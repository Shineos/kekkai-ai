package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/Shineos/kekkai-ai/internal/audit"
	"github.com/Shineos/kekkai-ai/internal/httpx"
	"github.com/Shineos/kekkai-ai/internal/sso"
)

const (
	// authTokenMaxBytes は、POST /auth/token の本文の上限。
	authTokenMaxBytes = 4 << 10
	// authTokenConcurrency は、POST /auth/token の同時実行の上限（IdP への要求を増やしすぎない）。
	authTokenConcurrency = 4
	// authTokenTimeout は、認可コードの交換の待ち時間。
	authTokenTimeout = 10 * time.Second
)

// authConfig は、GET /auth/config。管理画面のサインイン前の画面が、認可リクエストの組み立てに使う。
// SSO が無効のときは {"enabled":false}。IdP の情報をまだ取得できていなければ 503。
func (s *Server) authConfig(w http.ResponseWriter, r *http.Request) {
	if s.opts.SSO == nil {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	cfg, err := s.opts.SSO.AuthConfig()
	if err != nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, "idp_unavailable", "IdP の情報を取得できていません。しばらく待ってから再試行してください。")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, cfg)
}

// authTokenRequest は、POST /auth/token の本文。ブラウザが認可コードと PKCE の検証子を送る。
type authTokenRequest struct {
	Code         string `json:"code"`
	CodeVerifier string `json:"code_verifier"`
	RedirectURI  string `json:"redirect_uri"`
	Nonce        string `json:"nonce"`
}

// authTokenResponse は、POST /auth/token の応答。ID トークンと、表示名・ロール。
type authTokenResponse struct {
	Token     string `json:"token"`
	ExpiresAt string `json:"expires_at"`
	Name      string `json:"name"`
	Role      string `json:"role"`
}

// authToken は、POST /auth/token。認可コードを IdP のトークンエンドポイントで ID トークンに交換し、
// 検証してからブラウザに返す。認証不要だが、IdP への要求を起こすため、同時実行と要求元アドレスごとの
// レート制限で制限している（Gate が行う）。値はログに出さない。
func (s *Server) authToken(w http.ResponseWriter, r *http.Request) {
	if s.opts.SSO == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, authTokenMaxBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		httpx.WriteError(w, http.StatusRequestEntityTooLarge, httpx.CodePayloadTooLarge, "リクエスト本文が上限（4KiB）を超えました。")
		return
	}
	var req authTokenRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest, "リクエストの形式が正しくありません。")
		return
	}
	if err := req.validate(); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest, err.Error())
		return
	}
	select {
	case s.authSem <- struct{}{}:
		defer func() { <-s.authSem }()
	default:
		httpx.WriteError(w, http.StatusTooManyRequests, httpx.CodeRateLimited, "サインインの処理が混み合っています。しばらく待ってから再試行してください。")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), authTokenTimeout)
	defer cancel()
	ident, token, expiry, err := s.opts.SSO.Exchange(ctx, req.Code, req.CodeVerifier, req.RedirectURI, req.Nonce)
	switch {
	case errors.Is(err, sso.ErrNotReady), errors.Is(err, sso.ErrUnavailable):
		httpx.WriteError(w, http.StatusServiceUnavailable, "idp_unavailable", "IdP に接続できません。しばらく待ってから再試行してください。")
		return
	case errors.Is(err, sso.ErrNoRole):
		httpx.WriteError(w, http.StatusForbidden, httpx.CodeForbidden, "このアカウントには Kekkai-AI のロールがありません。")
		return
	case err != nil:
		// コードの誤り・期限切れなど。理由は区別しない。
		httpx.WriteError(w, http.StatusUnauthorized, httpx.CodeUnauthorized, "サインインに失敗しました。もう一度サインインしてください。")
		return
	}
	// サインインの成功だけを監査ログに記録する（失敗は認証前の要求のため、監査ログをふくらませない）。
	s.opts.Audit.Emit(audit.Event{Type: audit.SSOLogin, Payload: audit.SSOLoginPayload{
		Issuer: ident.Issuer, Sub: ident.Subject, Name: ident.Name, Role: ident.Role.String(),
	}})
	s.log.Info("sso login", "sub", ident.Subject, "role", ident.Role.String())
	httpx.WriteJSON(w, http.StatusOK, authTokenResponse{
		Token: token, ExpiresAt: expiry.UTC().Format(time.RFC3339), Name: ident.Name, Role: ident.Role.String(),
	})
}

// validate は、本文の各項目の形式を確かめる。IdP に送る前に、長さと文字種を絞る。
func (req *authTokenRequest) validate() error {
	if req.Code == "" || len(req.Code) > 4096 || !printableASCII(req.Code) {
		return errors.New("code の形式が正しくありません。")
	}
	if len(req.CodeVerifier) < 43 || len(req.CodeVerifier) > 128 || !pkceVerifier(req.CodeVerifier) {
		return errors.New("code_verifier の形式が正しくありません。")
	}
	if len(req.RedirectURI) > 500 || !validRedirectURI(req.RedirectURI) {
		return errors.New("redirect_uri の形式が正しくありません。")
	}
	if req.Nonce == "" || len(req.Nonce) > 512 || !base64URL(req.Nonce) {
		return errors.New("nonce の形式が正しくありません。")
	}
	return nil
}

// printableASCII は、空白を除く印字可能な ASCII だけでできているか（認可コードは不透明な値）。
func printableASCII(s string) bool {
	for _, c := range s {
		if c < 0x21 || c > 0x7e {
			return false
		}
	}
	return true
}

// pkceVerifier は、RFC 7636 の code_verifier の文字種か。
func pkceVerifier(s string) bool {
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-', c == '.', c == '_', c == '~':
		default:
			return false
		}
	}
	return true
}

// base64URL は、base64url（と base64）の文字種か。nonce はブラウザが生成する。
func base64URL(s string) bool {
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-', c == '_', c == '=', c == '+', c == '/':
		default:
			return false
		}
	}
	return true
}

// validRedirectURI は、戻り先が管理画面のオリジンの URL として妥当か。
// 登録済みの値との一致は IdP が確かめる。ここでは、外部への送信に使われる値として形だけを絞る。
func validRedirectURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		return u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"
	default:
		return false
	}
}

// meHandler は、GET /v1/me。サインイン中の実行者の種類とロールを返す（画面の権限の確認に使う）。
func (s *Server) meHandler(w http.ResponseWriter, r *http.Request) {
	ident, ok := httpx.IdentityFrom(r.Context())
	if !ok {
		httpx.WriteError(w, http.StatusUnauthorized, httpx.CodeUnauthorized, "サインインが必要です。")
		return
	}
	if ident.SSO() {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"kind": "sso", "subject": ident.Subject, "name": ident.Name, "issuer": ident.Issuer, "role": ident.Role.String(),
		})
		return
	}
	label := s.opts.ApproverLabels[ident.KeyFP]
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"kind": "key", "fingerprint": ident.KeyFP, "label": label})
}
