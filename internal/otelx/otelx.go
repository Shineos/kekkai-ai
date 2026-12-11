// Package otelx は、OpenTelemetry への計測データの書き出しを担う。
// 既定は無効。KEKKAI_OTLP_ENDPOINT が設定されたときだけ、スパンとメトリクスを
// OTLP/HTTP で書き出す（Slack通知と同じ位置づけ。設定がなければ外部とは通信しない）。
package otelx

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	prombridge "go.opentelemetry.io/contrib/bridges/prometheus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// Options は、OpenTelemetry への書き出しの設定一式。
type Options struct {
	// Endpoint は、OTLP/HTTP の基点のURL（例: http://localhost:4318）。
	// スパンは {endpoint}/v1/traces に、メトリクスは {endpoint}/v1/metrics に送る。
	// 空なら書き出しは無効（New は nil を返す。トレーサーも伝播も組み込まない）。
	Endpoint string

	// Headers は、書き出しのリクエストに載せるヘッダ（例: 認証のヘッダ）。
	Headers map[string]string

	// InsecureSkipVerify は、https の書き先のサーバー証明書の検証を省く（自己署名のオンプレ収集器向け）。
	InsecureSkipVerify bool

	// MetricsInterval は、メトリクスの書き出しの間隔（既定60秒。1秒〜1時間）。
	// 下限と上限の検査は設定の読み込み側（internal/config）が行う。
	MetricsInterval time.Duration

	// ServiceVersion は、リソースの属性 service.version に載せる値。
	ServiceVersion string

	// Registry は、本体が集計している Prometheus のレジストリ。
	// nil ならメトリクスの橋渡しはしない（スパンだけを書き出す）。
	Registry *prometheus.Registry

	// Resource は、リソース（service.name など）。
	// nil なら既定のリソースに service.name=kekkai を載せたものを使う。
	Resource *sdkresource.Resource
}

// Telemetry は、有効のときのトレーサーと伝播、書き出しの後始末をまとめたもの。
// 無効のときは New が nil を返すため、無効時はトレーサーと伝播も組み込まない
// （無効時の経路に追加の処理が生まれない）。
type Telemetry struct {
	tracer          trace.Tracer
	propagator      propagation.TextMapPropagator
	tracesShutdown  func(context.Context) error
	metricsShutdown func(context.Context) error
}

// New は、設定に応じて書き出しを組み立てる。Endpoint が空なら無効として
// nil を返す（呼び出し側は nil を「無効」として扱う）。無効のときはエラーではない。
func New(opts Options) (*Telemetry, error) {
	// 既定無効: 基点のURLが空なら何も組み込まず nil を返す。
	// Slack通知と同じ位置づけで、設定がなければ外部とは一切通信しない。
	if opts.Endpoint == "" {
		return nil, nil
	}

	u, err := url.Parse(opts.Endpoint)
	if err != nil {
		return nil, err
	}

	// 環回・プライベートのアドレスも認める: 書き先はデプロイ担当者が環境変数で
	// 指定する信頼できる設定値であり、Slack や response_url のような外部入力では
	// ない。サイドカーの収集器（localhost:4318 など）を指すのが普通なので、
	// httpx.NewOutboundClient のような公開アドレスの制約はここでは課さない。

	if opts.MetricsInterval == 0 {
		opts.MetricsInterval = time.Minute
	}

	// 書き先のURL。基点の後ろに、信号ごとの標準の経路を補う
	// （スパンは /v1/traces、メトリクスは /v1/metrics。OTEL_EXPORTER_OTLP_ENDPOINT と同じ規約）。
	// 基点に経路があるときは、その後ろに補う（http://host/otlp → http://host/otlp/v1/traces）。
	// exporter は渡されたURLのパスをそのまま使い、経路を補わないため、ここで必ず補う。
	base := strings.TrimRight(opts.Endpoint, "/")
	traceURL, metricURL := base+"/v1/traces", base+"/v1/metrics"

	// スパンの書き出し。
	traceExp, err := otlptracehttp.New(context.Background(),
		otlptracehttp.WithEndpointURL(traceURL),
		tlsOption(u.Scheme, opts.InsecureSkipVerify),
		otlptracehttp.WithHeaders(opts.Headers),
	)
	if err != nil {
		return nil, err
	}

	// メトリクスの書き出し。スパン側と同じ基点・TLS・ヘッダを使う。
	metricExp, err := otlpmetrichttp.New(context.Background(),
		otlpmetrichttp.WithEndpointURL(metricURL),
		tlsMetricOption(u.Scheme, opts.InsecureSkipVerify),
		otlpmetrichttp.WithHeaders(opts.Headers),
	)
	if err != nil {
		// スパン側が作れた後にメトリクス側で失敗したら、スパン側を片付けてから失敗を返す。
		_ = traceExp.Shutdown(context.Background())
		return nil, err
	}

	// リソース: service.name=kekkai を既定のリソースに載せる（service.version は空なら載せない）。
	attrs := []attribute.KeyValue{attribute.String("service.name", "kekkai")}
	if opts.ServiceVersion != "" {
		attrs = append(attrs, attribute.String("service.version", opts.ServiceVersion))
	}
	res := opts.Resource
	if res == nil {
		res, err = sdkresource.Merge(sdkresource.Default(), sdkresource.NewSchemaless(attrs...))
		if err != nil {
			_ = traceExp.Shutdown(context.Background())
			_ = metricExp.Shutdown(context.Background())
			return nil, err
		}
	}

	// メトリクスの周期的な読み取り。本体が集計している Prometheus のレジストリを
	// 橋渡しして、その中身も同じ間隔で書き出す。
	readerOpts := []sdkmetric.PeriodicReaderOption{sdkmetric.WithInterval(opts.MetricsInterval)}
	if opts.Registry != nil {
		readerOpts = append(readerOpts,
			sdkmetric.WithProducer(prombridge.NewMetricProducer(prombridge.WithGatherer(opts.Registry))),
		)
	}
	reader := sdkmetric.NewPeriodicReader(metricExp, readerOpts...)

	tracerProvider := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(traceExp),
		sdktrace.WithResource(res),
	)
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))

	return &Telemetry{
		tracer:          tracerProvider.Tracer("github.com/Shineos/kekkai-ai", trace.WithInstrumentationVersion(opts.ServiceVersion)),
		propagator:      propagation.TraceContext{},
		tracesShutdown:  tracerProvider.Shutdown,
		metricsShutdown: meterProvider.Shutdown,
	}, nil
}

// tlsOption は、スパンの書き出し（otlptracehttp）の TLS の設定を作る。
// https 以外の書き先では nil を渡して既定に戻す（http の書き先でも書き出せる）。
func tlsOption(scheme string, skip bool) otlptracehttp.Option {
	if scheme != "https" {
		return otlptracehttp.WithTLSClientConfig(nil)
	}
	// OTLP の SDK の既定の TLS もサーバー証明書を検証する。InsecureSkipVerify=true
	// は検証を省く設定で、自己署名のオンプレ収集器向け。
	return otlptracehttp.WithTLSClientConfig(&tls.Config{InsecureSkipVerify: skip})
}

// tlsMetricOption は、メトリクスの書き出し（otlpmetrichttp）の TLS の設定を作る。
// スパンの書き出しと同じ考え方。
func tlsMetricOption(scheme string, skip bool) otlpmetrichttp.Option {
	if scheme != "https" {
		return otlpmetrichttp.WithTLSClientConfig(nil)
	}
	return otlpmetrichttp.WithTLSClientConfig(&tls.Config{InsecureSkipVerify: skip})
}

// Tracer は、スパンを作るトレーサーを返す。無効のとき（Telemetry が nil のとき）は nil を返す。
func (t *Telemetry) Tracer() trace.Tracer {
	if t == nil {
		return nil
	}
	return t.tracer
}

// Propagator は、スパンの文脈を受け渡す伝播（W3C Trace Context）を返す。
// 無効のとき（Telemetry が nil のとき）は nil を返す。
func (t *Telemetry) Propagator() propagation.TextMapPropagator {
	if t == nil {
		return nil
	}
	return t.propagator
}

// Shutdown は、書き出しを片付ける。メトリクスを先に片付けて最後の周期的な書き出しを
// すくい、それからスパンを片付ける。どちらかが失敗してももう片方の後始末は行い、
// 最初の失敗を返す。無効のとき（Telemetry が nil のとき）は nil を返す。
func (t *Telemetry) Shutdown(ctx context.Context) error {
	if t == nil {
		return nil
	}
	merr := t.metricsShutdown(ctx)
	serr := t.tracesShutdown(ctx)
	if merr != nil {
		return merr
	}
	return serr
}

// LogExportFailures は、SDK が報告する書き出しの失敗を、渡されたロガーの warn として出す。
// 既定のままだと SDK は失敗を標準のログ（stderr・JSON でない書式）に出すため、書き出しを有効にした
// ときだけ呼ぶ。失敗しても判定・承認・監査ログには影響しない。
func LogExportFailures(log *slog.Logger) {
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		log.Warn("テレメトリを書き出せませんでした", "error", err.Error())
	}))
}
