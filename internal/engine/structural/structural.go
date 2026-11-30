// Package structural は、ツール呼び出しの構造検査のインターフェースを提供する。
package structural

import "github.com/GuangxiZheng/kekkai-ai/internal/engine/model"

// Emitter は、検査が該当したことを通知するための関数。
// action には、その検査にポリシーが指定したアクションを渡す。
type Emitter func(ruleID string, action model.Action, evidence model.Evidence)

// Check は検査の種類（send_email など）の実装。
type Check interface {
	// Type は検査の種類の名前を返す。ツール設定の type と対応する。
	Type() string
	// Apply はツール呼び出し1件を検査し、該当した分だけ emit を呼ぶ。
	Apply(call model.ToolCall, cfg model.ToolConfig, ctx model.Context, emit Emitter)
}
