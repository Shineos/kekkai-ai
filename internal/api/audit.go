package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/GuangxiZheng/kekkai-ai/internal/httpx"
)

// auditHandler は、監査イベントの新しいものから順に返す（GET /v1/audit）。
// 管理画面の「監査ログ」の表示用。イベントの中身（payload）には審査対象の原文は含まれない
// （監査ログの設計どおり）。追記型のログを後ろから読む（after = 前回読んだ最後の seq）。
func (s *Server) auditHandler(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	after := int64(0)
	if v := q.Get("after"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest, "after は 0 以上の整数で指定してください。")
			return
		}
		after = n
	}
	limit := 100
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 500 {
			httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest, "limit は 1〜500 の整数で指定してください。")
			return
		}
		limit = n
	}
	ctx, cancel := context.WithTimeout(r.Context(), reviewTimeout)
	defer cancel()
	records, err := s.opts.Store.AuditRecords(ctx, after, limit)
	if err != nil {
		s.log.Error("監査イベントを読めませんでした", "error", err.Error())
		httpx.WriteError(w, http.StatusInternalServerError, httpx.CodeInternal, "監査イベントを読めませんでした。")
		return
	}
	total, err := s.opts.Store.AuditCount(ctx)
	if err != nil {
		s.log.Error("監査イベントの件数を読めませんでした", "error", err.Error())
		httpx.WriteError(w, http.StatusInternalServerError, httpx.CodeInternal, "監査イベントを読めませんでした。")
		return
	}
	events := make([]auditEventJSON, 0, len(records))
	next := after
	for _, rec := range records {
		var payload any
		if err := json.Unmarshal([]byte(rec.Payload), &payload); err != nil {
			// payload は監査の記録時に JSON にしているため、壊れていることはないはず。壊れていたら文字列のまま出す。
			payload = rec.Payload
		}
		events = append(events, auditEventJSON{
			Seq:          rec.Seq,
			OccurredAt:   rec.OccurredAt.UTC().Format(time.RFC3339),
			Type:         rec.Type,
			EvaluationID: rec.EvaluationID,
			ReviewID:     rec.ReviewID,
			Payload:      payload,
			Hash:         rec.Hash,
		})
		next = rec.Seq
	}
	httpx.WriteJSON(w, http.StatusOK, auditJSON{
		Events:    events,
		NextAfter: next,
		// len(records) == limit のときは続きがある可能性。クライアントは next_after から再び読む。
		HasMore: len(records) == limit,
		// Total は、監査イベントの全件数（ページング表示の「全N件」用）。
		Total: total,
	})
}

// auditEventJSON は、監査イベント1件。payload はイベントの種類ごとの内容（JSON オブジェクト）。
type auditEventJSON struct {
	Seq          int64  `json:"seq"`
	OccurredAt   string `json:"occurred_at"`
	Type         string `json:"event_type"`
	EvaluationID string `json:"evaluation_id,omitempty"`
	ReviewID     string `json:"review_id,omitempty"`
	Payload      any    `json:"payload"`
	// Hash は、監査ログのハッシュチェーンのこのレコードのハッシュ（改ざん検知の表示用）。
	Hash string `json:"hash"`
}

// auditJSON は、GET /v1/audit の応答。next_after は、続きを読むときに after に指定する値。
type auditJSON struct {
	Events    []auditEventJSON `json:"events"`
	NextAfter int64            `json:"next_after"`
	HasMore   bool             `json:"has_more"`
	// Total は、監査イベントの全件数（ページング表示の「全N件」用）。
	Total int64 `json:"total"`
}
