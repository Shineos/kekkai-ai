// Package semantic は、意味判定のインターフェースを提供する。
package semantic

import (
	"context"
	"errors"
)

// ErrParse は、推論サーバーの出力を解析できなかったときのエラー。
var ErrParse = errors.New("semantic: 推論結果を解析できませんでした")

// 判定アダプタの役割。
const (
	RoleRuleJudge  = "rule_judge"  // 業務ルールの判定
	RoleInputGuard = "input_guard" // 入力の安全性の判定
)

// Input は判定アダプタへの入力。
type Input struct {
	Text   string // 正規化済みの判定対象
	Prompt string // 業務ルールの判定基準（rule_judge だけ使う）
}

// Output は判定アダプタからの出力。ラベルと確信度だけを持ち、生成した文章は含めない。
type Output struct {
	Hit        bool    // 基準に該当したか
	Confidence float64 // 確信度（0〜1）
	Uncertain  bool    // 「判断できない」と判定されたか
	// Controversial は、入力の安全性の判定で「判定が分かれる」と判定されたか。
	Controversial bool
	Categories    []string // 入力の安全性の判定で検出されたカテゴリ
}

// Judge は判定アダプタ。失敗したときは error を返し、判定を下げる結果は返さない。
type Judge interface {
	Role() string
	Judge(ctx context.Context, in Input) (Output, error)
}
