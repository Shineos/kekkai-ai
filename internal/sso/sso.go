// Package sso は、管理画面のサインインに使う OpenID Connect（OIDC）の処理を担う。
//
// 流れは Authorization Code Flow + PKCE。ブラウザ（管理画面）は IdP の認可エンドポイントへ
// リダイレクトし、戻ってきた認可コードを本体の POST /auth/token に渡す。本体が IdP の
// トークンエンドポイントで ID トークンに交換して検証し、ブラウザに返す。以後、ブラウザは
// ID トークンを Bearer として API に送り、本体は呼び出しのたびに署名・issuer・audience・期限を
// 検証する（状態を持たない）。Cookie は使わない（CSRF は成立しない）。
//
// 既定では無効。KEKKAI_OIDC_ISSUER が設定されたときだけ、main がこのパッケージの Manager を
// 組み立てる。IdP のアドレスは導入者が環境変数で指定する内部の宛て先として扱い、
// リダイレクトを追わず、汎用のプロキシの環境変数も読まない（Slack 通知と同じ規約）。
package sso

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

// Role は、OIDC でサインインした人のロール。値が大きいほど権限が強い。
type Role int

const (
	// RoleNone は、どのロールにも一致しなかった（権限なし）。
	RoleNone Role = iota
	RoleViewer
	RoleApprover
	RoleAdmin
)

// String は、ロールの名前（応答と監査ログに載せる表記）。
func (r Role) String() string {
	switch r {
	case RoleViewer:
		return "viewer"
	case RoleApprover:
		return "approver"
	case RoleAdmin:
		return "admin"
	default:
		return ""
	}
}

// Config は、OIDC の設定（環境変数から読んだ値）。
type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	Scopes       []string
	// RolesClaim は、ロールの値を持つクレームの名前。ドットで区切ってネストを指定できる
	// （例: realm_access.roles）。
	RolesClaim    string
	AdminRoles    []string
	ApproverRoles []string
	ViewerRoles   []string
}

// AdminEnabled は、SSO の管理ロールが設定されているか（管理 API を SSO で使えるか）。
func (c Config) AdminEnabled() bool { return len(c.AdminRoles) > 0 }

// Identity は、検証済みの ID トークンから取り出した実行者。
type Identity struct {
	Issuer  string
	Subject string
	// Name は、表示名（name、なければ email、なければ sub）。
	Name string
	Role Role
}

// Fingerprint は、監査ログと承認レコードに載せる識別子（Slack の押下者の `slack:<ID>` と同じ規約）。
func (i Identity) Fingerprint() string { return "oidc:" + i.Subject }

// エラーの種類。呼び出し側は errors.Is で判別して、HTTP の応答を決める。
var (
	// ErrNotReady は、IdP の情報（検出文書）をまだ取得できていない。
	ErrNotReady = errors.New("sso: IdP の情報をまだ取得できていません")
	// ErrUnavailable は、IdP に接続できない（トークンエンドポイントが応答しないなど）。
	ErrUnavailable = errors.New("sso: IdP に接続できません")
	// ErrInvalidToken は、ID トークンが不正（署名・issuer・audience・期限・nonce の不一致）。
	ErrInvalidToken = errors.New("sso: ID トークンが不正です")
	// ErrExpired は、ID トークンの期限が切れている。
	ErrExpired = errors.New("sso: ID トークンの期限が切れています")
	// ErrNoRole は、どのロールにも一致しなかった。
	ErrNoRole = errors.New("sso: このアカウントにはロールがありません")
)

// MaxTokenLength は、受け付ける ID トークンの長さの上限（Gate が Bearer を読み取るときにも使う）。
const MaxTokenLength = 8 << 10

// maxResponseBytes は、IdP の応答（検出文書・JWKS・トークン）の上限。
const maxResponseBytes = 1 << 20

// discoveryTimeout は、検出文書と JWKS の取得の待ち時間。
const discoveryTimeout = 5 * time.Second

// clockSkew は、iat・nbf の未来方向に許す時計のずれ。
const clockSkew = 60 * time.Second

// NewHTTPClient は、IdP との通信に使う HTTP クライアントを作る。
// リダイレクトを追わず、汎用のプロキシの環境変数（HTTP_PROXY / HTTPS_PROXY）も読まない。
// 証明書の検証は省けない（内部の認証局を使う場合は、OS の証明書の束に加えるか SSL_CERT_FILE で指定する）。
func NewHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: nil, // 環境変数のプロキシを読まない
			DialContext: (&net.Dialer{
				Timeout:   discoveryTimeout,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
			ForceAttemptHTTP2:   true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Provider は、検出文書を取得済みの IdP の情報。Manager が保持する。
type Provider struct {
	issuer       string
	clientID     string
	clientSecret string
	scopes       []string
	rolesClaim   string
	admin        []string
	approver     []string
	viewer       []string

	client       *http.Client
	verifier     *oidc.IDTokenVerifier
	authEndpoint string
	tokenURL     string
	now          func() time.Time
}

// AuthConfig は、ブラウザに返す認可リクエストの設定（秘密情報は含まない）。
type AuthConfig struct {
	Enabled               bool   `json:"enabled"`
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	ClientID              string `json:"client_id"`
	Scopes                string `json:"scopes"`
	PKCE                  string `json:"pkce"`
}

// Manager は、IdP の検出を繰り返し試み、できたときの Provider を保持する。
// 起動時に IdP が停止していてもサーバーは起動し（/readyz は影響を受けない）、
// 30 秒ごとに再試行する。SSO のログインだけが、IdP が回復するまで 503 になる。
type Manager struct {
	cfg    Config
	client *http.Client
	log    *slog.Logger
	now    func() time.Time

	mu       sync.RWMutex
	provider *Provider
	lastErr  error
}

// NewManager は、設定から Manager を作る。この時点では IdP に接続しない（Run が行う）。
func NewManager(cfg Config, client *http.Client, log *slog.Logger) *Manager {
	if client == nil {
		client = NewHTTPClient(discoveryTimeout)
	}
	return &Manager{cfg: cfg, client: client, log: log, now: time.Now}
}

// Run は、IdP の検出を、できるまで（30 秒間隔で）繰り返す。ctx が終わると戻る。
// 起動時に一度、そのあとは失敗しているあいだだけ繰り返す（成功したら間隔を空けずに待つ）。
func (m *Manager) Run(ctx context.Context) {
	const retryInterval = 30 * time.Second
	for {
		if m.Provider() == nil {
			m.ensure(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retryInterval):
		}
	}
}

// ensure は、検出文書を取りに行って Provider を作る（できていれば何もしない）。
func (m *Manager) ensure(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.provider != nil {
		return
	}
	p, err := m.discover(ctx)
	if err != nil {
		m.lastErr = err
		if m.log != nil {
			m.log.Warn("IdP の情報を取得できませんでした（SSO のログインは、取得できるまで利用できません）", "error", err.Error())
		}
		return
	}
	m.provider = p
	if m.log != nil {
		m.log.Info("IdP の情報を取得しました", "issuer", m.cfg.Issuer)
	}
}

// Provider は、使える Provider を返す（まだ取得できていなければ nil）。
func (m *Manager) Provider() *Provider {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.provider
}

// Verify は、API の呼び出しに付いた ID トークンを検証する（Manager は httpx.Gate の
// SSOVerifier として使う）。
func (m *Manager) Verify(ctx context.Context, raw string) (Identity, error) {
	p := m.Provider()
	if p == nil {
		return Identity{}, ErrNotReady
	}
	return p.Verify(ctx, raw)
}

// AdminEnabled は、SSO の管理ロールが設定されているかを返す（管理 API を SSO で使えるか）。
func (m *Manager) AdminEnabled() bool { return m.cfg.AdminEnabled() }

// AuthConfig は、ブラウザに返す認可リクエストの設定を返す。まだ取得できていなければ ErrNotReady。
func (m *Manager) AuthConfig() (AuthConfig, error) {
	p := m.Provider()
	if p == nil {
		m.mu.RLock()
		err := m.lastErr
		m.mu.RUnlock()
		if err != nil {
			return AuthConfig{}, fmt.Errorf("%w: %v", ErrNotReady, err)
		}
		return AuthConfig{}, ErrNotReady
	}
	return p.AuthConfig(), nil
}

// Exchange は、認可コードを ID トークンに交換して検証し、実行者を取り出す（POST /auth/token）。
func (m *Manager) Exchange(ctx context.Context, code, verifier, redirectURI, nonce string) (Identity, string, time.Time, error) {
	p := m.Provider()
	if p == nil {
		return Identity{}, "", time.Time{}, ErrNotReady
	}
	return p.Exchange(ctx, code, verifier, redirectURI, nonce)
}

// discover は、検出文書を取得して Provider を作る。URLの制約を満たさないときは失敗する。
func (m *Manager) discover(ctx context.Context) (*Provider, error) {
	if err := ValidateIssuer(m.cfg.Issuer); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	ctx = oidc.ClientContext(ctx, m.client)
	op, err := oidc.NewProvider(ctx, m.cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	ep := op.Endpoint()
	if err := validateEndpoint(ep.AuthURL); err != nil {
		return nil, fmt.Errorf("認可エンドポイントが不正です: %w", err)
	}
	if err := validateEndpoint(ep.TokenURL); err != nil {
		return nil, fmt.Errorf("トークンエンドポイントが不正です: %w", err)
	}
	// 署名は RS256 だけを受け付ける（go-oidc の既定）。none と HMAC は拒む。
	verifier := op.Verifier(&oidc.Config{ClientID: m.cfg.ClientID})
	return &Provider{
		issuer: m.cfg.Issuer, clientID: m.cfg.ClientID, clientSecret: m.cfg.ClientSecret,
		scopes: m.cfg.Scopes, rolesClaim: m.cfg.RolesClaim,
		admin: m.cfg.AdminRoles, approver: m.cfg.ApproverRoles, viewer: m.cfg.ViewerRoles,
		client: m.client, verifier: verifier,
		authEndpoint: ep.AuthURL, tokenURL: ep.TokenURL, now: m.now,
	}, nil
}

// AuthConfig は、ブラウザに返す認可リクエストの設定。
func (p *Provider) AuthConfig() AuthConfig {
	return AuthConfig{
		Enabled: true, Issuer: p.issuer, AuthorizationEndpoint: p.authEndpoint,
		ClientID: p.clientID, Scopes: strings.Join(p.scopes, " "), PKCE: "S256",
	}
}

// Verify は、ID トークンを検証して実行者を取り出す。
// 署名（RS256）、issuer、audience（client_id）、期限を確かめ、iat・nbf が未来すぎないことも確かめる。
func (p *Provider) Verify(ctx context.Context, raw string) (Identity, error) {
	if raw == "" || len(raw) > MaxTokenLength {
		return Identity{}, ErrInvalidToken
	}
	idt, err := p.verifyRaw(ctx, raw)
	if err != nil {
		return Identity{}, err
	}
	var claims map[string]any
	if err := idt.Claims(&claims); err != nil {
		return Identity{}, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	now := p.now()
	for _, key := range []string{"iat", "nbf"} {
		if v, ok := claimFloat(claims, key); ok && v > float64(now.Add(clockSkew).Unix()) {
			return Identity{}, fmt.Errorf("%w: %s が未来です", ErrInvalidToken, key)
		}
	}
	role := p.roleOf(claims)
	if role == RoleNone {
		return Identity{}, ErrNoRole
	}
	name := claimString(claims, "name")
	if name == "" {
		name = claimString(claims, "email")
	}
	if name == "" {
		name = idt.Subject
	}
	return Identity{Issuer: p.issuer, Subject: idt.Subject, Name: name, Role: role}, nil
}

// Exchange は、認可コードをトークンエンドポイントで ID トークンに交換し、検証する。
// nonce は、ブラウザが認可リクエストに付けた値と一致することを確かめる（トークンの差し替え対策）。
func (p *Provider) Exchange(ctx context.Context, code, verifier, redirectURI, nonce string) (Identity, string, time.Time, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {redirectURI},
		"client_id":     {p.clientID},
	}
	if p.clientSecret != "" {
		form.Set("client_secret", p.clientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return Identity{}, "", time.Time{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return Identity{}, "", time.Time{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if resp.StatusCode != http.StatusOK {
		// 本文にはコードや検証子が含まれうるため、ログや応答に載せない。状態だけを返す。
		// IdP が要求を拒んだ（コードの誤り・期限切れなど）ときは 4xx で、トークンが不正と同じ扱いにする。
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			return Identity{}, "", time.Time{}, fmt.Errorf("%w: トークンエンドポイントが HTTP %d を返しました", ErrUnavailable, resp.StatusCode)
		}
		return Identity{}, "", time.Time{}, fmt.Errorf("%w: トークンエンドポイントが HTTP %d を返しました", ErrInvalidToken, resp.StatusCode)
	}
	var tok struct {
		IDToken string `json:"id_token"`
	}
	if err := json.Unmarshal(body, &tok); err != nil || tok.IDToken == "" {
		return Identity{}, "", time.Time{}, fmt.Errorf("%w: 応答に id_token がありません", ErrInvalidToken)
	}
	idt, err := p.verifyRaw(ctx, tok.IDToken)
	if err != nil {
		return Identity{}, "", time.Time{}, err
	}
	var claims map[string]any
	if err := idt.Claims(&claims); err != nil {
		return Identity{}, "", time.Time{}, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	if claimString(claims, "nonce") != nonce {
		return Identity{}, "", time.Time{}, fmt.Errorf("%w: nonce が一致しません", ErrInvalidToken)
	}
	role := p.roleOf(claims)
	if role == RoleNone {
		return Identity{}, "", time.Time{}, ErrNoRole
	}
	name := claimString(claims, "name")
	if name == "" {
		name = claimString(claims, "email")
	}
	if name == "" {
		name = idt.Subject
	}
	return Identity{Issuer: p.issuer, Subject: idt.Subject, Name: name, Role: role}, tok.IDToken, idt.Expiry, nil
}

// verifyRaw は、署名・issuer・audience・期限を検証する（Exchange と Verify の共通部分）。
func (p *Provider) verifyRaw(ctx context.Context, raw string) (*oidc.IDToken, error) {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	ctx = oidc.ClientContext(ctx, p.client)
	idt, err := p.verifier.Verify(ctx, raw)
	if err != nil {
		if strings.Contains(err.Error(), "token is expired") {
			return nil, fmt.Errorf("%w: %v", ErrExpired, err)
		}
		return nil, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	return idt, nil
}

// roleOf は、クレームの値からロールを決める。管理 > 承認 > 閲覧の順に優先し、
// どれにも一致しなければ RoleNone。値は完全一致で比べる。
func (p *Provider) roleOf(claims map[string]any) Role {
	values := claimStrings(claims, p.rolesClaim)
	has := func(list []string) bool {
		for _, v := range values {
			for _, want := range list {
				if v == want {
					return true
				}
			}
		}
		return false
	}
	switch {
	case has(p.admin):
		return RoleAdmin
	case has(p.approver):
		return RoleApprover
	case has(p.viewer):
		return RoleViewer
	default:
		return RoleNone
	}
}

// claimStrings は、クレームの値（文字列、または文字列の配列）を返す。ドットでネストを辿る。
func claimStrings(claims map[string]any, path string) []string {
	v, ok := claimPath(claims, path)
	if !ok {
		return nil
	}
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return t
	default:
		return nil
	}
}

// claimString は、クレームの値を文字列として返す（なければ空文字列）。
func claimString(claims map[string]any, path string) string {
	v, ok := claimPath(claims, path)
	if !ok {
		return ""
	}
	s, _ := v.(string)
	return s
}

// claimFloat は、クレームの値を数値として返す（JSON の数値は float64）。
func claimFloat(claims map[string]any, key string) (float64, bool) {
	v, ok := claims[key]
	if !ok {
		return 0, false
	}
	f, ok := v.(float64)
	return f, ok
}

// claimPath は、ドット区切りの経路でクレームの値をたどる。
func claimPath(claims map[string]any, path string) (any, bool) {
	if path == "" {
		return nil, false
	}
	cur := any(claims)
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = m[part]; !ok {
			return nil, false
		}
	}
	return cur, true
}

// ValidateIssuer は、issuer のURLが設定として妥当かを確かめる。
// https であること（環回だけは開発用に http を認める）。認証情報・クエリ・断片を含まないこと。
func ValidateIssuer(raw string) error {
	return validateURL(raw, true)
}

// validateEndpoint は、IdP が検出文書で示したエンドポイントのURLを確かめる。
func validateEndpoint(raw string) error {
	return validateURL(raw, true)
}

// validateURL は、IdP の URL の共通の制約を確かめる。
// 環回の http は、開発と試験のためにだけ認める（環境変数で指定する issuer）。
func validateURL(raw string, allowLoopbackHTTP bool) error {
	if strings.ContainsAny(raw, " \t\r\n") {
		return errors.New("URL に空白を含めることはできません")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("URL を解析できません")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !allowLoopbackHTTP || !isLoopbackHost(u.Hostname()) {
			return errors.New("URL は https で始めてください（環回のホストだけ http を認めます）")
		}
	default:
		return errors.New("URL は https で始めてください")
	}
	if u.User != nil {
		return errors.New("URL に認証情報を含めることはできません")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("URL にクエリやフラグメントを含めることはできません")
	}
	return nil
}

// isLoopbackHost は、ホストが環回（localhost、127.0.0.1、::1）かどうか。
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
