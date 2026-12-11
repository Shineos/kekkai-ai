package audit

import (
	"context"
	"encoding/json"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"

	"github.com/Shineos/kekkai-ai/internal/store"
)

// LogEmitter は、ログレコードを受けて OTLP で書き出すもの（otelx.LogExporter が満たす）。
type LogEmitter interface {
	// Logger は、ログレコードを作るためのロガー。
	Logger() log.Logger
	// Flush は、Logger で出したレコードを書き出す。失敗したらエラーを返す。
	Flush(ctx context.Context) error
	// Shutdown は、書き出し先を片付ける。
	Shutdown(ctx context.Context) error
}

// OTLPSink は、監査レコードを OTLP のログとして書き出す（KEKKAI_AUDIT_EXPORT=otlp）。
// 監査レコード1件をログレコード1件にする。本文は GET /v1/audit の各イベントと同じ形の JSON で、
// イベント名（event.name）にイベントの種類、属性に seq を載せる。
type OTLPSink struct {
	logs LogEmitter
}

// NewOTLPSink は、OTLP のログの書き出し先を作る。
func NewOTLPSink(logs LogEmitter) *OTLPSink {
	return &OTLPSink{logs: logs}
}

// Export は、レコードを受け取った並び（seq の昇順）のまま書き出す。
// ログレコードは SDK のロガーを通して作る（ゼロ値の Record には属性を載せられないため）。
func (o *OTLPSink) Export(ctx context.Context, records []store.AuditRecord) error {
	logger := o.logs.Logger()
	for _, rec := range records {
		body, err := json.Marshal(newExportEvent(rec))
		if err != nil {
			return err
		}
		severity, text := severityOf(rec.Type)
		var r log.Record
		r.SetTimestamp(rec.OccurredAt)
		r.SetEventName(rec.Type)
		r.SetSeverity(severity)
		r.SetSeverityText(text)
		r.SetBody(attribute.StringValue(string(body)))
		r.AddAttributes(attribute.Int64("kekkai.audit.seq", rec.Seq))
		logger.Emit(ctx, r)
	}
	return o.logs.Flush(ctx)
}

// Shutdown は、書き出し先を片付ける。
func (o *OTLPSink) Shutdown(ctx context.Context) error {
	return o.logs.Shutdown(ctx)
}

// exportEventJSON は、外部に書き出す監査イベント1件。GET /v1/audit の各イベントと同じ形
// （payload は JSON のオブジェクト）。審査対象の原文は、監査ログの設計どおり含まれない。
type exportEventJSON struct {
	Seq          int64  `json:"seq"`
	OccurredAt   string `json:"occurred_at"`
	Type         string `json:"event_type"`
	EvaluationID string `json:"evaluation_id,omitempty"`
	ReviewID     string `json:"review_id,omitempty"`
	Payload      any    `json:"payload"`
	Hash         string `json:"hash"`
}

func newExportEvent(rec store.AuditRecord) exportEventJSON {
	// payload は監査の記録時に JSON にしているため、壊れていることはないはず。壊れていたら文字列のまま出す。
	var payload any
	if err := json.Unmarshal([]byte(rec.Payload), &payload); err != nil {
		payload = rec.Payload
	}
	return exportEventJSON{
		Seq: rec.Seq, OccurredAt: rec.OccurredAt.UTC().Format(time.RFC3339), Type: rec.Type,
		EvaluationID: rec.EvaluationID, ReviewID: rec.ReviewID, Payload: payload, Hash: rec.Hash,
	}
}

// severityOf は、イベントの種類から重大度を決める。失敗を表すイベントは ERROR、それ以外は INFO。
func severityOf(eventType string) (log.Severity, string) {
	switch eventType {
	case NotifyFailed, LLMUnavailable:
		return log.SeverityError, "ERROR"
	default:
		return log.SeverityInfo, "INFO"
	}
}
