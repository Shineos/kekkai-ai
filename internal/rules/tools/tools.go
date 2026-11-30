// Package tools は、ツール呼び出しの検査の種類（宛先ドメイン、金額上限、読み取り専用）をまとめたルールパック。
package tools

import (
	"net/mail"
	"regexp"
	"strings"

	"github.com/GuangxiZheng/kekkai-ai/internal/engine"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/model"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/pattern"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/structural"
)

// ルールID。
const (
	RuleExternalRecipient = "tool.external_recipient"
	RuleAmountLimitExceed = "tool.amount_limit_exceeded"
	RuleSQLNotReadonly    = "tool.sql_not_readonly"
)

// Pack は、ツール呼び出しの検査の種類のルールパック。
type Pack struct{}

// Name はルールパックの名前。
func (Pack) Name() string { return "tools" }

// Register は、検査の種類と既定の検出内容を登録簿に登録する。
func (Pack) Register(r *engine.Registry) {
	r.RegisterCheck(sendEmail{})
	r.RegisterCheck(approvePayment{})
	r.RegisterCheck(executeSQL{})
	r.SetDescription(RuleExternalRecipient, "社外ドメイン宛ての送信です")
	r.SetDescription(RuleAmountLimitExceed, "設定された金額上限を超える操作です")
	r.SetDescription(RuleSQLNotReadonly, "読み取り以外のSQLを含む操作です")
}

// sendEmail は、宛先のドメインが許可リストに含まれるかを検査する。
type sendEmail struct{}

func (sendEmail) Type() string { return "send_email" }

func (sendEmail) Apply(call model.ToolCall, cfg model.ToolConfig, _ model.Context, emit structural.Emitter) {
	fields := cfg.RecipientFields
	if len(fields) == 0 {
		fields = []string{"to", "cc", "bcc"}
	}
	allowed := make([]string, 0, len(cfg.AllowedDomains))
	for _, d := range cfg.AllowedDomains {
		// ポリシーの読み込み時に正規化済みだが、検査側でもう一度正規化する（結果は同じになる）。
		if n, ok := structural.NormalizeDomain(d); ok {
			allowed = append(allowed, n)
		}
	}

	fieldPath := func(f string) string { return "args." + f }
	reported := map[string]bool{}
	violated := false
	total := 0
	for _, f := range fields {
		v, ok := structural.Lookup(call.Args, f)
		if !ok {
			continue
		}
		addrs, readable := recipients(v)
		if !readable {
			violated = report(emit, reported, cfg.OnExternal, model.Evidence{"field": fieldPath(f), "unreadable": true}) || violated
			continue
		}
		for _, a := range addrs {
			total++
			d, ok := domainOf(a)
			if ok && domainAllowed(d, allowed) {
				continue
			}
			ev := model.Evidence{"field": fieldPath(f)}
			if ok {
				ev["recipient_domain"] = d
			} else {
				ev["unreadable"] = true
			}
			violated = report(emit, reported, cfg.OnExternal, ev) || violated
		}
	}
	// 宛先が1つもないときも、検証できないため該当とする。
	// cc や bcc が省略されているだけなら、ここに来ない（読み取れた宛先がある）。
	if total == 0 && !violated {
		report(emit, reported, cfg.OnExternal, model.Evidence{"field": fieldPath(fields[0]), "empty": true})
	}
}

// report は、同じ内容の検出結果を2回以上通知しないようにして emit を呼ぶ。通知したかどうかを返す。
func report(emit structural.Emitter, seen map[string]bool, action model.Action, ev model.Evidence) bool {
	key := ""
	for _, k := range []string{"field", "recipient_domain", "unreadable", "empty"} {
		if v, ok := ev[k]; ok {
			key += k + "=" + toString(v) + "\x00"
		}
	}
	if seen[key] {
		return false
	}
	seen[key] = true
	emit(RuleExternalRecipient, action, ev)
	return true
}

func toString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// Recipients は、宛先のフィールドから、読み取れた宛先のアドレスを取り出す。
// 承認レコードの要約と通知の文面に使う。読み取れない値は無視する（検査は sendEmail が別に行う）。
func Recipients(args map[string]any, fields []string) []string {
	if len(fields) == 0 {
		fields = []string{"to", "cc", "bcc"}
	}
	var out []string
	for _, f := range fields {
		v, ok := structural.Lookup(args, f)
		if !ok {
			continue
		}
		if addrs, readable := recipients(v); readable {
			out = append(out, addrs...)
		}
	}
	return out
}

// recipients は、宛先のフィールドの値を読み取る。
// 値は文字列、文字列の配列、{"email": "..."} 形式のオブジェクト、その配列のどれでもよい。
// カンマ・セミコロン区切りの文字列は分割する。読み取れないときは false。
func recipients(v any) ([]string, bool) {
	switch x := v.(type) {
	case string:
		if strings.TrimSpace(x) == "" {
			return nil, false
		}
		return splitAddresses(x)
	case []any:
		var out []string
		for _, e := range x {
			switch item := e.(type) {
			case string:
				addrs, ok := splitAddresses(item)
				if !ok {
					return nil, false
				}
				out = append(out, addrs...)
			case map[string]any:
				s, ok := item["email"].(string)
				if !ok {
					return nil, false
				}
				addrs, ok := splitAddresses(s)
				if !ok {
					return nil, false
				}
				out = append(out, addrs...)
			default:
				return nil, false
			}
		}
		return out, true
	case map[string]any:
		s, ok := x["email"].(string)
		if !ok {
			return nil, false
		}
		return splitAddresses(s)
	}
	return nil, false
}

// splitAddresses は、カンマ・セミコロン区切りの文字列を、解析できたアドレスに分ける。
// 1つでも解析できない部分があれば false。
func splitAddresses(s string) ([]string, bool) {
	s = strings.TrimSpace(pattern.Normalize(s))
	if s == "" {
		return nil, true
	}
	if list, err := mail.ParseAddressList(s); err == nil && len(list) > 0 {
		out := make([]string, 0, len(list))
		for _, a := range list {
			out = append(out, a.Address)
		}
		return out, true
	}
	// 末尾にドットを含む表示名付きのアドレスは、一括では解析できないため、1件ずつ解析する。
	var out []string
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == '\n' }) {
		a, ok := parseAddress(strings.TrimSpace(part))
		if !ok {
			return nil, false
		}
		out = append(out, a)
	}
	return out, len(out) > 0
}

// parseAddress は、宛先1件を RFC 5322 のアドレスとして解析する。
// ドメインの末尾にルートのドットが付いた形式（user@example.co.jp.）は、そのままだと解析できないため、
// ドットを除いて解析する。表示名付きの「田中 <user@example.co.jp.>」でも同じように除く。
func parseAddress(s string) (string, bool) {
	if a, err := mail.ParseAddress(s); err == nil {
		return a.Address, true
	}
	trimmed := s
	switch {
	case strings.HasSuffix(trimmed, ".>"):
		trimmed = trimmed[:len(trimmed)-2] + ">"
	case strings.HasSuffix(trimmed, "."):
		trimmed = trimmed[:len(trimmed)-1]
	default:
		return "", false
	}
	if a, err := mail.ParseAddress(trimmed); err == nil {
		return a.Address, true
	}
	return "", false
}

// domainOf は、メールアドレスから正規化したドメイン部を取り出す。
// ドメイン部がないもの、IPアドレスのドメイン、ドメインとして解釈できないものは false。
func domainOf(addr string) (string, bool) {
	at := strings.LastIndex(addr, "@")
	if at <= 0 || at == len(addr)-1 {
		return "", false
	}
	dom := addr[at+1:]
	if dom[0] == '[' {
		return "", false
	}
	return structural.NormalizeDomain(dom)
}

func domainAllowed(domain string, allowed []string) bool {
	for _, a := range allowed {
		if a != "" && (domain == a || strings.HasSuffix(domain, "."+a)) {
			return true
		}
	}
	return false
}

// approvePayment は、金額が上限を超えていないかを検査する。
type approvePayment struct{}

func (approvePayment) Type() string { return "approve_payment" }

func (approvePayment) Apply(call model.ToolCall, cfg model.ToolConfig, _ model.Context, emit structural.Emitter) {
	if cfg.MaxAmount == nil {
		return
	}
	field := cfg.AmountField
	if field == "" {
		field = "amount"
	}
	v, _ := structural.Lookup(call.Args, field)
	amount, ok := structural.ParseAmount(v)
	// 値が存在しない、負の値、解釈できないものは、上限を超えたものとして扱う。
	if ok && amount >= 0 && amount <= *cfg.MaxAmount {
		return
	}
	emit(RuleAmountLimitExceed, cfg.OnExceed, model.Evidence{"field": "args." + field, "limit": *cfg.MaxAmount})
}

// executeSQL は、SQLが単一の SELECT 文かどうかを検査する。
type executeSQL struct{}

func (executeSQL) Type() string { return "execute_sql" }

func (executeSQL) Apply(call model.ToolCall, cfg model.ToolConfig, _ model.Context, emit structural.Emitter) {
	if !cfg.ReadonlyOnly {
		return
	}
	field := cfg.QueryField
	if field == "" {
		field = "sql"
	}
	v, _ := structural.Lookup(call.Args, field)
	query, ok := v.(string)
	if !ok || !readonlySelect(pattern.Normalize(query)) {
		emit(RuleSQLNotReadonly, cfg.OnViolation, model.Evidence{"field": "args." + field})
	}
}

// 読み取り以外の操作や、状態を変える呼び出し、時間のかかる関数につながるトークン列。
// トークンは単語単位で比べる（pg_sleep と pg_sleep_for は別のトークン）。
var deniedTokens = [][]string{
	{"into"},
	{"for", "update"},
	{"for", "share"},
	{"for", "key", "share"},
	{"for", "no", "key", "update"},
	{"lock", "in", "share", "mode"},
	// サーバーのファイルの読み書き。
	{"load_file"},
	{"outfile"},
	{"dumpfile"},
	{"lo_import"},
	{"lo_export"},
	{"pg_read_file"},
	{"pg_read_binary_file"},
	{"pg_ls_dir"},
	{"pg_stat_file"},
	// 待ち時間（サービス妨げにつながる）。
	{"sleep"},
	{"pg_sleep"},
	{"pg_sleep_for"},
	{"pg_sleep_until"},
	{"benchmark"},
	// ロックと状態の変更。
	{"get_lock"},
	{"pg_advisory_lock"},
	{"nextval"},
	{"setval"},
	{"pg_terminate_backend"},
	{"pg_cancel_backend"},
	// ほかのサーバーへの接続と実行。
	{"dblink"},
	{"dblink_exec"},
}

var sqlTokens = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*|[0-9]+|[ \t\n]+|[^ \t\n]`)

// readonlySelect は、クエリが単一の SELECT 文かどうかをヒューリスティックで判定する。
// 文字列リテラルの中の記号で誤検出する可能性があるが、安全側に倒す。
func readonlySelect(q string) bool {
	if q == "" || strings.ContainsAny(q, ";") || strings.Contains(q, "--") || strings.Contains(q, "/*") || strings.Contains(q, "#") {
		return false
	}
	// 単語（識別子と記号）を並べる。空白は読み飛ばす。
	var words []string
	for _, tok := range sqlTokens.FindAllString(q, -1) {
		if tok[0] == ' ' || tok[0] == '\t' || tok[0] == '\n' {
			continue
		}
		words = append(words, strings.ToLower(tok))
	}
	if len(words) == 0 || words[0] != "select" {
		return false
	}
	for i := range words {
		for _, seq := range deniedTokens {
			if i+len(seq) <= len(words) && equalSeq(words[i:i+len(seq)], seq) {
				return false
			}
		}
	}
	return true
}

func equalSeq(a, b []string) bool {
	for i := range b {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
