package config

import (
	"os"
	"path/filepath"
	"testing"
)

// setOIDCEnv は、SSO の環境変数を一括で設定する（空の値は取り除く）。
func setOIDCEnv(t *testing.T, values map[string]string) {
	t.Helper()
	t.Setenv(EnvEvaluatorKeys, "evaluator-key-0123456789abcdef0123456789abcdef")
	for _, name := range []string{
		EnvOIDCIssuer, EnvOIDCClientID, EnvOIDCClientSecret, EnvOIDCClientSecretFile,
		EnvOIDCScopes, EnvOIDCRolesClaim, EnvOIDCAdminRoles, EnvOIDCApproverRoles, EnvOIDCViewerRoles,
	} {
		t.Setenv(name, "")
	}
	for k, v := range values {
		t.Setenv(k, v)
	}
}

// issuer が未設定なら SSO は無効で、既定の動作のまま。
func TestFromEnvOIDCDisabled(t *testing.T) {
	setOIDCEnv(t, nil)
	c, _, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.OIDCIssuer != "" || c.OIDCClientID != "" || len(c.OIDCScopes) != 0 {
		t.Errorf("SSO が無効なのに値が入っています: %+v", c)
	}
}

// 有効な設定は、既定の scope とクレーム名で読み込める。
func TestFromEnvOIDCEnabled(t *testing.T) {
	setOIDCEnv(t, map[string]string{
		EnvOIDCIssuer:        "https://sso.example.com/realms/main",
		EnvOIDCClientID:      "kekkai",
		EnvOIDCApproverRoles: "kekkai-approver, platform-admins",
		EnvOIDCViewerRoles:   "kekkai-viewer",
	})
	c, _, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.OIDCIssuer != "https://sso.example.com/realms/main" || c.OIDCClientID != "kekkai" {
		t.Errorf("issuer か client_id が違います: %+v", c)
	}
	if len(c.OIDCScopes) != 3 || c.OIDCScopes[0] != "openid" {
		t.Errorf("既定の scope が違います: %v", c.OIDCScopes)
	}
	if c.OIDCRolesClaim != "groups" {
		t.Errorf("既定のクレーム名が違います: %q", c.OIDCRolesClaim)
	}
	if len(c.OIDCApproverRoles) != 2 || len(c.OIDCViewerRoles) != 1 {
		t.Errorf("ロールの値が違います: %v %v", c.OIDCApproverRoles, c.OIDCViewerRoles)
	}
}

// クレーム名はネストを指定でき、scope は明示できる。
func TestFromEnvOIDCCustom(t *testing.T) {
	setOIDCEnv(t, map[string]string{
		EnvOIDCIssuer:      "http://localhost:8081",
		EnvOIDCClientID:    "kekkai",
		EnvOIDCScopes:      "openid, groups",
		EnvOIDCRolesClaim:  "realm_access.roles",
		EnvOIDCAdminRoles:  "kekkai-admin",
		EnvOIDCViewerRoles: "kekkai-viewer",
	})
	c, _, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.OIDCScopes) != 2 || c.OIDCScopes[1] != "groups" || c.OIDCRolesClaim != "realm_access.roles" {
		t.Errorf("scope かクレーム名が違います: %v %q", c.OIDCScopes, c.OIDCRolesClaim)
	}
}

// クライアントシークレットはファイルからも読める（前後の空白は落とす）。
func TestFromEnvOIDCSecretFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("  s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setOIDCEnv(t, map[string]string{
		EnvOIDCIssuer:           "https://sso.example.com",
		EnvOIDCClientID:         "kekkai",
		EnvOIDCClientSecretFile: path,
		EnvOIDCViewerRoles:      "kekkai-viewer",
	})
	c, _, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.OIDCClientSecret != "s3cret" {
		t.Errorf("シークレットを読めません: %q", c.OIDCClientSecret)
	}
}

// 設定の誤りは起動時にエラーにする（値そのものは出さない）。
func TestFromEnvOIDCErrors(t *testing.T) {
	cases := []struct {
		name   string
		values map[string]string
	}{
		{"issuer が http の外部", map[string]string{
			EnvOIDCIssuer: "http://sso.example.com", EnvOIDCClientID: "kekkai", EnvOIDCViewerRoles: "v"}},
		{"issuer に認証情報", map[string]string{
			EnvOIDCIssuer: "https://u:p@sso.example.com", EnvOIDCClientID: "kekkai", EnvOIDCViewerRoles: "v"}},
		{"client_id がない", map[string]string{
			EnvOIDCIssuer: "https://sso.example.com", EnvOIDCViewerRoles: "v"}},
		{"ロールの値がない", map[string]string{
			EnvOIDCIssuer: "https://sso.example.com", EnvOIDCClientID: "kekkai"}},
		{"ロールの値の重複", map[string]string{
			EnvOIDCIssuer: "https://sso.example.com", EnvOIDCClientID: "kekkai",
			EnvOIDCAdminRoles: "same", EnvOIDCApproverRoles: "same"}},
		{"openid のない scope", map[string]string{
			EnvOIDCIssuer: "https://sso.example.com", EnvOIDCClientID: "kekkai",
			EnvOIDCScopes: "profile", EnvOIDCViewerRoles: "v"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setOIDCEnv(t, tc.values)
			if _, _, err := FromEnv(); err == nil {
				t.Error("誤った設定が通りました")
			}
		})
	}

	// シークレットの二重指定と、読めないファイル。
	setOIDCEnv(t, map[string]string{
		EnvOIDCIssuer: "https://sso.example.com", EnvOIDCClientID: "kekkai",
		EnvOIDCClientSecret: "a", EnvOIDCClientSecretFile: "/nonexistent", EnvOIDCViewerRoles: "v",
	})
	if _, _, err := FromEnv(); err == nil {
		t.Error("シークレットの二重指定が通りました")
	}
	setOIDCEnv(t, map[string]string{
		EnvOIDCIssuer: "https://sso.example.com", EnvOIDCClientID: "kekkai",
		EnvOIDCClientSecretFile: filepath.Join(t.TempDir(), "missing"), EnvOIDCViewerRoles: "v",
	})
	if _, _, err := FromEnv(); err == nil {
		t.Error("読めないファイルが通りました")
	}
}
