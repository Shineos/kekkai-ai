// KEKKAI_OTLP_* 環境変数の読み込みの試験。
package config

import (
	"strings"
	"testing"
	"time"
)

// 基本のキー（審査用と承認用）。OTLP の試験のために設定しておく。
func otlpBaseKeys(t *testing.T) {
	t.Helper()
	t.Setenv(EnvEvaluatorKeys, "evaluator-key-0123456789abcdef0123456789abcdef")
	t.Setenv(EnvApproverKeys, "approver-key-0123456789abcdef0123456789abcdef")
	for _, k := range []string{
		EnvListenAddr, EnvPolicyPath, EnvDBPath, EnvRateLimitRPS, EnvRetentionDays, EnvLLMTimeoutMS,
		EnvLLMSlots, EnvGuardLLMSlots, EnvLLMURL, EnvGuardLLMURL, EnvLLMKey,
		EnvSlackWebhookURL, EnvOTLPEndpoint, EnvOTLPHeaders, EnvOTLPTLSSkipVerify, EnvOTLPMetricsIntervalMS,
		EnvAuditExport, EnvAuditExportIntervalMS,
	} {
		t.Setenv(k, "")
	}
}

// TestFromEnvOTLPDisabled は、エンドポイントが未設定なら無効（既定）であることを確かめる。
func TestFromEnvOTLPDisabled(t *testing.T) {
	otlpBaseKeys(t)
	c, _, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.OTLPEndpoint != "" || c.OTLPMetricsInterval != 0 || c.OTLPTLSSkipVerify {
		t.Errorf("未設定なのに書き出しの設定が読めました: %+v", c)
	}
}

// TestFromEnvOTLPEnabled は、エンドポイントを設定したときの読み込みを確かめる。
func TestFromEnvOTLPEnabled(t *testing.T) {
	otlpBaseKeys(t)
	t.Setenv(EnvOTLPEndpoint, "http://localhost:4318")
	t.Setenv(EnvOTLPHeaders, "Authorization=Bearer abc123secret, X-Trace-Tenant = team-a")
	c, _, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.OTLPEndpoint != "http://localhost:4318" {
		t.Errorf("エンドポイントが違います: %q", c.OTLPEndpoint)
	}
	if got := c.OTLPHeaders["Authorization"]; got != "Bearer abc123secret" {
		t.Errorf("ヘッダが違います: %v", c.OTLPHeaders)
	}
	if got := c.OTLPHeaders["X-Trace-Tenant"]; got != "team-a" {
		t.Errorf("ヘッダが違います: %v", c.OTLPHeaders)
	}
	if c.OTLPMetricsInterval != time.Minute {
		t.Errorf("間隔の既定値が違います: %v", c.OTLPMetricsInterval)
	}
	// 間隔の指定（1秒〜1時間の範囲）。
	t.Setenv(EnvOTLPMetricsIntervalMS, "2000")
	if c, _, err = FromEnv(); err != nil || c.OTLPMetricsInterval != 2*time.Second {
		t.Errorf("間隔が読めません: %v %v", c, err)
	}
	t.Setenv(EnvOTLPTLSSkipVerify, "yes")
	if c, _, err = FromEnv(); err != nil || !c.OTLPTLSSkipVerify {
		t.Errorf("証明書の検証を省けません: %v %v", c, err)
	}
}

// TestFromEnvOTLPErrors は、誤った設定が起動を拒むことを確かめる。
// エラーメッセージには値（認証情報を含みうる）を出さない。
func TestFromEnvOTLPErrors(t *testing.T) {
	otlpBaseKeys(t)
	t.Setenv(EnvOTLPEndpoint, "ftp://collector:4318")
	if _, _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), EnvOTLPEndpoint) {
		t.Errorf("http以外のURLを拒めません: %v", err)
	}
	t.Setenv(EnvOTLPEndpoint, "http://")
	if _, _, err := FromEnv(); err == nil {
		t.Error("ホストのないURLを拒めません")
	}
	t.Setenv(EnvOTLPEndpoint, "http://user:secret-password@collector:4318")
	if _, _, err := FromEnv(); err == nil || strings.Contains(err.Error(), "secret-password") {
		t.Errorf("認証情報つきのURLを拒めません（値が漏れる）: %v", err)
	}
	t.Setenv(EnvOTLPEndpoint, "http://collector:4318")
	t.Setenv(EnvOTLPHeaders, "Authorization=Bearer abc123secret")
	t.Setenv(EnvOTLPHeaders, "noequals")
	if _, _, err := FromEnv(); err == nil || strings.Contains(err.Error(), "abc123secret") {
		t.Errorf("key=value の形式でないヘッダを拒めません（値が漏れる）: %v", err)
	}
	t.Setenv(EnvOTLPHeaders, "bad name=1")
	if _, _, err := FromEnv(); err == nil {
		t.Error("空白を含むヘッダ名を拒めません")
	}
	t.Setenv(EnvOTLPHeaders, "A=1,a=2")
	if _, _, err := FromEnv(); err == nil {
		t.Error("同じヘッダ名を2回読めます")
	}
	t.Setenv(EnvOTLPHeaders, "X-Ok=1")
	t.Setenv(EnvOTLPMetricsIntervalMS, "500")
	if _, _, err := FromEnv(); err == nil {
		t.Error("短すぎる間隔を指定できます")
	}
	t.Setenv(EnvOTLPMetricsIntervalMS, "3600001")
	if _, _, err := FromEnv(); err == nil {
		t.Error("長すぎる間隔を指定できます")
	}
	t.Setenv(EnvOTLPMetricsIntervalMS, "")
	t.Setenv(EnvOTLPTLSSkipVerify, "maybe")
	if _, _, err := FromEnv(); err == nil {
		t.Error("TLSの検証を省く設定に文字列を読めます")
	}
}

// TestFromEnvAuditExport は、監査イベントの外部への書き出しの設定の読み込みを確かめる。
func TestFromEnvAuditExport(t *testing.T) {
	otlpBaseKeys(t)
	t.Setenv(EnvOTLPEndpoint, "http://localhost:4318")
	// 既定は書き出さない。
	c, _, err := FromEnv()
	if err != nil || c.AuditExport != "" || c.AuditExportInterval != 0 {
		t.Fatalf("既定で書き出しが有効です: %q %v %v", c.AuditExport, c.AuditExportInterval, err)
	}
	t.Setenv(EnvAuditExport, "otlp")
	c, _, err = FromEnv()
	if err != nil || c.AuditExport != "otlp" || c.AuditExportInterval != 5*time.Second {
		t.Errorf("設定が読めません: %q %v %v", c.AuditExport, c.AuditExportInterval, err)
	}
	t.Setenv(EnvAuditExportIntervalMS, "2000")
	if c, _, err = FromEnv(); err != nil || c.AuditExportInterval != 2*time.Second {
		t.Errorf("間隔が読めません: %v %v", c.AuditExportInterval, err)
	}
	// OTLP の基点がないときは、otlp を選べない。
	t.Setenv(EnvOTLPEndpoint, "")
	if _, _, err = FromEnv(); err == nil {
		t.Error("OTLP の基点がないのに otlp を選べます")
	}
	t.Setenv(EnvOTLPEndpoint, "http://localhost:4318")
	t.Setenv(EnvAuditExport, "webhook")
	if _, _, err = FromEnv(); err == nil {
		t.Error("知らない書き出し方法を選べます")
	}
	t.Setenv(EnvAuditExport, "otlp")
	t.Setenv(EnvAuditExportIntervalMS, "500")
	if _, _, err = FromEnv(); err == nil {
		t.Error("短すぎる間隔を指定できます")
	}
}
