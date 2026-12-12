package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"github.com/Shineos/kekkai-ai/internal/audit"
	"github.com/Shineos/kekkai-ai/internal/httpx"
	"github.com/Shineos/kekkai-ai/internal/store"
)

// キー発行の上限と生成の規約（docs/internal/plans/2026-12-02-key-issuance.md §4）。
const (
	maxKeyLabel    = 100             // ラベルは1〜100文字
	keySecretBytes = 16              // 平文は16バイトの乱数（16進数で32桁）
	keyIDRandomHex = 32              // key_id の乱数部分（16進数32桁）
	adminTimeout   = 5 * time.Second // 管理APIのハンドラーの期限
)

// keyPlaintextPrefix は、キー種別ごとの平文の接頭辞。
func keyPlaintextPrefix(kind string) string {
	if kind == store.KindApprover {
		return "ak_"
	}
	return "ek_"
}

// createKeyRequest は、POST /v1/admin/keys のリクエスト。
type createKeyRequest struct {
	Kind  *string `json:"kind"`
	Label *string `json:"label"`
}

// validate は、キー種別とラベルを検証する。
func (req *createKeyRequest) validate() (kind, label string, ferr *fieldError) {
	if req.Kind == nil {
		return "", "", invalid("kind", "kind は必須です。evaluator か approver を指定してください。")
	}
	kind = *req.Kind
	switch kind {
	case store.KindEvaluator, store.KindApprover:
	default:
		return "", "", invalid("kind", "kind は evaluator か approver を指定してください。")
	}
	if req.Label == nil {
		return "", "", invalid("label", "label は必須です。1〜100文字で指定してください。")
	}
	label = *req.Label
	if !validText(label, maxKeyLabel, true) {
		return "", "", invalid("label", "label は1〜100文字で、制御文字を含まない文字列にしてください。")
	}
	return kind, label, nil
}

// keyAuditPayload は、key.issued / key.revoked の内容（設計 §7）。
// キーの平文とハッシュは含めない（監査ログに秘密情報を残さない）。
type keyAuditPayload struct {
	KeyID      string `json:"key_id"`
	Kind       string `json:"kind"`
	Label      string `json:"label"`
	AdminKeyFP string `json:"admin_key_fp"` // 操作した管理者キーの指紋（SHA-256 先頭8桁）
}

// adminFingerprint は、操作した実行者（管理者キーの指紋、または SSO の `oidc:<sub>`）を返す（監査ログの記録用）。
// 前段（Gate）で管理者キーか SSO の管理ロールを確認済み。通常ここには来ない。
func (s *Server) adminFingerprint(w http.ResponseWriter, r *http.Request) (string, bool) {
	ident, ok := httpx.IdentityFrom(r.Context())
	if !ok {
		httpx.WriteError(w, http.StatusForbidden, httpx.CodeForbidden, "管理者用のAPIキーが必要です。")
		return "", false
	}
	return ident.Fingerprint(), true
}

// invalidateKeyRings は、審査用・承認用の認証（httpx.KeyRing）が持つDB発行キーのキャッシュを
// 破棄する。キーの発行・失効の直後に呼ぶ（失効を即時に反映させる。設計 §5）。
func (s *Server) invalidateKeyRings() {
	s.opts.Evaluator.Invalidate()
	s.opts.Approver.Invalidate()
}

// createKeyHandler は、APIキーを発行する（POST /v1/admin/keys）。
// 平文は応答に1回だけ現れる。DBにはハッシュだけを保存し、ログと監査イベントに平文を出さない。
func (s *Server) createKeyHandler(w http.ResponseWriter, r *http.Request) {
	adminFP, ok := s.adminFingerprint(w, r)
	if !ok {
		return
	}
	body, ok := s.readJSONBody(w, r)
	if !ok {
		return
	}
	var req createKeyRequest
	if ferr := decodeBody(body, &req); ferr != nil {
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest, ferr.message)
		return
	}
	kind, label, ferr := req.validate()
	if ferr != nil {
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest, ferr.message)
		return
	}
	// 平文: crypto/rand 16バイト → 16進数32桁。種別の接頭辞（ek_ / ak_）を付ける。
	var secret [keySecretBytes]byte
	if _, err := rand.Read(secret[:]); err != nil {
		s.internal(w, r, "キーを生成できません", err)
		return
	}
	var idRand [keyIDRandomHex / 2]byte
	if _, err := rand.Read(idRand[:]); err != nil {
		s.internal(w, r, "キーを生成できません", err)
		return
	}
	plain := keyPlaintextPrefix(kind) + hex.EncodeToString(secret[:])
	sum := sha256.Sum256([]byte(plain))
	now := time.Now()
	k := &store.APIKey{
		KeyID:     "key_" + hex.EncodeToString(idRand[:]),
		Kind:      kind,
		Label:     label,
		KeyHash:   hex.EncodeToString(sum[:]),
		KeyPrefix: plain[:8], // 接頭辞（3桁）+ 乱数の先頭5桁。一覧の表示用
		CreatedBy: adminFP,
		CreatedAt: now,
	}
	ev, err := audit.Record(audit.Event{
		Type:    audit.KeyIssued,
		Payload: keyAuditPayload{KeyID: k.KeyID, Kind: kind, Label: label, AdminKeyFP: adminFP},
	})
	if err != nil {
		s.internal(w, r, "キーの発行を監査ログに記録できません", err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
	defer cancel()
	if err := s.opts.Store.CreateAPIKey(ctx, k, &ev); err != nil {
		if errors.Is(err, store.ErrConflict) {
			// 同じハッシュのキーがすでにある（乱数の重複。事実上起こらない）。
			httpx.WriteError(w, http.StatusConflict, httpx.CodeConflict, "キーを発行できませんでした。もう一度お試しください。")
			return
		}
		s.internal(w, r, "キーを保存できません", err)
		return
	}
	s.invalidateKeyRings()
	s.log.Info("key issued", "key_id", k.KeyID, "kind", k.Kind, "prefix", k.KeyPrefix, "admin_key_fp", adminFP)
	httpx.WriteJSON(w, http.StatusCreated, issuedKeyJSON{
		KeyID:     k.KeyID,
		Kind:      k.Kind,
		Label:     k.Label,
		Key:       plain, // 平文はここで1回だけ。以後は prefix のみ
		KeyPrefix: k.KeyPrefix,
		CreatedAt: now.UTC().Format(time.RFC3339),
	})
}

// issuedKeyJSON は、POST /v1/admin/keys の応答。key は発行時の1回だけ返す平文。
type issuedKeyJSON struct {
	KeyID     string `json:"key_id"`
	Kind      string `json:"kind"`
	Label     string `json:"label"`
	Key       string `json:"key"`
	KeyPrefix string `json:"key_prefix"`
	CreatedAt string `json:"created_at"`
}

// listKeysHandler は、発行したAPIキーの一覧を返す（GET /v1/admin/keys）。
// 失効済みのキーも含める。平文は返さない（一覧にあるのは先頭8桁の prefix だけ）。
func (s *Server) listKeysHandler(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.adminFingerprint(w, r); !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
	defer cancel()
	list, err := s.opts.Store.ListAPIKeys(ctx)
	if err != nil {
		s.internal(w, r, "キーの一覧を読めません", err)
		return
	}
	keys := make([]apiKeyJSON, 0, len(list))
	for i := range list {
		k := &list[i]
		entry := apiKeyJSON{
			KeyID:     k.KeyID,
			Kind:      k.Kind,
			Label:     k.Label,
			KeyPrefix: k.KeyPrefix,
			CreatedBy: k.CreatedBy,
			CreatedAt: k.CreatedAt.UTC().Format(time.RFC3339),
		}
		if k.RevokedAt != nil {
			v := k.RevokedAt.UTC().Format(time.RFC3339)
			entry.RevokedAt = &v
		}
		keys = append(keys, entry)
	}
	httpx.WriteJSON(w, http.StatusOK, apiKeysJSON{Keys: keys})
}

// apiKeyJSON は、キー一覧の1件。平文は含まない。
type apiKeyJSON struct {
	KeyID     string  `json:"key_id"`
	Kind      string  `json:"kind"`
	Label     string  `json:"label"`
	KeyPrefix string  `json:"key_prefix"`
	CreatedBy string  `json:"created_by"`
	CreatedAt string  `json:"created_at"`
	RevokedAt *string `json:"revoked_at,omitempty"`
}

// apiKeysJSON は、GET /v1/admin/keys の応答。
type apiKeysJSON struct {
	Keys []apiKeyJSON `json:"keys"`
}

// revokeKeyHandler は、キーを失効させる（POST /v1/admin/keys/{key_id}/revoke）。
// 失効は即時（認証のキャッシュをこの場で無効化する）。すでに失効済みのときは、
// 現在の記録をそのまま返す（失効の再実行はエラーにしない。結果は同じため）。
func (s *Server) revokeKeyHandler(w http.ResponseWriter, r *http.Request) {
	adminFP, ok := s.adminFingerprint(w, r)
	if !ok {
		return
	}
	keyID := r.PathValue("key_id")
	if keyID == "" {
		httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "指定したキーIDは存在しません。")
		return
	}
	k, err := s.opts.Store.APIKeyByID(r.Context(), keyID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "指定したキーIDは存在しません。")
		return
	case err != nil:
		s.internal(w, r, "キーを読めません", err)
		return
	}
	var ev *store.AuditEvent
	if k.RevokedAt == nil {
		rec, aerr := audit.Record(audit.Event{
			Type:    audit.KeyRevoked,
			Payload: keyAuditPayload{KeyID: k.KeyID, Kind: k.Kind, Label: k.Label, AdminKeyFP: adminFP},
		})
		if aerr != nil {
			s.internal(w, r, "キーの失効を監査ログに記録できません", aerr)
			return
		}
		ev = &rec
	}
	ctx, cancel := context.WithTimeout(r.Context(), adminTimeout)
	defer cancel()
	updated, _, err := s.opts.Store.RevokeAPIKey(ctx, keyID, time.Now(), ev)
	if err != nil {
		s.internal(w, r, "キーを失効できません", err)
		return
	}
	s.invalidateKeyRings()
	if ev != nil {
		s.log.Info("key revoked", "key_id", keyID, "kind", updated.Kind, "admin_key_fp", adminFP)
	}
	revokedAt := ""
	if updated.RevokedAt != nil {
		revokedAt = updated.RevokedAt.UTC().Format(time.RFC3339)
	}
	httpx.WriteJSON(w, http.StatusOK, revokedKeyJSON{KeyID: updated.KeyID, RevokedAt: revokedAt})
}

// revokedKeyJSON は、POST /v1/admin/keys/{key_id}/revoke の応答。
type revokedKeyJSON struct {
	KeyID     string `json:"key_id"`
	RevokedAt string `json:"revoked_at"`
}
