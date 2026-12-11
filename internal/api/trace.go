// このファイルは、OpenTelemetry への書き出しが有効なときの、API層のスパンを担う。
// 既定は無効。KEKKAI_OTLP_ENDPOINT が設定されたときだけ組み込まれるため、
// 無効時はスパンの作成も伝播の処理も経路に現れない（トレーサーが nil のときは経路の登録をそのままにする）。
package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// registerV1 は、/v1 経路の登録に使う。トレーサーがあるときだけ、経路ごとのスパンを載せる。
// スパン名はパターン（例: POST /v1/evaluate）にする。承認レコードのIDのような個別のパスを
// 名前に載せないため、スパン名の基数が増えない。
func (s *Server) registerV1(pattern string, h http.HandlerFunc) {
	// 無効のときはそのまま登録する（経路に追加の処理を載せない）。
	if s.opts.Tracer == nil {
		s.mux.HandleFunc(pattern, h)
		return
	}
	s.mux.HandleFunc(pattern, s.tracedRoute(pattern, h))
}

// tracedRoute は、経路ごとのサーバースパンで覆ったハンドラーを返す。
// 呼び出し元の分散トレースの文脈は W3C Trace Context（traceparent ヘッダ）で受け取る。
func (s *Server) tracedRoute(pattern string, next http.HandlerFunc) http.HandlerFunc {
	tracer, propagator := s.opts.Tracer, s.opts.Propagator
	// http.route にはメソッドを含めない（セマンティック規約の route はパスのひな形）。
	route := pattern
	if i := strings.IndexByte(pattern, ' '); i >= 0 {
		route = pattern[i+1:]
	}
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := propagator.Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		ctx, span := tracer.Start(ctx, pattern, trace.WithSpanKind(trace.SpanKindServer))
		defer span.End()
		sw := &statusWriter{ResponseWriter: w}
		next(sw, r.WithContext(ctx))
		// 属性は HTTP セマンティック規約の名前（http.request.method、http.route、http.response.status_code）。
		// 本文・ヘッダ・クエリ・クライアントの情報（IP など）は載せない。審査対象の原文や認証情報が
		// 計測データに載ることはない（監査ログと同じ原則）。
		span.SetAttributes(
			attribute.String("http.request.method", r.Method),
			attribute.String("http.route", route),
			attribute.Int("http.response.status_code", sw.status),
		)
		// 5xx だけをスパン上の失敗にする。4xx は呼び出し側の誤りであり、この経路の障害ではない。
		if sw.status >= 500 {
			span.SetStatus(codes.Error, strconv.Itoa(sw.status))
		}
	}
}

// statusWriter は、応答のステータスコードを記録する ResponseWriter。書き込みはそのまま委譲する。
type statusWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

// evaluateSpan は、審査の実行を覆う内部スパンを開始する。無効のときは nil のスパンを返す。
// 属性は GenAI のセマンティック規約の名前空間に沿う。判定に使った原文は一切載せない
// （載せるのは判定の結果と、根拠になったルールのIDだけ）。
func (s *Server) evaluateSpan(ctx context.Context) (context.Context, trace.Span) {
	if s.opts.Tracer == nil {
		return ctx, nil
	}
	return s.opts.Tracer.Start(ctx, "evaluate",
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(attribute.String("gen_ai.operation.name", "evaluate")))
}
