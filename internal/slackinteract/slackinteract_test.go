package slackinteract

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(os.Stderr, nil)) }

// sign は、Slackが署名を作るのと同じ手順。
func sign(secret, ts, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + ts + ":" + body))
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

// 署名の検証。正しい署名と時刻は通る。署名が違う、時刻のずれが大きい、鍵が違うときは拒む。
func TestVerifySignature(t *testing.T) {
	const key = "test-signing-key-0123456789abcdef"
	body := []byte(`payload=a`)
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	ts := strconv.FormatInt(now.Unix(), 10)
	sig := sign(key, ts, string(body))
	if err := VerifySignature(key, sig, ts, body, now); err != nil {
		t.Fatalf("正しい署名を拒みました: %v", err)
	}
	// 本文が1文字でも違えば拒む。
	if err := VerifySignature(key, sig, ts, []byte(`payload=b`), now); err == nil {
		t.Error("本文の違う署名を通しました")
	}
	// 時刻のずれが窓を超える（古い本文の再送）ときは拒む。
	old := strconv.FormatInt(now.Add(-replayWindow-time.Minute).Unix(), 10)
	if err := VerifySignature(key, sign(key, old, string(body)), old, body, now); err == nil {
		t.Error("古い時刻の署名を通しました")
	}
	// 未来の時刻も同じ窓で拒む。
	future := strconv.FormatInt(now.Add(replayWindow+time.Minute).Unix(), 10)
	if err := VerifySignature(key, sign(key, future, string(body)), future, body, now); err == nil {
		t.Error("未来の時刻の署名を通しました")
	}
	// 鍵が違えば拒む。
	if err := VerifySignature("another-key", sig, ts, body, now); err == nil {
		t.Error("別の鍵の署名を通しました")
	}
	// 形が違う署名も拒む。
	if err := VerifySignature(key, "v0=deadbeef", ts, body, now); err == nil {
		t.Error("形の違う署名を通しました")
	}
	// 窓のすぐ内側は通る（境界の確認）。
	edge := strconv.FormatInt(now.Add(-replayWindow+time.Minute).Unix(), 10)
	if err := VerifySignature(key, sign(key, edge, string(body)), edge, body, now); err != nil {
		t.Errorf("窓の内側の署名を拒みました: %v", err)
	}
}

// Parse は、urlencoded の本文から payload を取り出す。押したボタン、押した人、response_url を読む。
func TestParse(t *testing.T) {
	payload := `{"type":"block_actions","user":{"id":"U0123ABCDEF","username":"yamada.taro","name":"yamada"},` +
		`"channel":{"id":"C01"},"response_url":"https://hooks.slack.com/actions/T01/B02/xx/yy",` +
		`"actions":[{"action_id":"review.approve","value":"rev_abc"}]}`
	body := "payload=" + url.QueryEscape(payload)
	p, err := Parse([]byte(body))
	if err != nil {
		t.Fatalf("解析できませんでした: %v", err)
	}
	if p.Type != "block_actions" || p.User.ID != "U0123ABCDEF" || p.User.Username != "yamada.taro" ||
		p.ResponseURL != "https://hooks.slack.com/actions/T01/B02/xx/yy" {
		t.Errorf("payload の内容が違います: %+v", p)
	}
	if p.Channel.ID != "C01" {
		t.Errorf("チャンネルが違います: %+v", p.Channel)
	}
	if len(p.Actions) != 1 || p.Actions[0].ActionID != "review.approve" || p.Actions[0].Value != "rev_abc" {
		t.Errorf("actions が違います: %+v", p.Actions)
	}
	if p.User.DisplayName() != "yamada.taro" || p.User.Fingerprint() != "slack:U0123ABCDEF" {
		t.Errorf("押下者の名前と識別子が違います: %s / %s", p.User.DisplayName(), p.User.Fingerprint())
	}
	// ユーザー名がなければ名前、それもなければユーザーID。
	if got := (User{ID: "U1", Name: "yamada"}).DisplayName(); got != "yamada" {
		t.Errorf("名前への落ち方が違います: %s", got)
	}
	if got := (User{ID: "U1"}).DisplayName(); got != "U1" {
		t.Errorf("ユーザーIDへの落ち方が違います: %s", got)
	}
	// 許可の一覧。空なら誰でも、あれば一致するIDだけ。
	u := User{ID: "U1"}
	if !u.Allowed(nil) {
		t.Error("一覧が空のときは誰でも押せるはずです")
	}
	if u.Allowed([]string{"U2"}) {
		t.Error("一覧にないユーザーを通しました")
	}
	if !u.Allowed([]string{"U2", "U1"}) {
		t.Error("一覧にあるユーザーを拒みました")
	}
	// payload がない、JSON が壊れている。
	if _, err := Parse([]byte("other=1")); err == nil {
		t.Error("payload がない本文を通しました")
	}
	if _, err := Parse([]byte("payload=%7Bbroken")); err == nil {
		t.Error("壊れた JSON を通しました")
	}
}

// Reply は、押下の結果を response_url に書き戻す。replace_original で、元の通知を結果の文に置き換える。
// 失敗のときは再試行し、届かなければ諦める（呼び出し元は止まらない）。
func TestReply(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	attempt := 0
	failures := 1 // 最初の1回だけ失敗させる
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		attempt++
		cur := attempt
		mu.Unlock()
		if cur <= failures {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	saved := replyBackoff
	replyBackoff = []time.Duration{time.Millisecond}
	defer func() { replyBackoff = saved }()

	Reply(context.Background(), srv.Client(), srv.URL,
		"【Kekkai-AI】`rev_x` を *承認* しました（承認者: yamada / U0123）", testLogger())
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("リクエスト数が違います: %d（%v）", len(bodies), bodies)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(bodies[1]), &v); err != nil {
		t.Fatalf("復唱の本文が JSON ではありません: %v", err)
	}
	if v["replace_original"] != true {
		t.Errorf("replace_original が true ではありません: %v", v)
	}
	raw, _ := json.Marshal(v)
	if !strings.Contains(string(raw), "rev_x") || !strings.Contains(string(raw), "承認") {
		t.Errorf("復唱の文が違います: %s", raw)
	}
}

// Reply は、届かなければ諦める。ctx の期限が来たら止まる。
func TestReplyGivesUp(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	target := closed.URL
	closed.Close()
	saved := replyBackoff
	replyBackoff = []time.Duration{time.Millisecond}
	defer func() { replyBackoff = saved }()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	Reply(ctx, closed.Client(), target, "復唱", testLogger())
}

// 結果の文。確定した、権限がない、すでに確定している、のそれぞれで書き分ける。
func TestResultText(t *testing.T) {
	if got := ResultText("rev_x", "承認", "yamada", "U1", "approved"); !strings.Contains(got, "*承認* しました") || !strings.Contains(got, "rev_x") {
		t.Errorf("確定の文が違います: %s", got)
	}
	if got := ResultText("rev_x", "却下", "suzuki", "U2", "rejected"); !strings.Contains(got, "*却下* しました") {
		t.Errorf("却下の文が違います: %s", got)
	}
	if got := ResultText("rev_x", "承認", "yamada", "U1", "denied"); !strings.Contains(got, "権限がありません") {
		t.Errorf("権限の文が違います: %s", got)
	}
	if got := ResultText("rev_x", "承認", "yamada", "U1", ""); !strings.Contains(got, "できませんでした") {
		t.Errorf("確定できないときの文が違います: %s", got)
	}
	if got := ResultText("rev_x", "承認", "yamada", "U1", "expired"); !strings.Contains(got, "expired") {
		t.Errorf("現在の状態を書く文が違います: %s", got)
	}
	// 承認IDとユーザー名は、mrkdwn の記号をエスケープする。
	if got := ResultText("rev_<x>", "承認", "a<b", "U1", "approved"); strings.Contains(got, "<x>") || !strings.Contains(got, "&lt;x&gt;") {
		t.Errorf("mrkdwn のエスケープがありません: %s", got)
	}
}
