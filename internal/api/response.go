package api

import (
	"encoding/json"
	"math"
	"time"

	"github.com/GuangxiZheng/kekkai-ai/internal/engine/model"
	"github.com/GuangxiZheng/kekkai-ai/internal/hitl"
)

type reasonJSON struct {
	Rule   string `json:"rule"`
	Reason string `json:"reason"`
}

// itemJSON は、審査の応答に入る項目。
type itemJSON struct {
	Index        int              `json:"index"`
	Kind         string           `json:"kind"`
	ToolCallID   *string          `json:"tool_call_id,omitempty"`
	Tool         *string          `json:"tool,omitempty"`
	Decision     string           `json:"decision"`
	MatchedRules []string         `json:"matched_rules"`
	Observed     []string         `json:"observed"`
	Evidence     []map[string]any `json:"evidence"`
}

// evaluateJSON は、POST /v1/evaluate の応答。
type evaluateJSON struct {
	Decision      string       `json:"decision"`
	EvaluationID  string       `json:"evaluation_id"`
	PolicyVersion string       `json:"policy_version"`
	ReviewID      string       `json:"review_id,omitempty"`
	RequestHash   string       `json:"request_hash,omitempty"`
	Degraded      bool         `json:"degraded"`
	Items         []itemJSON   `json:"items"`
	Reasons       []reasonJSON `json:"reasons"`
	LatencyMS     float64      `json:"latency_ms"`
}

// reviewJSON は、承認レコードの照会と、承認・却下の応答。
type reviewJSON struct {
	ReviewID      string          `json:"review_id"`
	Status        string          `json:"status"`
	CreatedAt     string          `json:"created_at"`
	ExpiresAt     string          `json:"expires_at"`
	DecidedAt     *string         `json:"decided_at"`
	DecidedBy     *string         `json:"decided_by"`
	SeverityHint  *string         `json:"severity_hint"`
	EvaluationID  string          `json:"evaluation_id"`
	PolicyVersion string          `json:"policy_version"`
	RequestHash   string          `json:"request_hash"`
	Context       json.RawMessage `json:"context"`
	Items         []hitl.ItemView `json:"items,omitempty"`
	Reasons       []reasonJSON    `json:"reasons"`
}

// roundMS は、ミリ秒を小数第3位までに丸める。
func roundMS(ms float64) float64 { return math.Round(ms*1000) / 1000 }

func reasonJSONs(reasons []model.Reason) []reasonJSON {
	out := make([]reasonJSON, 0, len(reasons))
	for _, r := range reasons {
		out = append(out, reasonJSON{Rule: r.Rule, Reason: r.Text})
	}
	return out
}

// newEvaluateJSON は、判定の結果から応答を作る。review_id と request_hash は、承認待ちのときだけ設定する。
func newEvaluateJSON(evaluationID string, pol *model.Policy, res *model.Result, reasons []model.Reason, latencyMS float64) *evaluateJSON {
	out := &evaluateJSON{
		Decision:      res.Decision().String(),
		EvaluationID:  evaluationID,
		PolicyVersion: pol.Version(),
		Degraded:      res.Degraded,
		Items:         make([]itemJSON, 0, len(res.Items)),
		Reasons:       reasonJSONs(reasons),
		LatencyMS:     roundMS(latencyMS),
	}
	for _, it := range res.Items {
		item := itemJSON{
			Index:        it.Index,
			Kind:         it.Kind,
			Decision:     it.Decision().String(),
			MatchedRules: make([]string, 0, len(it.Findings)),
			Observed:     make([]string, 0, len(it.Observed)),
			Evidence:     make([]map[string]any, 0, len(it.Findings)),
		}
		if it.Kind == model.KindToolCall {
			// tool_call_id は、要求に tool_calls[].id があったときだけ出す（なければ省略する）。
			tool := it.Tool
			item.Tool = &tool
			if it.ToolCallID != "" {
				id := it.ToolCallID
				item.ToolCallID = &id
			}
		}
		for _, f := range it.Findings {
			item.MatchedRules = append(item.MatchedRules, f.RuleID)
			// 補足情報のある検出結果だけを evidence に入れる（ルールID は matched_rules が持つ）。
			if len(f.Evidence) > 0 {
				item.Evidence = append(item.Evidence, evidenceEntry(f))
			}
		}
		item.Observed = append(item.Observed, it.Observed...)
		out.Items = append(out.Items, item)
	}
	return out
}

// evidenceEntry は、検出結果の補足情報にルールIDを加えた、API の evidence の要素を作る。
func evidenceEntry(f model.Finding) map[string]any {
	ev := make(map[string]any, len(f.Evidence)+1)
	for k, v := range f.Evidence {
		ev[k] = v
	}
	ev["rule"] = f.RuleID
	return ev
}

// newReviewJSON は、承認レコードの照会の応答を作る。
func newReviewJSON(v *hitl.View) *reviewJSON {
	r := v.Review
	out := &reviewJSON{
		ReviewID:      r.ID,
		Status:        r.Status,
		CreatedAt:     r.CreatedAt.Format(timeFormat),
		ExpiresAt:     r.ExpiresAt.Format(timeFormat),
		EvaluationID:  r.EvaluationID,
		PolicyVersion: r.PolicyVersion,
		RequestHash:   r.RequestHash,
		Context:       v.Context,
		Items:         v.Items,
		Reasons:       reasonJSONs(v.Reasons),
	}
	if r.DecidedAt != nil {
		at := r.DecidedAt.Format(timeFormat)
		out.DecidedAt = &at
	}
	if r.DecidedAt != nil && r.DecidedBy != "" {
		by := r.DecidedBy
		out.DecidedBy = &by
	}
	if r.SeverityHint != "" {
		hint := r.SeverityHint
		out.SeverityHint = &hint
	}
	return out
}

// recordJSON は、監査ログに保存する、原文を含まない項目と理由の JSON。
func recordJSON(resp *evaluateJSON) (items, reasons string) {
	raw, _ := json.Marshal(resp.Items)
	items = string(raw)
	raw, _ = json.Marshal(resp.Reasons)
	return items, string(raw)
}

// timeFormat は、API の時刻の形式（RFC 3339、UTC）。
const timeFormat = time.RFC3339
