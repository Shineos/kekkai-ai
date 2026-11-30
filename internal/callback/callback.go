// Package callback は、承認結果を呼び出し元に通知する Webhook（コールバック）を担う。
//
// 承認・却下・取り消しが確定したときに、設定された URL に HMAC-SHA256 で署名した JSON を POST する。
// ベストエフォートであり、起動中に送れないときは間隔を伸ばして最大3回試み、それでも届かなければ
// ログに残して諦める（再起動後の再送はしない）。呼び出し元は、確実性が必要なときは
// GET /v1/reviews/{id} のポーリングで補うこと。
//
// セキュリティ: URL は https に限り、接続先は公開されたアドレスに限る（環回・プライベートなどには
// 送らない。httpx.NewOutboundClient と同じ制約）。リダイレクトは追わない。
// 署名（X-Kekkai-Signature ヘッダー、HMAC-SHA256、鍵は KEKKAI_CALLBACK_TOKEN）を検証すれば、
// 呼び出し元は本当に Kekkai-AI からの通知かを確かめられる。
package callback

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"
)

// Event は、コールバックで伝える承認レコードの変化。原文は含まない（要約と識別情報だけ）。
type Event struct {
	Event         string `json:"event"`                    // review.approved | review.rejected | review.cancelled
	ReviewID      string `json:"review_id"`                // 承認ID
	Status        string `json:"status"`                   // approved | rejected | cancelled
	DecidedBy     string `json:"decided_by,omitempty"`     // 申告された承認者名（取り消しのときは空）
	DecidedByFP   string `json:"decided_by_fp,omitempty"`  // 使われたキーの指紋
	ApproverLabel string `json:"approver_label,omitempty"` // 承認用キーのラベル（設定があれば）
	DecidedAt     string `json:"decided_at"`               // 確定した時刻（RFC 3339、UTC）
	RequestHash   string `json:"request_hash"`             // 呼び出し元が保存した内容の一致確認に使う
	EvaluationID  string `json:"evaluation_id,omitempty"`
	PolicyVersion string `json:"policy_version,omitempty"`
	SeverityHint  string `json:"severity_hint,omitempty"`
}

// 送信の試行と待ち時間。3 回試み、届かなければ諦める。
var attemptBackoff = []time.Duration{time.Second, 4 * time.Second, 16 * time.Second}

// Notifier は、コールバックの送信者。
type Notifier struct {
	url    string
	token  string
	client *http.Client
	log    *slog.Logger
	queue  chan Event

	// attemptBackoff の参照（テストで短くする）。
	backoff []time.Duration
}

// New は、コールバックの送信者を作る。url は起動時に検証済みであること。
// token は署名の鍵（KEKKAI_CALLBACK_TOKEN）。未設定のときは署名なしで送る（推奨しない）。
// client は通常 httpx.NewOutboundClient(timeout) を渡す。
func New(url, token string, client *http.Client, log *slog.Logger) *Notifier {
	return &Notifier{
		url: url, token: token, client: client, log: log,
		queue: make(chan Event, 64), backoff: attemptBackoff,
	}
}

// Enqueue は、コールバックを送信キューに入れる。ブロックしない（満杯のときは落としてログに出す）。
func (n *Notifier) Enqueue(ev Event) {
	select {
	case n.queue <- ev:
	default:
		n.log.Warn("コールバックのキューが満杯のため、通知を送れません", "review_id", ev.ReviewID, "event", ev.Event)
	}
}

// Run は、キューのコールバックを順に送る。ctx がキャンセルされるまで繰り返す。
func (n *Notifier) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-n.queue:
			n.deliver(ctx, ev)
		}
	}
}

// deliver は、コールバックを 1 件送る。2xx 以外や接続の誤りでは間隔を伸ばして再試行し、
// 上限に達したら諦める。
func (n *Notifier) deliver(ctx context.Context, ev Event) {
	body, err := json.Marshal(ev)
	if err != nil {
		n.log.Error("コールバックの本文を作れません", "review_id", ev.ReviewID, "error", err.Error())
		return
	}
	for attempt, wait := range append([]time.Duration{0}, n.backoff...) {
		if attempt > 0 {
			if !sleep(ctx, wait) {
				return
			}
		}
		if n.post(ctx, ev, body) {
			return
		}
	}
	n.log.Warn("コールバックを送れません（呼び出し元は照会 API で状態を確認してください）",
		"review_id", ev.ReviewID, "event", ev.Event, "attempts", len(n.backoff)+1)
}

// post は、コールバックを 1 回送る。2xx のときだけ true を返す。
func (n *Notifier) post(ctx context.Context, ev Event, body []byte) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.url, bytes.NewReader(body))
	if err != nil {
		n.log.Warn("コールバックのリクエストを作れません", "error", err.Error())
		return false
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Kekkai-Timestamp", ts)
	req.Header.Set("X-Kekkai-Signature", Sign(n.token, ts, body))
	resp, err := n.client.Do(req)
	if err != nil {
		n.log.Warn("コールバックを送れません", "review_id", ev.ReviewID, "error", err.Error())
		return false
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		n.log.Warn("コールバックが失敗しました", "review_id", ev.ReviewID, "status", resp.StatusCode)
		return false
	}
	return true
}

// Sign は、コールバックの署名を作る。X-Kekkai-Signature ヘッダーの値。
// 呼び出し元は、受け取った時刻と本文から同じ形で作り、一致すること（一定時間内の受信）を確かめる。
func Sign(token, ts string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(token))
	fmt.Fprintf(mac, "%s.%s", ts, body)
	return "t=" + ts + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
