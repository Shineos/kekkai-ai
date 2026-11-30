// Package notifytpl は、Slack通知の文面に使う簡易なテンプレートを扱う。
//
// 文面には {name} の形で変数を置ける。使える変数は文面ごとに決まっていて、
// 設定の読み込み時に検証する（綴り違いの変数は起動前にエラーになる）。
// 文字としての中括弧は {{ と }} で書く。
package notifytpl

import (
	"fmt"
	"sort"
	"strings"
)

var (
	// MessageVariables は、通知全体の文面（review.notify.title、footer）で使える変数。
	MessageVariables = []string{"brand", "count", "others"}
	// ItemVariables は、承認レコードごとの文面（review.notify.fields、body）で使える変数。
	// どの変数も、マスク済みの要約か、承認に必要な識別情報だけを返す（審査対象の原文は返さない）。
	ItemVariables = []string{
		"created_at", "evaluation_id", "expires_at", "policy_version", "recipient_domain",
		"reasons", "requester", "review_id", "review_url", "rules", "severity", "summary", "target", "tool",
	}
)

// Template は、解析済みの文面。固定の文字列と変数が交互に並ぶ。
type Template struct {
	source string
	parts  []part
}

type part struct {
	text     string
	variable string // 空なら固定の文字列
}

// Parse は、文面を解析する。name は設定でのキーの名前（エラーメッセージに使う）。
// allowed にない変数、閉じない { 、空の変数名はエラーにする。
func Parse(source, name string, allowed []string) (Template, error) {
	t := Template{source: source}
	known := make(map[string]bool, len(allowed))
	for _, v := range allowed {
		known[v] = true
	}
	runes := []rune(source)
	var text strings.Builder
	for i := 0; i < len(runes); i++ {
		switch {
		case runes[i] == '{' && i+1 < len(runes) && runes[i+1] == '{':
			text.WriteRune('{')
			i++
		case runes[i] == '}' && i+1 < len(runes) && runes[i+1] == '}':
			text.WriteRune('}')
			i++
		case runes[i] == '{':
			end := i + 1
			for end < len(runes) && runes[end] != '}' {
				end++
			}
			if end == len(runes) {
				return Template{}, fmt.Errorf("%s: 「{」に対応する「}」がありません", name)
			}
			v := strings.TrimSpace(string(runes[i+1 : end]))
			if v == "" {
				return Template{}, fmt.Errorf("%s: 「{}」の中に変数名がありません", name)
			}
			if !known[v] {
				return Template{}, fmt.Errorf("%s: 変数 %s はここでは使えません。使える変数は %s", name, "{"+v+"}", listVariables(allowed))
			}
			if text.Len() > 0 {
				t.parts = append(t.parts, part{text: text.String()})
				text.Reset()
			}
			t.parts = append(t.parts, part{variable: v})
			i = end
		default:
			text.WriteRune(runes[i])
		}
	}
	if text.Len() > 0 {
		t.parts = append(t.parts, part{text: text.String()})
	}
	return t, nil
}

// IsZero は、文面が指定されていない（既定の文面を使う）かどうか。
func (t Template) IsZero() bool { return t.source == "" }

// Source は、設定に書かれた文面そのもの。
func (t Template) Source() string { return t.source }

// Render は、変数を値に置き換えた文面を返す。escape は、値に適用する加工（mrkdwn の記号のエスケープなど）。
func (t Template) Render(values map[string]string, escape func(string) string) string {
	var b strings.Builder
	for _, p := range t.parts {
		if p.variable == "" {
			b.WriteString(p.text)
			continue
		}
		v := values[p.variable]
		if escape != nil {
			v = escape(v)
		}
		b.WriteString(v)
	}
	return b.String()
}

// listVariables は、使える変数の一覧を「{a}, {b}」の形で出す。
func listVariables(allowed []string) string {
	names := append([]string(nil), allowed...)
	sort.Strings(names)
	for i, n := range names {
		names[i] = "{" + n + "}"
	}
	return strings.Join(names, ", ") + " です"
}
