package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// テスト専用のダミーのWebhook URL。実際の送信は模擬の関数が受け取る。
const testWebhook = "https://hooks.slack.com/services/" + "T00000000/B00000000/XXXXXXXXXXXXXXXXXXXXXXXX"

// slackPayloadForTest は、通知の JSON のうち確認する部分。
type slackPayloadForTest struct {
	Text        string `json:"text"`
	Attachments []struct {
		Color  string `json:"color"`
		Blocks []struct {
			Type string `json:"type"`
			Text *struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"text"`
		} `json:"blocks"`
	} `json:"attachments"`
}

// Slack通知の文面の確認コマンド（kekkai notify preview / test）。
// 意味ルールのあるポリシーでも、推論サーバーなしで読める。
func TestNotifyCommands(t *testing.T) {
	dir := t.TempDir()
	policy := filepath.Join(dir, "guard_policy.yaml")
	// 意味ルールを書いて、推論サーバーがなくても読めることを確かめる。
	source := `version: 1
id: default-ja
review:
  notify:
    provider: slack
    webhook_url: "${SLACK_WEBHOOK_URL}"
    title: "承認待ち {count}件"
rules:
  semantic:
    custom_rules:
      - { id: a, prompt: x, action: log, reason: y }
`
	if err := os.WriteFile(policy, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	getenv := func(k string) string {
		switch k {
		case "SLACK_WEBHOOK_URL":
			return testWebhook
		case "KEKKAI_POLICY_PATH":
			return policy
		}
		return ""
	}

	// preview は、見本の通知の JSON を標準出力に出す。送信はしない。
	var out, errOut bytes.Buffer
	sent := 0
	never := func(context.Context, string, *url.URL, []byte) (int, error) {
		sent++
		return 0, errors.New("送信してはいけない")
	}
	if code := runNotify("preview", nil, getenv, &out, &errOut, never); code != 0 || sent != 0 {
		t.Fatalf("preview: code=%d sent=%d err=%s", code, sent, errOut.String())
	}
	var payload slackPayloadForTest
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &payload); err != nil {
		t.Fatalf("出力が JSON ではありません: %v\n%s", err, out.String())
	}
	// トップレベルの text は送らない（カードの前の表示と重複するため）。見出しと注記はカードのほうに載る。
	if payload.Text != "" {
		t.Errorf("text を送ってはいけません: %s", out.String())
	}
	raw := out.String()
	if !strings.Contains(raw, "rev_0123456789abcdef0123456789abcdef") || !strings.Contains(raw, notifySampleNotice) || !strings.Contains(raw, `<https://shineos.com/|Shineos Inc.>`) {
		t.Errorf("カードに承認ID・注記・提供元のリンクがありません: %s", out.String())
	}
	if len(payload.Attachments) != 1 || payload.Attachments[0].Color != "warning" || payload.Attachments[0].Blocks[0].Type != "header" || payload.Attachments[0].Blocks[0].Text.Text != "承認待ち 1件" {
		t.Errorf("メッセージカードが違います: %s", out.String())
	}
	if !strings.Contains(errOut.String(), "Block Kit Builder") {
		t.Errorf("案内がありません: %s", errOut.String())
	}
	previewed := compact(t, out.Bytes())

	// test は、ポリシーの Webhook に見本を1通送る。送る内容は preview と同じ形。
	out.Reset()
	var sentTo string
	var sentBody []byte
	send := func(_ context.Context, webhook string, _ *url.URL, body []byte) (int, error) {
		sent++
		sentTo, sentBody = webhook, body
		return 200, nil
	}
	if code := runNotify("test", nil, getenv, &out, &errOut, send); code != 0 || sent != 1 || sentTo != testWebhook {
		t.Fatalf("test: code=%d sent=%d err=%s", code, sent, errOut.String())
	}
	if !strings.Contains(out.String(), "Slackに見本の通知を1通送りました") {
		t.Errorf("メッセージが違います: %s", out.String())
	}
	// 見本の期限は現在時刻から作るため、時刻の部分は揃えてから比べる。
	if previewed = normalizeTimes(previewed); previewed != normalizeTimes(compact(t, sentBody)) {
		t.Errorf("test が送った内容が preview と違います:\n%s\n%s", previewed, sentBody)
	}

	// --policy でポリシーを指定できる（KEKKAI_POLICY_PATH より優先）。
	out.Reset()
	noEnv := func(string) string { return testWebhook }
	if code := runNotify("preview", []string{"--policy", policy}, noEnv, &out, &errOut, never); code != 0 || !strings.Contains(out.String(), `"color": "warning"`) {
		t.Errorf("--policy: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}

	// プロキシが設定されているときは、プロキシを経由して送る。認証情報は出力に出さない。
	out.Reset()
	errOut.Reset()
	var sentProxy *url.URL
	viaProxy := func(_ context.Context, webhook string, proxy *url.URL, body []byte) (int, error) {
		sentTo, sentProxy = webhook, proxy
		return 200, nil
	}
	proxied := func(k string) string {
		if k == "KEKKAI_SLACK_PROXY_URL" {
			return "http://proxy-user:proxy-secret@10.0.0.5:3128"
		}
		return getenv(k)
	}
	if code := runNotify("test", nil, proxied, &out, &errOut, viaProxy); code != 0 || sentProxy == nil || sentProxy.Host != "10.0.0.5:3128" {
		t.Fatalf("プロキシ: code=%d proxy=%v err=%s", code, sentProxy, errOut.String())
	}
	if e := errOut.String(); !strings.Contains(e, "プロキシを経由して送ります: http://10.0.0.5:3128") || strings.Contains(e, "proxy-secret") || strings.Contains(e, "proxy-user") {
		t.Errorf("プロキシの出力が違います: %s", e)
	}
	// プロキシの形式が誤っていれば、送らない。値そのもの（認証情報を含む）は出さない。
	out.Reset()
	errOut.Reset()
	badProxy := func(k string) string {
		if k == "KEKKAI_SLACK_PROXY_URL" {
			return "socks5://proxy-user:proxy-secret@proxy:1080"
		}
		return getenv(k)
	}
	if code := runNotify("test", nil, badProxy, &out, &errOut, viaProxy); code != 1 || !strings.Contains(errOut.String(), "KEKKAI_SLACK_PROXY_URL が不正です") || strings.Contains(errOut.String(), "proxy-secret") {
		t.Errorf("プロキシの誤り: code=%d err=%s", code, errOut.String())
	}

	// 送信に失敗したときは、種類と対処の案内だけを出す。エラーの本文（URLを含む）は出さない。
	out.Reset()
	errOut.Reset()
	failing := func(context.Context, string, *url.URL, []byte) (int, error) {
		return 404, errors.New(`Post "http://127.0.0.1/fake-slack": EOF`)
	}
	if code := runNotify("test", nil, getenv, &out, &errOut, failing); code != 1 {
		t.Fatalf("失敗: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}
	if e := errOut.String(); !strings.Contains(e, "種類: http_404") || strings.Contains(e, "SECRET") || out.Len() != 0 {
		t.Errorf("失敗時の出力が違います: out=%q err=%q", out.String(), e)
	}

	// Slack通知の設定がないときは送らない。
	out.Reset()
	errOut.Reset()
	unset := func(string) string { return "" }
	if code := runNotify("test", []string{"--policy", policy}, unset, &out, &errOut, never); code != 1 || !strings.Contains(errOut.String(), "Slack通知の設定がないため") {
		t.Errorf("設定なし: code=%d err=%s", code, errOut.String())
	}

	// 文面の誤りは、送信前に分かる。
	out.Reset()
	errOut.Reset()
	broken := filepath.Join(dir, "broken.yaml")
	if err := os.WriteFile(broken, []byte(strings.Replace(source, `title: "承認待ち {count}件"`, `title: "承認待ち {review_id}件"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := runNotify("preview", []string{"--policy", broken}, getenv, &out, &errOut, never); code != 1 || !strings.Contains(errOut.String(), "review.notify.title") || out.Len() != 0 {
		t.Errorf("文面の誤り: code=%d out=%q err=%s", code, out.String(), errOut.String())
	}
	if code := runNotify("preview", []string{"--policy", filepath.Join(dir, "missing.yaml")}, getenv, &out, &errOut, never); code != 1 {
		t.Errorf("ポリシーがない: code=%d", code)
	}

	// 引数の誤りは終了コード 2。
	for _, args := range [][]string{{"extra"}, {"--policy"}} {
		errOut.Reset()
		if code := runNotify("preview", args, getenv, &out, &errOut, never); code != 2 || !strings.Contains(errOut.String(), "使い方: kekkai notify preview") {
			t.Errorf("%v: code=%d err=%s", args, code, errOut.String())
		}
	}
}

// sampleTimeRe は、見本の通知の時刻（日本時間）の部分。
var sampleTimeRe = regexp.MustCompile(`\d{4}-\d{2}-\d{2} \d{2}:\d{2} JST`)

func normalizeTimes(s string) string { return sampleTimeRe.ReplaceAllString(s, "<時刻>") }

// compact は、JSON の空白を詰めて比較できる形にする。
func compact(t *testing.T, raw []byte) string {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		t.Fatalf("JSON ではありません: %v\n%s", err, raw)
	}
	return buf.String()
}
