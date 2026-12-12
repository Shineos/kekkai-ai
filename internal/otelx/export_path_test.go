package otelx

import (
	"bytes"
	"context"
	"log/slog"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

// TestEndpointPathPrefix は、基点に経路の前置きがあるとき、その後ろに信号の経路が補われることを確かめる
// （リバースプロキシの前置きで書き出す構成）。
func TestEndpointPathPrefix(t *testing.T) {
	cap := &capture{}
	srv := newCaptureServer(t, cap)
	defer srv.Close()

	tel := newTracedTelemetry(t, srv.URL+"/otlp", nil)
	emitOneSpan(tel)
	if err := shutdown(tel); err != nil {
		t.Fatalf("後始末で書き出しに失敗しました: %v", err)
	}
	assertPaths(t, cap, "/otlp/v1/traces", "/otlp/v1/metrics")
}

// TestEndpointTrailingSlash は、基点の末尾にスラッシュがあっても、経路が二重にならないことを確かめる。
func TestEndpointTrailingSlash(t *testing.T) {
	cap := &capture{}
	srv := newCaptureServer(t, cap)
	defer srv.Close()

	tel := newTracedTelemetry(t, srv.URL+"/", nil)
	emitOneSpan(tel)
	if err := shutdown(tel); err != nil {
		t.Fatalf("後始末で書き出しに失敗しました: %v", err)
	}
	assertPaths(t, cap, "/v1/traces", "/v1/metrics")
}

// TestLogExportFailures は、書き出しの失敗が、渡したロガーの warn として出ることを確かめる。
// 収集器が 400 を返すと、exporter は再試行せずに失敗を SDK のエラーハンドラーへ渡す。
func TestLogExportFailures(t *testing.T) {
	cap := &capture{status: 400}
	srv := newCaptureServer(t, cap)
	defer srv.Close()

	var logs bytes.Buffer
	LogExportFailures(slog.New(slog.NewJSONHandler(&logs, nil)))

	tel := newTracedTelemetry(t, srv.URL, nil)
	emitOneSpan(tel)
	_ = shutdown(tel) // 収集器が失敗を返すため、後始末はエラーになる。

	if !bytes.Contains(logs.Bytes(), []byte(`"level":"WARN"`)) ||
		!bytes.Contains(logs.Bytes(), []byte(`"msg":"テレメトリを書き出せませんでした"`)) {
		t.Errorf("書き出しの失敗がロガーに出ていません: %s", logs.String())
	}
}

// newCaptureServer は、模擬収集器のサーバーを立てる。
func newCaptureServer(t *testing.T, c *capture) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(c.handler())
	t.Cleanup(srv.Close)
	return srv
}

func emitOneSpan(tel *Telemetry) {
	_, span := tel.Tracer().Start(context.Background(), "export-path-test")
	span.End()
}

func shutdown(tel *Telemetry) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return tel.Shutdown(ctx)
}

// assertPaths は、受け取った経路が、並び順を問わず want と一致することを確かめる。
func assertPaths(t *testing.T, cap *capture, want ...string) {
	t.Helper()
	got := cap.allPaths()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("書き出し先の経路が違います:\n実際: %v\n期待: %v", got, want)
	}
}
