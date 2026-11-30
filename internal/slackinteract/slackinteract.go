// Package slackinteract は、Slack のインタラクティブ機能（承認ボタンの押下）を受け付ける部分を担う。
//
// 承認待ちの通知に載せたボタンを押すと、Slack はアプリに設定された Request URL に
// application/x-www-form-urlencoded で押下の情報を POST する。このパッケージは、
// そのリクエストの署名検証（X-Slack-Signature、HMAC-SHA256）、本文の解析、
// 押下の結果を元のメッセージに書き戻す response_url への復唱を行う。
//
// セキュリティ:
//   - 署名は X-Slack-Signature（v0=hex）を、Signing Secret で HMAC-SHA256（"v0:<時刻>:<本文>"）して確かめる。
//     一致しない、または時刻のずれが大きいリクエストは受け付けない。時刻の窓で古い本文の再送（リプレイ）を防ぐ。
//   - 同じボタンの押下が届いても、承認フロー側が冪等（同じ状態への復唱は無害）なので、二重の承認にはならない。
//   - response_url への復唱は、httpx.NewOutboundClient と同じ制約（公開アドレスのみ）で送る。
//     いたずらに内部アドレスを response_url に差し込んでも、内部には送らない。
package slackinteract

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
	"net/url"
	"strconv"
	"strings"
	"time"
)

// replayWindow は、X-Slack-Request-Timestamp の許容するずれ。Slack の推奨（5分）に合わせる。
const replayWindow = 5 * time.Minute

// VerifySignature は、Slack の署名を検証する。
// header は X-Slack-Signature（v0=hex）、ts は X-Slack-Request-Timestamp（unix秒）、body は生の本文。
// 署名が一致しない、時刻の形が誤っている、時刻のずれが replayWindow を超えるときは、理由を返す。
func VerifySignature(secret, header, ts string, body []byte, now time.Time) error {
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return fmt.Errorf("時刻のヘッダーが数値ではありません")
	}
	if d := time.Duration(now.Unix()-sec) * time.Second; d > replayWindow || d < -replayWindow {
		return fmt.Errorf("時刻のずれが大きすぎます（リプレイの可能性）")
	}
	if !strings.HasPrefix(header, "v0=") {
		return fmt.Errorf("署名の形が違います")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "v0:%s:%s", ts, body)
	want := hex.EncodeToString(mac.Sum(nil))
	got := strings.TrimPrefix(header, "v0=")
	if !hmac.Equal([]byte(got), []byte(want)) {
		return fmt.Errorf("署名が一致しません")
	}
	return nil
}

// Action は、押されたボタン。ActionID は、ボタンに付けた識別子（review.approve など）。
type Action struct {
	ActionID string `json:"action_id"`
	Value    string `json:"value"`
}

// User は、ボタンを押した Slack のユーザー。
type User struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Name     string `json:"name"`
}

// Payload は、インタラクションの中身（form の payload フィールドに入った JSON）。
type Payload struct {
	Type string `json:"type"` // ボタンの押下は block_actions
	User User   `json:"user"`
	// Channel は、通知が流れたチャンネル（記録はしない。 Slack に由来する情報のため）。
	Channel struct {
		ID string `json:"id"`
	} `json:"channel"`
	ResponseURL string   `json:"response_url"`
	Actions     []Action `json:"actions"`
}

// Parse は、urlencoded の本文から payload を取り出して解析する。
func Parse(body []byte) (*Payload, error) {
	values, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, fmt.Errorf("本文の形式が正しくありません")
	}
	raw := values.Get("payload")
	if raw == "" {
		return nil, fmt.Errorf("payload がありません")
	}
	var p Payload
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return nil, fmt.Errorf("payload の JSON が正しくありません")
	}
	return &p, nil
}

// DisplayName は、承認者として記録する名前。ユーザー名があればそれ、なければユーザーID。
func (u User) DisplayName() string {
	if u.Username != "" {
		return u.Username
	}
	if u.Name != "" {
		return u.Name
	}
	return u.ID
}

// Fingerprint は、監査ログに載せる押下者の識別子（Slack のユーザーID）。
func (u User) Fingerprint() string { return "slack:" + u.ID }

// Allowed は、押下者が許可したユーザーの一覧に含まれるかどうか。一覧が空のときは、誰でもよい。
func (u User) Allowed(ids []string) bool {
	if len(ids) == 0 {
		return true
	}
	for _, id := range ids {
		if id == u.ID {
			return true
		}
	}
	return false
}

// replyMaxAttempts は、response_url への復唱の再試行の回数。
var replyBackoff = []time.Duration{time.Second, 4 * time.Second}

// Reply は、押下の結果を response_url に書き戻す（元のメッセージを、結果の文に置き換える）。
// response_url は、Slack が押下ごとに発行する1回限りの URL。ベストエフォートで、
// 届かなければログに残して諦める（承認の確定には影響しない）。
func Reply(ctx context.Context, client *http.Client, responseURL string, text string, log *slog.Logger) {
	if responseURL == "" {
		return
	}
	body, err := json.Marshal(map[string]any{
		"replace_original": true,
		"blocks": []map[string]any{{
			"type": "section",
			"text": map[string]any{"type": "mrkdwn", "text": text},
		}},
	})
	if err != nil {
		log.Warn("復唱の本文を作れません", "error", err.Error())
		return
	}
	for attempt, wait := range append([]time.Duration{0}, replyBackoff...) {
		if attempt > 0 {
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			t.Stop()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, responseURL, bytes.NewReader(body))
		if err != nil {
			log.Warn("復唱のリクエストを作れません", "error", err.Error())
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			log.Warn("復唱を送れません", "error", err.Error())
			continue
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return
		}
		log.Warn("復唱が失敗しました", "status", resp.StatusCode)
	}
	log.Warn("復唱を送れません（承認自体は確定しています。照会 API で状態を確認してください）")
}

// escape は、Slack の mrkdwn で特別な意味を持つ記号をエスケープする。復唱の文に差し込む
// 承認IDやユーザー名など、Slack に由来しない値に使う。
func escape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// ResultText は、押下の結果として元のメッセージに書き戻す文を作る。
// status は、確定後の承認レコードの状態（approved、rejected、conflict 時の現在の状態など）。
func ResultText(reviewID, verb, approver, userID, status string) string {
	id := "`" + escape(reviewID) + "`"
	who := ""
	if approver != "" {
		who = "（承認者: " + escape(approver) + " / " + escape(userID) + "）"
	}
	switch {
	case status == "approved" && verb == "承認", status == "rejected" && verb == "却下":
		return fmt.Sprintf("【Kekkai-AI】%s を *%s* しました%s。", id, verb, who)
	case status == "denied":
		return fmt.Sprintf("【Kekkai-AI】%s の承認はできません。このユーザーには承認の権限がありません。", id)
	}
	if status == "" {
		return fmt.Sprintf("【Kekkai-AI】%s を %s できませんでした（すでに確定・期限切れの可能性）。照会 API で状態を確認してください。", id, verb)
	}
	return fmt.Sprintf("【Kekkai-AI】%s を %s できませんでした（現在の状態: %s）。照会 API で状態を確認してください。", id, verb, escape(status))
}
