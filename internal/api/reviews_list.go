package api

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/GuangxiZheng/kekkai-ai/internal/httpx"
	"github.com/GuangxiZheng/kekkai-ai/internal/store"
)

// 一覧の既定と上限。1ページの既定は 20 件、最大 100 件。
const (
	reviewListDefaultLimit = 20
	reviewListMaxLimit     = 100
)

// reviewListJSON は、承認レコードの一覧の応答。
// reviews は新しい順。total は、limit と offset を無視したときの一致件数（ページングに使う）。
type reviewListJSON struct {
	Reviews []*reviewJSON `json:"reviews"`
	Total   int           `json:"total"`
	Limit   int           `json:"limit"`
	Offset  int           `json:"offset"`
}

// listReviews は、承認レコードの一覧を返す（GET /v1/reviews）。承認用キーが必要。
//
// 絞り込み（クエリパラメータ）:
//
//	status    状態。pending（既定）| approved | rejected | expired | all
//	requester 依頼者（context.user_id）と完全一致
//	tool      ツール名（review_items の tool）と完全一致
//	severity  深刻度のヒント（例: block）と完全一致
//	limit     1ページの件数（既定 20、最大 100）
//	offset    先頭から読み飛ばす件数（既定 0）
//
// 一覧は新しい順。単一の照会（GET /v1/reviews/{id}）と同じ形の承認レコードを reviews に入れる。
// 一覧は承認用キーでのみ読める（審査用キーを持つ呼び出し元が承認レコードを列挙できないようにするため）。
func (s *Server) listReviews(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	status := strings.ToLower(strings.TrimSpace(q.Get("status")))
	switch status {
	case "", "pending":
		status = store.StatusPending
	case store.StatusApproved, store.StatusRejected, store.StatusExpired, store.StatusCancelled, "all":
		if status == "all" {
			status = ""
		}
	default:
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest,
			"status は pending、approved、rejected、expired、all のいずれかにしてください。")
		return
	}

	limit, ok := queryInt(w, q, "limit", reviewListDefaultLimit)
	if !ok {
		return
	}
	if limit < 1 || limit > reviewListMaxLimit {
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest,
			"limit は 1〜100 で指定してください。")
		return
	}
	offset, ok := queryInt(w, q, "offset", 0)
	if !ok {
		return
	}
	if offset < 0 {
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest,
			"offset は 0 以上にしてください。")
		return
	}

	// 作成時刻の範囲（両端を含む）。RFC 3339 の日時。
	var createdAfter, createdBefore time.Time
	for name, dest := range map[string]*time.Time{"created_after": &createdAfter, "created_before": &createdBefore} {
		if raw := strings.TrimSpace(q.Get(name)); raw != "" {
			at, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest,
					name+" は RFC 3339 の日時（例: 2026-11-26T09:00:00Z）で指定してください。")
				return
			}
			*dest = at
		}
	}

	// 承認IDの前方一致。一致は substr で取るため LIKE の特殊文字は関係ないが、
	// 派生した文字列を条件に入れないよう、印字可能な ASCII と承認IDに使われる文字だけを許す。
	idPrefix := strings.TrimSpace(q.Get("id_prefix"))
	if idPrefix != "" && (len(idPrefix) > 64 || strings.ContainsFunc(idPrefix, func(c rune) bool {
		return c < '0' || c > 'z' || strings.ContainsRune("%^`|", c)
	})) {
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest,
			"id_prefix は承認IDの先頭の文字（半角英数字と _）で指定してください。")
		return
	}

	// 軽い一覧のモード。include_items=false のときは、項目（items）を読まずに応答する。
	includeItems := true
	switch strings.ToLower(q.Get("include_items")) {
	case "", "true", "1":
	case "false", "0":
		includeItems = false
	default:
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest,
			"include_items は true か false で指定してください。")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), reviewTimeout)
	defer cancel()
	views, total, err := s.opts.Reviews.List(ctx, store.ReviewFilter{
		Status:        status,
		Requester:     strings.TrimSpace(q.Get("requester")),
		Tool:          strings.TrimSpace(q.Get("tool")),
		Severity:      strings.TrimSpace(q.Get("severity")),
		CreatedAfter:  createdAfter,
		CreatedBefore: createdBefore,
		IDPrefix:      idPrefix,
		SkipItems:     !includeItems,
		Limit:         limit,
		Offset:        offset,
	})
	if err != nil {
		s.internal(w, r, "承認レコードの一覧を読めません", err)
		return
	}
	out := &reviewListJSON{Reviews: make([]*reviewJSON, 0, len(views)), Total: total, Limit: limit, Offset: offset}
	for _, v := range views {
		out.Reviews = append(out.Reviews, newReviewJSON(v))
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// queryInt は、整数のクエリパラメータを読む。未指定のときは def を返す。
// 読めないときは 400 を応答して false を返す。
func queryInt(w http.ResponseWriter, q url.Values, name string, def int) (int, bool) {
	raw := q.Get(name)
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest,
			name+" は整数で指定してください。")
		return 0, false
	}
	return n, true
}
