package otelx

import (
	"context"
	"crypto/tls"
	"net/url"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"
)

// instrumentationName は、スパンとログの計装スコープの名前。
const instrumentationName = "github.com/Shineos/kekkai-ai"

// exportTimeout は、ログを1回書き出すときの待ち時間。
const exportTimeout = 5 * time.Second

// signalURL は、基点の後ろに信号の経路を補えた書き先のURLを返す
// （スパンは /v1/traces、メトリクスは /v1/metrics、ログは /v1/logs。OTEL_EXPORTER_OTLP_ENDPOINT と同じ規約）。
// 基点に経路があるときは、その後ろに補う（http://host/otlp → http://host/otlp/v1/traces）。
// exporter は渡されたURLのパスをそのまま使い、経路を補わないため、ここで必ず補う。
func signalURL(endpoint, signal string) string {
	return strings.TrimRight(endpoint, "/") + "/v1/" + signal
}

// tlsConfig は、書き先の TLS の設定を作る。https 以外は nil（既定に戻す。http の書き先でも書き出せる）。
// OTLP の SDK の既定の TLS もサーバー証明書を検証する。InsecureSkipVerify=true は検証を省く設定で、
// 自己署名のオンプレ収集器向け。
func tlsConfig(scheme string, skip bool) *tls.Config {
	if scheme != "https" {
		return nil
	}
	return &tls.Config{InsecureSkipVerify: skip}
}

// resourceFor は、書き出しに載せるリソースを作る。opts.Resource があればそれを使い、
// なければ既定のリソースに service.name=kekkai を載せる（service.version は空なら載せない）。
func resourceFor(opts Options) (*sdkresource.Resource, error) {
	if opts.Resource != nil {
		return opts.Resource, nil
	}
	attrs := []attribute.KeyValue{attribute.String("service.name", "kekkai")}
	if opts.ServiceVersion != "" {
		attrs = append(attrs, attribute.String("service.version", opts.ServiceVersion))
	}
	return sdkresource.Merge(sdkresource.Default(), sdkresource.NewSchemaless(attrs...))
}

// collectProcessor は、Logger が出したログレコードをためるだけの処理器。
// SDK の BatchProcessor は書き出しの失敗を SDK のエラーハンドラーへ渡して握りつぶすため、
// 失敗を呼び出し元へ返せるように、ここでは自分でためて Flush で送る。
type collectProcessor struct {
	mu    sync.Mutex
	batch []sdklog.Record
}

func (p *collectProcessor) Enabled(context.Context, sdklog.EnabledParameters) bool { return true }

func (p *collectProcessor) OnEmit(_ context.Context, r *sdklog.Record) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.batch = append(p.batch, r.Clone())
	return nil
}

func (p *collectProcessor) Shutdown(context.Context) error { return nil }

func (p *collectProcessor) ForceFlush(context.Context) error { return nil }

// take は、ためたレコードを取り出して空にする。
func (p *collectProcessor) take() []sdklog.Record {
	p.mu.Lock()
	defer p.mu.Unlock()
	batch := p.batch
	p.batch = nil
	return batch
}

// LogExporter は、ログを OTLP/HTTP で書き出す（監査イベントの外部への書き出しに使う）。
// Logger で作ったログレコードをいったんためて、Flush でまとめて送る。
// スパンやメトリクスと同じ基点・TLS・ヘッダ・リソース（service.name など）を使う。
type LogExporter struct {
	logger   log.Logger
	pending  *collectProcessor
	provider *sdklog.LoggerProvider
	exporter sdklog.Exporter
}

// NewLogExporter は、ログの書き出し先を作る。書き先は {endpoint}/v1/logs。
// 再試行はしない（呼び出し側が失敗を記録して次に進める）。Endpoint が空なら nil を返す（無効）。
func NewLogExporter(opts Options) (*LogExporter, error) {
	if opts.Endpoint == "" {
		return nil, nil
	}
	u, err := url.Parse(opts.Endpoint)
	if err != nil {
		return nil, err
	}
	res, err := resourceFor(opts)
	if err != nil {
		return nil, err
	}
	exporter, err := otlploghttp.New(context.Background(),
		otlploghttp.WithEndpointURL(signalURL(opts.Endpoint, "logs")),
		otlploghttp.WithTLSClientConfig(tlsConfig(u.Scheme, opts.InsecureSkipVerify)),
		otlploghttp.WithHeaders(opts.Headers),
		otlploghttp.WithProxy(noProxy), // スパンやメトリクスと同じく、常に直接接続にする
		otlploghttp.WithTimeout(exportTimeout),
		otlploghttp.WithRetry(otlploghttp.RetryConfig{Enabled: false}),
	)
	if err != nil {
		return nil, err
	}
	pending := &collectProcessor{}
	provider := sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(pending))
	logger := provider.Logger(instrumentationName, log.WithInstrumentationVersion(opts.ServiceVersion))
	return &LogExporter{logger: logger, pending: pending, provider: provider, exporter: exporter}, nil
}

// Logger は、ログレコードを作るためのロガー。ここで出したレコードはためられて、Flush で送られる。
func (e *LogExporter) Logger() log.Logger { return e.logger }

// Flush は、Logger で出したログレコードをまとめて書き出す。
// 失敗したらエラーを返す（再試行しない）。ためた分は、成功しても失敗しても消える。
func (e *LogExporter) Flush(ctx context.Context) error {
	batch := e.pending.take()
	if len(batch) == 0 {
		return nil
	}
	return e.exporter.Export(ctx, batch)
}

// Shutdown は、書き出し先を片付ける。
func (e *LogExporter) Shutdown(ctx context.Context) error {
	if err := e.provider.Shutdown(ctx); err != nil {
		return err
	}
	return e.exporter.Shutdown(ctx)
}
