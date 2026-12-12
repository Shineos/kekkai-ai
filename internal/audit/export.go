package audit

import (
	"context"
	"log/slog"
	"time"

	"github.com/Shineos/kekkai-ai/internal/store"
)

// 外部への書き出しの結果（メトリクスのラベル）。
const (
	exported = "exported" // 書き出せた
	dropped  = "dropped"  // 書き出せず捨てた
)

const (
	// exportBatch は、1回に読んで書き出す監査レコードの件数の上限。
	exportBatch = 500
	// exportMaxBatches は、1回の確認で書き出す批の数の上限。大量にたまっても、
	// 次の確認までの間に処理を独占しないようにする。
	exportMaxBatches = 20
)

// ExportReader は、監査ログを読むもの（*store.Store が満たす）。
type ExportReader interface {
	AuditLastSeq(ctx context.Context) (int64, error)
	AuditRecords(ctx context.Context, after int64, limit int) ([]store.AuditRecord, error)
}

// Sink は、監査レコードを外部に書き出すもの。
type Sink interface {
	// Export は、レコードを seq の昇順で書き出す。失敗したらエラーを返す（呼び出し元は再送しない）。
	Export(ctx context.Context, records []store.AuditRecord) error
	// Shutdown は、書き出し先を片付ける。
	Shutdown(ctx context.Context) error
}

// Exporter は、監査ログに追記されたレコードを定期的に読んで外部に書き出す（ベストエフォート）。
//
//   - 起動より前の記録は書き出さない（開始位置は、起動して最初に確認したときの最後の seq）。
//   - seq の昇順で書き出す。
//   - 書き出しに失敗した分は再送しない。監査ログ本体は変わらず、失敗はログとメトリクスに残る。
//
// 監査ログの書き込みの経路からは切り離されているため、書き出し先の障害が判定・承認・監査ログの
// 書き込みを遅らせることはない。Run と Drain は同時に呼ばないこと（after を保護していない）。
type Exporter struct {
	reader   ExportReader
	sink     Sink
	log      *slog.Logger
	onResult func(result string, n int)
	interval time.Duration
	after    int64 // 前回までに書き出した（または捨てた）最後の seq。-1 は開始位置が未決定
}

// NewExporter は、外部への書き出しを作る。interval ごとに新しい記録を確認する。
// onResult は、書き出せた件数（exported）と捨てた件数（dropped）を伝える。
func NewExporter(reader ExportReader, sink Sink, log *slog.Logger, onResult func(result string, n int), interval time.Duration) *Exporter {
	return &Exporter{reader: reader, sink: sink, log: log, onResult: onResult, interval: interval, after: -1}
}

// Run は、定期的な確認を始める。ctx がキャンセルされたら戻る。
// 最初に開始位置を決める（それより前の記録は書き出さない）。
func (e *Exporter) Run(ctx context.Context) {
	last, err := e.reader.AuditLastSeq(ctx)
	if err != nil {
		if ctx.Err() == nil {
			e.log.Error("監査イベントの書き出しの開始位置を読めませんでした", "error", err.Error())
		}
		return
	}
	e.after = last
	ticker := time.NewTicker(e.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			e.flush(ctx)
		}
	}
}

// Drain は、残りを書き出す。停止処理で、監査ログのキューを空にしたあとに呼ぶ。
// ctx の期限が来たら、そこまでで終える（残りは書き出さない）。Run が始まっていないときは何もしない。
func (e *Exporter) Drain(ctx context.Context) {
	if e.after < 0 {
		return
	}
	e.flush(ctx)
}

// flush は、前回の位置より後ろの記録を書き出す。書き出しに失敗したら、その分を捨てて
// （再送しない）この回の処理を終える。書き出し先の障害の可能性が高いため、続けない。
// ctx が取り消されたとき（停止処理など）は位置を進めず、あとで書き出せるようにする。
func (e *Exporter) flush(ctx context.Context) {
	for range exportMaxBatches {
		records, err := e.reader.AuditRecords(ctx, e.after, exportBatch)
		if err != nil {
			if ctx.Err() == nil {
				e.log.Error("監査イベントを読めませんでした", "error", err.Error())
			}
			return
		}
		if len(records) == 0 {
			return
		}
		last := records[len(records)-1].Seq
		if err := e.sink.Export(ctx, records); err != nil {
			if ctx.Err() != nil {
				return
			}
			e.result(dropped, len(records))
			e.log.Warn("監査イベントを書き出せませんでした（この分は再送しません）", "count", len(records), "error", err.Error())
			e.after = last
			return
		}
		e.result(exported, len(records))
		e.after = last
	}
}

func (e *Exporter) result(result string, n int) {
	if e.onResult != nil {
		e.onResult(result, n)
	}
}
