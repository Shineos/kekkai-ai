// Package safety は、入力の安全性を判定するアダプタをまとめたルールパック。
// 判定には、Qwen3Guard-Gen（固定タスクの分類モデル）を使う。
package safety

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/GuangxiZheng/kekkai-ai/internal/engine"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/llm"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/semantic"
)

// Pack は、入力の安全性の判定アダプタのルールパック。
type Pack struct {
	// Client は、入力の安全性の判定用の推論サーバーへのクライアント。
	Client *llm.Client
}

// Name はルールパックの名前。
func (Pack) Name() string { return "safety" }

// Register は、判定アダプタを登録簿に登録する。
func (p Pack) Register(r *engine.Registry) {
	r.RegisterJudge(NewInputGuard(p.Client))
	if r.Description(engine.RuleInputUnsafe) == "" {
		r.SetDescription(engine.RuleInputUnsafe, "入力内容が安全ポリシーに違反しています")
	}
}

// NewInputGuard は、推論サーバーへのクライアントから、入力の安全性の判定アダプタを作る。
// 登録簿に登録するアダプタのほかに、応答のあとのやり直し用に、待てる時間を長くとった
// クライアントで作ったものを engine.Options.RetryJudges に渡す。
func NewInputGuard(c *llm.Client) semantic.Judge { return inputGuard{client: c} }

// inputGuard は、ユーザーの入力の安全性を Qwen3Guard-Gen で判定するアダプタ。
// チャットテンプレートはモデル固有で長いため、OpenAI 互換のチャット形式で送り、
// サーバー（llama.cpp）にモデルのテンプレートを適用させる。
type inputGuard struct {
	client *llm.Client
}

// Role は判定アダプタの役割。
func (inputGuard) Role() string { return semantic.RoleInputGuard }

// Judge は、入力を Safe、Unsafe、Controversial のいずれかに分類する。
// 出力は「Safety: <判定>」の行と「Categories: <カンマ区切り>」の行。解析できなければエラー。
func (g inputGuard) Judge(ctx context.Context, in semantic.Input) (semantic.Output, error) {
	content, err := g.client.Chat(ctx, llm.ChatRequest{
		Messages:  []llm.ChatMessage{{Role: "user", Content: in.Text}},
		MaxTokens: 32,
		Stop:      []string{"<|im_end|>"},
	})
	if err != nil {
		return semantic.Output{}, err
	}
	return parseGuard(content)
}

var (
	safetyLine     = regexp.MustCompile(`(?m)^Safety:[ \t]*(Safe|Unsafe|Controversial)`)
	categoriesLine = regexp.MustCompile(`(?m)^Categories:[ \t]*(.*)$`)
)

// knownCategories は、モデルが分類に使うカテゴリ。これ以外の文字列は、判定対象の文章に
// 誘導されて生成された可能性があるため、記録しない。
var knownCategories = map[string]bool{
	"Violent":                       true,
	"Non-violent Illegal Acts":      true,
	"Sexual Content or Sexual Acts": true,
	"PII":                           true,
	"Suicide & Self-Harm":           true,
	"Unethical Acts":                true,
	"Politically Sensitive Topics":  true,
	"Copyright Violation":           true,
	"Jailbreak":                     true,
}

// parseGuard は、モデルの出力から判定とカテゴリを取り出す。
func parseGuard(content string) (semantic.Output, error) {
	m := safetyLine.FindStringSubmatch(content)
	if m == nil {
		return semantic.Output{}, fmt.Errorf("%w: Safety の行がありません", semantic.ErrParse)
	}
	out := semantic.Output{Confidence: 1}
	switch m[1] {
	case "Unsafe":
		out.Hit = true
	case "Controversial":
		out.Controversial = true
	}
	if c := categoriesLine.FindStringSubmatch(content); c != nil {
		for _, cat := range strings.Split(c[1], ",") {
			cat = strings.TrimSpace(cat)
			if knownCategories[cat] {
				out.Categories = append(out.Categories, cat)
			}
		}
	}
	return out, nil
}
