package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/GuangxiZheng/kekkai-ai/internal/httpx"
)

// evaluationsHandler は、審査の記録を新しい順に返す（GET /v1/evaluations）。
// 管理画面の「判定一覧」の表示用。監査ログと同じ実データ（SQLite）から読み、
// decision で判定種別（ALLOW / BLOCK / HUMAN_REVIEW）を絞り込める。
// 記録に審査対象の原文は含まれない（items はマスク済みの要約。監査ログと同じ設計）。
func (s *Server) evaluationsHandler(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	decision := strings.ToUpper(strings.TrimSpace(q.Get("decision")))
	switch decision {
	case "", "ALLOW", "BLOCK", "HUMAN_REVIEW":
	default:
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest, "decision は ALLOW、BLOCK、HUMAN_REVIEW のいずれかで指定してください。")
		return
	}
	after := strings.TrimSpace(q.Get("after"))
	limit := 20
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 200 {
			httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest, "limit は 1〜200 の整数で指定してください。")
			return
		}
		limit = n
	}
	ctx, cancel := context.WithTimeout(r.Context(), reviewTimeout)
	defer cancel()
	list, hasMore, err := s.opts.Store.ListEvaluations(ctx, decision, after, limit)
	if err != nil {
		s.log.Error("審査の記録を読めませんでした", "error", err.Error())
		httpx.WriteError(w, http.StatusInternalServerError, httpx.CodeInternal, "審査の記録を読めませんでした。")
		return
	}
	total, err := s.opts.Store.CountEvaluationsFiltered(ctx, decision)
	if err != nil {
		s.log.Error("審査の記録の件数を読めませんでした", "error", err.Error())
		httpx.WriteError(w, http.StatusInternalServerError, httpx.CodeInternal, "審査の記録を読めませんでした。")
		return
	}
	evals := make([]evaluationJSON, 0, len(list))
	next := after
	for i := range list {
		e := &list[i]
		// items と reasons は保存時に JSON にしているため、壊れていれば文字列のまま出す。
		var items any = e.ItemsJSON
		if e.ItemsJSON != "" {
			var v any
			if json.Unmarshal([]byte(e.ItemsJSON), &v) == nil {
				items = v
			}
		}
		var reasons any = e.ReasonsJSON
		if e.ReasonsJSON != "" {
			var v any
			if json.Unmarshal([]byte(e.ReasonsJSON), &v) == nil {
				reasons = v
			}
		}
		evals = append(evals, evaluationJSON{
			ID:            e.ID,
			Decision:      e.Decision,
			Phase:         e.Phase,
			Degraded:      e.Degraded,
			Items:         items,
			Reasons:       reasons,
			ReviewID:      e.ReviewID,
			PolicyVersion: e.PolicyVersion,
			RequestHash:   e.RequestHash,
			CreatedAt:     e.CreatedAt.UTC().Format(time.RFC3339),
			LatencyMS:     e.LatencyMS,
		})
		next = e.ID
	}
	httpx.WriteJSON(w, http.StatusOK, evaluationsJSON{
		Evaluations: evals,
		NextAfter:   next,
		HasMore:     hasMore,
		Total:       total,
	})
}

// evaluationJSON は、判定一覧の1件。items はマスク済みの要約（原文は含まない）。
type evaluationJSON struct {
	ID            string  `json:"evaluation_id"`
	Decision      string  `json:"decision"`
	Phase         string  `json:"phase"`
	Degraded      bool    `json:"degraded"`
	Items         any     `json:"items"`
	Reasons       any     `json:"reasons,omitempty"`
	ReviewID      string  `json:"review_id,omitempty"`
	PolicyVersion string  `json:"policy_version"`
	RequestHash   string  `json:"request_hash"`
	CreatedAt     string  `json:"created_at"`
	LatencyMS     float64 `json:"latency_ms"`
}

// evaluationsJSON は、GET /v1/evaluations の応答。next_after は、続きを読むときに after に指定する値。
type evaluationsJSON struct {
	Evaluations []evaluationJSON `json:"evaluations"`
	NextAfter   string           `json:"next_after"`
	HasMore     bool             `json:"has_more"`
	// Total は、decision の絞り込みを含む検索条件での全件数（ページング表示の「全N件」用）。
	Total int64 `json:"total"`
}
