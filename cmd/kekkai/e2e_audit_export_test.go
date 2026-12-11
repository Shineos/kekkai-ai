package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Shineos/kekkai-ai/internal/audit"
	"github.com/Shineos/kekkai-ai/internal/config"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	"google.golang.org/protobuf/proto"
)

// logCollector は、OTLP のログの受け先の模擬。/v1/logs に届いた本文をためる。
type logCollector struct {
	mu     sync.Mutex
	bodies [][]byte
	server *httptest.Server
}

func newLogCollector(t *testing.T) *logCollector {
	t.Helper()
	c := &logCollector{}
	c.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/logs" {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.bodies = append(c.bodies, body)
		c.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(c.server.Close)
	return c
}

// eventNames は、届いたログレコードのイベント名をすべて返す。
func (c *logCollector) eventNames(t *testing.T) []string {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	var names []string
	for _, body := range c.bodies {
		var req collogspb.ExportLogsServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Fatalf("書き出しの本文を読めません: %v", err)
		}
		for _, rl := range req.GetResourceLogs() {
			for _, sl := range rl.GetScopeLogs() {
				for _, rec := range sl.GetLogRecords() {
					names = append(names, rec.GetEventName())
				}
			}
		}
	}
	return names
}

// 監査イベントの外部への書き出し（otlp）の通し。起動より前のイベント（policy.loaded）は書き出さず、
// 起動後の審査のイベントが OTLP のログとして届く。書き出しを有効にしない通常の起動では何も届かない
// （TestE2EQuickstart など、収集器を設定していない試験がそれに当たる）。
func TestE2EAuditExport(t *testing.T) {
	collector := newLogCollector(t)
	env := shippedPolicyEnv(t)
	env[config.EnvOTLPEndpoint] = collector.server.URL
	env[config.EnvAuditExport] = "otlp"
	env[config.EnvAuditExportIntervalMS] = "1000"
	s := startServer(t, env)

	if r := s.evaluate(`{"phase":"pre_llm","user_input":"hello"}`); r.status != http.StatusOK {
		t.Fatalf("審査できませんでした: %d %s", r.status, r.body)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !slices.Contains(collector.eventNames(t), audit.EvaluateCompleted) {
		if time.Now().After(deadline) {
			t.Fatalf("監査イベントが書き出されませんでした: %v", collector.eventNames(t))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := s.stop(); err != nil {
		t.Fatal(err)
	}
	if names := collector.eventNames(t); slices.Contains(names, audit.PolicyLoaded) {
		t.Errorf("起動より前のイベントを書き出しています: %v", names)
	}
}
