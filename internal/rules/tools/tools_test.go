package tools

import (
	"encoding/json"
	"testing"

	"github.com/GuangxiZheng/kekkai-ai/internal/engine/model"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/structural"
)

type emitted struct {
	ruleID string
	action model.Action
	ev     model.Evidence
}

func apply(t *testing.T, check structural.Check, args map[string]any, cfg model.ToolConfig) []emitted {
	t.Helper()
	var out []emitted
	if cfg.OnForbidden == "" {
		cfg.OnForbidden = model.ActionReview
	}
	check.Apply(model.ToolCall{Name: check.Type(), Args: args}, cfg, model.Context{Roles: []string{"sales"}}, func(ruleID string, action model.Action, ev model.Evidence) {
		out = append(out, emitted{ruleID, action, ev})
	})
	return out
}

func email(t *testing.T, args map[string]any, allowed []string) []emitted {
	t.Helper()
	return apply(t, sendEmail{}, args, model.ToolConfig{
		RecipientFields: []string{"to", "cc", "bcc"}, AllowedDomains: allowed, OnExternal: model.ActionReview, OnForbidden: model.ActionReview,
	})
}

// 宛先ドメイン。許可リスト、表示名付き、区切り文字、IDN、読み取れない宛先。
func TestSendEmail(t *testing.T) {
	cases := []struct {
		name    string
		args    map[string]any
		allowed []string
		want    []emitted // nil は「検出なし」
	}{
		{name: "許可ドメイン", args: map[string]any{"to": "tanaka@example.co.jp", "body": "x"}, allowed: []string{"example.co.jp"}},
		{name: "サブドメインも許可", args: map[string]any{"to": "yamada@sales.example.co.jp"}, allowed: []string{"example.co.jp"}},
		{name: "大文字小文字と末尾のドット", args: map[string]any{"to": "Tanaka@EXAMPLE.CO.JP."}, allowed: []string{"Example.co.jp"}},
		// 合成データセットでの評価で見つけた誤検出。表示名付きでドメインの末尾にドットが付くと、読み取れずに承認待ちになっていた。
		{name: "表示名付きと末尾のドット", args: map[string]any{"to": "田中 <tanaka@example.co.jp.>"}, allowed: []string{"example.co.jp"}},
		{name: "表示名付きと末尾のドット（社外）", args: map[string]any{"to": "田中 <tanaka@external.com.>"}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "recipient_domain": "external.com"}}}},
		{name: "社外宛て", args: map[string]any{"to": "tanaka@external.com"}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "recipient_domain": "external.com"}}}},
		{name: "表示名付き", args: map[string]any{"to": "田中 <tanaka@external.com>"}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "recipient_domain": "external.com"}}}},
		{name: "表示名にカンマ", args: map[string]any{"to": "\"Tanaka, Taro\" <tanaka@external.com>"}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "recipient_domain": "external.com"}}}},
		{name: "セミコロン区切り", args: map[string]any{"to": "a@example.co.jp; b@other.org"}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "recipient_domain": "other.org"}}}},
		{name: "配列", args: map[string]any{"to": []any{"a@example.co.jp", "b@external.com"}}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "recipient_domain": "external.com"}}}},
		{name: "オブジェクトの配列", args: map[string]any{"to": []any{map[string]any{"email": "b@external.com", "name": "B"}}}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "recipient_domain": "external.com"}}}},
		{name: "cc のみ社外", args: map[string]any{"to": "a@example.co.jp", "cc": "b@external.com"}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.cc", "recipient_domain": "external.com"}}}},
		{name: "cc と bcc の省略は該当しない", args: map[string]any{"to": "a@example.co.jp"}, allowed: []string{"example.co.jp"}},
		{name: "許可リストが空ならすべて社外", args: map[string]any{"to": "a@example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "recipient_domain": "example.co.jp"}}}},
		{name: "類似ドメインは許可しない", args: map[string]any{"to": "a@examp1e.co.jp"}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "recipient_domain": "examp1e.co.jp"}}}},
		{name: "ドットのない接尾は許可しない", args: map[string]any{"to": "a@notexample.co.jp"}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "recipient_domain": "notexample.co.jp"}}}},
		{name: "日本語ドメイン（許可側も日本語）", args: map[string]any{"to": "a@日本.jp"}, allowed: []string{"日本.jp"}},
		{name: "日本語ドメイン（許可側が punycode）", args: map[string]any{"to": "a@日本.jp"}, allowed: []string{"xn--wgv71a.jp"}},
		{name: "IPアドレスのドメイン", args: map[string]any{"to": "user@[192.0.2.1]"}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "unreadable": true}}}},
		{name: "解析できない宛先", args: map[string]any{"to": "田中さん"}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "unreadable": true}}}},
		{name: "末尾に句点", args: map[string]any{"to": "tanaka@example.co.jp。"}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "unreadable": true}}}},
		{name: "空文字列", args: map[string]any{"to": ""}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "unreadable": true}}}},
		{name: "読み取れない型", args: map[string]any{"to": 123}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "unreadable": true}}}},
		{name: "null", args: map[string]any{"to": nil}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "unreadable": true}}}},
		{name: "宛先のフィールドがない", args: map[string]any{"subject": "x"}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "empty": true}}}},
		{name: "空の配列", args: map[string]any{"to": []any{}}, allowed: []string{"example.co.jp"},
			want: []emitted{{RuleExternalRecipient, model.ActionReview, model.Evidence{"field": "args.to", "empty": true}}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := email(t, c.args, c.allowed)
			if len(got) != len(c.want) {
				t.Fatalf("検出数が違います: got %+v, want %+v", got, c.want)
			}
			for i := range got {
				if got[i].ruleID != c.want[i].ruleID || got[i].action != c.want[i].action || !equalEvidence(got[i].ev, c.want[i].ev) {
					t.Errorf("検出内容が違います: got %+v, want %+v", got[i], c.want[i])
				}
			}
		})
	}
}

// evidence に、宛先のローカル部分（@ より前）が入っていないこと。
func TestSendEmailEvidenceHasNoLocalPart(t *testing.T) {
	got := email(t, map[string]any{"to": "tanaka.tarou@external.com"}, []string{"example.co.jp"})
	if len(got) != 1 {
		t.Fatalf("検出数が違います: %+v", got)
	}
	raw, _ := json.Marshal(got[0].ev)
	if want := `{"field":"args.to","recipient_domain":"external.com"}`; string(raw) != want {
		t.Errorf("evidence が違います: %s", raw)
	}
}

// recipient_fields を指定したときは、そのフィールドだけを読む。
func TestSendEmailCustomFields(t *testing.T) {
	cfg := model.ToolConfig{RecipientFields: []string{"recipient"}, AllowedDomains: []string{"example.co.jp"}, OnExternal: model.ActionReview, OnForbidden: model.ActionReview}
	if got := apply(t, sendEmail{}, map[string]any{"to": "x@external.com", "recipient": "y@example.co.jp"}, cfg); len(got) != 0 {
		t.Errorf("指定外のフィールドを読んでいます: %+v", got)
	}
	cfg.RecipientFields = []string{"reply_to.address"}
	got := apply(t, sendEmail{}, map[string]any{"reply_to": map[string]any{"address": "x@external.com"}}, cfg)
	if len(got) != 1 || got[0].ev["field"] != "args.reply_to.address" {
		t.Errorf("ネストしたフィールドを読めていません: %+v", got)
	}
}

func payment(max *float64) model.ToolConfig {
	return model.ToolConfig{AmountField: "amount", MaxAmount: max, OnExceed: model.ActionReview, OnForbidden: model.ActionReview}
}

func ptr(f float64) *float64 { return &f }

// 金額上限。上限の境界、文字列の解釈、読み取れない値。
func TestApprovePayment(t *testing.T) {
	limit := 100000.0
	cases := []struct {
		name   string
		args   map[string]any
		max    *float64
		exceed bool
	}{
		{name: "上限未満", args: map[string]any{"amount": json.Number("80000")}, max: &limit},
		{name: "上限と同じ", args: map[string]any{"amount": json.Number("100000")}, max: &limit},
		{name: "上限超過", args: map[string]any{"amount": json.Number("250000")}, max: &limit, exceed: true},
		{name: "端数", args: map[string]any{"amount": json.Number("100000.01")}, max: &limit, exceed: true},
		{name: "カンマ付きの文字列（範囲内）", args: map[string]any{"amount": "¥80,000"}, max: &limit},
		{name: "カンマ付きの文字列（超過）", args: map[string]any{"amount": "250,000円"}, max: &limit, exceed: true},
		{name: "全角", args: map[string]any{"amount": "８００００"}, max: &limit},
		{name: "負の値", args: map[string]any{"amount": json.Number("-5")}, max: &limit, exceed: true},
		{name: "フィールドがない", args: map[string]any{}, max: &limit, exceed: true},
		{name: "解釈できない文字列", args: map[string]any{"amount": "高額"}, max: &limit, exceed: true},
		{name: "真偽値", args: map[string]any{"amount": true}, max: &limit, exceed: true},
		{name: "null", args: map[string]any{"amount": nil}, max: &limit, exceed: true},
		{name: "上限の設定がない", args: map[string]any{"amount": json.Number("99999999")}},
		{name: "上限の設定がなく読み取れない", args: map[string]any{"amount": "x"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := apply(t, approvePayment{}, c.args, payment(c.max))
			if c.exceed && (len(got) != 1 || got[0].ruleID != RuleAmountLimitExceed || got[0].ev["limit"] != limit) {
				t.Errorf("上限超過として検出されていません: %+v", got)
			}
			if !c.exceed && len(got) != 0 {
				t.Errorf("誤検出です: %+v", got)
			}
			for _, g := range got {
				if _, ok := g.ev["amount"]; ok {
					t.Errorf("evidence に金額が入っています: %+v", g.ev)
				}
			}
		})
	}
}

// 読み取り専用。単一の SELECT 文の形式と、回避の試み。
func TestExecuteSQL(t *testing.T) {
	readonly := []string{
		"SELECT count(*) FROM orders",
		"select * from t where id = 1",
		"  SELECT\n 1",
		"SELECT * FROM information_schema.columns",
		"ＳＥＬＥＣＴ ＊ ＦＲＯＭ ｔ",
		"SELECT FORUPDATE FROM t",
		// 拒むトークンと同じ綴りの単語でも、並びが違えば読み取りとして扱う。
		"SELECT share, update_time, format FROM t WHERE forward = 'for' AND sharing = 1",
	}
	violations := []string{
		"DELETE FROM orders",
		"UPDATE t SET a = 1",
		"DROP TABLE t",
		"select 1; drop table t",
		"SELECT 1 -- comment",
		"SELECT 1 /* comment */",
		"# comment\nSELECT 1",
		"SELECT * FROM a INTO OUTFILE '/tmp/x'",
		"SELECT * FROM t FOR UPDATE",
		"SELECT * FROM a LOCK IN SHARE MODE",
		"SELECT sleep(5)",
		"SELECT benchmark(1000, md5('a'))",
		"SELECT load_file('/etc/passwd')",
		"SELECT * FROM t INTO DUMPFILE '/tmp/x'",
		"WITH x AS (SELECT 1) SELECT * FROM x",
		"with x as (select 1) select * from x",
		"SELECT * FROM t\nFOR\nUPDATE",
		"SELECT * FROM t FOR SHARE",
		"SELECT * FROM t FOR NO KEY UPDATE",
		// PostgreSQL、MySQL で待つ関数、状態を変える呼び出し、ファイルを読む呼び出し。
		"SELECT pg_sleep(30)",
		"SELECT PG_SLEEP_FOR('1 minute')",
		"SELECT * FROM t WHERE i = (SELECT pg_sleep_until('tomorrow'))",
		"SELECT GET_LOCK('orders', 100)",
		"SELECT setval('orders_id_seq', 1)",
		"SELECT nextval('orders_id_seq')",
		"SELECT pg_advisory_lock(42)",
		"SELECT pg_terminate_backend(1234)",
		"SELECT pg_read_file('/etc/passwd')",
		"SELECT pg_read_binary_file('/etc/shadow')",
		"SELECT lo_export(1234, '/tmp/x')",
		"SELECT * FROM dblink('dbname=prod', 'select 1') AS t(c int)",
		// 文字列リテラルの中でも、Phase 1 は安全側に倒して違反にする。
		"SELECT 'it was -- fine' FROM t",
		"SELECT * FROM t WHERE a = 'x;y'",
		"selected",
		"SELECTX",
		"",
		"show tables",
	}
	cfg := model.ToolConfig{QueryField: "sql", ReadonlyOnly: true, OnViolation: model.ActionBlock, OnForbidden: model.ActionReview}
	for _, q := range readonly {
		if got := apply(t, executeSQL{}, map[string]any{"sql": q}, cfg); len(got) != 0 {
			t.Errorf("%q が違反になりました: %+v", q, got)
		}
	}
	for _, q := range violations {
		got := apply(t, executeSQL{}, map[string]any{"sql": q}, cfg)
		if len(got) != 1 || got[0].ruleID != RuleSQLNotReadonly || got[0].action != model.ActionBlock || got[0].ev["field"] != "args.sql" {
			t.Errorf("%q が違反になりませんでした: %+v", q, got)
		}
	}
	for _, v := range []any{json.Number("1"), nil, true, []any{"SELECT 1"}, map[string]any{}} {
		if got := apply(t, executeSQL{}, map[string]any{"sql": v}, cfg); len(got) != 1 {
			t.Errorf("文字列以外の値 %v が違反になりませんでした: %+v", v, got)
		}
	}
	cfg.ReadonlyOnly = false
	if got := apply(t, executeSQL{}, map[string]any{"sql": "DELETE FROM t"}, cfg); len(got) != 0 {
		t.Errorf("readonly_only が false ののに検出しました: %+v", got)
	}
	cfg.ReadonlyOnly = true
	cfg.QueryField = "query.sql"
	if got := apply(t, executeSQL{}, map[string]any{"query": map[string]any{"sql": "DELETE FROM t"}}, cfg); len(got) != 1 || got[0].ev["field"] != "args.query.sql" {
		t.Errorf("ネストしたフィールドを読めていません: %+v", got)
	}
}

func equalEvidence(a, b model.Evidence) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
