package audit

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/log/embedded"

	"github.com/Shineos/kekkai-ai/internal/store"
)

// captureEmitter は、ログの書き出し先の模擬。ロガーが出したレコードをためる。
type captureEmitter struct {
	mu      sync.Mutex
	records []log.Record
}

func (c *captureEmitter) Logger() log.Logger { return captureLogger{c: c} }

func (c *captureEmitter) Flush(context.Context) error { return nil }

func (c *captureEmitter) Shutdown(context.Context) error { return nil }

// emitted は、受け取ったレコードを返す。
func (c *captureEmitter) emitted() []log.Record {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.records)
}

type captureLogger struct {
	embedded.Logger
	c *captureEmitter
}

func (l captureLogger) Enabled(context.Context, log.EnabledParameters) bool { return true }

func (l captureLogger) Emit(_ context.Context, r log.Record) {
	l.c.mu.Lock()
	defer l.c.mu.Unlock()
	l.c.records = append(l.c.records, r.Clone())
}

// seqAttr は、ログレコードの kekkai.audit.seq の値を返す。
func seqAttr(r log.Record) (int64, bool) {
	var seq int64
	found := false
	r.WalkAttributes(func(kv attribute.KeyValue) bool {
		if string(kv.Key) == "kekkai.audit.seq" {
			seq, found = kv.Value.AsInt64(), true
			return false
		}
		return true
	})
	return seq, found
}

// 監査レコード1件がログレコード1件になる。本文は GET /v1/audit の各イベントと同じ形の JSON で、
// イベント名に種類、属性に seq が載る。失敗を表すイベントは ERROR になる。
func TestOTLPSinkMapsRecords(t *testing.T) {
	at := time.Date(2026, 12, 12, 1, 2, 3, 0, time.UTC)
	emitter := &captureEmitter{}
	records := []store.AuditRecord{
		{Seq: 7, OccurredAt: at, Type: EvaluateCompleted, EvaluationID: "evl_1", Payload: `{"decision":"BLOCK","n":1}`, Hash: "hash7"},
		{Seq: 8, OccurredAt: at, Type: NotifyFailed, ReviewID: "rev_1", Payload: `{"count":2}`, Hash: "hash8"},
	}
	if err := NewOTLPSink(emitter).Export(context.Background(), records); err != nil {
		t.Fatalf("書き出せません: %v", err)
	}
	got := emitter.emitted()
	if len(got) != 2 {
		t.Fatalf("ログレコードの数が違います: %d", len(got))
	}
	first := got[0]
	if first.EventName() != "evaluate.completed" || first.Severity() != log.SeverityInfo || first.SeverityText() != "INFO" {
		t.Errorf("1件目のイベント名・重大度が違います: %q %v %q", first.EventName(), first.Severity(), first.SeverityText())
	}
	if !first.Timestamp().Equal(at) {
		t.Errorf("1件目の時刻が違います: %v", first.Timestamp())
	}
	if seq, ok := seqAttr(first); !ok || seq != 7 {
		t.Errorf("1件目の seq の属性が違います: %d（あり: %t）", seq, ok)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(first.Body().AsString()), &body); err != nil {
		t.Fatalf("本文が JSON として読めません: %v", err)
	}
	if body["seq"] != float64(7) || body["event_type"] != "evaluate.completed" || body["occurred_at"] != "2026-12-12T01:02:03Z" ||
		body["evaluation_id"] != "evl_1" || body["hash"] != "hash7" {
		t.Errorf("本文の項目が違います: %v", body)
	}
	if _, has := body["review_id"]; has {
		t.Error("空の review_id が出ています")
	}
	// payload は JSON のオブジェクトとして埋め込む（文字列にしない）。
	if payload, ok := body["payload"].(map[string]any); !ok || payload["decision"] != "BLOCK" || payload["n"] != float64(1) {
		t.Errorf("payload がオブジェクトになっていません: %#v", body["payload"])
	}
	second := got[1]
	if second.EventName() != "notify.failed" || second.Severity() != log.SeverityError || second.SeverityText() != "ERROR" {
		t.Errorf("2件目のイベント名・重大度が違います: %q %v %q", second.EventName(), second.Severity(), second.SeverityText())
	}
}

// payload が JSON として壊れているときは、文字列のまま出す（書き出しを止めない）。
func TestOTLPSinkBrokenPayload(t *testing.T) {
	emitter := &captureEmitter{}
	records := []store.AuditRecord{{Seq: 1, OccurredAt: time.Now(), Type: PolicyLoaded, Payload: `not json`}}
	if err := NewOTLPSink(emitter).Export(context.Background(), records); err != nil {
		t.Fatalf("書き出せません: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(emitter.emitted()[0].Body().AsString()), &body); err != nil {
		t.Fatal(err)
	}
	if body["payload"] != "not json" {
		t.Errorf("payload が文字列のまま出ていません: %#v", body["payload"])
	}
}
