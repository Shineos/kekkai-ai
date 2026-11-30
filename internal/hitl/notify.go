package hitl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/GuangxiZheng/kekkai-ai/internal/audit"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/model"
	"github.com/GuangxiZheng/kekkai-ai/internal/httpx"
	"github.com/GuangxiZheng/kekkai-ai/internal/notifytpl"
	"github.com/GuangxiZheng/kekkai-ai/internal/store"
)

const (
	// notifyInterval は、送信待ちを定期に確認する間隔。通常は承認待ちができた時点で処理するので、これは確認の位置づけ。
	notifyInterval = 60 * time.Second
	// notifyDebounce は、起こされてから処理を始めるまでの待ち時間。続けてできた承認待ちを1通にまとめる。
	notifyDebounce = time.Second
	// notifyMinGap は、起こされてから処理を行う最小の間隔。承認待ちが大量にできても、Slackへの送信はこれより密にならない。
	notifyMinGap = 2 * time.Second
	// notifyMaxItems は、1通に載せる承認レコードの件数の上限。
	notifyMaxItems = 10
	// notifyMaxItemsWithButtons は、承認ボタンを載せるときの1通あたりの上限。
	// 承認レコードごとにボタン（actions ブロック）が増えるため、Slack のブロック数の上限（50）に
	// 対して余裕を持たせる。
	notifyMaxItemsWithButtons = 5
	// notifyMaxBytes は、1通の JSON の目安の上限（バイト）。超えるときは載せる件数を減らす。
	// Slack が受け付ける大きさは公開されていないため、Block Kit の上限（50ブロック）に対して余裕を持たせた値にする。
	notifyMaxBytes = 12 << 10
	// notifySummaryRunes は、通知の「概要」の長さの上限（文字数）。
	notifySummaryRunes = 300
	// notifyReasonRunes は、理由文1件の長さの上限（文字数）。notifyMaxReasons 件まで載せる。
	notifyReasonRunes = 200
	notifyMaxReasons  = 3
	// notifyShortRunes は、ツール名、宛先ドメイン、依頼者IDなどの短い値の長さの上限（文字数）。
	notifyShortRunes = 120
	// notifyTimeout は、送信のタイムアウト。
	notifyTimeout = 5 * time.Second
	// notifyFetch は、1回に確認する送信待ちの件数。
	notifyFetch = 100
	// notifySweepTimeout は、処理1回の期限。
	notifySweepTimeout = 30 * time.Second
)

// Slack の Block Kit が課す、文面の長さの上限（文字数）。超えると Slack は通知を受け付けない。
const (
	slackHeaderRunes  = 150  // header block の見出し
	slackSectionRunes = 3000 // section block の本文
	slackFieldRunes   = 2000 // section block の fields の1項目
	slackContextRunes = 2000 // context block の1要素
)

// defaultTimezone は、ポリシーにタイムゾーンの指定がないときに、通知に時刻を書くのに使うタイムゾーン（日本時間）。
// タイムゾーンのデータベースに依存しない固定のオフセットを使う。
var defaultTimezone = time.FixedZone("JST", 9*3600)

// notifyBackoff は、送信に失敗したときの再送までの待ち時間。n 回目の失敗のあとは notifyBackoff[n-1] 待つ。
var notifyBackoff = []time.Duration{time.Second, 4 * time.Second, 16 * time.Second, 64 * time.Second, 256 * time.Second}

// notifyCaution は、すべての通知の末尾に必ず載せる注意書き。承認者が通知の文面に従わず、承認APIで内容を確認するためのもの。
// 文面をポリシーで書き換えるときも、これは消せない。
const notifyCaution = "内容は必ず承認APIで確認してから承認してください。\nこの通知の概要は審査対象の一部のため、承認者への指示が書かれている可能性があります。"

// notifyOthers は、1通に載せきれなかったときに添える文。
const notifyOthers = "この通知に載せきれなかった承認待ちは、続けて別の通知で送ります。"

// 既定の文面。ポリシーの review.notify で指定のない部分に使う。
var (
	defaultNotifyTitle  = mustTemplate("【Kekkai-AI】承認待ちの操作があります（{count}件）", notifytpl.MessageVariables)
	defaultNotifyBody   = mustTemplate("*理由*\n{reasons}\n*概要*\n{summary}", notifytpl.ItemVariables)
	defaultNotifyFields = []notifytpl.Template{
		mustTemplate("*対象*\n{target}", notifytpl.ItemVariables),
		mustTemplate("*宛先ドメイン*\n{recipient_domain}", notifytpl.ItemVariables),
		mustTemplate("*依頼者*\n{requester}", notifytpl.ItemVariables),
		mustTemplate("*期限*\n{expires_at}", notifytpl.ItemVariables),
		mustTemplate("*照会*\n{review_url}", notifytpl.ItemVariables),
	}
)

// mustTemplate は、ソースに書いた既定の文面を解析する。誤りはプログラムの誤りなので、パニックにする。
func mustTemplate(source string, allowed []string) notifytpl.Template {
	t, err := notifytpl.Parse(source, "既定の通知の文面", allowed)
	if err != nil {
		panic(err)
	}
	return t
}

// notifierInfo は、承認レコードに保存した実行者の情報のうち、通知に使うもの。
type notifierInfo struct {
	UserID string `json:"user_id"`
}

// Notifier は、承認待ちの承認レコードを Slack に通知する。送信のみで、承認のURLやボタンは含めない。
//
// 文面は Block Kit のメッセージで、マスク済みの要約だけを載せる。文面は導入者がポリシーで書き換えられるが、
// 変数が返すのはマスク済みの要約と識別情報だけなので、審査対象の原文を通知に出すことはできない。
// 通知の末尾の注意書き（notifyCaution）は固定で、消せない。
//
// 送信は、送信待ちのテーブル（outbox）を介して行う。承認レコードの作成と同じトランザクションで
// 送信待ちに登録し、このワーカーが送る。承認待ちができたときは Wake で起こされてすぐ送る。
// 失敗した場合は指数バックオフで再送する。
type Notifier struct {
	st      *store.Store
	svc     *Service
	webhook string
	tmpl    model.NotifyTemplate
	client  *http.Client
	log     *slog.Logger
	m       Metrics
	wake    chan struct{}
	// buttons は、通知に承認ボタンを載せるか（Slackアプリの Signing Secret を設定したときだけ有効）。
	buttons bool

	// 送信の歩調と再送の待ち時間。テストでは短くする。
	interval time.Duration
	debounce time.Duration
	minGap   time.Duration
	backoff  []time.Duration
}

// NewNotifier は、Slack通知の送信者を作る。cfg.WebhookURL が空なら通知しない。
// WebhookURL は、起動時に httpx.ValidateSlackWebhook で検証済みであること。
// proxy は、導入者が環境変数で指定したプロキシ（httpx.ParseProxy の戻り値）。nil なら直接接続する。
func NewNotifier(st *store.Store, svc *Service, cfg model.NotifyConfig, proxy *url.URL, log *slog.Logger, m Metrics) *Notifier {
	return &Notifier{
		st: st, svc: svc, webhook: cfg.WebhookURL, tmpl: cfg.Template, client: httpx.NewOutboundClient(notifyTimeout, proxy),
		log: log, m: m, wake: make(chan struct{}, 1),
		interval: notifyInterval, debounce: notifyDebounce, minGap: notifyMinGap, backoff: notifyBackoff,
	}
}

// Enabled は、通知を行う設定かどうか。
func (n *Notifier) Enabled() bool { return n != nil && n.webhook != "" }

// EnableSlackButtons は、通知に承認ボタンを載せるようにする。
// Slackアプリの Signing Secret（KEKKAI_SLACK_SIGNING_KEY）を設定し、Slackアプリ側に
// Request URL を登録したときに呼ぶ。呼ばない限り、通知にボタンは載らない。
func (n *Notifier) EnableSlackButtons() {
	if n != nil {
		n.buttons = true
	}
}

// Wake は、通知の送信待ちができたことを伝える。Run が少し待ってから処理する。ブロックしない。
// 通知しない設定のときは、何もしない。
func (n *Notifier) Wake() {
	if n == nil || !n.Enabled() {
		return
	}
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

// Run は、送信待ちの通知を処理する。起動直後と、Wake で起こされたときに処理し、
// そのほかは次の送信時刻（再送の時刻、通知を待っている承認レコードの時刻）に処理する。
// 確認として、一定の間隔でも処理する。ctx がキャンセルされるまで繰り返す。
//
// 処理はこのゴルーチンの中だけで行う。送信待ちの行は処理の開始時に確保しないため、
// 複数のゴルーチンで同時に Sweep を動かすと二重に送ることがある。
func (n *Notifier) Run(ctx context.Context) {
	ok := n.sweep(ctx) == nil
	ticker := time.NewTicker(n.interval)
	defer ticker.Stop()
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		<-timer.C
	}
	defer timer.Stop()
	n.schedule(ctx, timer, ok)
	// notBefore は、次に Wake による処理を始めてよい時刻。送信の間隔を空けるため。
	var notBefore time.Time
	for {
		var ok bool
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ok = n.sweep(ctx) == nil
		case <-timer.C:
			ok = n.sweep(ctx) == nil
		case <-n.wake:
			// 続けてできた承認待ちを1通にまとめ、前の処理との間隔を空ける。
			if !sleepContext(ctx, n.debounce) {
				return
			}
			if wait := notBefore.Sub(time.Now()); wait > 0 {
				if !sleepContext(ctx, wait) {
					return
				}
			}
			notBefore = time.Now().Add(n.minGap)
			ok = n.sweep(ctx) == nil
		}
		n.schedule(ctx, timer, ok)
	}
}

// sweep は、処理を1回行う。エラーはログに出して返す。
func (n *Notifier) sweep(ctx context.Context) error {
	sctx, cancel := context.WithTimeout(ctx, notifySweepTimeout)
	defer cancel()
	err := n.Sweep(sctx, time.Now())
	if err != nil && !errors.Is(err, context.Canceled) {
		n.log.Error("Slack通知の処理に失敗しました", "error", err.Error())
	}
	return err
}

// schedule は、次の処理の時刻を決める。今すぐ送るべきものが残っていて、直前の処理が成功しているときは
// 自分自身を起こす（Wake の歩調に任せる）。送信時刻が先のものだけのときは、その時刻まで待つ。
// 直前の処理が失敗しているときは、すぐにやり直さず、定期の確認（interval）に任せる。
// 失敗のあとにすぐやり直すと、送信は済んだのに送信済みの記録ができていない場合に、同じ通知を何度も送ることになるため。
func (n *Notifier) schedule(ctx context.Context, timer *time.Timer, afterSuccess bool) {
	// 前に設定した時刻を取り消す。発火済みで読まれていない値が残っていないようにする。
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	next, ok, err := n.st.NextNotificationAt(ctx)
	if err != nil {
		n.log.Error("通知の送信待ちを確認できませんでした", "error", err.Error())
		return
	}
	if !ok {
		return
	}
	if !next.After(time.Now()) {
		if afterSuccess {
			n.Wake()
		}
		return
	}
	timer.Reset(next.Sub(time.Now()))
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Sweep は、送信時刻を過ぎた送信待ちを処理する。1回につき1通まで送る。
// 1通に載せきれない分が残っているときは、呼び出し元が続けて Sweep を呼ぶこと。
func (n *Notifier) Sweep(ctx context.Context, now time.Time) error {
	due, err := n.st.DueNotifications(ctx, now, notifyFetch)
	if err != nil {
		return err
	}
	var done []store.Due
	var items []notifyItem
	rest := 0 // 1通に載せきれない件数
	for _, d := range due {
		if d.ReviewStatus != store.StatusPending {
			// すでに承認・却下・期限切れのものは、通知せずに送信済みにする。
			done = append(done, d)
			continue
		}
		// ボタンを載せるときは、1通に載せられる件数が減る（ブロック数の上限に対して余裕を取るため）。
		maxItems := notifyMaxItems
		if n.buttons {
			maxItems = notifyMaxItemsWithButtons
		}
		if len(items) == maxItems {
			rest++
			continue
		}
		v, err := n.svc.Get(ctx, d.ReviewID)
		if errors.Is(err, store.ErrNotFound) {
			// 読めないものは送れない。送信済みにしないと、この先も毎回拾われるため、送信済みにする。
			done = append(done, d)
			continue
		}
		if err != nil {
			return err
		}
		items = append(items, notifyItem{due: d, view: v})
	}
	if err := n.st.NotificationsSent(ctx, done, now, nil); err != nil {
		return err
	}
	if len(items) == 0 {
		return nil
	}
	// 1通の大きさに収まる件数だけ載せる。1件だけでも収まらないときは、そのまま送って Slack に判定させる。
	take := items
	body, err := n.payload(take, rest)
	if err != nil {
		return err
	}
	for len(body) > notifyMaxBytes && len(take) > 1 {
		take = take[:len(take)-1]
		if body, err = n.payload(take, rest+len(items)-len(take)); err != nil {
			return err
		}
	}
	status, err := sendSlack(ctx, n.client, n.webhook, body)
	if err != nil {
		n.failed(ctx, dues(take), now, status, err)
		return nil
	}
	ev, err := audit.Record(audit.Event{Type: audit.NotifySent, Payload: notifyCount{Count: len(take)}})
	if err != nil {
		return err
	}
	if err := n.st.NotificationsSent(ctx, dues(take), now, &ev); err != nil {
		return err
	}
	n.m.NotifyInc("sent")
	return nil
}

// notifyItem は、1通に載せる承認レコードと、その送信待ちの行。
type notifyItem struct {
	due  store.Due
	view *View
}

func dues(items []notifyItem) []store.Due {
	out := make([]store.Due, 0, len(items))
	for _, it := range items {
		out = append(out, it.due)
	}
	return out
}

// payload は、承認レコードから Slack に送る JSON を作る。others は、1通に載せきれなかった件数。
func (n *Notifier) payload(items []notifyItem, others int) ([]byte, error) {
	views := make([]*View, len(items))
	for i, it := range items {
		views[i] = it.view
	}
	return encodeSlack(buildSlackMessage(views, others, n.tmpl, "", n.buttons))
}

// notifyCount は、notify.sent と notify.failed の監査イベントの内容。
type notifyCount struct {
	Count  int    `json:"count"`
	Reason string `json:"reason,omitempty"`
}

// slackError は、Slack が 2xx 以外で応答したときのエラー。code は、応答の本文が既知のエラーコードのときだけ入る。
type slackError struct {
	status int
	code   string
}

func (e *slackError) Error() string {
	if e.code != "" {
		return fmt.Sprintf("slack %s (http %d)", e.code, e.status)
	}
	return fmt.Sprintf("http %d", e.status)
}

// slackCodes は、Slack の Incoming Webhook が応答の本文で返すエラーコード。
var slackCodes = map[string]bool{
	"no_service":           true, // Webhook が無効、無効化、または削除されている
	"invalid_payload":      true, // JSON の形が正しくない
	"no_text":              true, // text がない
	"too_many_attachments": true,
	"too_many_blocks":      true,
	"invalid_blocks":       true,
	"block_mismatch":       true,
}

// knownSlackCode は、応答の本文が既知のエラーコードと一致するとき、そのコードを返す。ほかの本文は使わない。
// （エラーの応答に送信内容の写しが含まれることがあるため、記録するのは既知のコードだけにする。）
func knownSlackCode(body string) string {
	code := strings.TrimSpace(body)
	if slackCodes[code] {
		return code
	}
	return ""
}

// sendSlack は、SlackのIncoming Webhookに JSON を送る。ステータスコードと、失敗したときのエラーを返す。
// エラーにはURLが含まれることがあるため、呼び出し元で分類して扱う。
func sendSlack(ctx context.Context, client *http.Client, webhook string, body []byte) (int, error) {
	if err := httpx.ValidateSlackWebhook(webhook); err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhook, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// 失敗のときだけ、応答の先頭を読む。Slack は "no_service" などの短いコードを返す。
		// 読んだものが既知のコードと一致したときだけ、種類として使う。本文そのものは記録しない。
		head, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return resp.StatusCode, &slackError{status: resp.StatusCode, code: knownSlackCode(string(head))}
	}
	// 成功の応答の本文は読まない（送信した内容の写しを含むことがあるため）。
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	return resp.StatusCode, nil
}

// SendSlack は、SlackのIncoming Webhookに JSON を送る（kekkai notify test 用）。
// proxy は、導入者が環境変数で指定したプロキシ。nil なら直接接続する。
// ステータスコードと、失敗したときのエラーを返す。エラーにURLが含まれることがあるため、
// 表示するときは NotifyReason で種類にしてからにすること。
func SendSlack(ctx context.Context, webhook string, proxy *url.URL, body []byte) (int, error) {
	return sendSlack(ctx, httpx.NewOutboundClient(notifyTimeout, proxy), webhook, body)
}

// NotifyReason は、送信の失敗を、記録してよい短い種類にする。URLや応答の本文は出さない。
func NotifyReason(status int, err error) string { return classifyNotifyError(status, err) }

// failed は、送信に失敗した通知の再送を予約する。再送の上限に達したものはあきらめる。
// エラーの本文にはURLや送信内容が含まれ得るため、分類した種類だけを記録する。
func (n *Notifier) failed(ctx context.Context, due []store.Due, now time.Time, status int, err error) {
	reason := classifyNotifyError(status, err)
	n.log.Warn("Slack通知を送れませんでした", "count", len(due), "reason", reason, "status", status, "hint", NotifyHint(reason))
	n.m.NotifyInc("failed")
	var retry, abandon []store.Due
	for _, d := range due {
		if d.Attempts >= store.MaxNotifyRetries {
			abandon = append(abandon, d)
		} else {
			retry = append(retry, d)
		}
	}
	// 待ち時間は、これまでの失敗の回数で決まる。同じ回数のものをまとめて予約する。
	groups := map[int][]store.Due{}
	for _, d := range retry {
		groups[d.Attempts] = append(groups[d.Attempts], d)
	}
	for attempts, group := range groups {
		if err := n.st.NotificationsRetry(ctx, group, now.Add(n.backoff[attempts]), reason); err != nil {
			n.log.Error("Slack通知の再送の予約に失敗しました", "error", err.Error())
		}
	}
	if len(abandon) > 0 {
		ev, err := audit.Record(audit.Event{Type: audit.NotifyFailed, Payload: notifyCount{Count: len(abandon), Reason: reason}})
		if err != nil {
			n.log.Error("監査イベントを作成できません", "error", err.Error())
			return
		}
		if err := n.st.NotificationsAbandoned(ctx, abandon, now, reason, &ev); err != nil {
			n.log.Error("Slack通知の中断の記録に失敗しました", "error", err.Error())
		}
	}
}

// classifyNotifyError は、送信の失敗を、記録してよい短い種類に分ける。URLや応答の本文は出さない。
func classifyNotifyError(status int, err error) string {
	var se *slackError
	if status != 0 && errors.As(err, &se) && se.code != "" {
		return "slack_" + se.code
	}
	switch {
	case status != 0:
		return fmt.Sprintf("http_%d", status)
	case err == nil:
		return "unknown"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, httpx.ErrUnsafeDestination):
		return "unsafe_destination"
	case strings.Contains(err.Error(), "proxyconnect"):
		// プロキシへの接続や、プロキシとの CONNECT の交渉に失敗した（プロキシを指定したときだけ起こる）。
		return "proxy"
	case strings.Contains(err.Error(), "no such host") || strings.Contains(err.Error(), "ServerMisbehaving"):
		return "dns"
	}
	return "network"
}

// NotifyHint は、失敗の種類（NotifyReason の戻り値）ごとの対処の案内。当てはまるものがないときは空文字列。
func NotifyHint(reason string) string {
	switch reason {
	case "slack_no_service":
		return "Webhook が無効か、無効化されています。Slack で Incoming Webhook の設定を確認してください。"
	case "slack_invalid_payload", "slack_invalid_blocks", "slack_no_text", "slack_block_mismatch":
		return "通知の文面を確認してください（kekkai notify preview）。"
	case "slack_too_many_attachments", "slack_too_many_blocks":
		return "通知の文面が長すぎます。review.notify の fields や body を短くしてください。"
	case "http_429":
		return "Slack の送信回数の上限に達しました。しばらく待ってから再送します。"
	case "unsafe_destination":
		return "Webhook URL が送信してよい形ではありません。環境変数 SLACK_WEBHOOK_URL の値を確認してください。"
	case "dns", "network":
		return "Slack に接続できません。hooks.slack.com へ HTTPS で直接接続できるか確認してください（プロキシを使う環境では KEKKAI_SLACK_PROXY_URL を設定してください）。"
	case "timeout":
		return "Slack からの応答がありません。hooks.slack.com へ HTTPS で直接接続できるか確認してください（プロキシを使う環境では KEKKAI_SLACK_PROXY_URL を設定してください）。"
	case "proxy":
		return "プロキシに接続できないか、プロキシが接続を拒みました。KEKKAI_SLACK_PROXY_URL のホストとポート、プロキシの認証設定を確認してください。"
	}
	return ""
}

// ---- 文面 ----

// slackMessage は、Incoming Webhook に送る JSON の形。
//   - text は、通知（プッシュ通知やプレビュー）に使われる平文のまとめ。
//   - attachments は、色付きの帯（color）と、その中の Block Kit のブロックからなるメッセージカード。
type slackMessage struct {
	// Text は送らない。Incoming Webhook では text と attachments が両方あると、チャンネルに
	// text が先に表示されてカードと重複する。カードだけを送る（text がなくても受け付けられることを
	// 実機で確認済み。プッシュ通知の文面は text から作られるため、簡素になる欠点はある）。
	Text        string            `json:"text,omitempty"`
	Attachments []slackAttachment `json:"attachments"`
}

type slackAttachment struct {
	Color  string       `json:"color"` // good、warning、danger、または #RRGGBB。メッセージの左端の帯の色
	Blocks []slackBlock `json:"blocks"`
}

type slackBlock struct {
	Type     string      `json:"type"` // header、section、divider、context、actions
	Text     *slackText  `json:"text,omitempty"`
	Fields   []slackText `json:"fields,omitempty"`
	// Elements は、context ブロックでは slackText、actions ブロックでは slackButton の並び。
	Elements []any `json:"elements,omitempty"`
}

// slackButton は、承認ボタン（actions ブロックの要素）。
type slackButton struct {
	Type     string    `json:"type"` // button
	Text     slackText `json:"text"`
	Style    string    `json:"style,omitempty"` // primary（承認）、danger（却下）
	ActionID string    `json:"action_id"`
	Value    string    `json:"value"` // 承認ID
}

// ボタンに付ける識別子。押下のインタラクションで、押されたボタンを確かめるのに使う。
const (
	buttonApprove = "review.approve"
	buttonReject  = "review.reject"
)

type slackText struct {
	Type string `json:"type"` // plain_text または mrkdwn
	Text string `json:"text"`
}

func plain(text string) *slackText  { return &slackText{Type: "plain_text", Text: text} }
func mrkdwn(text string) *slackText { return &slackText{Type: "mrkdwn", Text: text} }

// buildSlackMessage は、承認レコードから Slack に送るメッセージカードを組み立てる。
//
// 並びは、見出し（header）、承認レコードごとの「承認ID、項目（2段組）、本文、承認ボタン、区切り線」、
// 載せきれなかった件数の注記、導入先の注記（review.notify.footer）、注意書き、ポリシーのバージョン。
// BLOCK に相当する内容が1件でもあれば、帯の色を danger（赤）にする。それ以外は warning（黄）。
//
// tmpl の指定のない部分には既定の文面を使う。notice が空でなければ、見出しの直後に載せる
// （kekkai notify test が、実際の承認待ちではないことを伝えるため）。
// others は、1通に載せきれなかった承認レコードの件数。
// buttons が真のときは、承認レコードごとに承認と却下のボタンを載せる（押下は /v1/slack/interactions で受ける）。
func buildSlackMessage(views []*View, others int, tmpl model.NotifyTemplate, notice string, buttons bool) slackMessage {
	title, fields, body := notifyTemplateOf(tmpl)
	brand, brandURL := brandOf(tmpl)
	tmpl.Brand, tmpl.BrandURL = brand, brandURL
	msgVars := map[string]string{"count": strconv.Itoa(len(views)), "others": strconv.Itoa(others), "brand": brand}

	context := []any{}
	blocks := []slackBlock{{Type: "header", Text: plain(clip(title.Render(msgVars, nil), slackHeaderRunes))}}
	if notice != "" {
		blocks = append(blocks, slackBlock{Type: "section", Text: mrkdwn(clip(escapeMrkdwn(notice), slackSectionRunes))})
	}
	color := "warning"
	loc := locationOf(tmpl)
	for _, v := range views {
		values := itemValues(v, loc)
		values["review_url"] = reviewURL(tmpl.APIURL, v.Review.ID)
		blocks = append(blocks, slackBlock{Type: "section", Text: mrkdwn(idLine(v))})
		if texts := renderFields(fields, values); len(texts) > 0 {
			blocks = append(blocks, slackBlock{Type: "section", Fields: texts})
		}
		if text := strings.TrimSpace(body.Render(values, escapeMrkdwn)); text != "" {
			blocks = append(blocks, slackBlock{Type: "section", Text: mrkdwn(clip(text, slackSectionRunes))})
		}
		if buttons {
			blocks = append(blocks, slackBlock{Type: "actions", Elements: []any{
				slackButton{Type: "button", Text: slackText{Type: "plain_text", Text: "承認"}, Style: "primary", ActionID: buttonApprove, Value: v.Review.ID},
				slackButton{Type: "button", Text: slackText{Type: "plain_text", Text: "却下"}, Style: "danger", ActionID: buttonReject, Value: v.Review.ID},
			}})
		}
		blocks = append(blocks, slackBlock{Type: "divider"})
		if v.Review.SeverityHint == "block" {
			color = "danger"
		}
	}
	if others > 0 {
		blocks = append(blocks, slackBlock{Type: "context", Elements: []any{*mrkdwn(notifyOthers)}})
	}
	if footer := strings.TrimSpace(tmpl.Footer.Render(msgVars, escapeMrkdwn)); footer != "" {
		blocks = append(blocks, slackBlock{Type: "section", Text: mrkdwn(clip(footer, slackSectionRunes))})
	}
	blocks = append(blocks, slackBlock{Type: "section", Text: mrkdwn(notifyCaution)})
	if brand := brandMrkdwn(tmpl); brand != "" {
		context = append(context, *mrkdwn(brand))
	}
	context = append(context, *mrkdwn("Kekkai-AI"))
	if len(views) > 0 && views[0].Review.PolicyVersion != "" {
		context = append(context, *mrkdwn("ポリシー " + escapeMrkdwn(views[0].Review.PolicyVersion)))
	}
	blocks = append(blocks, slackBlock{Type: "context", Elements: context})

	return slackMessage{
		Attachments: []slackAttachment{{Color: color, Blocks: blocks}},
	}
}

// 既定の提供元の名前と、そのリンク先。ポリシーに指定がないときに使う。
const (
	defaultNotifyBrand    = "Shineos Inc."
	defaultNotifyBrandURL = "https://shineos.com/"
)

// brandOf は、提供元の名前とリンク先を返す。名前の指定がないときは既定値（Shineos Inc. とそのサイト）。
// 名前だけが指定されていてリンクがないときは、リンクなしの平文になる（brandURL は空）。
func brandOf(tmpl model.NotifyTemplate) (string, string) {
	if tmpl.Brand == "" {
		return defaultNotifyBrand, defaultNotifyBrandURL
	}
	return tmpl.Brand, tmpl.BrandURL
}

// brandMrkdwn は、通知の末尾（context）に載せる提供元の名前。リンクの設定があれば mrkdwn のリンクにする。
// 文面（brand、brand_url）はポリシーに書かれたものなので、リンクの URL はエスケープせずそのまま使う。
// 空のときは載せない。
func brandMrkdwn(tmpl model.NotifyTemplate) string {
	if tmpl.Brand == "" {
		return ""
	}
	if tmpl.BrandURL == "" {
		return escapeMrkdwn(tmpl.Brand)
	}
	return "<" + tmpl.BrandURL + "|" + escapeMrkdwn(tmpl.Brand) + ">"
}

// brandText は、文面の変数 {brand} に差し込む名前（リンクなしの平文。見出しは plain_text のため）。
func brandText(tmpl model.NotifyTemplate) string {
	return tmpl.Brand
}

// notifyTemplateOf は、ポリシーの文面に、指定のない部分の既定の文面を当てたものを返す。
func notifyTemplateOf(tmpl model.NotifyTemplate) (title notifytpl.Template, fields []notifytpl.Template, body notifytpl.Template) {
	title, fields, body = tmpl.Title, tmpl.Fields, tmpl.Body
	if title.IsZero() {
		title = defaultNotifyTitle
	}
	if len(fields) == 0 {
		fields = defaultNotifyFields
	}
	if body.IsZero() {
		body = defaultNotifyBody
	}
	return title, fields, body
}

// renderFields は、承認レコードごとの項目（2段組）を組み立てる。空になった項目は載せない。
func renderFields(fields []notifytpl.Template, values map[string]string) []slackText {
	var out []slackText
	for _, f := range fields {
		if text := strings.TrimSpace(f.Render(values, escapeMrkdwn)); text != "" {
			out = append(out, *mrkdwn(clip(text, slackFieldRunes)))
		}
	}
	return out
}

// idLine は、承認レコードの先頭に必ず載せる行。承認IDはコピーしやすいようにコードの書式にする。
// ラベルと承認IDは別の行にする。同じ行にすると、狭い画面（携帯など）で承認IDが右端からはみ出すため。
// BLOCK に相当する内容があれば、その旨を強調して書く。
func idLine(v *View) string {
	line := "*承認ID*\n`" + v.Review.ID + "`"
	if v.Review.SeverityHint == "block" {
		line += "\n*BLOCK に相当する内容が含まれます（severity_hint: block）*"
	}
	return line
}

// locationOf は、通知に時刻を書くときのタイムゾーンを返す。指定がなければ既定（日本時間）。
func locationOf(tmpl model.NotifyTemplate) *time.Location {
	if tmpl.Timezone != nil {
		return tmpl.Timezone
	}
	return defaultTimezone
}

// itemValues は、承認レコードごとの文面に差し込む変数の値。loc は、時刻を書くときのタイムゾーン。
// どの値も、マスク済みの要約か、識別情報だけ（審査対象の原文は返さない）。値は mrkdwn の記号をエスケープしていない。
// エスケープは Template.Render で行う。値がないときは「—」を返す。
// reviewURL は、承認レコードの照会（GET /v1/reviews/{id}）の URL。
// ベースURL（review.notify.api_url）の指定がなければパスだけを返す。指定があればフルのURLになる。
// Kekkai-AI 自身はこの URL にリクエストを送らない（通知に載せるだけ）。
func reviewURL(apiURL, reviewID string) string {
	if apiURL == "" {
		return "/v1/reviews/" + reviewID
	}
	return strings.TrimRight(apiURL, "/") + "/v1/reviews/" + reviewID
}

func itemValues(v *View, loc *time.Location) map[string]string {
	var info notifierInfo
	if len(v.Context) > 0 {
		json.Unmarshal(v.Context, &info)
	}
	var first ItemView
	if len(v.Items) > 0 {
		first = v.Items[0]
	}
	return map[string]string{
		"review_id":        v.Review.ID,
		"target":           targetLabel(first),
		"tool":             dash(clip(str(first.Tool), notifyShortRunes)),
		"recipient_domain": dash(clip(recipientDomain(first), notifyShortRunes)),
		"requester":        dash(clip(info.UserID, notifyShortRunes)),
		"reasons":          reasonsText(v.Reasons),
		"summary":          summaryText(v.Items),
		"rules":            dash(clip(rulesText(v.Items), notifyReasonRunes)),
		"severity":         severityText(v.Review.SeverityHint),
		"created_at":       timeText(v.Review.CreatedAt, loc),
		"expires_at":       timeText(v.Review.ExpiresAt, loc),
		"evaluation_id":    v.Review.EvaluationID,
		"policy_version":   v.Review.PolicyVersion,
	}
}

// targetLabel は、承認を必要とする項目の種類を、承認者に伝わる言葉で表す。
func targetLabel(it ItemView) string {
	switch it.Kind {
	case model.KindUserInput:
		return "入力内容（user_input）"
	case model.KindLLMText:
		return "回答文（llm_text）"
	}
	if name := str(it.Tool); name != "" {
		return name
	}
	return "ツール呼び出し（tool_call）"
}

// recipientDomain は、ツール呼び出しの宛先ドメイン（メールなど、宛先のあるツール）。
func recipientDomain(it ItemView) string {
	for _, ev := range it.Evidence {
		if domain, ok := ev["recipient_domain"].(string); ok && domain != "" {
			return domain
		}
	}
	return ""
}

// reasonsText は、承認を必要とする理由を箇条書きにする。長い理由は切り詰め、多いときは件数で伝える。
func reasonsText(reasons []model.Reason) string {
	var lines []string
	for i, r := range reasons {
		if i == notifyMaxReasons {
			lines = append(lines, fmt.Sprintf("• ほか%d件の理由", len(reasons)-notifyMaxReasons))
			break
		}
		lines = append(lines, "• "+clip(r.Text, notifyReasonRunes))
	}
	if len(lines) == 0 {
		return "—"
	}
	return strings.Join(lines, "\n")
}

// summaryText は、最初の項目の要約。項目が複数あるときは、その旨を添える。
func summaryText(items []ItemView) string {
	if len(items) == 0 {
		return "—"
	}
	s := clip(items[0].Summary, notifySummaryRunes)
	if len(items) > 1 {
		s += fmt.Sprintf("\n（この承認待ちにはほか%d件の項目があります。内容は照会APIで確認してください）", len(items)-1)
	}
	return s
}

// rulesText は、承認を必要とする項目に一致したルールID（重複を除く）。
func rulesText(items []ItemView) string {
	seen := map[string]bool{}
	var rules []string
	for _, it := range items {
		for _, r := range it.MatchedRules {
			if r != "" && !seen[r] {
				seen[r] = true
				rules = append(rules, r)
			}
		}
	}
	return strings.Join(rules, ", ")
}

// severityText は、承認の判断の参考になる深刻度（severity_hint）。
func severityText(hint string) string {
	if hint == "block" {
		return "BLOCK 相当（severity_hint: block）"
	}
	return "—"
}

// timeText は、時刻を指定のタイムゾーンで書く（例: 2026-11-26 21:00 JST）。
// タイムゾーンに略称がなければ、協定世界時からの差（例: +09:00）を書く。
func timeText(t time.Time, loc *time.Location) string {
	if t.IsZero() {
		return "—"
	}
	local := t.In(loc)
	name, offset := local.Zone()
	if name == "" || name[0] == '+' || name[0] == '-' || name[0] >= '0' && name[0] <= '9' {
		sign := "+"
		if offset < 0 {
			sign, offset = "-", -offset
		}
		name = fmt.Sprintf("%s%02d:%02d", sign, offset/3600, offset%3600/60)
	}
	return local.Format("2006-01-02 15:04") + " " + name
}

// escapeMrkdwn は、Slack の mrkdwn で特別な意味を持つ記号をエスケープする。
// 変数の値（審査対象に由来する要約、ツール名、宛先を含む）すべてに使い、リンクやメンションとして解釈されないようにする。
// テンプレートそのものは導入者のポリシーに書かれたものであるため、書式（*太字* など）はそのまま使える。
func escapeMrkdwn(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// clip は、文面を上限の文字数に切り詰める。切り詰めたときは末尾に「…」を付ける。
// 切り目が、一体として表示される文字の並びの途中にならないようにする
// （濁点などの結合文字、絵文字の肌の色や異体字の指定、零幅文字で連結された絵文字、旗を作る地域指示子）。
// 区切りの空白で終わるようにし、空白のあとに「…」が来ないようにする。
func clip(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	end := max
	// 切り目（runes[end] の直前）が文字の並びの途中なら、並びの先頭まで戻る。
	for end > 0 && insideCluster(runes, end) {
		end--
	}
	return strings.TrimRight(string(runes[:end]), " \t\n\r") + "…"
}

// insideCluster は、runes[i] の直前で切ると文字の並びの途中になるかどうか。
func insideCluster(runes []rune, i int) bool {
	// 切り落とす側の先頭が、前の文字に付くものなら、その前で切ってはいけない。
	if continuesCluster(runes[i]) {
		return true
	}
	// 残す側の末尾が、次の文字に付くもの（絵文字を連結する零幅文字など）なら、その前で切ってはいけない。
	if joinsNext(runes[i-1]) {
		return true
	}
	// 地域指示子は2つで旗になる。並びの途中で切らない。
	return regionalIndicator(runes[i-1]) && regionalIndicator(runes[i])
}

// continuesCluster は、前の文字に付いて一体として表示される文字かどうか。
func continuesCluster(r rune) bool {
	return unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Sk, r) ||
		r == '\u200d' || r >= '\ufe00' && r <= '\ufe0f' || regionalIndicator(r)
}

// joinsNext は、次の文字に付いて一体として表示される文字かどうか（絵文字を連結する零幅文字）。
func joinsNext(r rune) bool {
	return r == '\u200d'
}

// regionalIndicator は、旗を作る地域指示子（絵文字）かどうか。
func regionalIndicator(r rune) bool {
	return r >= 0x1f1e6 && r <= 0x1f1ff
}

func dash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// encodeSlack は、メッセージを JSON にする。日本語などを実体参照に逃がさない（そのほうが小さくなる）。
func encodeSlack(m slackMessage) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// SamplePayload は、文面を確認するための見本の通知（kekkai notify preview / test が使う）。
// tmpl には、ポリシーの review.notify の文面を渡す。now は見本の承認待ちができた時刻。
func SamplePayload(tmpl model.NotifyTemplate, notice string, now time.Time, buttons bool) ([]byte, error) {
	tool := "send_email"
	view := &View{
		Review: &store.Review{
			ID: "rev_0123456789abcdef0123456789abcdef", EvaluationID: "evl_0123456789abcdef", PolicyVersion: "default-ja@0123456789ab",
			Status: store.StatusPending, Phase: model.PhasePostLLM, CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour),
		},
		Items: []ItemView{{
			Index: 0, Kind: model.KindToolCall, Tool: &tool, Decision: "HUMAN_REVIEW", MatchedRules: []string{"tool.external_recipient"},
			Evidence: []map[string]any{{"field": "args.to", "recipient_domain": "example.com"}},
			Summary:  "ツール: send_email / 宛先: taro@example.com / args.subject: 見積書のご送付 / args.body: 本日の打ち合わせの内容を踏まえ、見積書を添付します。",
		}},
		Reasons: []model.Reason{{Rule: "tool.external_recipient", Text: "社外ドメイン宛ての送信です。管理者の承認が必要です。"}},
		Context: json.RawMessage(`{"user_id":"yamada.taro"}`),
	}
	return encodeSlack(buildSlackMessage([]*View{view}, 0, tmpl, notice, buttons))
}
