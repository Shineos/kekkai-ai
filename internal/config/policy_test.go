package config

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GuangxiZheng/kekkai-ai/internal/engine"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/model"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/semantic"
	"github.com/GuangxiZheng/kekkai-ai/internal/rules/jp_pii"
	"github.com/GuangxiZheng/kekkai-ai/internal/rules/tools"
)

// dictRulesYAML は、n 件の辞書ルールの YAML を作る（件数上限のテスト用。ID は d0、d1、… と重複しない）。
func dictRulesYAML(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "      - { id: d%d, action: allow, reason: y, terms: [x] }\n", i)
	}
	return b.String()
}

// テスト用のダミーのWebhook URL。実際のサービスには送らない。
const testWebhook = "https://hooks.slack.com/services/" + "T00000000/B00000000/XXXXXXXXXXXXXXXXXXXXXXXX"

func registry(withJudge bool) *engine.Registry {
	reg := engine.NewRegistry()
	reg.Add(jp_pii.Pack{})
	reg.Add(tools.Pack{})
	if withJudge {
		reg.RegisterJudge(stubJudge{})
	}
	return reg
}

type stubJudge struct{}

func (stubJudge) Role() string { return semantic.RoleRuleJudge }

func (stubJudge) Judge(_ context.Context, _ semantic.Input) (semantic.Output, error) {
	return semantic.Output{}, nil
}

func noEnv(string) string { return "" }

func load(t *testing.T, yaml string, reg *engine.Registry, env func(string) string) (*model.Policy, []string, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "guard_policy.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	return LoadPolicy(path, reg, env)
}

// エラーになることを確認し、エラーメッセージにキーのパスが含まれることを確かめる。
func wantError(t *testing.T, yaml string, reg *engine.Registry, path string) {
	t.Helper()
	_, _, err := load(t, yaml, reg, noEnv)
	if err == nil {
		t.Fatalf("エラーになりませんでした（%s）", path)
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("エラーメッセージにキーのパスがありません: %v（%s を含むべき）", err, path)
	}
}

const valid = `
version: 1
id: default-ja
`

// 同梱のポリシーファイルが、警告なく読めること。
func TestShippedPolicyLoads(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "guard_policy.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// 同梱ポリシーには、脱獄対策の業務ルール（jailbreak_prompt）が有効で含まれるため、
	// 意味判定の判定アダプタが登録された登録簿で読む（アドオンなしでは起動しない）。
	reg := registry(true)
	pol, warnings, err := ParsePolicy(data, reg, func(string) string { return testWebhook })
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Errorf("警告が出ました: %v", warnings)
	}
	sum := sha256.Sum256(data)
	if pol.Version() != "default-ja@"+hex.EncodeToString(sum[:])[:12] {
		t.Errorf("policy_version が違います: %s", pol.Version())
	}
	if pol.Notify.Provider != "slack" || pol.Notify.WebhookURL != testWebhook {
		t.Errorf("通知の設定が違います: %+v", pol.Notify)
	}
	// 見出しの既定は「【Kekkai-AI】承認待ちの操作があります（N件）」。同梱のポリシーで
	// title や brand を上書きしない（利用者の指示: 見出しの【Kekkai-AI】は変えない）。
	if !pol.Notify.Template.Title.IsZero() || pol.Notify.Template.Brand != "" || pol.Notify.Template.BrandURL != "" {
		t.Errorf("同梱のポリシーで通知の見出しや提供元を上書きしています: %+v", pol.Notify.Template)
	}
	// 脱獄（プロンプトインジェクション）対策の業務ルールが、承認待ち（review）で有効。
	// 入力の安全性（input_safety）は無効のまま。
	if !pol.SemanticEnabled() || pol.InputSafety.Enabled {
		t.Errorf("ポリシーの意味ルールの有効状態が違います: %+v", pol)
	}
	if len(pol.CustomRules) != 1 || pol.CustomRules[0].ID != "jailbreak_prompt" || pol.CustomRules[0].Action != model.ActionReview {
		t.Errorf("脱獄対策の業務ルールが違います: %+v", pol.CustomRules)
	}
	if pol.Tools["send_email"].AllowedDomains[0] != "example.co.jp" {
		t.Errorf("ポリシーの内容が違います: %+v", pol)
	}
	// 環境変数がなければ、通知なしで起動して警告を出す。
	pol, warnings, err = ParsePolicy(data, reg, noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if pol.Notify.Provider != "none" || pol.Notify.WebhookURL != "" || len(warnings) != 1 || !strings.Contains(warnings[0], "SLACK_WEBHOOK_URL") {
		t.Errorf("環境変数が未設定のときの扱いが違います: %+v %v", pol.Notify, warnings)
	}
}

// Slack通知の文面（review.notify.title、fields、body、footer）は導入者が書き換えられる。
// 変数の綴りは設定の読み込み時に検証する。送信時に初めて分かるようにしない。
func TestNotifyTemplate(t *testing.T) {
	base := valid + "review:\n  notify:\n    provider: slack\n    webhook_url: \"${SLACK_WEBHOOK_URL}\"\n"
	env := func(string) string { return testWebhook }
	pol, warnings, err := load(t, base+`    title: "承認待ち {count}件"
    fields:
      - "*ツール*\n{tool}"
      - "*ルール*\n{rules}"
    body: |-
      *理由*
      {reasons}
    footer: "承認は承認画面から（ほか {others}件）"
`, registry(false), env)
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Errorf("警告が出ました: %v", warnings)
	}
	tmpl := pol.Notify.Template
	if tmpl.Title.Source() != "承認待ち {count}件" || tmpl.Body.Source() != "*理由*\n{reasons}" || tmpl.Footer.Source() != "承認は承認画面から（ほか {others}件）" || len(tmpl.Fields) != 2 {
		t.Errorf("文面が違います: %+v", tmpl)
	}
	if got := tmpl.Fields[0].Render(map[string]string{"tool": "send_email"}, nil); got != "*ツール*\nsend_email" {
		t.Errorf("文面の展開が違います: %q", got)
	}
	// 指定のない部分は未指定のまま。送信するときに既定の文面を使う。
	pol, _, err = load(t, base, registry(false), env)
	if err != nil {
		t.Fatal(err)
	}
	if tmpl := pol.Notify.Template; !tmpl.Title.IsZero() || !tmpl.Body.IsZero() || !tmpl.Footer.IsZero() || len(tmpl.Fields) != 0 {
		t.Errorf("未指定の部分に文面が入っています: %+v", tmpl)
	}
	many := ""
	for i := 0; i < 11; i++ {
		many += "      - \"{tool}\"\n"
	}
	for _, c := range []struct{ name, add, path string }{
		{"見出しに使えない変数", "    title: \"{review_id}\"\n", "review.notify.title"},
		{"本文に使えない変数", "    body: \"{count}\"\n", "review.notify.body"},
		{"項目に使えない変数", "    fields: [\"{tool}\", \"{nmae}\"]\n", "review.notify.fields[1]"},
		{"注記に使えない変数", "    footer: \"{summary}\"\n", "review.notify.footer"},
		{"閉じない括弧", "    title: \"{count\"\n", "review.notify.title"},
		{"空の変数名", "    title: \"{}\"\n", "review.notify.title"},
		{"項目が多い", "    fields:\n" + many, "review.notify.fields"},
		{"空の項目", "    fields: [\"  \"]\n", "review.notify.fields[0]"},
	} {
		wantError(t, base+c.add, registry(false), c.path)
	}
}

// 省略した項目には既定値が入ること。
func TestDefaults(t *testing.T) {
	pol, warnings, err := load(t, valid, registry(false), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Errorf("警告が出ました: %v", warnings)
	}
	if pol.Fallback != model.Review || pol.MaxInputChars != 8000 || pol.MinConfidence != 0.80 {
		t.Errorf("engine の既定値が違います: %+v", pol)
	}
	if !pol.ToolsEnabled || pol.UnknownTool != model.ActionReview || len(pol.Tools) != 0 || pol.HasTools() {
		t.Errorf("tool_calls の既定値が違います: %+v", pol)
	}
	// 検出項目の設定がなくても、既定のアクションで検出する。
	for name, want := range map[string]model.Action{
		"my_number": model.ActionBlock, "credit_card": model.ActionBlock, "bank_account": model.ActionReview,
		"phone_jp": model.ActionLog, "postal_code": model.ActionLog,
	} {
		got, ok := pol.Target(name)
		if !ok || got.Action != want {
			t.Errorf("検出項目 %s の既定のアクションが違います: %+v", name, got)
		}
	}
	if !pol.PIIEnabled || strings.Join(pol.ScopePre, ",") != "user_input" || strings.Join(pol.ScopePost, ",") != "llm_output.text,tool_call.args" {
		t.Errorf("pii の既定値が違います: %+v", pol)
	}
	if pol.InputSafety.Enabled || pol.InputSafety.OnUnsafe != model.ActionBlock || pol.InputSafety.OnControversial != model.ActionReview {
		t.Errorf("input_safety の既定値が違います: %+v", pol.InputSafety)
	}
	if pol.TTLHours != 24 || pol.Notify.Provider != "none" {
		t.Errorf("review の既定値が違います: %+v", pol)
	}
}

// ツールごとの設定と既定値。
func TestTools(t *testing.T) {
	pol, _, err := load(t, valid+`
rules:
  tool_calls:
    tools:
      send_email:
        allowed_domains: [Example.CO.JP., 日本.jp]
      gmail_send:
        type: send_email
        recipient_fields: [recipient]
        allowed_domains: [example.co.jp]
      approve_payment:
        amount_field: payment.amount
        max_amount: 50000
        action: log
      execute_sql: {}
      delete_customer:
        action: block
        allowed_roles: [Admin, " 経理 "]
        on_forbidden: block
`, registry(false), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if got := pol.Tools["send_email"]; got.Type != "send_email" ||
		strings.Join(got.RecipientFields, ",") != "to,cc,bcc" ||
		strings.Join(got.AllowedDomains, ",") != "example.co.jp,xn--wgv71a.jp" ||
		got.OnExternal != model.ActionReview {
		t.Errorf("send_email の設定が違います: %+v", got)
	}
	if got := pol.Tools["gmail_send"]; got.Type != "send_email" || got.RecipientFields[0] != "recipient" {
		t.Errorf("gmail_send の設定が違います: %+v", got)
	}
	if got := pol.Tools["approve_payment"]; got.AmountField != "payment.amount" || got.MaxAmount == nil || *got.MaxAmount != 50000 ||
		got.Action != model.ActionLog || got.OnExceed != model.ActionReview {
		t.Errorf("approve_payment の設定が違います: %+v", got)
	}
	if got := pol.Tools["execute_sql"]; got.Type != "execute_sql" || got.QueryField != "sql" || !got.ReadonlyOnly || got.OnViolation != model.ActionBlock {
		t.Errorf("execute_sql の既定値が違います: %+v", got)
	}
	got := pol.Tools["delete_customer"]
	if got.Type != "" || got.Action != model.ActionBlock || got.OnForbidden != model.ActionBlock ||
		strings.Join(got.AllowedRoles, ",") != "admin,経理" {
		t.Errorf("delete_customer の設定が違います: %+v", got)
	}
	if !got.RoleAllowed([]string{"経理"}) || got.RoleAllowed([]string{"sales"}) || got.RoleAllowed(nil) {
		t.Errorf("ロールの許可の判定が違います: %+v", got)
	}
}

// 誤ったポリシーは起動時に弾かれること。
func TestPolicyErrors(t *testing.T) {
	reg := registry(false)
	cases := []struct {
		name string
		yaml string
		path string
	}{
		{"version なし", "id: x\n", "version"},
		{"version が 2", "version: 2\nid: x\n", "version"},
		{"id なし", "version: 1\n", "id"},
		{"id の形式", "version: 1\nid: Default_JA\n", "id"},
		{"未知のキー", valid + "rules:\n  tool_calls:\n    enabled: true\n    unknow: 1\n", "rules.tool_calls.unknow"},
		{"未知のキー（ツール設定）", valid + "rules:\n  tool_calls:\n    tools:\n      send_email:\n        recipient: [to]\n", "send_email.recipient"},
		{"検出項目の名前", valid + "rules:\n  pii:\n    targets:\n      passport: { action: log }\n", "rules.pii.targets.passport"},
		{"検査の種類の名前", valid + "rules:\n  tool_calls:\n    tools:\n      x:\n        type: send_mail\n", "x.type"},
		{"アクションの値", valid + "rules:\n  pii:\n    targets:\n      my_number: { action: warn }\n", "rules.pii.targets.my_number.action"},
		{"検査に使わないキー", valid + "rules:\n  tool_calls:\n    tools:\n      send_email:\n        max_amount: 1\n", "send_email.max_amount"},
		{"検査の種類のないツール", valid + "rules:\n  tool_calls:\n    tools:\n      delete_customer:\n        max_amount: 1\n", "delete_customer.max_amount"},
		{"scope の値", valid + "rules:\n  pii:\n    scope:\n      post_llm: [password]\n", "rules.pii.scope.post_llm"},
		{"max_amount が負", valid + "rules:\n  tool_calls:\n    tools:\n      approve_payment:\n        max_amount: -1\n", "approve_payment.max_amount"},
		{"ドメインとして解釈できない", valid + "rules:\n  tool_calls:\n    tools:\n      send_email:\n        allowed_domains: [https://example.co.jp]\n", "send_email.allowed_domains"},
		{"fallback_decision", valid + "engine:\n  fallback_decision: MAYBE\n", "engine.fallback_decision"},
		{"max_input_chars の範囲", valid + "engine:\n  max_input_chars: 0\n", "engine.max_input_chars"},
		{"min_confidence の範囲", valid + "engine:\n  min_confidence: 1.5\n", "engine.min_confidence"},
		{"意味ルールにアドオンがない", valid + "rules:\n  semantic:\n    custom_rules:\n      - { id: a, prompt: x, action: log, reason: y }\n", "KEKKAI_LLM_URL"},
		{"入力の安全性にアドオンがない", valid + "rules:\n  semantic:\n    input_safety:\n      enabled: true\n", "KEKKAI_GUARD_LLM_URL"},
		{"ルールID の形式", valid + "rules:\n  semantic:\n    custom_rules:\n      - { id: 1a, prompt: x, action: allow, reason: y }\n", "[0].id"},
		{"ルールID の重複", valid + "rules:\n  semantic:\n    custom_rules:\n      - { id: a, prompt: x, action: allow, reason: y }\n      - { id: a, prompt: x, action: allow, reason: y }\n", "[1].id"},
		{"判定基準なし", valid + "rules:\n  semantic:\n    custom_rules:\n      - { id: a, action: allow, reason: y }\n", "[0].prompt"},
		{"アクションなし", valid + "rules:\n  semantic:\n    custom_rules:\n      - { id: a, prompt: x, reason: y }\n", "[0].action"},
		{"検出内容なし", valid + "rules:\n  semantic:\n    custom_rules:\n      - { id: a, prompt: x, action: allow }\n", "[0].reason"},
		{"phase の値", valid + "rules:\n  semantic:\n    custom_rules:\n      - { id: a, prompt: x, action: allow, reason: y, phase: [before] }\n", "[0].phase"},
		{"scope の値（tool_call.args）", valid + "rules:\n  semantic:\n    custom_rules:\n      - { id: a, prompt: x, action: allow, reason: y, scope: [tool_call.args] }\n", "[0].scope"},
		{"scope の値", valid + "rules:\n  semantic:\n    custom_rules:\n      - { id: a, prompt: x, action: allow, reason: y, scope: [password] }\n", "[0].scope"},
		{"辞書ルールのIDの形式", valid + "rules:\n  dictionary:\n    rules:\n      - { id: 1a, action: allow, reason: y, terms: [x] }\n", "[0].id"},
		{"辞書ルールのIDの重複", valid + "rules:\n  dictionary:\n    rules:\n      - { id: a, action: allow, reason: y, terms: [x] }\n      - { id: a, action: allow, reason: y, terms: [x] }\n", "[1].id"},
		{"辞書ルールのアクションなし", valid + "rules:\n  dictionary:\n    rules:\n      - { id: a, reason: y, terms: [x] }\n", "[0].action"},
		{"辞書ルールのアクションの値", valid + "rules:\n  dictionary:\n    rules:\n      - { id: a, action: warn, reason: y, terms: [x] }\n", "[0].action"},
		{"辞書ルールの検出内容なし", valid + "rules:\n  dictionary:\n    rules:\n      - { id: a, action: allow, terms: [x] }\n", "[0].reason"},
		{"辞書ルールの語と正規表現のどちらもない", valid + "rules:\n  dictionary:\n    rules:\n      - { id: a, action: allow, reason: y }\n", "[0]: terms"},
		{"辞書ルールの空の語", valid + "rules:\n  dictionary:\n    rules:\n      - { id: a, action: allow, reason: y, terms: [\"　\"] }\n", "[0].terms[0]"},
		{"辞書ルールの正規表現の誤り", valid + "rules:\n  dictionary:\n    rules:\n      - { id: a, action: allow, reason: y, patterns: [\"(\"] }\n", "[0].patterns[0]"},
		{"辞書ルールのphaseの値", valid + "rules:\n  dictionary:\n    rules:\n      - { id: a, action: allow, reason: y, terms: [x], phase: [before] }\n", "[0].phase"},
		{"辞書ルールのscopeの値", valid + "rules:\n  dictionary:\n    rules:\n      - { id: a, action: allow, reason: y, terms: [x], scope: [password] }\n", "[0].scope"},
		{"辞書ルールのscope（tool_call.args）", valid + "rules:\n  dictionary:\n    rules:\n      - { id: a, action: allow, reason: y, terms: [x], scope: [tool_call.args] }\n", "[0].scope"},
		{"辞書ルールの件数上限", valid + "rules:\n  dictionary:\n    rules:\n" + dictRulesYAML(65), "rules.dictionary.rules"},
		{"通知の provider", valid + "review:\n  notify:\n    provider: email\n", "review.notify.provider"},
		{"slack なのに webhook_url がない", valid + "review:\n  notify:\n    provider: slack\n", "review.notify.webhook_url"},
		{"webhook_url の直書き", valid + "review:\n  notify:\n    provider: slack\n    webhook_url: " + testWebhook + "\n", "review.notify.webhook_url"},
		{"ttl_hours の範囲", valid + "review:\n  ttl_hours: 0\n", "review.ttl_hours"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wantError(t, c.yaml, reg, c.path)
		})
	}
	// 判定基準の長さは 1000 文字まで。このケースだけ長い文を組み立てる。
	wantError(t, valid+"rules:\n  semantic:\n    custom_rules:\n      - { id: a, prompt: \""+strings.Repeat("あ", 1001)+"\", action: allow, reason: y }\n", reg, "[0].prompt")

	t.Run("webhook_url の検証", func(t *testing.T) {
		for name, url := range map[string]string{
			"http":       "http://hooks.slack.com/services/T/B/X",
			"host":       "https://hooks.slack.com.evil.example/services/T/B/X",
			"subdomain":  "https://a.hooks.slack.com/services/T/B/X",
			"userinfo":   "https://user:pass@hooks.slack.com/services/T/B/X",
			"query":      testWebhook + "?x=1",
			"no path":    "https://hooks.slack.com",
			"ip literal": "https://127.0.0.1/services/T/B/X",
		} {
			_, _, err := load(t, valid+"review:\n  notify:\n    provider: slack\n    webhook_url: \"${SLACK_WEBHOOK_URL}\"\n", reg, func(string) string { return url })
			if err == nil || !strings.Contains(err.Error(), "review.notify.webhook_url") {
				t.Errorf("%s (%s): エラーになりません: %v", name, url, err)
			}
			if err != nil && strings.Contains(err.Error(), url) {
				t.Errorf("%s: エラーメッセージにURLが出ています: %v", name, err)
			}
		}
	})
}

// 辞書ルールの読み込み。語は正規化され、正規表現はコンパイルされて入る。
func TestDictionaryParse(t *testing.T) {
	reg := registry(false)
	pol, _, err := load(t, valid+`rules:
  dictionary:
    rules:
      - id: confidential
        terms: ["　極秘　", "SECRET FILE"]
        patterns: ["社外秘[0-9]{3}"]
        action: block
        reason: "機密指定の語が含まれています。"
      - id: warn_word
        terms: ["注意"]
        action: log
        reason: "注意喚起の語が含まれています。"
`, reg, noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if !pol.DictEnabled || len(pol.Dictionary) != 2 {
		t.Fatalf("辞書ルールの読み込みが違います: enabled=%v rules=%d", pol.DictEnabled, len(pol.Dictionary))
	}
	r := pol.Dictionary[0]
	if r.ID != "confidential" || r.Action != model.ActionBlock || r.Description != "機密指定の語が含まれています。" {
		t.Errorf("ルールの内容が違います: %+v", r)
	}
	// 語は NFKC 正規化・前後の空白の除去・小文字化をして登録する。
	if len(r.Terms) != 2 || r.Terms[0] != "極秘" || r.Terms[1] != "secret file" {
		t.Errorf("語の正規化が違います: %q", r.Terms)
	}
	if len(r.Patterns) != 1 || !r.Patterns[0].MatchString("これは社外秘456です") || r.Patterns[0].MatchString("社外秘ABC") {
		t.Errorf("正規表現が違います")
	}
	// phase の既定は両方。scope の既定は空（phase に応じて決まる）。
	if len(r.Phase) != 2 || len(r.Scope) != 0 {
		t.Errorf("phase/scope の既定が違います: %v %v", r.Phase, r.Scope)
	}
	if pol.Dictionary[1].Action != model.ActionLog {
		t.Errorf("2件目のアクションが違います: %s", pol.Dictionary[1].Action)
	}
}

// アドオンがあるときの意味ルールと、警告。
func TestSemanticWithAddon(t *testing.T) {
	reg := registry(true)
	pol, warnings, err := load(t, `
version: 1
id: sem
engine:
  fallback_decision: ALLOW
rules:
  semantic:
    input_safety:
      enabled: true
    custom_rules:
      - id: a
        prompt: "競合他社への誹謗中傷が含まれていますか？"
        action: block
        reason: "競合他社に関する不適切な表現が検知されました。"
      - id: b
        prompt: x
        action: allow
        reason: y
        scope: [user_input]
`, reg, noEnv)
	if err == nil {
		t.Fatal("入力の安全性の判定アダプタがないのに読めました")
	}
	reg.RegisterJudge(stubGuard{})
	pol, warnings, err = load(t, `
version: 1
id: sem
engine:
  fallback_decision: ALLOW
rules:
  semantic:
    input_safety:
      enabled: true
      on_unsafe: review
    custom_rules:
      - id: a
        prompt: "競合他社への誹謗中傷が含まれていますか？"
        action: block
        reason: "競合他社に関する不適切な表現が検知されました。"
      - id: b
        prompt: x
        action: allow
        reason: y
        scope: [user_input]
`, reg, noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if !pol.SemanticEnabled() || !pol.InputSafety.Enabled || pol.InputSafety.OnUnsafe != model.ActionReview {
		t.Errorf("意味ルールの設定が違います: %+v", pol.InputSafety)
	}
	if len(pol.CustomRules) != 2 {
		t.Fatalf("ルールの数が違います: %+v", pol.CustomRules)
	}
	a := pol.CustomRules[0]
	if a.ID != "a" || a.Action != model.ActionBlock || a.Description != "競合他社に関する不適切な表現が検知されました。" ||
		strings.Join(a.Phase, ",") != "pre_llm,post_llm" || a.Scope != nil {
		t.Errorf("ルール a の既定値が違います: %+v", a)
	}
	if b := pol.CustomRules[1]; strings.Join(b.Scope, ",") != "user_input" {
		t.Errorf("ルール b の scope が違います: %+v", b)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "engine.fallback_decision") {
		t.Errorf("ALLOW の警告が出ません: %v", warnings)
	}

	// input_safety のブロックを書いたら有効になる（tool_calls や pii と同じ）。enabled: false なら無効。
	pol, _, err = load(t, `version: 1
id: sem
rules:
  semantic:
    input_safety:
      on_unsafe: log
`, reg, noEnv)
	if err != nil || !pol.InputSafety.Enabled || pol.InputSafety.OnUnsafe != model.ActionLog || pol.InputSafety.OnControversial != model.ActionReview {
		t.Errorf("input_safety を書いたら有効になるはずです: %+v %v", pol.InputSafety, err)
	}
	// 判定アダプタがないのにブロックを書いたら、書き方の誤りとして起動を中止する。
	if _, _, err := load(t, `version: 1
id: sem
rules:
  semantic:
    input_safety:
      on_unsafe: log
`, registry(false), noEnv); err == nil || !strings.Contains(err.Error(), "rules.semantic.input_safety が有効ですが") {
		t.Errorf("判定アダプタのない input_safety: %v", err)
	}
	pol, _, err = load(t, `version: 1
id: sem
rules:
  semantic:
    input_safety:
      enabled: false
`, registry(false), noEnv)
	if err != nil || pol.InputSafety.Enabled {
		t.Errorf("enabled: false なら無効で、判定アダプタを要求しないはずです: %+v %v", pol.InputSafety, err)
	}
}

type stubGuard struct{}

func (stubGuard) Role() string { return semantic.RoleInputGuard }

func (stubGuard) Judge(_ context.Context, _ semantic.Input) (semantic.Output, error) {
	return semantic.Output{}, nil
}

// 環境変数の読み込み。
func TestFromEnv(t *testing.T) {
	t.Setenv(EnvEvaluatorKeys, "")
	if _, _, err := FromEnv(); err == nil {
		t.Fatal("審査用キーがないのに起動できます")
	}
	t.Setenv(EnvEvaluatorKeys, " key-a-0123456789abcdef0123456789abcdef ,\n key-b-0123456789abcdef0123456789abcdef ")
	t.Setenv(EnvApproverKeys, "approver-0123456789abcdef0123456789abcdef")
	for _, k := range []string{EnvListenAddr, EnvPolicyPath, EnvDBPath, EnvRateLimitRPS, EnvRetentionDays, EnvLLMTimeoutMS, EnvLLMSlots, EnvGuardLLMSlots, EnvLLMURL, EnvGuardLLMURL, EnvLLMKey, EnvSlackWebhookURL} {
		t.Setenv(k, "")
	}
	c, warnings, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 || len(c.EvaluatorKeys) != 2 || c.EvaluatorKeys[1] != "key-b-0123456789abcdef0123456789abcdef" ||
		len(c.ApproverKeys) != 1 || c.ListenAddr != ":8080" || c.PolicyPath != "/app/guard_policy.yaml" || c.DBPath != "/data/kekkai.db" ||
		c.RateLimitRPS != 50 || c.RetentionDays != 90 || c.LLMTimeout != 500*time.Millisecond || c.LLMSlots != 2 || c.GuardLLMSlots != 1 ||
		c.SemanticEnabled() || c.GuardEnabled() {
		t.Errorf("既定値が違います: %+v %v", c, warnings)
	}
	t.Setenv(EnvEvaluatorKeys, "short")
	if _, warnings, err = FromEnv(); err != nil || len(warnings) != 1 {
		t.Errorf("短いキーに警告が出ません: %v %v", warnings, err)
	}
	t.Setenv(EnvEvaluatorKeys, "key-a-0123456789abcdef0123456789abcdef,key-b-0123456789abcdef0123456789abcdef")
	t.Setenv(EnvRateLimitRPS, "0")
	if _, _, err = FromEnv(); err == nil {
		t.Error("レート制限に 0 を指定できます")
	}
	t.Setenv(EnvRateLimitRPS, "10")
	t.Setenv(EnvLLMTimeoutMS, "x")
	if _, _, err = FromEnv(); err == nil {
		t.Error("タイムアウトに数値以外を指定できます")
	}
	t.Setenv(EnvLLMTimeoutMS, "1000")
	t.Setenv(EnvLLMURL, "http://llm:8080")
	t.Setenv(EnvApproverKeys, "a b")
	if _, _, err = FromEnv(); err == nil {
		t.Error("空白を含むキーを読めます")
	}
	t.Setenv(EnvApproverKeys, "")
	c, _, err = FromEnv()
	if err != nil || !c.SemanticEnabled() || c.GuardEnabled() || c.LLMTimeout != time.Second || len(c.ApproverKeys) != 0 {
		t.Errorf("設定が違います: %+v %v", c, err)
	}
}
