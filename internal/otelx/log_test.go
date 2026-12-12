package otelx

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"
)

// emitLog は、ログレコードを1件出す（ためられるだけで、まだ送られない）。
func emitLog(t *testing.T, exp *LogExporter, name, body string) {
	t.Helper()
	var r log.Record
	r.SetTimestamp(time.Now())
	r.SetEventName(name)
	r.SetBody(attribute.StringValue(body))
	exp.Logger().Emit(context.Background(), r)
}

// resourceAttr は、リソースの属性の値を返す（なければ空文字列と false）。
func resourceAttr(attrs map[string]string, key string) (string, bool) {
	v, ok := attrs[key]
	return v, ok
}

// 基点が空なら、ログの書き出し先は作らない（無効）。
func TestNewLogExporterDisabled(t *testing.T) {
	exp, err := NewLogExporter(Options{})
	if exp != nil || err != nil {
		t.Fatalf("基点が空なのに書き出し先ができました: %v %v", exp, err)
	}
}

// ログは {endpoint}/v1/logs に送れる。スパンやメトリクスと同じリソース属性が付き、
// ためた分は Flush ごとに送って消える。
func TestLogExporterPathBodyAndResource(t *testing.T) {
	cap := &capture{}
	srv := newCaptureServer(t, cap)
	defer srv.Close()

	exp, err := NewLogExporter(Options{
		Endpoint:       srv.URL + "/otlp",
		Headers:        map[string]string{"Authorization": "Bearer test-collector"},
		ServiceVersion: "vTest",
	})
	if err != nil {
		t.Fatalf("書き出し先を作れません: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	defer exp.Shutdown(ctx)

	emitLog(t, exp, "evaluate.completed", `{"seq":1}`)
	if err := exp.Flush(ctx); err != nil {
		t.Fatalf("書き出せません: %v", err)
	}
	assertPaths(t, cap, "/otlp/v1/logs")
	if got := cap.authFor("/otlp/v1/logs"); got != "Bearer test-collector" {
		t.Errorf("認証のヘッダが届きませんでした: %q", got)
	}
	var req collogspb.ExportLogsServiceRequest
	if err := proto.Unmarshal(cap.bodyFor("/otlp/v1/logs"), &req); err != nil {
		t.Fatalf("書き出しの本文を読めません: %v", err)
	}
	logs := req.GetResourceLogs()
	if len(logs) != 1 || len(logs[0].GetScopeLogs()) != 1 || len(logs[0].GetScopeLogs()[0].GetLogRecords()) != 1 {
		t.Fatalf("ログレコードの数が違います: resource_logs=%d", len(logs))
	}
	if name := logs[0].GetScopeLogs()[0].GetScope().GetName(); name != instrumentationName {
		t.Errorf("スコープの名前が違います: %q", name)
	}
	// リソースの属性（service.name など）はスパンやメトリクスと同じものが付く。
	attrs := map[string]string{}
	for _, kv := range logs[0].GetResource().GetAttributes() {
		attrs[kv.GetKey()] = kv.GetValue().GetStringValue()
	}
	if v, ok := resourceAttr(attrs, "service.name"); !ok || v != "kekkai" {
		t.Errorf("ログに service.name がありません: %v", attrs)
	}
	if v, ok := resourceAttr(attrs, "service.version"); !ok || v != "vTest" {
		t.Errorf("ログに service.version がありません: %v", attrs)
	}
	rec := logs[0].GetScopeLogs()[0].GetLogRecords()[0]
	if rec.GetEventName() != "evaluate.completed" || rec.GetBody().GetStringValue() != `{"seq":1}` {
		t.Errorf("ログレコードの中身が違います: %q %q", rec.GetEventName(), rec.GetBody().GetStringValue())
	}

	// ためた分は送ったあと消える（もう一度 Flush しても送らない）。
	if err := exp.Flush(ctx); err != nil {
		t.Fatalf("空の Flush で失敗しました: %v", err)
	}
	if n := len(cap.allPaths()); n != 1 {
		t.Errorf("同じ記録を二重に送っています: %v", cap.allPaths())
	}
}

// 書き出し先が 500 を返しても再試行しない（失敗はすぐに呼び出し元へ返る）。
// 再試行すると書き出し先の障害のあいだに処理が引き延ばされ、失敗した分を捨てて進める規約が保てない。
func TestLogExporterDoesNotRetry(t *testing.T) {
	cap := &capture{status: 500}
	srv := newCaptureServer(t, cap)
	defer srv.Close()

	exp, err := NewLogExporter(Options{Endpoint: srv.URL})
	if err != nil {
		t.Fatalf("書き出し先を作れません: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	defer exp.Shutdown(ctx)

	emitLog(t, exp, "evaluate.completed", "x")
	start := time.Now()
	if err := exp.Flush(ctx); err == nil {
		t.Fatal("書き出し先が失敗を返したのにエラーになりません")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("再試行して戻るまでに時間がかかっています: %v", elapsed)
	}
}

// メトリクスにも、スパンと同じリソース（service.name と service.version）が付く。
func TestMetricsCarryResource(t *testing.T) {
	cap := &capture{}
	srv := newCaptureServer(t, cap)
	defer srv.Close()

	reg := prometheus.NewRegistry()
	counter := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "test_kekkai_decisions_total"}, []string{"decision"})
	reg.MustRegister(counter)
	counter.WithLabelValues("ALLOW").Inc()

	tel := newTracedTelemetry(t, srv.URL, func(o *Options) {
		o.Headers = nil
		o.MetricsInterval = time.Hour // 周期の書き出しを起こさない（後始末のときの1回だけにする）
		o.Registry = reg
		o.ServiceVersion = "vTest"
	})
	if err := shutdown(tel); err != nil {
		t.Fatalf("後始末で書き出しに失敗しました: %v", err)
	}
	var req colmetricspb.ExportMetricsServiceRequest
	if err := proto.Unmarshal(cap.bodyFor("/v1/metrics"), &req); err != nil {
		t.Fatalf("書き出しの本文を読めません: %v", err)
	}
	rm := req.GetResourceMetrics()
	if len(rm) != 1 {
		t.Fatalf("リソースごとのメトリクスの数が違います: %d", len(rm))
	}
	attrs := map[string]string{}
	for _, kv := range rm[0].GetResource().GetAttributes() {
		attrs[kv.GetKey()] = kv.GetValue().GetStringValue()
	}
	if v, ok := resourceAttr(attrs, "service.name"); !ok || v != "kekkai" {
		t.Errorf("メトリクスに service.name がありません: %v", attrs)
	}
	if v, ok := resourceAttr(attrs, "service.version"); !ok || v != "vTest" {
		t.Errorf("メトリクスに service.version がありません: %v", attrs)
	}
}
