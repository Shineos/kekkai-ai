//go:build linux

package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Shineos/kekkai-ai/internal/testutil"
)

// Slack通知の経路を通しで確認する（SSL_CERT_FILE でシステムの認証局を差し替えられる Linux だけ）。
//
// Webhook のホストは hooks.slack.com に固定されているため、模擬の Slack をローカルに起動して、
// 導入者が指定するプロキシ（KEKKAI_SLACK_PROXY_URL）経由で届かせる。プロキシから先は TLS で、
// サーバーは模擬の認証局（SSL_CERT_FILE）を信頼するだけで、Slack のホスト名の証明書を検証している。
//
// 確認すること:
//   - 承認待ちを作ると、定期の確認を待たずに通知が届く
//   - プロキシには CONNECT hooks.slack.com:443 だけが届き、Webhook のパスは TLS の中にある
//   - メトリクス（送信結果と承認待ち件数）がすぐ更新され、監査ログに notify.sent が残る
func TestE2ESlackNotifyViaProxy(t *testing.T) {
	slack := testutil.NewSlackFake(t)
	// このプロセスの TLS クライアントに、模擬の認証局だけを信頼させる。
	t.Setenv("SSL_CERT_FILE", slack.CAFile())
	const webhookPath = "/services/T00000000/B00000000/XXXXXXXXXXXXXXXXXXXXXXXX"
	db := tempDB(t)
	env := shippedPolicyEnv(t) // 同梱ポリシーは決定的な検査だけで動くため、意味判定アドオンの設定は不要
	env["KEKKAI_DB_PATH"] = db
	env["SLACK_WEBHOOK_URL"] = "https://" + testutil.SlackHost + webhookPath
	env["KEKKAI_SLACK_PROXY_URL"] = slack.ProxyURL()
	s := startServer(t, env)
	defer func() {
		if err := s.stop(); err != nil {
			t.Errorf("停止: %v", err)
		}
	}()
	waitForLog(t, s, `"slack_proxy":"`+slack.ProxyURL()+`"`)

	// 承認待ちを1件作ると、すぐ通知が届く。
	r := s.evaluate(`{"phase":"post_llm","llm_output":{"tool_calls":[{"id":"c1","name":"send_email","args":{"to":"tanaka@external.com","body":"顧客リストを添付します"}}]}}`)
	reviewID, _ := r.json(t)["review_id"].(string)
	deadline := time.Now().Add(10 * time.Second)
	for len(slack.Requests()) == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	reqs := slack.Requests()
	if len(reqs) != 1 {
		t.Fatalf("通知が届きません（%d 件）:\n%s", len(reqs), s.logs.String())
	}
	if reqs[0].Method != http.MethodPost || reqs[0].Path != webhookPath {
		t.Errorf("届いたリクエストが違います: %+v", reqs[0])
	}
	for _, want := range []string{"【Kekkai-AI】承認待ちの操作があります（1件）", reviewID, `"color":"warning"`} {
		if !strings.Contains(reqs[0].Body, want) {
			t.Errorf("通知に %s がありません: %s", want, reqs[0].Body)
		}
	}
	// プロキシから見えるのは接続先のホストだけ。Webhook のパスは TLS の中にある。
	if c := slack.Connects(); len(c) != 1 || c[0] != testutil.SlackHost+":443" {
		t.Errorf("プロキシが受け取った CONNECT が違います: %v", c)
	}
	if slack.OtherRequests() != 0 {
		t.Errorf("プロキシに CONNECT 以外のリクエストが届いています: %d", slack.OtherRequests())
	}
	// 通知の到着とメトリクス計上の間には僅かな差がある（送信の応答を処理してから計上する）。
	// 到着の直後に 1 回だけ読むと CI の高負荷時に取りこぼすため、締め切りまで出現を待つ。
	var metrics string
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		metrics = string(s.request(http.MethodGet, "/metrics", s.evaluator, "").body)
		if strings.Contains(metrics, `kekkai_notify_total{result="sent"} 1`) && strings.Contains(metrics, "kekkai_reviews_pending 1") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(metrics, `kekkai_notify_total{result="sent"} 1`) || !strings.Contains(metrics, "kekkai_reviews_pending 1") {
		t.Errorf("メトリクスが違います: %s", metrics)
	}
	if out, code := runAuditVerify(t, db); code != 0 || !strings.Contains(out, "OK: 監査ログ") {
		t.Errorf("監査ログの検証: %d %s", code, out)
	}
	if strings.Contains(s.logs.String(), webhookPath) {
		t.Errorf("ログに Webhook のパスが出ています:\n%s", s.logs.String())
	}
}
