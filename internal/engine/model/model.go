// Package model は、判定エンジンとその周辺が共有する型を定める。
package model

import "strings"

// Decision は判定の深刻度を表す。値が大きいほど厳しい。
type Decision int

const (
	Allow  Decision = iota // ALLOW
	Review                 // HUMAN_REVIEW
	Block                  // BLOCK
)

func (d Decision) String() string {
	switch d {
	case Allow:
		return "ALLOW"
	case Review:
		return "HUMAN_REVIEW"
	case Block:
		return "BLOCK"
	}
	return "UNKNOWN"
}

// ParseDecision は文字列を判定に変換する。
func ParseDecision(s string) (Decision, bool) {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "ALLOW":
		return Allow, true
	case "HUMAN_REVIEW":
		return Review, true
	case "BLOCK":
		return Block, true
	}
	return Allow, false
}

// Action はルールが該当したときの処理。
type Action string

const (
	ActionAllow  Action = "allow"
	ActionLog    Action = "log"
	ActionReview Action = "review"
	ActionBlock  Action = "block"
)

// Valid は、アクションが定義済みの値かどうか。
func (a Action) Valid() bool {
	switch a {
	case ActionAllow, ActionLog, ActionReview, ActionBlock:
		return true
	}
	return false
}

// Enforcing は、判定に影響するアクション（review または block）かどうか。
func (a Action) Enforcing() bool { return a == ActionReview || a == ActionBlock }

// DecisionOf は、アクションから判定を求める。log と allow は第2戻り値が false。
func (a Action) DecisionOf() (Decision, bool) {
	switch a {
	case ActionReview:
		return Review, true
	case ActionBlock:
		return Block, true
	}
	return Allow, false
}

// Source は検出結果の出どころ。
type Source string

const (
	SourceDeterministic Source = "deterministic"
	SourceSemantic      Source = "semantic"
)

// 審査のタイミング。
const (
	PhasePreLLM  = "pre_llm"
	PhasePostLLM = "post_llm"
)

// 項目の種類。
const (
	KindUserInput = "user_input"
	KindLLMText   = "llm_text"
	KindToolCall  = "tool_call"
)

// 検査の対象フィールド（scope に使う名前）。
const (
	FieldUserInput = "user_input"
	FieldLLMText   = "llm_output.text"
	FieldToolArgs  = "tool_call.args"
)

// Evidence は検出結果の補足情報。審査対象の原文は入れない。
type Evidence map[string]any

// Finding は1件の検出結果。
type Finding struct {
	RuleID      string
	Decision    Decision
	Source      Source
	Evidence    Evidence
	Description string // 既定の検出内容、またはポリシーで上書きした文
}

// ToolCall は正規化済みのツール呼び出し。
type ToolCall struct {
	ID   string
	Name string
	Args map[string]any
}

// Context は呼び出し元が渡す実行者の情報。
type Context struct {
	UserID    string
	TenantID  string
	SessionID string
	Roles     []string
}

// Request は1回の審査リクエスト。
type Request struct {
	Phase     string
	UserInput string
	LLMText   string
	ToolCalls []ToolCall
	Context   Context
}

// ArgString はツール呼び出しの引数の中の、検査対象になる文字列。
type ArgString struct {
	Path string // "args.to" など
	Text string // 正規化済み
}

// Item は判定の単位（user_input、llm_text、tool_call）。
type Item struct {
	Index      int
	Kind       string
	ToolCallID string
	Tool       string
	Text       string      // 項目の正規化済みテキスト（user_input と llm_text）
	Args       []ArgString // tool_call の検査対象
	Call       *ToolCall
	Findings   []Finding
	Observed   []string
}

// Decision は、項目に付いた検出結果のうち最も厳しい判定を返す。
func (it *Item) Decision() Decision {
	var d Decision
	for _, f := range it.Findings {
		if f.Decision > d {
			d = f.Decision
		}
	}
	return d
}

// Reason は、判定の根拠になったルールと、ポリシーに定義した理由文。
// JSON の形（rule、reason）は API の reasons と同じで、承認レコードの reasons_json にもこの形で保存する。
type Reason struct {
	Rule string `json:"rule"`
	Text string `json:"reason"`
}

// RetryTask は、意味判定に失敗してフォールバックになった判定を、応答のあとにもう一度試すための材料。
// 試した結果は承認レコードに追記され、承認待ちの判定自体は変えない。
type RetryTask struct {
	Item   int    // 項目の位置（Result.Items の添字）
	Index  int    // API の項目の index（承認レコードの review_items のキー）
	Kind   string // 項目の種類（review_items のキー）
	Role   string // 判定アダプタの役割
	Guard  bool   // 入力の安全性の判定かどうか（偽なら業務ルールの判定）
	RuleID string
	Desc   string
	Action Action // 業務ルールのアクション（Guard が偽のときだけ使う）
	Prompt string // 業務ルールの判定基準
	Text   string // 判定対象の文章（正規化済み）
}

// Result は1回の審査の結果。
type Result struct {
	Items    []Item
	Retry    []RetryTask // 意味判定に失敗して承認待ちになった項目の、やり直しの材料
	Degraded bool
	StageMS  map[string]float64
}

// Decision は、全項目のうち最も厳しい判定を返す。
func (r *Result) Decision() Decision {
	var d Decision
	for i := range r.Items {
		if x := r.Items[i].Decision(); x > d {
			d = x
		}
	}
	return d
}
