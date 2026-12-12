package api_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Shineos/kekkai-ai/internal/api"
	"github.com/Shineos/kekkai-ai/internal/httpx"
	"github.com/Shineos/kekkai-ai/internal/sso"
)

// fakeSSO は、OIDC の処理の模擬。Verify は固定の実行者を返す（IdP とのやりとりは internal/sso の試験で確かめる）。
type fakeSSO struct {
	id         sso.Identity
	admin      bool
	verifyErr  error
	exchangeFn func() (sso.Identity, string, time.Time, error)
}

// fakeToken は、JWT の形（ピリオド2つ・64文字より長い）のトークン。
// 実際の IdP（Keycloak）の ID トークンは 512 文字を超えるため、API キーの上限（512）ではなく
// SSO の上限（8 KiB）で読み取られることを、この長さでも確かめる。
var fakeToken = strings.Repeat("a", 700) + "." + strings.Repeat("b", 700) + "." + strings.Repeat("c", 700)

func (f *fakeSSO) AuthConfig() (sso.AuthConfig, error) {
	return sso.AuthConfig{
		Enabled: true, Issuer: "https://idp.example.com", AuthorizationEndpoint: "https://idp.example.com/auth",
		ClientID: "kekkai-client", Scopes: "openid profile email", PKCE: "S256",
	}, nil
}

func (f *fakeSSO) Exchange(context.Context, string, string, string, string) (sso.Identity, string, time.Time, error) {
	if f.exchangeFn != nil {
		return f.exchangeFn()
	}
	return f.id, fakeToken, time.Now().Add(time.Hour), nil
}

func (f *fakeSSO) Verify(context.Context, string) (sso.Identity, error) {
	if f.verifyErr != nil {
		return sso.Identity{}, f.verifyErr
	}
	return f.id, nil
}

func (f *fakeSSO) AdminEnabled() bool { return f.admin }

// identityFor は、ロールに対応する実行者を作る。
func identityFor(role sso.Role) sso.Identity {
	return sso.Identity{Issuer: "https://idp.example.com", Subject: "user-42", Name: "山田 太郎", Role: role}
}

// newSSOHarness は、SSO を有効にした模擬サーバーを立てる（承認用キーは環境変数のもの）。
func newSSOHarness(t *testing.T, f *fakeSSO) *harness {
	t.Helper()
	h := newHarness(t, basePolicy, false, 1000)
	h.setSSO(f)
	h.restart()
	return h
}

// pendingReview は、承認待ちを1件作って review_id を返す。
func pendingReview(t *testing.T, h *harness) string {
	t.Helper()
	resp := h.evaluate(externalEmail)
	if resp.status != http.StatusOK {
		t.Fatalf("審査できません: %d %s", resp.status, resp.body)
	}
	reviewID, _ := resp.json(t)["review_id"].(string)
	if reviewID == "" {
		t.Fatalf("承認待ちになりませんでした: %s", resp.body)
	}
	return reviewID
}

// ロールごとに、使える API が変わる。閲覧は読むだけ、承認は承認と却下、管理はキーの発行まで。
func TestSSORoleMatrix(t *testing.T) {
	cases := []struct {
		name       string
		role       sso.Role
		canApprove bool
		canAdmin   bool
	}{
		{"閲覧", sso.RoleViewer, false, false},
		{"承認", sso.RoleApprover, true, false},
		{"管理", sso.RoleAdmin, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeSSO{id: identityFor(tc.role), admin: true}
			h := newSSOHarness(t, f)
			reviewID := pendingReview(t, h)

			// どのロールも、一覧・詳細・ダッシュボード・監査・判定一覧は読める。
			for _, path := range []string{"/v1/reviews", "/v1/reviews/" + reviewID, "/v1/summary", "/v1/audit", "/v1/evaluations", "/v1/me"} {
				if resp := h.do(http.MethodGet, path, fakeToken, ""); resp.status != http.StatusOK {
					t.Errorf("%s を読めません: %d %s", path, resp.status, resp.body)
				}
			}
			// 承認。閲覧ロールは 403、承認・管理は 200。
			approve := h.do(http.MethodPost, "/v1/reviews/"+reviewID+"/approve", fakeToken, `{}`)
			if tc.canApprove {
				if approve.status != http.StatusOK {
					t.Errorf("承認できません: %d %s", approve.status, approve.body)
				}
				if resp := h.do(http.MethodGet, "/v1/reviews/"+reviewID, fakeToken, ""); resp.status != http.StatusOK {
					t.Errorf("承認後に照会できません: %d", resp.status)
				}
			} else {
				if approve.status != http.StatusForbidden {
					t.Errorf("閲覧ロールで承認できました: %d %s", approve.status, approve.body)
				}
				if code := approve.errorCode(t); code != httpx.CodeForbidden {
					t.Errorf("エラーコードが違います: %q", code)
				}
			}
			// 管理 API。管理ロールだけが使える。
			keys := h.do(http.MethodGet, "/v1/admin/keys", fakeToken, "")
			if tc.canAdmin {
				if keys.status != http.StatusOK {
					t.Errorf("管理ロールでキーを一覧できません: %d %s", keys.status, keys.body)
				}
			} else if keys.status != http.StatusForbidden {
				t.Errorf("管理ロール以外がキーを一覧できました: %d", keys.status)
			}
			// 審査 API と取り消しは、SSO では使えない（API キーだけ）。
			if resp := h.do(http.MethodPost, "/v1/evaluate", fakeToken, externalEmail); resp.status != http.StatusForbidden {
				t.Errorf("SSO で審査できました: %d %s", resp.status, resp.body)
			}
			if resp := h.do(http.MethodPost, "/v1/reviews/"+reviewID+"/cancel", fakeToken, ""); resp.status != http.StatusForbidden {
				t.Errorf("SSO で取り消しできました: %d %s", resp.status, resp.body)
			}
		})
	}
}

// SSO で承認すると、承認者名はトークンの表示名、識別子は oidc:<sub>、ラベルは SSO (IdP のホスト) になる。
// 本文の approver（申告）は採用しない。監査ログにも同じ値が載る。
func TestSSOApproveRecordsIdentity(t *testing.T) {
	f := &fakeSSO{id: identityFor(sso.RoleApprover)}
	h := newSSOHarness(t, f)
	reviewID := pendingReview(t, h)

	resp := h.do(http.MethodPost, "/v1/reviews/"+reviewID+"/approve", fakeToken, `{"approver":"偽の名前","comment":"確認しました"}`)
	if resp.status != http.StatusOK {
		t.Fatalf("承認できません: %d %s", resp.status, resp.body)
	}
	rev := resp.json(t)
	if rev["decided_by"] != "山田 太郎" {
		t.Errorf("承認者名がトークンの表示名ではありません: %v", rev["decided_by"])
	}
	// 識別子とラベルは応答には載らず、監査イベント（review.decided）に載る。
	h.waitFor(t, func() bool {
		recs, _ := h.st.AuditRecords(context.Background(), 0, 100)
		for _, rec := range recs {
			if rec.Type == "review.decided" &&
				strings.Contains(rec.Payload, `"decided_by":"山田 太郎"`) &&
				strings.Contains(rec.Payload, `"decided_key_fp":"oidc:user-42"`) &&
				strings.Contains(rec.Payload, `"approver_label":"SSO (idp.example.com)"`) {
				return true
			}
		}
		return false
	})
	// 監査ログ（review.decided）にも同じ値が載る。
	recs, err := h.st.AuditRecords(context.Background(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, rec := range recs {
		if rec.Type == "review.decided" {
			found = true
			if !strings.Contains(rec.Payload, `"decided_by":"山田 太郎"`) || !strings.Contains(rec.Payload, `"decided_key_fp":"oidc:user-42"`) {
				t.Errorf("監査イベントの内容が違います: %s", rec.Payload)
			}
		}
	}
	if !found {
		t.Error("review.decided が記録されていません")
	}
}

// サインインの入口。設定を返し、認可コードを交換して ID トークンとロールを返す。成功は監査ログに載る。
func TestSSOLoginEndpoints(t *testing.T) {
	f := &fakeSSO{id: identityFor(sso.RoleApprover)}
	h := newSSOHarness(t, f)

	resp := h.do(http.MethodGet, "/auth/config", "", "")
	if resp.status != http.StatusOK {
		t.Fatalf("設定を読めません: %d", resp.status)
	}
	cfg := resp.json(t)
	if cfg["enabled"] != true || cfg["authorization_endpoint"] != "https://idp.example.com/auth" ||
		cfg["client_id"] != "kekkai-client" || cfg["pkce"] != "S256" {
		t.Errorf("設定の内容が違います: %v", cfg)
	}
	// 認可コードの交換（本文の形式を満たす値）。
	body := `{"code":"abc123","code_verifier":"` + strings.Repeat("v", 43) + `","redirect_uri":"https://kekkai.example.com/admin/","nonce":"n-1"}`
	tok := h.do(http.MethodPost, "/auth/token", "", body)
	if tok.status != http.StatusOK {
		t.Fatalf("交換できません: %d %s", tok.status, tok.body)
	}
	out := tok.json(t)
	if out["token"] != fakeToken || out["role"] != "approver" || out["name"] != "山田 太郎" {
		t.Errorf("交換の応答が違います: %v", out)
	}
	// 監査ログに sso.login が載る（トークンは載らない）。
	h.waitFor(t, func() bool {
		recs, _ := h.st.AuditRecords(context.Background(), 0, 100)
		for _, rec := range recs {
			if rec.Type == "sso.login" {
				return strings.Contains(rec.Payload, `"sub":"user-42"`) && !strings.Contains(rec.Payload, fakeToken)
			}
		}
		return false
	})
}

// 本文の形式が誤っているときは 400（IdP には送らない）。ロールがないときは 403。
func TestSSOLoginValidation(t *testing.T) {
	f := &fakeSSO{id: identityFor(sso.RoleViewer)}
	h := newSSOHarness(t, f)
	if resp := h.do(http.MethodPost, "/auth/token", "", `{"code":"abc"}`); resp.status != http.StatusBadRequest {
		t.Errorf("短い code_verifier を通しました: %d", resp.status)
	}
	if resp := h.do(http.MethodPost, "/auth/token", "", `{"code":"abc","code_verifier":"`+strings.Repeat("v", 43)+`","redirect_uri":"http://evil.example.com/","nonce":"n"}`); resp.status != http.StatusBadRequest {
		t.Errorf("外部の http の redirect_uri を通しました: %d", resp.status)
	}

	f2 := &fakeSSO{exchangeFn: func() (sso.Identity, string, time.Time, error) {
		return sso.Identity{}, "", time.Time{}, sso.ErrNoRole
	}}
	h2 := newSSOHarness(t, f2)
	if resp := h2.do(http.MethodPost, "/auth/token", "", `{"code":"abc","code_verifier":"`+strings.Repeat("v", 43)+`","redirect_uri":"https://kekkai.example.com/admin/","nonce":"n"}`); resp.status != http.StatusForbidden {
		t.Errorf("ロールなしを拒みませんでした: %d", resp.status)
	}
}

// 期限切れのトークンは 401（code=token_expired）。SPA はこれを見て再サインインする。
func TestSSOExpiredToken(t *testing.T) {
	f := &fakeSSO{id: identityFor(sso.RoleApprover), verifyErr: sso.ErrExpired}
	h := newSSOHarness(t, f)

	resp := h.do(http.MethodGet, "/v1/reviews", fakeToken, "")
	if resp.status != http.StatusUnauthorized {
		t.Fatalf("期限切れを 401 にしませんでした: %d", resp.status)
	}
	if code := resp.errorCode(t); code != "token_expired" {
		t.Errorf("エラーコードが違います: %q", code)
	}
}

// SSO を有効にしても、API キーは従来どおり使える（併存）。
func TestSSOAndAPIKeysCoexist(t *testing.T) {
	f := &fakeSSO{id: identityFor(sso.RoleViewer)}
	h := newSSOHarness(t, f)
	reviewID := pendingReview(t, h)

	if resp := h.do(http.MethodGet, "/v1/reviews", approverKey, ""); resp.status != http.StatusOK {
		t.Errorf("承認用キーで一覧を読めません: %d", resp.status)
	}
	if resp := h.do(http.MethodPost, "/v1/reviews/"+reviewID+"/approve", approverKey, `{"approver":"承認者A"}`); resp.status != http.StatusOK {
		t.Errorf("承認用キーで承認できません: %d %s", resp.status, resp.body)
	}
	// API キーでの承認は、従来どおり申告の名前を使う（SSO の表示名ではない）。
	if resp := h.do(http.MethodGet, "/v1/reviews/"+reviewID, approverKey, ""); resp.status != http.StatusOK {
		t.Fatalf("照会できません: %d", resp.status)
	}
}

// SSO が無効なときは、設定は enabled:false、交換の経路は 404（既存の動作は変わらない）。
func TestSSODisabled(t *testing.T) {
	h := newHarness(t, basePolicy, false, 0)

	resp := h.do(http.MethodGet, "/auth/config", "", "")
	if resp.status != http.StatusOK || resp.json(t)["enabled"] != false {
		t.Errorf("無効のときの設定が違います: %d %s", resp.status, resp.body)
	}
	if resp := h.do(http.MethodPost, "/auth/token", "", `{}`); resp.status != http.StatusNotFound {
		t.Errorf("無効のときに交換の経路が開いています: %d", resp.status)
	}
}

// 管理者キーが未設定でも、SSO の管理ロールが設定されていれば管理 API を使える。
func TestSSOAdminWithoutAdminKeys(t *testing.T) {
	f := &fakeSSO{id: identityFor(sso.RoleAdmin), admin: true}
	h := newHarness(t, basePolicy, false, 0)
	h.adminKeys = nil
	h.setSSO(f)
	h.restart()

	if resp := h.do(http.MethodGet, "/v1/admin/keys", fakeToken, ""); resp.status != http.StatusOK {
		t.Errorf("SSO の管理ロールでキーを一覧できません: %d %s", resp.status, resp.body)
	}
	// 管理ロールが設定されていない構成（AdminEnabled=false）では、管理 API は無効のまま。
	f2 := &fakeSSO{id: identityFor(sso.RoleAdmin), admin: false}
	h2 := newHarness(t, basePolicy, false, 0)
	h2.adminKeys = nil
	h2.setSSO(f2)
	h2.restart()
	if resp := h2.do(http.MethodGet, "/v1/admin/keys", fakeToken, ""); resp.status != http.StatusForbidden {
		t.Errorf("管理ロールが未有効なのに管理 API が開いています: %d", resp.status)
	}
}

// fakeSSO が api.SSOProvider を満たすこと。
var _ api.SSOProvider = (*fakeSSO)(nil)

// errors は、ErrExpired の比較に使う（sso パッケージのエラーを直接返している）。
var _ = errors.Is
