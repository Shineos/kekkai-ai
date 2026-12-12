package sso

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// mockIdP は、試験用の OpenID Provider。検出文書・JWKS・トークンエンドポイントを返す。
type mockIdP struct {
	server *httptest.Server
	key    *rsa.PrivateKey
	kid    string
	// alg は、署名のアルゴリズム（既定 RS256。alg none や HS256 の試験で差し替える）。
	alg string
	// claims は、発行する ID トークンのクレーム（iss・aud・exp は既定値に上書きされる）。
	claims map[string]any
	// tokenStatus は、トークンエンドポイントの応答のステータス（既定 200）。
	tokenStatus int
	mu          sync.Mutex
}

const mockClientID = "kekkai-test-client"

func newMockIdP(t *testing.T) *mockIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &mockIdP{key: key, kid: "test-key-1", alg: "RS256", tokenStatus: http.StatusOK}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		issuer := p.server.URL
		json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 issuer,
			"authorization_endpoint": issuer + "/auth",
			"token_endpoint":         issuer + "/token",
			"jwks_uri":               issuer + "/keys",
		})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		pub := p.key.Public().(*rsa.PublicKey)
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "kid": p.kid, "alg": "RS256", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		p.mu.Lock()
		status, claims := p.tokenStatus, p.claims
		p.mu.Unlock()
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		if r.PostForm.Get("code") == "" || r.PostForm.Get("code_verifier") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		tok := p.token(claims)
		json.NewEncoder(w).Encode(map[string]any{"id_token": tok, "token_type": "Bearer"})
	})
	p.server = httptest.NewServer(mux)
	t.Cleanup(p.server.Close)
	return p
}

// claim は、既定のクレーム（iss・aud・exp・iat・sub・nonce）に上書きを重ねて返す。
func (p *mockIdP) claim(overrides map[string]any) map[string]any {
	c := map[string]any{
		"iss": p.server.URL, "aud": mockClientID, "sub": "user-1",
		"iat": time.Now().Add(-time.Minute).Unix(), "exp": time.Now().Add(time.Hour).Unix(),
		"name": "山田 太郎", "nonce": "nonce-1",
		"groups": []string{"kekkai-viewer"},
	}
	for k, v := range overrides {
		c[k] = v
	}
	return c
}

// token は、クレームに署名した JWT を返す（alg が RS256 以外のときは、その形の署名を作る）。
func (p *mockIdP) token(overrides map[string]any) string {
	header := map[string]any{"alg": p.alg, "typ": "JWT", "kid": p.kid}
	claims := p.claim(overrides)
	hb, _ := json.Marshal(header)
	cb, _ := json.Marshal(claims)
	signing := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	switch p.alg {
	case "none":
		return signing + "."
	case "HS256":
		// 公開鍵を HMAC の鍵に使った署名（アルゴリズム混同の試験）。
		return signing + "." + base64.RawURLEncoding.EncodeToString(hmacSHA256(pubPEM(p.key), []byte(signing)))
	default:
		sum := rsaSign(p.key, signing)
		return signing + "." + base64.RawURLEncoding.EncodeToString(sum)
	}
}

// testConfig は、モックに合わせた Config。
func (p *mockIdP) testConfig() Config {
	return Config{
		Issuer: p.server.URL, ClientID: mockClientID,
		Scopes: []string{"openid", "profile", "email"}, RolesClaim: "groups",
		AdminRoles: []string{"kekkai-admin"}, ApproverRoles: []string{"kekkai-approver"},
		ViewerRoles: []string{"kekkai-viewer"},
	}
}

// newTestProvider は、検出を済ませた Provider を返す。
func (p *mockIdP) newTestProvider(t *testing.T) *Provider {
	t.Helper()
	m := NewManager(p.testConfig(), NewHTTPClient(5*time.Second), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pv, err := m.discover(ctx)
	if err != nil {
		t.Fatalf("検出できません: %v", err)
	}
	return pv
}

// 有効な ID トークンから、issuer・subject・表示名・ロールを取り出せる。
func TestVerifyRoles(t *testing.T) {
	idp := newMockIdP(t)
	p := idp.newTestProvider(t)
	cases := []struct {
		name string
		role string
		want Role
	}{
		{"閲覧", "kekkai-viewer", RoleViewer},
		{"承認", "kekkai-approver", RoleApprover},
		{"管理", "kekkai-admin", RoleAdmin},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id, err := p.Verify(context.Background(), idp.token(map[string]any{"groups": []string{"other", tc.role}}))
			if err != nil {
				t.Fatalf("検証できません: %v", err)
			}
			if id.Role != tc.want || id.Subject != "user-1" || id.Name != "山田 太郎" || id.Issuer != idp.server.URL {
				t.Errorf("実行者が違います: %+v", id)
			}
			if id.Fingerprint() != "oidc:user-1" {
				t.Errorf("指紋が違います: %q", id.Fingerprint())
			}
		})
	}
	// 優先順位: 管理 > 承認 > 閲覧。
	id, err := p.Verify(context.Background(), idp.token(map[string]any{"groups": []string{"kekkai-viewer", "kekkai-approver", "kekkai-admin"}}))
	if err != nil || id.Role != RoleAdmin {
		t.Errorf("優先順位が違います: %v %v", id.Role, err)
	}
	// 表示名がないときは email、それもなければ sub。
	id, err = p.Verify(context.Background(), idp.token(map[string]any{"name": "", "email": "taro@example.com"}))
	if err != nil || id.Name != "taro@example.com" {
		t.Errorf("表示名の代わりが違います: %q %v", id.Name, err)
	}
}

// 不正なトークンは拒む（署名アルゴリズムの混同・issuer・audience・期限・未来の nbf・ロールなし）。
func TestVerifyRejects(t *testing.T) {
	idp := newMockIdP(t)
	p := idp.newTestProvider(t)
	ctx := context.Background()

	if _, err := p.Verify(ctx, idp.token(map[string]any{"groups": []string{"kekkai-admin"}})); err != nil {
		t.Fatalf("前提のトークンが通りません: %v", err)
	}
	idp.alg = "none"
	if _, err := p.Verify(ctx, idp.token(nil)); err == nil {
		t.Error("alg=none が通りました")
	}
	idp.alg = "HS256"
	if _, err := p.Verify(ctx, idp.token(nil)); err == nil {
		t.Error("HS256（公開鍵を HMAC の鍵にした署名）が通りました")
	}
	idp.alg = "RS256"
	for name, claims := range map[string]map[string]any{
		"issuer の不一致":   {"iss": "https://other.example.com"},
		"audience の不一致": {"aud": "another-client"},
		"期限切れ":          {"exp": time.Now().Add(-time.Minute).Unix()},
		"nbf が未来":       {"nbf": time.Now().Add(10 * time.Minute).Unix()},
		"ロールなし":         {"groups": []string{"other"}},
	} {
		if _, err := p.Verify(ctx, idp.token(claims)); err == nil {
			t.Errorf("%s のトークンが通りました", name)
		}
	}
	if _, err := p.Verify(ctx, "a.b.c"); err == nil {
		t.Error("JWT でない文字列が通りました")
	}
	if _, err := p.Verify(ctx, strings.Repeat("a", MaxTokenLength+1)); err == nil {
		t.Error("長すぎるトークンが通りました")
	}
}

// 認可コードの交換では、nonce の一致を確かめる。トークンエンドポイントの 4xx は不正なコードとして扱う。
func TestExchange(t *testing.T) {
	idp := newMockIdP(t)
	p := idp.newTestProvider(t)
	ctx := context.Background()

	id, tok, exp, err := p.Exchange(ctx, "code-1", "verifier-1", "https://kekkai.example.com/admin/", "nonce-1")
	if err != nil {
		t.Fatalf("交換できません: %v", err)
	}
	if tok == "" || id.Role != RoleViewer || !exp.After(time.Now()) {
		t.Errorf("交換の結果が違います: %+v %v", id, exp)
	}
	if _, _, _, err := p.Exchange(ctx, "code-1", "verifier-1", "https://kekkai.example.com/admin/", "other-nonce"); err == nil {
		t.Error("nonce が違うのに交換できました")
	}
	idp.tokenStatus = http.StatusBadRequest
	if _, _, _, err := p.Exchange(ctx, "code-1", "verifier-1", "https://kekkai.example.com/admin/", "nonce-1"); err == nil {
		t.Error("トークンエンドポイントが 400 なのに交換できました")
	}
}

// issuer と、IdP が示したエンドポイントの URL の制約を確かめる。
func TestValidateURLs(t *testing.T) {
	for _, ok := range []string{"https://accounts.google.com", "http://127.0.0.1:8080", "http://localhost:8080", "http://[::1]:8080"} {
		if err := ValidateIssuer(ok); err != nil {
			t.Errorf("%s を拒みました: %v", ok, err)
		}
	}
	for _, bad := range []string{"http://example.com", "https://user:pass@example.com", "https://example.com/?q=1", "https://example.com/#f", "ftp://example.com", "https://", "https://exa mple.com"} {
		if err := ValidateIssuer(bad); err == nil {
			t.Errorf("%s を通しました", bad)
		}
	}
}

// 管理ロールが設定されているか（管理 API を SSO で使えるか）。
func TestAdminEnabled(t *testing.T) {
	if got := (Config{}).AdminEnabled(); got {
		t.Error("管理ロールが空なのに有効になりました")
	}
	if got := (Config{AdminRoles: []string{"x"}}).AdminEnabled(); !got {
		t.Error("管理ロールがあるのに無効になりました")
	}
}

// 署名は RSA-SHA256（テスト用の簡易実装）。
func rsaSign(key *rsa.PrivateKey, msg string) []byte {
	h := sha256.Sum256([]byte(msg))
	sum, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:])
	if err != nil {
		panic(err)
	}
	return sum
}

// hmacSHA256 は、HMAC-SHA256（アルゴリズム混同の試験用）。
func hmacSHA256(key, msg []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(msg)
	return mac.Sum(nil)
}

// pubPEM は、公開鍵を PEM にする（HMAC の鍵として使う文字列）。
func pubPEM(key *rsa.PrivateKey) []byte {
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		panic(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}
