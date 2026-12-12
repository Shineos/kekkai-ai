package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/Shineos/kekkai-ai/internal/hitl"
	"github.com/Shineos/kekkai-ai/internal/httpx"
	"github.com/Shineos/kekkai-ai/internal/store"
)

// issuerHost は、IdP の issuer のホスト名（承認用キーのラベルに載せる。例: "SSO (sso.example.com)"）。
func issuerHost(issuer string) string {
	if u, err := url.Parse(issuer); err == nil && u.Host != "" {
		return u.Host
	}
	return issuer
}

// readJSONBody は、JSON の本文を読む。上限超過と Content-Type の誤りを、対応するエラーで応答する。
// 読めないときは false を返す。
func (s *Server) readJSONBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := httpx.ReadBody(r)
	switch {
	case errors.Is(err, httpx.ErrBodyTooLarge):
		httpx.WriteError(w, http.StatusRequestEntityTooLarge, httpx.CodePayloadTooLarge, "リクエスト本文が上限（256KiB）を超えました。")
		return nil, false
	case errors.Is(err, httpx.ErrUnsupportedMedia):
		httpx.WriteError(w, http.StatusUnsupportedMediaType, httpx.CodeUnsupportedMedia, "Content-Type は application/json を指定してください。")
		return nil, false
	case err != nil:
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest, "リクエスト本文を読めません。")
		return nil, false
	}
	return body, true
}

// getReview は、承認レコードの状況を返す（GET /v1/reviews/{review_id}）。
// 承認を必要とする項目に、検出した個人情報をマスクした要約を加えて返す。
func (s *Server) getReview(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), reviewTimeout)
	defer cancel()
	view, err := s.opts.Reviews.Get(ctx, r.PathValue("id"))
	switch {
	case errors.Is(err, store.ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "指定した承認IDは存在しません。")
		return
	case err != nil:
		s.internal(w, r, "承認レコードを読めません", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, newReviewJSON(view))
}

// decideHandler は、承認（approve が真）または却下のハンドラーを作る。
// 承認待ちなら状態を変えて 200、すでに同じ状態ならそのまま 200、それ以外は 409 を返す。
func (s *Server) decideHandler(approve bool) http.HandlerFunc {
	action := "却下"
	if approve {
		action = "承認"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), reviewTimeout)
		defer cancel()
		body, ok := s.readJSONBody(w, r)
		if !ok {
			return
		}
		var req decideRequest
		if ferr := decodeBody(body, &req); ferr != nil {
			httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest, ferr.message)
			return
		}
		// 実行者は前段（Gate）が確かめている。承認者名は、SSO のときはトークンから取り、
		// API キーのときだけ本文の申告値を使う。
		ident, ok := httpx.IdentityFrom(r.Context())
		if !ok {
			httpx.WriteError(w, http.StatusForbidden, httpx.CodeForbidden, "承認用のAPIキーが必要です。")
			return
		}
		approver, comment, ferr := req.validate(!ident.SSO())
		if ferr != nil {
			httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest, ferr.message)
			return
		}
		label := s.opts.ApproverLabels[ident.KeyFP]
		if ident.SSO() {
			approver = ident.Name
			label = "SSO (" + issuerHost(ident.Issuer) + ")"
		}
		id := r.PathValue("id")
		view, outcome, err := s.opts.Reviews.Decide(ctx, id, approve, hitl.Decision{Approver: approver, Comment: comment, KeyFP: ident.Fingerprint(), Label: label}, time.Now())
		switch {
		case errors.Is(err, store.ErrNotFound):
			httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "指定した承認IDは存在しません。")
			return
		case err != nil:
			s.internal(w, r, action+"を記録できません", err)
			return
		case outcome == hitl.OutcomeConflict:
			// すでに却下済み、承認済み、または期限切れ。現在の状態は照会APIで確認できる。
			httpx.WriteError(w, http.StatusConflict, httpx.CodeConflict, "承認レコードは現在の状態と異なる結果に変更できません。")
			return
		}
		s.log.Info("review decided", "review_id", id, "status", view.Review.Status, "changed", outcome == hitl.OutcomeChanged)
		httpx.WriteJSON(w, http.StatusOK, newReviewJSON(view))
	}
}

// cancelHandler は、呼び出し元（審査用キー）による承認待ちの取り消し（POST /v1/reviews/{id}/cancel）。
// pending だけを cancelled にする。すでに取り消し済みなら 200、承認・却下・期限切れなら 409。
// 保留にしておいた操作が不要になった（呼び出し側のタスクが中止になった）ときに使う。
func (s *Server) cancelHandler(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), reviewTimeout)
	defer cancel()
	ident, ok := httpx.IdentityFrom(r.Context())
	if !ok || ident.SSO() {
		// 前段で審査用キーを確認している（SSO では使えない）。通常ここには来ない。
		httpx.WriteError(w, http.StatusForbidden, httpx.CodeForbidden, "審査用のAPIキーが必要です。")
		return
	}
	id := r.PathValue("id")
	view, outcome, err := s.opts.Reviews.Cancel(ctx, id, ident.Fingerprint(), time.Now())
	switch {
	case errors.Is(err, store.ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "指定した承認IDは存在しません。")
		return
	case err != nil:
		s.internal(w, r, "取り消しを記録できません", err)
		return
	case outcome == hitl.OutcomeConflict:
		httpx.WriteError(w, http.StatusConflict, httpx.CodeConflict, "承認レコードは現在の状態と異なる結果に変更できません。")
		return
	}
	s.log.Info("review cancelled", "review_id", id, "changed", outcome == hitl.OutcomeChanged)
	httpx.WriteJSON(w, http.StatusOK, newReviewJSON(view))
}
