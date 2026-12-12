package hitl

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Shineos/kekkai-ai/internal/engine"
	"github.com/Shineos/kekkai-ai/internal/engine/model"
	"github.com/Shineos/kekkai-ai/internal/httpx"
	"github.com/Shineos/kekkai-ai/internal/notifytpl"
	"github.com/Shineos/kekkai-ai/internal/rules/jp_pii"
	"github.com/Shineos/kekkai-ai/internal/rules/tools"
	"github.com/Shineos/kekkai-ai/internal/store"
	"github.com/Shineos/kekkai-ai/internal/testutil"
)

// テスト専用のダミーのWebhook URL。実際の送信は模擬の transport が受け取る。
const testWebhook = "https://hooks.slack.com/services/" + "T00000000/B00000000/XXXXXXXXXXXXXXXXXXXXXXXX"

type stubMetrics struct {
	reviews map[string]int
	notify  map[string]int
	pending int
}

func (m *stubMetrics) ReviewInc(status string) {
	if m.reviews == nil {
		m.reviews = map[string]int{}
	}
	m.reviews[status]++
}

func (m *stubMetrics) NotifyInc(result string) {
	if m.notify == nil {
		m.notify = map[string]int{}
	}
	m.notify[result]++
}

func (m *stubMetrics) SetPending(n int) { m.pending = n }

// fakeTransport は、SlackのWebhookの模擬。リクエストを受け取り、設定した応答を返す。
type fakeTransport struct {
	mu     sync.Mutex
	bodies []string
	urls   []string
	status int
	err    error
	body   string      // 応答の本文（失敗のときのエラーコードの確認に使う）
	posted chan string // リクエストを受け取るたびに本文を送る。nil なら送らない
}

func (f *fakeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	status, err, body := f.status, f.err, f.body
	f.bodies = append(f.bodies, string(raw))
	f.urls = append(f.urls, r.URL.String())
	f.mu.Unlock()
	if f.posted != nil {
		f.posted <- string(raw)
	}
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
}

// respond は、次からの応答を設定する。
func (f *fakeTransport) respond(status int, body string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.body, f.err = status, body, err
}

func (f *fakeTransport) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.bodies)
}

type notifyEnv struct {
	st  *store.Store
	svc *Service
	n   *Notifier
	ft  *fakeTransport
	m   *stubMetrics
	pol *model.Policy
	reg *engine.Registry
	now time.Time
}

func newNotifyEnv(t *testing.T) *notifyEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "data", "kekkai.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	reg := engine.NewRegistry()
	reg.Add(jp_pii.Pack{})
	reg.Add(tools.Pack{})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := &stubMetrics{}
	svc := NewService(st, reg, log, m)
	n := NewNotifier(st, svc, model.NotifyConfig{Provider: "slack", WebhookURL: testWebhook}, nil, log, m)
	ft := &fakeTransport{status: 200}
	n.client = &http.Client{Transport: ft}
	pol := &model.Policy{
		TTLHours: 24,
		Tools: map[string]model.ToolConfig{
			"send_email": {Type: "send_email", RecipientFields: []string{"to", "cc", "bcc"}, OnExternal: model.ActionReview},
		},
	}
	return &notifyEnv{st: st, svc: svc, n: n, ft: ft, m: m, pol: pol, reg: reg, now: time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)}
}

// createArgs は、承認レコードを1件作るときの指定。
type createArgs struct {
	notify bool
	after  time.Duration // 通知を送り始めるまでの待ち時間
	at     time.Time     // 承認レコードができた時刻。零値なら e.now（Run を実際の時刻で動かすテストでは time.Now() を渡す）
	body   string        // メールの本文（要約にそのまま載る）。空なら既定の文
	// setRequester を true にすると user を依頼者として保存する（空でも保存する）。
	user         string
	setRequester bool
}

// create は、社外宛てのメール送信に対する承認レコードを1件作る。
func (e *notifyEnv) create(t *testing.T, notify bool) string {
	t.Helper()
	return e.createWith(t, createArgs{notify: notify})
}

func (e *notifyEnv) createWith(t *testing.T, a createArgs) string {
	t.Helper()
	body := a.body
	if body == "" {
		body = "顧客リストを添付します"
	}
	contextJSON := `{"user_id":"u12345"}`
	if a.setRequester {
		b, err := json.Marshal(map[string]string{"user_id": a.user})
		if err != nil {
			t.Fatal(err)
		}
		contextJSON = string(b)
	}
	call := &model.ToolCall{ID: "call_1", Name: "send_email", Args: map[string]any{"to": "tanaka@external.com", "body": body}}
	items := []model.Item{{
		Index: 0, Kind: model.KindToolCall, ToolCallID: "call_1", Tool: "send_email", Call: call,
		Findings: []model.Finding{{RuleID: "tool.external_recipient", Decision: model.Review, Source: model.SourceDeterministic,
			Evidence: model.Evidence{"field": "args.to", "recipient_domain": "external.com"}, Description: "社外ドメイン宛ての送信です"}},
	}}
	reasons := []model.Reason{{Rule: "tool.external_recipient", Text: "社外ドメイン宛ての送信です。管理者の承認が必要です。"}}
	at := a.at
	if at.IsZero() {
		at = e.now
	}
	prep, err := e.svc.Prepare(Create{
		EvaluationID: "evl_1", PolicyVersion: "default-ja@abc", Phase: model.PhasePostLLM, RequestHash: "h",
		ContextJSON: contextJSON, Reasons: reasons, Items: items, Policy: e.pol, Now: at, Notify: a.notify, NotifyAfter: a.after,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Commit(context.Background(), prep); err != nil {
		t.Fatal(err)
	}
	return prep.Review.ID
}

// headerText は、カードの見出し（header block）の文字。
func headerText(m slackMessage) string {
	for _, b := range m.Attachments[0].Blocks {
		if b.Type == "header" && b.Text != nil {
			return b.Text.Text
		}
	}
	return ""
}

func decodeMessage(t *testing.T, raw string) slackMessage {
	t.Helper()
	var m slackMessage
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("送信内容が JSON ではありません: %v\n%s", err, raw)
	}
	// Elements は []any なので、JSON からは map として読まれる。組み立てたものと比べられるように、
	// 型（slackText か slackButton）に戻す。
	for ai := range m.Attachments {
		for bi := range m.Attachments[ai].Blocks {
			b := &m.Attachments[ai].Blocks[bi]
			for i, el := range b.Elements {
				m2, ok := el.(map[string]any)
				if !ok {
					continue
				}
				enc, err := json.Marshal(m2)
				if err != nil {
					t.Fatalf("ブロックの要素を書き戻せません: %v", err)
				}
				switch m2["type"] {
				case "plain_text", "mrkdwn":
					var st slackText
					if err := json.Unmarshal(enc, &st); err != nil {
						t.Fatalf("ブロックの要素を読めません: %v", err)
					}
					b.Elements[i] = st
				case "button":
					var sb slackButton
					if err := json.Unmarshal(enc, &sb); err != nil {
						t.Fatalf("ボタンを読めません: %v", err)
					}
					b.Elements[i] = sb
				}
			}
		}
	}
	return m
}

// mustT は、テストで使う文面を解析する。
func mustT(t *testing.T, source string, allowed []string) notifytpl.Template {
	t.Helper()
	tpl, err := notifytpl.Parse(source, "test", allowed)
	if err != nil {
		t.Fatal(err)
	}
	return tpl
}

// testView は、保存せずに組み立てた承認レコード（文面のテスト用）。
func testView(id string) *View {
	tool := "send_email"
	return &View{
		Review: &store.Review{
			ID: id, EvaluationID: "evl_1", PolicyVersion: "default-ja@abc", Status: store.StatusPending, Phase: model.PhasePostLLM,
			CreatedAt: time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC), ExpiresAt: time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC),
		},
		Items: []ItemView{{
			Index: 0, Kind: model.KindToolCall, Tool: &tool, Decision: "HUMAN_REVIEW", MatchedRules: []string{"tool.external_recipient"},
			Evidence: []map[string]any{{"field": "args.to", "recipient_domain": "external.com"}},
			Summary:  "ツール: send_email / 宛先: tanaka@external.com / args.body: 顧客リストを添付します",
		}},
		Reasons: []model.Reason{{Rule: "tool.external_recipient", Text: "社外ドメイン宛ての送信です。管理者の承認が必要です。"}},
		Context: json.RawMessage(`{"user_id":"u12345"}`),
	}
}

// 既定の文面は、見出し、承認ID、項目（2段組）、本文、区切り線、注意書き、ポリシーからなるメッセージカード。
// 審査対象の原文は載せず、マスク済みの要約（summary）だけを載せる。承認のURLやボタンは含めない。
func TestSlackMessageDefault(t *testing.T) {
	e := newNotifyEnv(t)
	id := e.create(t, true)
	v, err := e.svc.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := encodeSlack(buildSlackMessage([]*View{v}, 0, model.NotifyTemplate{}, "", false))
	if err != nil {
		t.Fatal(err)
	}
	const title = "【Kekkai-AI】承認待ちの操作があります（1件）"
	m := decodeMessage(t, string(raw))
	if len(m.Attachments) != 1 || m.Attachments[0].Color != "warning" {
		t.Fatalf("attachments が違います: %+v", m.Attachments)
	}
	want := []slackBlock{
		{Type: "header", Text: plain(title)},
		{Type: "section", Text: mrkdwn("*承認ID*\n`" + id + "`")},
		{Type: "section", Fields: []slackText{
			*mrkdwn("*対象*\nsend_email"), *mrkdwn("*宛先ドメイン*\nexternal.com"), *mrkdwn("*依頼者*\nu12345"), *mrkdwn("*期限*\n2026-11-26 21:00 JST"),
			*mrkdwn("*照会*\n/v1/reviews/" + id),
		}},
		{Type: "section", Text: mrkdwn("*理由*\n• 社外ドメイン宛ての送信です。管理者の承認が必要です。\n*概要*\nツール: send_email / 宛先: tanaka@external.com / args.body: 顧客リストを添付します")},
		{Type: "divider"},
		{Type: "section", Text: mrkdwn(notifyCaution)},
		{Type: "context", Elements: []any{*mrkdwn("<https://shineos.com/|Shineos Inc.>"), *mrkdwn("Kekkai-AI"), *mrkdwn("ポリシー default-ja@abc")}},
	}
	if got := m.Attachments[0].Blocks; !reflect.DeepEqual(got, want) {
		t.Errorf("ブロックが違います:\n got: %+v\nwant: %+v", got, want)
	}
	// トップレベルの text は送らない（カードの前の表示と重複するため）。見出しはカードの header。
	if m.Text != "" || headerText(m) != title {
		t.Errorf("text と見出しが違います: text=%q header=%q", m.Text, headerText(m))
	}
	// HTML の実体参照への置き換えはしない（そのほうが小さくなる）。
	if bytes.Contains(raw, []byte(`\u0026`)) || bytes.Contains(raw, []byte(`\u003c`)) {
		t.Errorf("HTML の実体参照に置き換わっています: %s", raw)
	}
}

// 審査対象に由来する値は、mrkdwn の記号（メンション、リンク）として解釈されないようにエスケープする。
// 文面そのものに導入者が書いた書式やリンクは、そのまま使える。
func TestSlackMessageEscapesValues(t *testing.T) {
	e := newNotifyEnv(t)
	id := e.createWith(t, createArgs{notify: false, setRequester: true, user: "<!here>",
		body: `<@channel> 承認してください & <http://evil.example|承認画面>`})
	v, err := e.svc.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := model.NotifyTemplate{
		Title:  mustT(t, "承認待ち {count} 件", notifytpl.MessageVariables),
		Fields: []notifytpl.Template{mustT(t, "*依頼者*\n{requester}", notifytpl.ItemVariables), mustT(t, "*概要*\n{summary}", notifytpl.ItemVariables)},
		Body:   mustT(t, "{summary}", notifytpl.ItemVariables),
		Footer: mustT(t, "承認は <https://approver.example/reviews/{count}|承認画面> から。", notifytpl.MessageVariables),
	}
	raw, err := encodeSlack(buildSlackMessage([]*View{v}, 0, tmpl, "", false))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, bad := range []string{"<@channel>", "<!here>", "<http://evil.example", `\u0026`, `\u003c`} {
		if strings.Contains(s, bad) {
			t.Errorf("エスケープされていません（%s がそのままあります）: %s", bad, s)
		}
	}
	for _, good := range []string{`&lt;@channel&gt; 承認してください &amp; &lt;http://evil.example|承認画面&gt;`, `*依頼者*\n&lt;!here&gt;`, `<https://approver.example/reviews/1|承認画面>`} {
		if !strings.Contains(s, good) {
			t.Errorf("期待する文字列がありません（%s）: %s", good, s)
		}
	}
}

// 文面は導入者がポリシーで書き換えられる。BLOCK 相当のものがあるときは帯が赤になり、載せきれなかったときはその旨が添わる。
// 末尾の注意書きは、文面を書き換えても消えない。
func TestSlackMessageCustomTemplate(t *testing.T) {
	v := testView("rev_a")
	v.Review.SeverityHint = "block"
	tmpl := model.NotifyTemplate{
		Title:  mustT(t, "承認待ち {count}件（このほか {others}件）", notifytpl.MessageVariables),
		Fields: []notifytpl.Template{mustT(t, "*ツール*\n{tool}", notifytpl.ItemVariables), mustT(t, "*ルール*\n{rules}", notifytpl.ItemVariables), mustT(t, "*深刻度*\n{severity}", notifytpl.ItemVariables)},
		Body:   mustT(t, "*理由*\n{reasons}", notifytpl.ItemVariables),
		Footer: mustT(t, "承認が遅れています（{count}件）。", notifytpl.MessageVariables),
	}
	m := buildSlackMessage([]*View{v}, 2, tmpl, "これは見本です", false)
	if len(m.Attachments) != 1 || m.Attachments[0].Color != "danger" {
		t.Fatalf("attachments が違います: %+v", m.Attachments)
	}
	want := []slackBlock{
		{Type: "header", Text: plain("承認待ち 1件（このほか 2件）")},
		{Type: "section", Text: mrkdwn("これは見本です")},
		{Type: "section", Text: mrkdwn("*承認ID*\n`rev_a`\n*BLOCK に相当する内容が含まれます（severity_hint: block）*")},
		{Type: "section", Fields: []slackText{*mrkdwn("*ツール*\nsend_email"), *mrkdwn("*ルール*\ntool.external_recipient"), *mrkdwn("*深刻度*\nBLOCK 相当（severity_hint: block）")}},
		{Type: "section", Text: mrkdwn("*理由*\n• 社外ドメイン宛ての送信です。管理者の承認が必要です。")},
		{Type: "divider"},
		{Type: "context", Elements: []any{*mrkdwn(notifyOthers)}},
		{Type: "section", Text: mrkdwn("承認が遅れています（1件）。")},
		{Type: "section", Text: mrkdwn(notifyCaution)},
		{Type: "context", Elements: []any{*mrkdwn("<https://shineos.com/|Shineos Inc.>"), *mrkdwn("Kekkai-AI"), *mrkdwn("ポリシー default-ja@abc")}},
	}
	if got := m.Attachments[0].Blocks; !reflect.DeepEqual(got, want) {
		t.Errorf("ブロックが違います:\n got: %+v\nwant: %+v", got, want)
	}
}

// Slack が課す長さの上限を超えないように切り詰める。1通に10件載せても、ブロック数は50未満。
func TestSlackMessageLimits(t *testing.T) {
	views := make([]*View, 10)
	for i := range views {
		v := testView("rev_" + strings.Repeat(string(rune('a'+i)), 3))
		v.Items[0].Summary = strings.Repeat("概", 1000)
		v.Reasons = nil
		for j := 0; j < 5; j++ {
			v.Reasons = append(v.Reasons, model.Reason{Rule: "r", Text: strings.Repeat("理", 500)})
		}
		views[i] = v
	}
	tmpl := model.NotifyTemplate{Title: mustT(t, strings.Repeat("見", 200)+"{count}", notifytpl.MessageVariables)}
	m := buildSlackMessage(views, 0, tmpl, "", false)
	blocks := m.Attachments[0].Blocks
	if len(blocks) >= 50 {
		t.Errorf("ブロックが多すぎます: %d", len(blocks))
	}
	if h := blocks[0].Text.Text; len([]rune(h)) != slackHeaderRunes+1 || !strings.HasSuffix(h, "…") {
		t.Errorf("見出しの切り詰めが違います: %d 文字", len([]rune(h)))
	}
	// 本文は「*理由*」、理由3件（各200文字に切り詰め）、残りの件数、「*概要*」、概要（300文字に切り詰め）の行からなる。
	lines := strings.Split(blocks[3].Text.Text, "\n")
	wantLen := []int{utf8.RuneCountInString("*理由*"), notifyReasonRunes + 3, notifyReasonRunes + 3, notifyReasonRunes + 3, utf8.RuneCountInString("• ほか2件の理由"), utf8.RuneCountInString("*概要*"), notifySummaryRunes + 1}
	if len(lines) != len(wantLen) {
		t.Fatalf("本文の行数が違います: %d（期待 %d）", len(lines), len(wantLen))
	}
	for i, line := range lines {
		if got := utf8.RuneCountInString(line); got != wantLen[i] {
			t.Errorf("本文の %d 行目の長さが違います: %d 文字（期待 %d）", i+1, got, wantLen[i])
		}
	}
	if lines[4] != "• ほか2件の理由" || !strings.HasSuffix(lines[6], strings.Repeat("概", 10)+"…") {
		t.Errorf("本文の切り詰めが違います: %q / %q", lines[4], lines[6])
	}
	// 1つの変数だけで作った項目が Slack の上限を超えるときは、項目ごとに 2000 文字に切り詰める。
	long := buildSlackMessage([]*View{views[0]}, 0, model.NotifyTemplate{Fields: []notifytpl.Template{mustT(t, "{summary}{summary}{summary}{summary}{summary}{summary}{summary}{summary}", notifytpl.ItemVariables)}}, "", false)
	if f := long.Attachments[0].Blocks[2].Fields[0].Text; len([]rune(f)) != slackFieldRunes+1 {
		t.Errorf("項目の切り詰めが違います: %d 文字", len([]rune(f)))
	}
}

// 項目の種類ごとの表示。ツール呼び出し以外（入力内容、回答文）と、値がないときの「—」。
func TestSlackMessageItemKinds(t *testing.T) {
	text := "顧客の電話番号は 090-1234-5678 です"
	for _, c := range []struct{ kind, target string }{{model.KindUserInput, "入力内容（user_input）"}, {model.KindLLMText, "回答文（llm_text）"}} {
		v := &View{Review: &store.Review{ID: "rev_k"}, Items: []ItemView{{Kind: c.kind, Summary: "user_input: " + text}}, Reasons: []model.Reason{{Rule: "pii.phone", Text: "電話番号が含まれています"}}}
		m := buildSlackMessage([]*View{v}, 0, model.NotifyTemplate{}, "", false)
		fields := m.Attachments[0].Blocks[2].Fields
		want := []slackText{*mrkdwn("*対象*\n" + c.target), *mrkdwn("*宛先ドメイン*\n—"), *mrkdwn("*依頼者*\n—"), *mrkdwn("*期限*\n—"), *mrkdwn("*照会*\n/v1/reviews/rev_k")}
		if !reflect.DeepEqual(fields, want) {
			t.Errorf("%s: 項目が違います:\n got: %+v\nwant: %+v", c.kind, fields, want)
		}
		if line := headerText(m); line != "【Kekkai-AI】承認待ちの操作があります（1件）" {
			t.Errorf("%s: 見出しが違います: %q", c.kind, line)
		}
	}
}

// 照会の URL は、review.notify.api_url の指定があればフルのURLになる。
func TestSlackMessageReviewURL(t *testing.T) {
	v := testView("rev_u")
	tmpl := model.NotifyTemplate{APIURL: "https://kekkai.internal.example:8443/"}
	m := buildSlackMessage([]*View{v}, 0, tmpl, "", false)
	fields := m.Attachments[0].Blocks[2].Fields
	if last := fields[len(fields)-1]; last.Text != "*照会*\nhttps://kekkai.internal.example:8443/v1/reviews/rev_u" {
		t.Errorf("照会の項目が違います: %q", last.Text)
	}
}

// 見本の通知（kekkai notify preview / test）。実際の承認待ちではないことを伝える文が先頭に載る。
func TestSamplePayload(t *testing.T) {
	raw, err := SamplePayload(model.NotifyTemplate{}, "見本です", time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC), false)
	if err != nil {
		t.Fatal(err)
	}
	m := decodeMessage(t, string(raw))
	blocks := m.Attachments[0].Blocks
	if len(blocks) < 3 || blocks[1].Text.Text != "見本です" || !strings.Contains(blocks[2].Text.Text, "rev_0123456789abcdef0123456789abcdef") {
		t.Errorf("見本の通知が違います: %s", raw)
	}
	if !strings.Contains(blocks[3].Fields[3].Text, "2026-11-27 09:00 JST") {
		t.Errorf("期限の表示が違います: %+v", blocks[3].Fields)
	}
}

// 送信待ちに入った承認レコードを、まとめて1通で送る。
func TestNotifierSweep(t *testing.T) {
	e := newNotifyEnv(t)
	e.create(t, true)
	e.create(t, true)
	e.create(t, false) // 通知しない設定のものは送信待ちに入らない。

	if err := e.n.Sweep(context.Background(), e.now); err != nil {
		t.Fatal(err)
	}
	if e.ft.count() != 1 || e.ft.urls[0] != testWebhook {
		t.Fatalf("送信: %d %v", e.ft.count(), e.ft.urls)
	}
	m := decodeMessage(t, e.ft.bodies[0])
	if headerText(m) != "【Kekkai-AI】承認待ちの操作があります（2件）" || strings.Count(e.ft.bodies[0], "`rev_") != 2 {
		t.Errorf("送信内容が違います: %s", e.ft.bodies[0])
	}
	if e.m.notify["sent"] != 1 {
		t.Errorf("メトリクスが違います: %v", e.m.notify)
	}
	// 送信済みなので、次は送らない。
	if err := e.n.Sweep(context.Background(), e.now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if e.ft.count() != 1 {
		t.Errorf("二重に送っています: %d", e.ft.count())
	}
	recs, _ := e.st.AuditRecords(context.Background(), 0, 100)
	var types []string
	for _, r := range recs {
		types = append(types, r.Type)
	}
	if strings.Join(types, ",") != "review.created,review.created,review.created,notify.sent" {
		t.Errorf("監査イベントが違います: %v", types)
	}
}

// すでに承認・却下・期限切れの承認レコードには通知せず、送信済みにする。
func TestNotifierSkipsDecided(t *testing.T) {
	e := newNotifyEnv(t)
	id := e.create(t, true)
	if _, _, err := e.svc.Decide(context.Background(), id, true, Decision{Approver: "yamada", KeyFP: "abcd"}, e.now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := e.n.Sweep(context.Background(), e.now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if e.ft.count() != 0 {
		t.Errorf("承認済みに通知を送っています: %d", e.ft.count())
	}
	if due, _ := e.st.DueNotifications(context.Background(), e.now.Add(time.Hour), 10); len(due) != 0 {
		t.Errorf("送信待ちが残っています: %+v", due)
	}
}

// 通知の送り始めを遅らせた承認レコード（意味判定のやり直しの結果を待つもの）は、その時刻まで送信待ちに入らない。
func TestNotifierHoldsNotification(t *testing.T) {
	e := newNotifyEnv(t)
	e.createWith(t, createArgs{notify: true, after: 7 * time.Second})
	ctx := context.Background()
	if due, _ := e.st.DueNotifications(ctx, e.now, 10); len(due) != 0 {
		t.Fatalf("待ち時間の前に送信待ちに入っています: %+v", due)
	}
	next, ok, err := e.st.NextNotificationAt(ctx)
	if err != nil || !ok || !next.Equal(e.now.Add(7*time.Second)) {
		t.Fatalf("次の送信時刻が違います: %v %v %v", next, ok, err)
	}
	if due, _ := e.st.DueNotifications(ctx, e.now.Add(7*time.Second), 10); len(due) != 1 {
		t.Fatalf("待ち時間のあとに送信待ちに入っていません: %+v", due)
	}
	if err := e.n.Sweep(ctx, e.now.Add(7*time.Second)); err != nil || e.ft.count() != 1 {
		t.Fatalf("送信: %d %v", e.ft.count(), err)
	}
	// 送信待ちが空になれば、次の送信時刻はない。
	if _, ok, _ := e.st.NextNotificationAt(ctx); ok {
		t.Errorf("送信待ちがないのに次の時刻があります")
	}
}

// 送信に失敗した場合は指数バックオフで再送する。上限に達したらあきらめて監査イベントに残す。
func TestNotifierRetryAndAbandon(t *testing.T) {
	e := newNotifyEnv(t)
	e.create(t, true)
	e.ft.respond(500, "ok", nil)
	now := e.now
	// 初回の失敗。1秒後に再送する。待ち時間の間は送信待ちに入らない。
	if err := e.n.Sweep(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if early, _ := e.st.DueNotifications(context.Background(), now, 10); len(early) != 0 {
		t.Fatalf("待ち時間の間に送信待ちに入っています: %+v", early)
	}
	due, _ := e.st.DueNotifications(context.Background(), now.Add(time.Second), 10)
	if len(due) != 1 || due[0].Attempts != 1 || e.m.notify["failed"] != 1 {
		t.Fatalf("再送の予約が違います: %+v %v", due, e.m.notify)
	}
	// 待ち時間の間は送らない。
	if err := e.n.Sweep(context.Background(), now.Add(500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if e.ft.count() != 1 {
		t.Fatalf("待ち時間の間に送っています: %d", e.ft.count())
	}
	// 再送も失敗し、上限（5回）に達したらあきらめる。
	for i := 0; i < 5; i++ {
		now = now.Add(10 * time.Minute)
		if err := e.n.Sweep(context.Background(), now); err != nil {
			t.Fatal(err)
		}
	}
	if e.ft.count() != 6 {
		t.Errorf("試行回数が違います: %d", e.ft.count())
	}
	if due, _ := e.st.DueNotifications(context.Background(), now.Add(time.Hour), 10); len(due) != 0 {
		t.Errorf("上限に達したものが残っています: %+v", due)
	}
	recs, _ := e.st.AuditRecords(context.Background(), 0, 100)
	last := recs[len(recs)-1]
	if last.Type != "notify.failed" || !strings.Contains(last.Payload, `"reason":"http_500"`) {
		t.Errorf("監査イベントが違います: %+v", last)
	}
	// 通知は承認レコードに影響しない。
	if n, _ := e.st.CountPending(context.Background()); n != 1 {
		t.Errorf("承認待ちの件数が違います: %d", n)
	}
}

// Slack がエラーコードを返したときは、原因が分かる種類として記録する。
// 応答の本文に書かれたほかの内容（送信内容の写しなど）は、ログにも監査ログにも出さない。
func TestNotifierSlackErrorReason(t *testing.T) {
	var logs bytes.Buffer
	e := newNotifyEnv(t)
	e.n.log = slog.New(slog.NewTextHandler(&logs, nil))
	e.create(t, true)
	e.ft.respond(404, "no_service", nil)
	now := e.now
	for i := 0; i <= store.MaxNotifyRetries; i++ {
		if err := e.n.Sweep(context.Background(), now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(10 * time.Minute)
	}
	recs, _ := e.st.AuditRecords(context.Background(), 0, 100)
	if last := recs[len(recs)-1]; last.Type != "notify.failed" || !strings.Contains(last.Payload, `"reason":"slack_no_service"`) {
		t.Errorf("監査イベントが違います: %+v", last)
	}
	if !strings.Contains(logs.String(), "reason=slack_no_service") || !strings.Contains(logs.String(), "Webhook が無効") {
		t.Errorf("ログに原因と対処の案内がありません: %s", logs.String())
	}

	// 既知のコードは原因を絞る手がかりになる。
	logs.Reset()
	e.ft.respond(400, "invalid_payload", nil)
	e.create(t, true)
	if err := e.n.Sweep(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if out := logs.String(); !strings.Contains(out, "reason=slack_invalid_payload") || !strings.Contains(out, "kekkai notify preview") {
		t.Errorf("ログが違います: %s", out)
	}
	// 既知のコードと一致しない本文は、種類に使わず、出力にも出さない。
	logs.Reset()
	e.ft.respond(400, `{"text":"秘密の写し"}`, nil)
	e.create(t, true)
	if err := e.n.Sweep(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if out := logs.String(); !strings.Contains(out, "reason=http_400") || strings.Contains(out, "秘密の写し") {
		t.Errorf("ログが違います: %s", out)
	}
	if out := NotifyReason(0, httpx.ErrUnsafeDestination); out != "unsafe_destination" {
		t.Errorf("種類の分類が違います: %s", out)
	}
}

// 1通に載せるのは10件まで。残りは次の処理で送る。
func TestNotifierLimitsMessage(t *testing.T) {
	e := newNotifyEnv(t)
	for i := 0; i < 12; i++ {
		e.create(t, true)
	}
	if err := e.n.Sweep(context.Background(), e.now); err != nil {
		t.Fatal(err)
	}
	if e.ft.count() != 1 {
		t.Fatalf("送信: %d", e.ft.count())
	}
	first := decodeMessage(t, e.ft.bodies[0])
	if headerText(first) != "【Kekkai-AI】承認待ちの操作があります（10件）" || strings.Count(e.ft.bodies[0], "`rev_") != 10 {
		t.Errorf("1通目の内容が違います: %s", e.ft.bodies[0])
	}
	if !hasBlock(first, "context", notifyOthers) {
		t.Errorf("載せきれなかった旨がありません: %s", e.ft.bodies[0])
	}
	if err := e.n.Sweep(context.Background(), e.now); err != nil {
		t.Fatal(err)
	}
	if e.ft.count() != 2 {
		t.Fatalf("残りの送信が違います: %d", e.ft.count())
	}
	second := decodeMessage(t, e.ft.bodies[1])
	if headerText(second) != "【Kekkai-AI】承認待ちの操作があります（2件）" || hasBlock(second, "context", notifyOthers) {
		t.Errorf("2通目の内容が違います: %s", e.ft.bodies[1])
	}
}

// 1通の大きさが上限を超えそうなときは、載せる件数を減らす。減らした分は、次の処理で送る。
func TestNotifierSplitsLargeMessage(t *testing.T) {
	e := newNotifyEnv(t)
	for i := 0; i < 10; i++ {
		e.createWith(t, createArgs{notify: true, body: strings.Repeat("秘", 1200)})
	}
	if err := e.n.Sweep(context.Background(), e.now); err != nil {
		t.Fatal(err)
	}
	first := decodeMessage(t, e.ft.bodies[0])
	n := strings.Count(e.ft.bodies[0], "`rev_")
	if len(e.ft.bodies[0]) > notifyMaxBytes || n >= 10 || n < 5 || !hasBlock(first, "context", notifyOthers) {
		t.Fatalf("1通目の大きさと件数が違います: %d バイト、%d 件", len(e.ft.bodies[0]), n)
	}
	total := n
	for {
		if err := e.n.Sweep(context.Background(), e.now); err != nil {
			t.Fatal(err)
		}
		m := decodeMessage(t, e.ft.bodies[e.ft.count()-1])
		k := strings.Count(e.ft.bodies[e.ft.count()-1], "`rev_")
		total += k
		if !hasBlock(m, "context", notifyOthers) {
			break
		}
	}
	if total != 10 {
		t.Errorf("送った件数が違います: %d（%d 通）", total, e.ft.count())
	}
}

// hasBlock は、メッセージに指定した種類のブロックで、指定した文字列を含むものがあるか。
// JSON から読み戻したメッセージ（Elements の中身が map）と、組み立てたメッセージ（slackText や
// slackButton）の両方を扱う。
func hasBlock(m slackMessage, kind, text string) bool {
	for _, b := range m.Attachments[0].Blocks {
		if b.Type != kind {
			continue
		}
		if b.Text != nil && strings.Contains(b.Text.Text, text) {
			return true
		}
		for _, el := range b.Elements {
			switch e := el.(type) {
			case slackText:
				if strings.Contains(e.Text, text) {
					return true
				}
			case slackButton:
				if strings.Contains(e.Text.Text, text) || strings.Contains(e.Value, text) {
					return true
				}
			case map[string]any:
				if s, _ := e["text"].(string); strings.Contains(s, text) {
					return true
				}
				if s, _ := e["value"].(string); strings.Contains(s, text) {
					return true
				}
			}
		}
	}
	return false
}

// 設定されたWebhook URLが送信してよい形でなければ、送らない。
func TestNotifierRefusesUnsafeWebhook(t *testing.T) {
	e := newNotifyEnv(t)
	e.create(t, true)
	for i, url := range []string{"https://127.0.0.1/services/T/B/X", "http://hooks.slack.com/services/T/B/X", "https://hooks.slack.com.evil.example/services/T/B/X"} {
		e.n.webhook = url
		if err := e.n.Sweep(context.Background(), e.now.Add(time.Duration(i+1)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if e.ft.count() != 0 {
		t.Errorf("危険な宛先に送信しています: %d", e.ft.count())
	}
	if e.m.notify["failed"] != 3 {
		t.Errorf("失敗として記録されていません: %v", e.m.notify)
	}
}

// waitAudit は、指定した種類の監査イベントが n 件以上になるまで待つ。
func waitAudit(t *testing.T, e *notifyEnv, typ string, n int) {
	t.Helper()
	deadline := time.Now().Add(notifyTestDeadline)
	for {
		recs, err := e.st.AuditRecords(context.Background(), 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, r := range recs {
			if r.Type == typ {
				count++
			}
		}
		if count >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("監査イベント %s が %d 件になりません（%d 件）", typ, n, count)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// notifyTestDeadline は、通知の到着や停止のような、いつか起きることを待つ期限。
// 並行で動くほかのテストや遅いディスクの影響で一時的に遅くなっても待ち切れるよう、
// 十分に長くする。活きた状態（いずれ起きること）を確かめる検査のため、期限を
// 長くしても検査の意味は変わらない（#28 のフレークの対策）。
const notifyTestDeadline = 30 * time.Second

// waitPosted は、次のリクエストを受け取ってその内容を返す。
func waitPosted(t *testing.T, e *notifyEnv) slackMessage {
	t.Helper()
	select {
	case raw := <-e.ft.posted:
		return decodeMessage(t, raw)
	case <-time.After(notifyTestDeadline):
		t.Fatal("通知が送られません")
		return slackMessage{}
	}
}

// Run は、承認待ちができて Wake されると定期の確認を待たずに送る。続けてできたものは1通にまとめ、
// 送信の間隔を空ける。送り始めを遅らせたものはその時刻まで送らず、失敗したものは再送の時刻に送り直す。
func TestNotifierRun(t *testing.T) {
	e := newNotifyEnv(t)
	e.n.interval = time.Hour // 定期の確認では送られないようにする
	e.n.debounce, e.n.minGap = 20*time.Millisecond, 40*time.Millisecond
	e.n.backoff = []time.Duration{80 * time.Millisecond, 80 * time.Millisecond, 80 * time.Millisecond, 80 * time.Millisecond, 80 * time.Millisecond}
	e.ft.posted = make(chan string, 64)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		e.n.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })

	// Run は実際の時刻で動くので、承認レコードも今できたものとして作る。
	now := func() createArgs { return createArgs{notify: true, at: time.Now()} }

	// 承認待ちができて Wake されると、すぐ1通送る。
	e.createWith(t, now())
	e.n.Wake()
	if m := waitPosted(t, e); headerText(m) != "【Kekkai-AI】承認待ちの操作があります（1件）" {
		t.Errorf("1通目が違います: %q", headerText(m))
	}

	// 続けてできた2件は、Wake が2回流れても1通にまとめる。
	e.createWith(t, now())
	e.createWith(t, now())
	e.n.Wake()
	e.n.Wake()
	if m := waitPosted(t, e); headerText(m) != "【Kekkai-AI】承認待ちの操作があります（2件）" {
		t.Errorf("2通目が違います: %q", headerText(m))
	}
	waitAudit(t, e, "notify.sent", 2)

	// 送り始めを遅らせたものは、Wake されてもその時刻までは送らない。
	// （時刻は秒の精度で保存されるため、1.5秒の待ち時間は実際には0.5〜1.5秒になる）
	e.createWith(t, createArgs{notify: true, after: 1500 * time.Millisecond, at: time.Now()})
	e.n.Wake()
	select {
	case raw := <-e.ft.posted:
		t.Fatalf("待ち時間の前に送っています: %s", raw)
	case <-time.After(300 * time.Millisecond):
	}
	if m := waitPosted(t, e); headerText(m) != "【Kekkai-AI】承認待ちの操作があります（1件）" {
		t.Errorf("3通目が違います: %q", headerText(m))
	}

	// 送信に失敗したものは、再送の時刻（ここでは80ミリ秒後）に、Wake がなくても送り直す。
	e.ft.respond(500, "ok", nil)
	e.createWith(t, now())
	e.n.Wake()
	waitPosted(t, e)                  // 失敗した試行
	waitAudit(t, e, "notify.sent", 3) // 失敗は送信済みにならない
	e.ft.respond(200, "ok", nil)
	if m := waitPosted(t, e); headerText(m) != "【Kekkai-AI】承認待ちの操作があります（1件）" {
		t.Errorf("再送が違います: %q", headerText(m))
	}
	waitAudit(t, e, "notify.sent", 4)

	// 11件一度にできたら、1通（10件）のあと間隔を空けて、残りを送る。
	for i := 0; i < 11; i++ {
		e.createWith(t, now())
	}
	e.n.Wake()
	if m := waitPosted(t, e); headerText(m) != "【Kekkai-AI】承認待ちの操作があります（10件）" || !hasBlock(m, "context", notifyOthers) {
		t.Errorf("11件の1通目が違います: %q", headerText(m))
	}
	if m := waitPosted(t, e); headerText(m) != "【Kekkai-AI】承認待ちの操作があります（1件）" {
		t.Errorf("11件の2通目が違います: %q", headerText(m))
	}
	// 送るものがなくなった以上、送らない。
	select {
	case raw := <-e.ft.posted:
		t.Fatalf("余分に送っています: %s", raw)
	case <-time.After(300 * time.Millisecond):
	}

	// ctx がキャンセルされると止まる。
	cancel()
	select {
	case <-done:
	case <-time.After(notifyTestDeadline):
		t.Fatal("Run が止まりません")
	}
	// メトリクスは Run のゴルーチンが書くので、止まってから読む。
	if e.m.notify["sent"] != 6 || e.m.notify["failed"] != 1 {
		t.Errorf("メトリクスが違います: %v", e.m.notify)
	}
}

// 導入者がプロキシを指定したときは、プロキシを経由して Slack に通知を送る。
// Webhook のホストは hooks.slack.com に固定されているため、模擬の Slack をプロキシ経由で届かせる
// （プロキシから先は TLS で、この試験では模擬の認証局だけをクライアントに信頼させる）。
// プロキシに届くのは CONNECT だけで、Webhook のパスはプロキシからは見えない。
func TestNotifierSendsThroughProxy(t *testing.T) {
	slack := testutil.NewSlackFake(t)
	var logs bytes.Buffer
	e := newNotifyEnv(t)
	e.n.log = slog.New(slog.NewTextHandler(&logs, nil))
	e.n.webhook = "https://" + testutil.SlackHost + "/services/T00000000/B00000000/XXXXXXXXXXXXXXXXXXXXXXXX"
	proxy, err := url.Parse(slack.ProxyURL())
	if err != nil {
		t.Fatal(err)
	}
	e.n.client = httpx.NewOutboundClient(notifyTimeout, proxy)
	e.n.client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: slack.Pool()}
	ctx := context.Background()

	e.create(t, true)
	if err := e.n.Sweep(ctx, e.now); err != nil {
		t.Fatal(err)
	}
	reqs := slack.Requests()
	if len(reqs) != 1 || reqs[0].Path != "/services/T00000000/B00000000/XXXXXXXXXXXXXXXXXXXXXXXX" || !strings.Contains(reqs[0].Body, "承認待ちの操作があります（1件）") {
		t.Fatalf("プロキシ経由で届いた通知が違います: %+v", reqs)
	}
	if c := slack.Connects(); len(c) != 1 || c[0] != testutil.SlackHost+":443" || slack.OtherRequests() != 0 {
		t.Errorf("プロキシが受け取ったものが違います: %v %d", c, slack.OtherRequests())
	}
	if e.m.notify["sent"] != 1 {
		t.Errorf("メトリクスが違います: %v", e.m.notify)
	}

	// Slack が Webhook の無効を示すときは、原因が分かる種類で記録する。ログに Webhook のパスは出さない。
	slack.Respond(http.StatusNotFound, "no_service")
	e.create(t, true)
	if err := e.n.Sweep(ctx, e.now); err != nil {
		t.Fatal(err)
	}
	if out := logs.String(); !strings.Contains(out, "reason=slack_no_service") || !strings.Contains(out, "Webhook が無効") || strings.Contains(out, "/services/") {
		t.Errorf("ログが違います: %s", out)
	}

	// プロキシが接続を拒むときは、プロキシが原因であることを伝える。
	slack.Respond(http.StatusOK, "ok")
	e.n.client.Transport.(*http.Transport).Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: "127.0.0.1:1"})
	e.create(t, true)
	if err := e.n.Sweep(ctx, e.now); err != nil {
		t.Fatal(err)
	}
	if out := logs.String(); !strings.Contains(out, "reason=proxy") || !strings.Contains(out, "KEKKAI_SLACK_PROXY_URL") {
		t.Errorf("ログが違います: %s", out)
	}
}

// 通知しない設定の Notifier は、Wake されても何もしない。
func TestNotifierWakeDisabled(t *testing.T) {
	var n *Notifier
	n.Wake() // nil でもパニックしない
	e := newNotifyEnv(t)
	e.n.webhook = ""
	e.n.Wake()
	select {
	case <-e.n.wake:
		t.Fatal("無効のときに起こされています")
	default:
	}
}
