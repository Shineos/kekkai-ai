package engine

import (
	"sort"
	"strings"
)

// Mask は、登録済みの全検出器で見つけた範囲を、検出項目ごとのプレースホルダーに置き換える。
// 承認レコードの要約と通知の文面に使う。ポリシーのアクションは見ない（log の検出項目も置き換える）。
// s は正規化済みのテキストであること。
func Mask(reg *Registry, s string) string {
	if s == "" {
		return s
	}
	type span struct {
		start, end int
		text       string
	}
	var spans []span
	for name, matches := range reg.DetectAll(s) {
		ph := reg.Placeholder(name)
		if ph == "" {
			continue
		}
		for _, m := range matches {
			spans = append(spans, span{m.Start, m.End, ph})
		}
	}
	if len(spans) == 0 {
		return s
	}
	// 早く始まるものを優先し、同じ位置から始まるものは長い方を優先する。重なる範囲は飛ばす。
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start < spans[j].start
		}
		return spans[i].end > spans[j].end
	})
	rs := []rune(s)
	var b strings.Builder
	cur := 0
	for _, sp := range spans {
		if sp.start < cur || sp.end > len(rs) {
			continue
		}
		b.WriteString(string(rs[cur:sp.start]))
		b.WriteString(sp.text)
		cur = sp.end
	}
	b.WriteString(string(rs[cur:]))
	return b.String()
}

// Truncate は、文章を上限の文字数に切り詰める。切り詰めたときは末尾に「…」を付ける。
func Truncate(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len([]rune(s)) <= max {
		return s
	}
	return string([]rune(s)[:max]) + "…"
}
