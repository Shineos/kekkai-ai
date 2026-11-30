package hitl

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/GuangxiZheng/kekkai-ai/internal/engine"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/model"
	"github.com/GuangxiZheng/kekkai-ai/internal/rules/tools"
)

// 要約の長さの上限（文字数）。
const (
	summaryMaxRunes    = 500
	summaryFieldRunes  = 200 // 本文やSQLの冒頭
	summaryTextRunes   = 200 // user_input と llm_text の冒頭
	summaryAmountRunes = 64
	summaryMaxLeaves   = 8
)

// summary は、承認者が内容を判断するための要約を作る。
// 検出した個人情報はマスクする。ただし承認の判断に必要なもの（宛先のアドレス、金額）はマスクしない。
func (s *Service) summary(pol *model.Policy, it *model.Item) string {
	if it.Kind != model.KindToolCall {
		return engine.Truncate(s.mask(it.Text), summaryTextRunes)
	}
	cfg := pol.Tools[it.Tool]
	parts := []string{"ツール: " + it.Tool}
	if cfg.Type == "send_email" {
		if to := tools.Recipients(it.Call.Args, cfg.RecipientFields); len(to) > 0 {
			for i := range to {
				to[i] = engine.Truncate(strings.TrimSpace(to[i]), summaryFieldRunes)
			}
			parts = append(parts, "宛先: "+strings.Join(to, ", "))
		} else {
			parts = append(parts, "宛先: （読み取れません）")
		}
	}
	skip := map[string]bool{}
	for _, f := range cfg.RecipientFields {
		skip["args."+f] = true
	}
	// 種別ごとの主なフィールドを先に置く。
	primary := ""
	switch cfg.Type {
	case "approve_payment":
		primary = "args." + cfg.AmountField
	case "execute_sql":
		primary = "args." + cfg.QueryField
	}
	leaves := scalarLeaves(it.Call.Args)
	if primary != "" {
		for _, l := range leaves {
			if l.path == primary {
				if cfg.Type == "approve_payment" {
					// 金額は承認の判断に必要なためマスクしない。
					parts = append(parts, l.path+": "+engine.Truncate(strings.TrimSpace(l.text), summaryAmountRunes))
				} else {
					parts = append(parts, l.path+": "+engine.Truncate(s.mask(l.text), summaryFieldRunes))
				}
				skip[l.path] = true
			}
		}
	}
	count := 0
	for _, l := range leaves {
		if skip[l.path] || count >= summaryMaxLeaves {
			continue
		}
		parts = append(parts, l.path+": "+engine.Truncate(s.mask(l.text), summaryFieldRunes))
		count++
	}
	return engine.Truncate(strings.Join(parts, " / "), summaryMaxRunes)
}

type leaf struct {
	path string
	text string
}

// scalarLeaves は、args の中の文字列・数値・真偽値の葉を、パス付きで取り出す。
// パスは args.to、args.attachments[0].content の形式。オブジェクトのキーは並べ替える。
func scalarLeaves(args map[string]any) []leaf {
	var out []leaf
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch x := v.(type) {
		case string:
			out = append(out, leaf{path, x})
		case json.Number:
			out = append(out, leaf{path, x.String()})
		case bool:
			out = append(out, leaf{path, strconv.FormatBool(x)})
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				walk(path+"."+k, x[k])
			}
		case []any:
			for i, e := range x {
				walk(fmt.Sprintf("%s[%d]", path, i), e)
			}
		}
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		walk("args."+k, args[k])
	}
	return out
}
