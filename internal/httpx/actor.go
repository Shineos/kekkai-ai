package httpx

import (
	"context"
	"net"
	"net/http"
	"strings"

	"github.com/Shineos/kekkai-ai/internal/sso"
)

// IdentityKind は、リクエストの実行者をどう認証したか。
type IdentityKind int

const (
	// IdentityKey は API キー（審査用・承認用・管理者）。
	IdentityKey IdentityKind = iota
	// IdentitySSO は OIDC の ID トークン。
	IdentitySSO
)

// Identity は、認証済みの実行者。ハンドラーは、監査ログに載せる識別子をこれから取る。
type Identity struct {
	Kind IdentityKind
	// KeyFP は、API キーの指紋（SHA-256 の先頭8桁）。IdentityKey のときだけ。
	KeyFP string
	// Subject・Name・Issuer は、OIDC の ID トークンの値。IdentitySSO のときだけ。
	Subject string
	Name    string
	Issuer  string
	// Role は、OIDC のロール。IdentitySSO のときだけ。
	Role sso.Role
}

// SSO は、SSO で認証したかどうか。
func (i Identity) SSO() bool { return i.Kind == IdentitySSO }

// Fingerprint は、監査ログと承認レコードに載せる識別子。
// API キーは指紋（SHA-256 の先頭8桁）、SSO は `oidc:<sub>`（Slack の押下者の `slack:<ID>` と同じ規約）。
func (i Identity) Fingerprint() string {
	if i.SSO() {
		return "oidc:" + i.Subject
	}
	return i.KeyFP
}

// SSOVerifier は、ID トークンを検証するもの（sso.Manager が満たす。テストでは差し替える）。
type SSOVerifier interface {
	Verify(ctx context.Context, raw string) (sso.Identity, error)
	// AdminEnabled は、SSO の管理ロールが設定されているか（管理 API を SSO で使えるか）。
	AdminEnabled() bool
}

type identityKey struct{}

// WithIdentity は、実行者をリクエストの文脈に入れる（Gate が行う）。
func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, id)
}

// IdentityFrom は、リクエストの実行者を返す（Gate を通っていなければ ok は false）。
func IdentityFrom(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityKey{}).(Identity)
	return id, ok
}

// looksLikeJWT は、トークンが JWT の形（ピリオドを2つ含む）かどうか。
// API キーはこの形を取らないため、SSO のトークンだけを SSO の検証に回すために使う。
func looksLikeJWT(token string) bool {
	return strings.Count(token, ".") == 2 && len(token) > 64
}

// ssoAdminEnabled は、SSO の管理ロールが設定されているか。
func (g *Gate) ssoAdminEnabled() bool {
	return g.SSO != nil && g.SSO.AdminEnabled()
}

// clientIP は、レート制限の鍵に使う要求元のアドレス（ポートを除く）。
// リバースプロキシの後ろでは全員が同じアドレスになる（X-Forwarded-For は信用しない）。
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// roleError は、SSO のロールが足りないときの 403 の文言。
func roleError(need scope) string {
	switch need {
	case scopeAdmin:
		return "この操作には管理ロールが必要です。"
	case scopeApprover:
		return "この操作には承認ロール（または管理ロール）が必要です。"
	default:
		return "この操作には閲覧ロール（またはそれ以上）が必要です。"
	}
}
