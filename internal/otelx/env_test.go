package otelx

import (
	"encoding/pem"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// OpenTelemetry の標準の環境変数（OTEL_*）のうち、Kekkai-AI が明示的に指定していない項目は SDK が読む。
// ここでは公開文書に書いたとおりに効くこと（効かないこと）を確かめる。
// プロセスで一度だけ読まれる環境変数（プロキシ、OTEL_RESOURCE_ATTRIBUTES、SSL_CERT_FILE）は、
// ほかの試験と同じバイナリで動かすと先に読まれてしまって差し替えられないため、envtest パッケージで試す。

// setEnvOrUnset は、環境変数を設定する（空なら取り除く）。試験が終わったら元に戻す。
func setEnvOrUnset(t *testing.T, key, value string) {
	t.Helper()
	prev, had := os.LookupEnv(key)
	if value == "" {
		os.Unsetenv(key)
	} else {
		os.Setenv(key, value)
	}
	t.Cleanup(func() {
		if had {
			os.Setenv(key, prev)
		} else {
			os.Unsetenv(key)
		}
	})
}

// TestStandardSamplerEnv は、OTEL_TRACES_SAMPLER（と OTEL_TRACES_SAMPLER_ARG）でスパンの
// サンプリングを変えられることを確かめる。既定は全件。メトリクスはサンプリングの影響を受けない。
func TestStandardSamplerEnv(t *testing.T) {
	cases := []struct {
		name       string
		sampler    string
		arg        string
		wantTraces bool
	}{
		{name: "既定は全件", wantTraces: true},
		{name: "always_off", sampler: "always_off", wantTraces: false},
		{name: "比率0", sampler: "parentbased_traceidratio", arg: "0", wantTraces: false},
		{name: "比率1", sampler: "parentbased_traceidratio", arg: "1.0", wantTraces: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cap := &capture{}
			srv := newCaptureServer(t, cap)
			setEnvOrUnset(t, "OTEL_TRACES_SAMPLER", tc.sampler)
			setEnvOrUnset(t, "OTEL_TRACES_SAMPLER_ARG", tc.arg)

			tel := newTracedTelemetry(t, srv.URL, func(o *Options) {
				o.MetricsInterval = time.Hour // 周期の書き出しを起こさない（後始末のときの1回だけにする）
			})
			emitOneSpan(tel)
			if err := shutdown(tel); err != nil {
				t.Fatalf("後始末で書き出しに失敗しました: %v", err)
			}
			if got := cap.seen("/v1/traces"); got != tc.wantTraces {
				t.Errorf("スパンの書き出しが%s（期待は%s）", yesNo(got), yesNo(tc.wantTraces))
			}
			if !cap.seen("/v1/metrics") {
				t.Error("メトリクスの書き出しが届きませんでした")
			}
		})
	}
}

// TestStandardCompressionEnv は、OTEL_EXPORTER_OTLP_COMPRESSION=gzip で書き出しを圧縮できることを確かめる。
// 既定は圧縮しない。
func TestStandardCompressionEnv(t *testing.T) {
	for _, tc := range []struct{ name, env, want string }{
		{name: "既定は圧縮なし", want: ""},
		{name: "gzip", env: "gzip", want: "gzip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cap := &capture{}
			srv := newCaptureServer(t, cap)
			setEnvOrUnset(t, "OTEL_EXPORTER_OTLP_COMPRESSION", tc.env)

			tel := newTracedTelemetry(t, srv.URL, func(o *Options) {
				o.MetricsInterval = time.Hour
			})
			emitOneSpan(tel)
			if err := shutdown(tel); err != nil {
				t.Fatalf("後始末で書き出しに失敗しました: %v", err)
			}
			for _, path := range []string{"/v1/traces", "/v1/metrics"} {
				if got := cap.encodingOf(path); got != tc.want {
					t.Errorf("%s の Content-Encoding が %q（期待は %q）", path, got, tc.want)
				}
			}
		})
	}
}

// TestStandardTimeoutEnv は、OTEL_EXPORTER_OTLP_TIMEOUT（ミリ秒）で1回の書き出しの待ち時間を変えられることを確かめる。
// 収集器が応答するまでに時間がかかるとき、指定した時間で書き出しを諦めて失敗にする。
func TestStandardTimeoutEnv(t *testing.T) {
	cap := &capture{delay: 1500 * time.Millisecond}
	srv := newCaptureServer(t, cap)
	setEnvOrUnset(t, "OTEL_EXPORTER_OTLP_TIMEOUT", "100")

	tel := newTracedTelemetry(t, srv.URL, func(o *Options) {
		o.MetricsInterval = time.Hour
	})
	emitOneSpan(tel)
	start := time.Now()
	err := shutdown(tel)
	if err == nil {
		t.Fatal("収集器が時間内に応答しないのに書き出せました")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("OTEL_EXPORTER_OTLP_TIMEOUT が効いていません（%v かかりました）", elapsed)
	}
}

// TestStandardHeadersEnvIsIgnored は、ヘッダーは KEKKAI_OTLP_HEADERS だけで決まることを確かめる。
// 標準の OTEL_EXPORTER_OTLP_HEADERS は、KEKKAI_OTLP_HEADERS を設定していないときでも効かない。
func TestStandardHeadersEnvIsIgnored(t *testing.T) {
	cap := &capture{}
	srv := newCaptureServer(t, cap)
	setEnvOrUnset(t, "OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Bearer from-env")
	setEnvOrUnset(t, "OTEL_EXPORTER_OTLP_TRACES_HEADERS", "Authorization=Bearer from-env")

	tel := newTracedTelemetry(t, srv.URL, func(o *Options) {
		o.Headers = nil
		o.MetricsInterval = time.Hour
	})
	emitOneSpan(tel)
	if err := shutdown(tel); err != nil {
		t.Fatalf("後始末で書き出しに失敗しました: %v", err)
	}
	if got := cap.authFor("/v1/traces"); got != "" {
		t.Errorf("標準の環境変数のヘッダーが付きました: %q", got)
	}
}

// TestStandardEndpointEnvIsIgnored は、書き先は KEKKAI_OTLP_ENDPOINT だけで決まることを確かめる。
// 標準の OTEL_EXPORTER_OTLP_ENDPOINT に届かない宛て先を指定しても、KEKKAI_OTLP_ENDPOINT の書き先に送る。
func TestStandardEndpointEnvIsIgnored(t *testing.T) {
	cap := &capture{}
	srv := newCaptureServer(t, cap)
	setEnvOrUnset(t, "OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:9")
	setEnvOrUnset(t, "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "http://127.0.0.1:9/v1/traces")

	tel := newTracedTelemetry(t, srv.URL, func(o *Options) {
		o.MetricsInterval = time.Hour
	})
	emitOneSpan(tel)
	if err := shutdown(tel); err != nil {
		t.Fatalf("後始末で書き出しに失敗しました: %v", err)
	}
	assertPaths(t, cap, "/v1/traces", "/v1/metrics")
}

// TestStandardCertificateEnvIsIgnored は、https の書き先では標準の OTEL_EXPORTER_OTLP_CERTIFICATE が
// 効かないことを確かめる（Kekkai-AI が渡す TLS の設定が優先される）。内部の認証局を信頼させるには
// SSL_CERT_FILE を使う（envtest パッケージの TestPrivateCAViaSSLCertFile）。
func TestStandardCertificateEnvIsIgnored(t *testing.T) {
	cap := &capture{}
	srv := httptest.NewTLSServer(cap.handler())
	defer srv.Close()
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	certFile := filepath.Join(t.TempDir(), "collector.crt")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	setEnvOrUnset(t, "OTEL_EXPORTER_OTLP_CERTIFICATE", certFile)
	setEnvOrUnset(t, "OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE", certFile)

	// 検証は省かない（InsecureSkipVerify を設定しない）。
	tel := newTracedTelemetry(t, srv.URL, func(o *Options) {
		o.MetricsInterval = time.Hour
	})
	emitOneSpan(tel)
	if err := shutdown(tel); err == nil {
		t.Error("標準の環境変数の証明書を信頼して書き出せました。Kekkai-AI の TLS の設定が優先されていません")
	}
}

func yesNo(b bool) string {
	if b {
		return "あります"
	}
	return "ありません"
}
