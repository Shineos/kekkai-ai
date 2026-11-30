package main

import (
	"net/http"
	"strings"
	"testing"
)

// Slack通知にプロキシを指定して起動する。起動ログにプロキシのアドレス（認証情報は除く）が出る。
// 通知がプロキシを経由して模擬の Slack に届くことは、Linux では TestE2ESlackNotifyViaProxy（別ファイル）で、
// それ以外の環境では internal/hitl と internal/httpx の試験で確認する。
// ここでは、プロキシにつながらないときの扱いを確認する（原因がプロキシであることが伝わり、承認レコードは承認待ちのまま）。
func TestE2ESlackProxyStartup(t *testing.T) {
	// 認証情報つきのプロキシのURL。ポートは接続が拒まれるもの。認証情報は固定のダミーで、どこにも使えない値。
	const proxyURL = "http://proxy-user:proxy-secret@127.0.0.1:1"
	env, _ := shippedPolicyEnv(t) // 同梱ポリシーには脱獄対策の業務ルールがあるため、意味判定アドオンの設定が必要
	env["SLACK_WEBHOOK_URL"] = "https://hooks.slack.com/services/" + "T00000000/B00000000/XXXXXXXXXXXXXXXXXXXXXXXX"
	env["KEKKAI_SLACK_PROXY_URL"] = proxyURL
	s := startServer(t, env)
	defer func() {
		if err := s.stop(); err != nil {
			t.Errorf("停止: %v", err)
		}
	}()
	waitForLog(t, s, `"slack_proxy":"http://127.0.0.1:1"`)
	if strings.Contains(s.logs.String(), "proxy-secret") || strings.Contains(s.logs.String(), "proxy-user") {
		t.Errorf("ログにプロキシの認証情報が出ています:\n%s", s.logs.String())
	}

	r := s.evaluate(`{"phase":"post_llm","llm_output":{"tool_calls":[{"id":"c1","name":"send_email","args":{"to":"tanaka@external.com","body":"顧客リストを添付します"}}]}}`)
	reviewID, _ := r.json(t)["review_id"].(string)
	waitForLog(t, s, `"reason":"proxy"`)
	if !strings.Contains(s.logs.String(), "KEKKAI_SLACK_PROXY_URL") {
		t.Errorf("対処の案内がありません:\n%s", s.logs.String())
	}
	g := s.request(http.MethodGet, "/v1/reviews/"+reviewID, s.approver, "")
	if g.status != http.StatusOK || g.field(t, "status") != "pending" {
		t.Errorf("通知に失敗しても承認レコードは承認待ちのはずです: %d %s", g.status, g.body)
	}
	if strings.Contains(s.logs.String(), "/services/") {
		t.Errorf("ログに Webhook のパスが出ています:\n%s", s.logs.String())
	}
}
