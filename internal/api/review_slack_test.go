package api_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// slackSigningKey は、テスト専用のダミーの Signing Secret（Slackボタンの押下の署名検証に使う値）。
const slackSigningKey = "slack-signing-test-key-0123456789abcdef"

// slackReplies は、押下の結果の書き戻し先（response_url）の模擬。届いた本文を記録する。
type slackReplies struct {
	mu     sync.Mutex
	bodies []string
}

func (s *slackReplies) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.bodies = append(s.bodies, string(raw))
		s.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}
}

func (s *slackReplies) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.bodies)
}

func (s *slackReplies) last() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bodies[len(s.bodies)-1]
}

// signSlack は、Slackが押下に付ける署名を作る（v0=<HMAC-SHA256(key, "v0:<時刻>:<本文>")>）。
func signSlack(key, ts, body string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("v0:" + ts + ":" + body))
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

// slackClick は、Slackボタンの押下を模したリクエストを送る。ts を指定しなければ現在の時刻を使う。
func (h *harness) slackClick(payload, key string, ts ...string) *response {
	h.t.Helper()
	when := time.Now().Unix()
	if len(ts) > 0 {
		if n, err := strconv.ParseInt(ts[0], 10, 64); err == nil {
			when = n
		}
	}
	timeStr := strconv.FormatInt(when, 10)
	body := "payload=" + url.QueryEscape(payload)
	req, err := http.NewRequest(http.MethodPost, h.ts.URL+"/v1/slack/interactions", strings.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Slack-Request-Timestamp", timeStr)
	req.Header.Set("X-Slack-Signature", signSlack(key, timeStr, body))
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatal(err)
	}
	return &response{status: resp.StatusCode, header: resp.Header, body: raw}
}

// noReviewRequestID は、審査の要求から request_id を除く（Slackの押下と同じ経路で承認待ちを作るため）。
func noReviewRequestID() string {
	return strings.Replace(externalEmail, `"request_id":"0f3b1a7e-5c2d-4e8f-9a6b-1d2c3e4f5a6b",`, "", 1)
}

// 承認ボタンの一連の流れ。押下の署名を検証して承認・却下を確定させ、押下者の名前を監査と
// コールバックに残し、結果を response_url に書き戻す（元の通知を結果の文に置き換える）。
// 同じ押下の再送（冪等の復唱）では状態は変わらない。署名が違う、時刻が古い押下は拒む。
func TestSlackButtonFlow(t *testing.T) {
	replies := &slackReplies{}
	replySrv := httptest.NewServer(replies.handler())
	defer replySrv.Close()

	h := newHarness(t, basePolicy, false, 50)
	h.setSlackButtons(slackSigningKey, nil, replySrv)
	fake := &fakeCallback{}
	h.setDecisionCallback(fake.record)
	h.restart()

	id, _ := h.evaluate(noReviewRequestID()).json(t)["review_id"].(string)

	// 承認ボタンを押す。
	payload := `{"type":"block_actions","user":{"id":"U0123ABCDEF","username":"yamada.taro"},` +
		`"response_url":"` + replySrv.URL + `","actions":[{"action_id":"review.approve","value":"` + id + `"}]}`
	if g := h.slackClick(payload, slackSigningKey); g.status != http.StatusOK {
		t.Fatalf("押下: %d %s", g.status, g.body)
	}
	// 承認が確定している。承認者はSlackのユーザー名。
	g := h.do(http.MethodGet, "/v1/reviews/"+id, evaluatorKey, "")
	if g.status != http.StatusOK {
		t.Fatalf("照会: %d %s", g.status, g.body)
	}
	v := g.json(t)
	if v["status"] != "approved" || v["decided_by"] != "yamada.taro" {
		t.Errorf("承認の結果が違います: status=%v decided_by=%v", v["status"], v["decided_by"])
	}
	// コールバックのイベントにも、押下者の識別子（slack:<ユーザーID>）が載る。
	h.waitFor(t, func() bool { return fake.count() == 1 })
	if ev := fake.last(); ev.DecidedBy != "yamada.taro" || ev.DecidedByFP != "slack:U0123ABCDEF" {
		t.Errorf("コールバックの承認者が違います: %+v", ev)
	}
	// response_url に、結果の文が書き戻される（元の通知を置き換える）。
	h.waitFor(t, func() bool { return replies.count() >= 1 })
	reply := replies.last()
	if !strings.Contains(reply, `"replace_original":true`) || !strings.Contains(reply, "承認") || !strings.Contains(reply, id) {
		t.Errorf("書き戻しが違います: %s", reply)
	}

	// 2度目の同じ押下（冪等の復唱）でも 200。状態は変わらない。
	if g := h.slackClick(payload, slackSigningKey); g.status != http.StatusOK {
		t.Fatalf("再押下: %d %s", g.status, g.body)
	}
	g = h.do(http.MethodGet, "/v1/reviews/"+id, evaluatorKey, "")
	if v := g.json(t); v["status"] != "approved" {
		t.Errorf("再押下で状態が変わりました: %v", v["status"])
	}

	// 却下ボタンも確定できる。
	id2, _ := h.evaluate(noReviewRequestID()).json(t)["review_id"].(string)
	payload2 := `{"type":"block_actions","user":{"id":"U0123ABCDEF","username":"yamada.taro"},` +
		`"response_url":"` + replySrv.URL + `","actions":[{"action_id":"review.reject","value":"` + id2 + `"}]}`
	if g := h.slackClick(payload2, slackSigningKey); g.status != http.StatusOK {
		t.Fatalf("却下の押下: %d %s", g.status, g.body)
	}
	g = h.do(http.MethodGet, "/v1/reviews/"+id2, evaluatorKey, "")
	if v := g.json(t); v["status"] != "rejected" {
		t.Errorf("却下の結果が違います: %v", v["status"])
	}

	// すでに確定したものに、逆の結果を押すと確定しない。書き戻しには現在の状態を書く。
	payload3 := `{"type":"block_actions","user":{"id":"U0123ABCDEF","username":"yamada.taro"},` +
		`"response_url":"` + replySrv.URL + `","actions":[{"action_id":"review.approve","value":"` + id2 + `"}]}`
	before := replies.count()
	if g := h.slackClick(payload3, slackSigningKey); g.status != http.StatusOK {
		t.Fatalf("競合の押下: %d %s", g.status, g.body)
	}
	h.waitFor(t, func() bool { return replies.count() > before })
	if !strings.Contains(replies.last(), "rejected") {
		t.Errorf("競合の書き戻しが違います: %s", replies.last())
	}

	// 署名が違う押下は拒む（401）。
	if g := h.slackClick(payload, "another-signing-key"); g.status != http.StatusUnauthorized {
		t.Errorf("署名の違う押下を通しました: %d", g.status)
	}
	// 時刻が古い押下（古い本文の再送）も拒む。
	oldTs := strconv.FormatInt(time.Now().Add(-10*time.Minute).Unix(), 10)
	if g := h.slackClick(payload, slackSigningKey, oldTs); g.status != http.StatusUnauthorized {
		t.Errorf("古い時刻の押下を通しました: %d", g.status)
	}
	// 存在しない承認IDは受領するが、確定はしない。書き戻しには「できませんでした」を書く。
	payload4 := `{"type":"block_actions","user":{"id":"U0123ABCDEF","username":"yamada.taro"},` +
		`"response_url":"` + replySrv.URL + `","actions":[{"action_id":"review.approve","value":"rev_ffffffff"}]}`
	before = replies.count()
	if g := h.slackClick(payload4, slackSigningKey); g.status != http.StatusOK {
		t.Fatalf("未知の承認IDの押下: %d %s", g.status, g.body)
	}
	h.waitFor(t, func() bool { return replies.count() > before })
	if !strings.Contains(replies.last(), "できませんでした") {
		t.Errorf("未知の承認IDの書き戻しが違います: %s", replies.last())
	}
	// 対応していない種類（ショートカットなど）は受領だけする。
	payload5 := `{"type":"message_action","user":{"id":"U1"},"response_url":"` + replySrv.URL + `","actions":[]}`
	if g := h.slackClick(payload5, slackSigningKey); g.status != http.StatusOK {
		t.Errorf("message_action を拒みました: %d", g.status)
	}
}

// 押してよいユーザーの一覧（KEKKAI_SLACK_APPROVER_IDS）。一覧にないユーザーの押下は確定しない。
func TestSlackButtonAllowlist(t *testing.T) {
	replies := &slackReplies{}
	replySrv := httptest.NewServer(replies.handler())
	defer replySrv.Close()

	h := newHarness(t, basePolicy, false, 50)
	h.setSlackButtons(slackSigningKey, []string{"U_OK"}, replySrv)
	h.restart()

	id, _ := h.evaluate(noReviewRequestID()).json(t)["review_id"].(string)

	click := func(userID string) {
		payload := `{"type":"block_actions","user":{"id":"` + userID + `","username":"u"},` +
			`"response_url":"` + replySrv.URL + `","actions":[{"action_id":"review.approve","value":"` + id + `"}]}`
		if g := h.slackClick(payload, slackSigningKey); g.status != http.StatusOK {
			t.Fatalf("押下（%s）: %d %s", userID, g.status, g.body)
		}
	}
	// 一覧にないユーザーは確定できない。書き戻しには権限がないことを書く。
	before := replies.count()
	click("U_BAD")
	h.waitFor(t, func() bool { return replies.count() > before })
	if !strings.Contains(replies.last(), "権限がありません") {
		t.Errorf("権限の書き戻しが違います: %s", replies.last())
	}
	g := h.do(http.MethodGet, "/v1/reviews/"+id, evaluatorKey, "")
	if v := g.json(t); v["status"] != "pending" {
		t.Errorf("一覧にないユーザーの押下で承認されました: %v", v["status"])
	}
	// 一覧にあるユーザーは確定できる。
	click("U_OK")
	g = h.do(http.MethodGet, "/v1/reviews/"+id, evaluatorKey, "")
	if v := g.json(t); v["status"] != "approved" {
		t.Errorf("一覧のユーザーの押下が確定しませんでした: %v", v["status"])
	}
}

// Signing Secret がなければ、押下の受け付けは存在しない（404）。正しい署名をつけても通らない。
func TestSlackButtonDisabled(t *testing.T) {
	h := newHarness(t, basePolicy, false, 50)
	h.restart()

	payload := `{"type":"block_actions","user":{"id":"U1"},"actions":[{"action_id":"review.approve","value":"rev_x"}]}`
	body := "payload=" + url.QueryEscape(payload)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	req, err := http.NewRequest(http.MethodPost, h.ts.URL+"/v1/slack/interactions", strings.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Slack-Request-Timestamp", ts)
	req.Header.Set("X-Slack-Signature", signSlack(slackSigningKey, ts, body))
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("無効な受け付けが %d を返しました（期待 404）", resp.StatusCode)
	}
}
