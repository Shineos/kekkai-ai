// OpenTelemetry への書き出しの試験。収集器の模擬（httptest.Server）に対して実際に書き出せることと、
// 既定（エンドポイント未設定）で何も組み込まれないことを確かめる。
package otelx

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

// capture は、OTLP の書き出し先の模擬。受け取った経路・ヘッダ・本文を記録する。
// status に 0 以外を入れると、そのステータスコードを返す（書き出しの失敗の再現）。
// delay に時間を入れると、その時間だけ待ってから応答する（書き出しのタイムアウトを試すときに使う）。
type capture struct {
	mu     sync.Mutex
	paths  []string
	auths  []string
	bodies map[string][]byte
	// encodings は、経路ごとの最初の要求の Content-Encoding ヘッダ（圧縮の確認に使う）。
	encodings map[string]string
	status    int
	delay     time.Duration
}

func (c *capture) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if c.delay > 0 {
			time.Sleep(c.delay)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.paths = append(c.paths, r.URL.Path)
		c.auths = append(c.auths, r.Header.Get("Authorization"))
		if c.bodies == nil {
			c.bodies = map[string][]byte{}
		}
		if c.encodings == nil {
			c.encodings = map[string]string{}
		}
		if _, seen := c.bodies[r.URL.Path]; !seen {
			c.bodies[r.URL.Path] = body
			c.encodings[r.URL.Path] = r.Header.Get("Content-Encoding")
		}
		if c.status != 0 {
			w.WriteHeader(c.status)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}

// encodingOf は、経路の最初の要求の Content-Encoding ヘッダを返す（なければ空文字列）。
func (c *capture) encodingOf(path string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.encodings[path]
}

// allPaths は、受け取った経路をすべて返す。
func (c *capture) allPaths() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.paths...)
}

func (c *capture) seen(path string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.paths {
		if p == path {
			return true
		}
	}
	return false
}

func (c *capture) authFor(path string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, p := range c.paths {
		if p == path {
			return c.auths[i]
		}
	}
	return ""
}

func (c *capture) bodyFor(path string) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bodies[path]
}

// newTracedTelemetry は、模擬収集器に向いた書き出しを作る。
func newTracedTelemetry(t *testing.T, srvURL string, opts func(*Options)) *Telemetry {
	t.Helper()
	o := Options{Endpoint: srvURL, Headers: map[string]string{"Authorization": "Bearer test-collector"}}
	if opts != nil {
		opts(&o)
	}
	tel, err := New(o)
	if err != nil {
		t.Fatalf("書き出しを組み立てられません: %v", err)
	}
	if tel == nil {
		t.Fatal("エンドポイントがあるのに無効になりました")
	}
	return tel
}

// TestNewDisabledByDefault は、エンドポイントが未設定なら何も組み込まないことを確かめる。
func TestNewDisabledByDefault(t *testing.T) {
	tel, err := New(Options{})
	if tel != nil || err != nil {
		t.Fatalf("エンドポイントが空なのに組み込まれました: %v %v", tel, err)
	}
	// nil の Telemetry の操作は、無効として静かに何もしない。
	if tel.Tracer() != nil || tel.Propagator() != nil {
		t.Error("nil の Telemetry がトレーサーを返しました")
	}
	if err := tel.Shutdown(context.Background()); err != nil {
		t.Errorf("nil の Telemetry の後始末がエラーになりました: %v", err)
	}
}

// TestShutdownExportsTraces は、後始末のときにバッファのスパンを書き出すことを確かめる。
func TestShutdownExportsTraces(t *testing.T) {
	cap := &capture{}
	srv := httptest.NewServer(cap.handler())
	defer srv.Close()

	tel := newTracedTelemetry(t, srv.URL, nil)
	_, span := tel.Tracer().Start(context.Background(), "guardrail-test")
	span.SetAttributes(attribute.String("kekkai.evaluate.decision", "ALLOW"))
	span.End()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := tel.Shutdown(ctx); err != nil {
		t.Fatalf("後始末で書き出しに失敗しました: %v", err)
	}
	if !cap.seen("/v1/traces") {
		t.Fatal("スパンの書き出しが届きませんでした")
	}
	if got := cap.authFor("/v1/traces"); got != "Bearer test-collector" {
		t.Errorf("認証のヘッダが届きませんでした: %q", got)
	}
	// 本文は OTLP/HTTP（protobuf）として読めること。
	var req coltracepb.ExportTraceServiceRequest
	if err := proto.Unmarshal(cap.bodyFor("/v1/traces"), &req); err != nil {
		t.Fatalf("書き出しの本文を読めません: %v", err)
	}
	found := false
	for _, rs := range req.GetResourceSpans() {
		if rs.GetResource().GetAttributes() != nil {
			for _, kv := range rs.GetResource().GetAttributes() {
				if kv.GetKey() == "service.name" && kv.GetValue().GetStringValue() == "kekkai" {
					found = true
				}
			}
		}
	}
	if !found {
		t.Error("リソースに service.name=kekkai がありません")
	}
}

// TestShutdownExportsBridgedMetrics は、本体の Prometheus のレジストリの値が OTLP の
// メトリクスとして書き出されることを確かめる。
func TestShutdownExportsBridgedMetrics(t *testing.T) {
	cap := &capture{}
	srv := httptest.NewServer(cap.handler())
	defer srv.Close()

	reg := prometheus.NewRegistry()
	counter := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "test_kekkai_decisions_total",
	}, []string{"decision"})
	reg.MustRegister(counter)
	counter.WithLabelValues("ALLOW").Inc()

	tel := newTracedTelemetry(t, srv.URL, func(o *Options) {
		o.Headers = nil
		o.MetricsInterval = time.Hour // 周期の書き出しを起こさない（後始末のときの1回だけにする）
		o.Registry = reg
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := tel.Shutdown(ctx); err != nil {
		t.Fatalf("後始末で書き出しに失敗しました: %v", err)
	}
	if !cap.seen("/v1/metrics") {
		t.Fatal("メトリクスの書き出しが届きませんでした")
	}
	var req colmetricspb.ExportMetricsServiceRequest
	if err := proto.Unmarshal(cap.bodyFor("/v1/metrics"), &req); err != nil {
		t.Fatalf("書き出しの本文を読めません: %v", err)
	}
	found := false
	for _, rm := range req.GetResourceMetrics() {
		for _, sm := range rm.GetScopeMetrics() {
			for _, m := range sm.GetMetrics() {
				if strings.HasPrefix(m.GetName(), "test_kekkai_decisions") {
					found = true
				}
			}
		}
	}
	if !found {
		t.Error("橋渡ししたメトリクス（test_kekkai_decisions_total）が書き出されていません")
	}
}

// TestTLSSkipVerify は、https の書き先での証明書の検証の挙動を確かめる。
func TestTLSSkipVerify(t *testing.T) {
	cap := &capture{}
	srv := httptest.NewTLSServer(cap.handler())
	defer srv.Close()

	// 検証を省くときは、自己署名の証明書でも書き出せる。
	tel := newTracedTelemetry(t, srv.URL, func(o *Options) {
		o.InsecureSkipVerify = true
	})
	_, span := tel.Tracer().Start(context.Background(), "self-signed")
	span.End()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := tel.Shutdown(ctx); err != nil {
		t.Errorf("検証を省いたのに書き出せませんでした: %v", err)
	}

	// 既定は検証するため、信頼しない証明書の書き先には書き出せない。
	tel2 := newTracedTelemetry(t, srv.URL, nil)
	_, span2 := tel2.Tracer().Start(context.Background(), "untrusted")
	span2.End()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel2()
	if err := tel2.Shutdown(ctx2); err == nil {
		t.Error("信頼しない証明書の書き先に書き出せました")
	}
}
