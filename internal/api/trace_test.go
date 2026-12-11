// OpenTelemetry のAPI層のスパンの試験。書き出し先のないトレーサー（SpanRecorder）に記録させ、
// 経路のスパンと審査のスパンの内容（判定・ルールID・承認レコードのID。原文は載せない）を確かめる。
package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// spanRecorderHarness は、スパンを記録するトレーサーを組み込んだハーネスを作る。
func spanRecorderHarness(t *testing.T, policy string) (*harness, *tracetest.SpanRecorder) {
	t.Helper()
	h := newHarness(t, policy, false, 0)
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	h.setTracer(tp.Tracer("api-test"), propagation.TraceContext{})
	h.restart()
	return h, sr
}

// spansByName は、記録されたスパンのうち、名前が一致するものを返す。
func spansByName(t *testing.T, sr *tracetest.SpanRecorder, name string) []sdktrace.ReadOnlySpan {
	t.Helper()
	var out []sdktrace.ReadOnlySpan
	for _, s := range sr.Started() {
		if s.Name() == name {
			out = append(out, s)
		}
	}
	return out
}

// attrOf は、スパンの属性の値を文字列で返す（なければ空文字列と false）。
func attrOf(s sdktrace.ReadOnlySpan, key string) (string, bool) {
	for _, kv := range s.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.String(), true
		}
	}
	return "", false
}

// hasAttr は、スパンにそのキーの属性があるかを返す。
func hasAttr(s sdktrace.ReadOnlySpan, key string) bool {
	for _, kv := range s.Attributes() {
		if string(kv.Key) == key {
			return true
		}
	}
	return false
}

// assertNoRawText は、スパンのどの属性にも、審査対象の原文が載っていないことを確かめる。
func assertNoRawText(t *testing.T, sr *tracetest.SpanRecorder, sentinel string) {
	t.Helper()
	for _, s := range sr.Started() {
		for _, kv := range s.Attributes() {
			if emitted := kv.Value.String(); strings.Contains(emitted, sentinel) {
				t.Errorf("スパン %s の属性 %s に原文が載っています: %s", s.Name(), kv.Key, emitted)
			}
		}
	}
}

// TestTraceEvaluateSpans は、審査の経路のスパンと審査のスパンの内容を確かめる（ALLOW の場合）。
func TestTraceEvaluateSpans(t *testing.T) {
	h, sr := spanRecorderHarness(t, basePolicy)
	body := `{"phase":"pre_llm","user_input":"これは普通の入力です (sentinel-plain-text)"}`
	resp := h.evaluate(body)
	if resp.status != 200 {
		t.Fatalf("審査できませんでした: %d %s", resp.status, resp.body)
	}
	route := spansByName(t, sr, "POST /v1/evaluate")
	if len(route) != 1 {
		t.Fatalf("経路のスパンが1つありません: %d", len(route))
	}
	if route[0].SpanKind() != trace.SpanKindServer {
		t.Errorf("経路のスパンの種類が違います: %s", route[0].SpanKind())
	}
	if got, _ := attrOf(route[0], "http.route"); got != "/v1/evaluate" {
		t.Errorf("http.route が違います: %q", got)
	}
	if got, _ := attrOf(route[0], "http.response.status_code"); got != "200" {
		t.Errorf("ステータスコードが載っていません: %q", got)
	}
	// 審査のスパン。判定と適用ルールのIDを載せる。原文は載せない。
	ev := spansByName(t, sr, "evaluate")
	if len(ev) != 1 {
		t.Fatalf("審査のスパンが1つありません: %d", len(ev))
	}
	if ev[0].SpanKind() != trace.SpanKindInternal {
		t.Errorf("審査のスパンの種類が違います: %s", ev[0].SpanKind())
	}
	if got, _ := attrOf(ev[0], "gen_ai.operation.name"); got != "evaluate" {
		t.Errorf("gen_ai.operation.name が違います: %q", got)
	}
	if got, _ := attrOf(ev[0], "kekkai.evaluate.decision"); got != "ALLOW" {
		t.Errorf("判定が載っていません: %q", got)
	}
	if got, _ := attrOf(ev[0], "kekkai.evaluate.phase"); got != "pre_llm" {
		t.Errorf("フェーズが載っていません: %q", got)
	}
	if hasAttr(ev[0], "kekkai.evaluate.review_id") {
		t.Error("ALLOW なのに承認レコードのIDが載っています")
	}
	// 審査のスパンは経路のスパンの子。
	if ev[0].Parent().SpanID() != route[0].SpanContext().SpanID() {
		t.Error("審査のスパンが経路のスパンの子ではありません")
	}
	assertNoRawText(t, sr, "sentinel-plain-text")
}

// TestTraceBlockRuleIDs は、検出のあった審査のスパンに、根拠のルールのIDが載ることを確かめる。
func TestTraceBlockRuleIDs(t *testing.T) {
	h, sr := spanRecorderHarness(t, basePolicy)
	body := `{"phase":"pre_llm","user_input":"マイナンバーは 123456789018 です (sentinel-block-text)"}`
	resp := h.evaluate(body)
	if resp.status != 200 {
		t.Fatalf("審査できませんでした: %d %s", resp.status, resp.body)
	}
	ev := spansByName(t, sr, "evaluate")
	if len(ev) != 1 {
		t.Fatalf("審査のスパンが1つありません: %d", len(ev))
	}
	if got, _ := attrOf(ev[0], "kekkai.evaluate.decision"); got != "BLOCK" {
		t.Errorf("判定が載っていません: %q", got)
	}
	if got, _ := attrOf(ev[0], "kekkai.evaluate.rule_ids"); !strings.Contains(got, "my_number") {
		t.Errorf("ルールのIDが載っていません: %q", got)
	}
	assertNoRawText(t, sr, "sentinel-block-text")
}

// TestTraceReviewAndApproveSpans は、承認待ちと承認の経路のスパンを確かめる。
// スパン名はパターンのままで、承認レコードのID（個別のパス）は名前に載らない。
func TestTraceReviewAndApproveSpans(t *testing.T) {
	h, sr := spanRecorderHarness(t, basePolicy)
	// 知らないツールの呼び出しは承認待ちになる（unknown_tool: review）。
	body := `{"phase":"post_llm","llm_output":{"tool_calls":[{"id":"call_1","name":"mystery_tool","args":{"x":"1"}}]}}`
	resp := h.evaluate(body)
	if resp.status != 200 {
		t.Fatalf("審査できませんでした: %d %s", resp.status, resp.body)
	}
	var v map[string]any
	if err := json.Unmarshal(resp.body, &v); err != nil {
		t.Fatal(err)
	}
	reviewID, _ := v["review_id"].(string)
	if reviewID == "" {
		t.Fatal("承認待ちなのに review_id がありません")
	}
	ev := spansByName(t, sr, "evaluate")
	if len(ev) != 1 {
		t.Fatalf("審査のスパンが1つありません: %d", len(ev))
	}
	if got, _ := attrOf(ev[0], "kekkai.evaluate.decision"); got != "HUMAN_REVIEW" {
		t.Errorf("判定が載っていません: %q", got)
	}
	if got, _ := attrOf(ev[0], "kekkai.evaluate.review_id"); got != reviewID {
		t.Errorf("承認レコードのIDが載っていません: %q vs %q", got, reviewID)
	}
	// 承認の経路。スパン名はパターンのままで、IDは名前に載らない。
	if resp := h.do(http.MethodPost, "/v1/reviews/"+reviewID+"/approve", approverKey, `{"approver":"承認者A"}`); resp.status != 200 {
		t.Fatalf("承認できませんでした: %d %s", resp.status, resp.body)
	}
	approve := spansByName(t, sr, "POST /v1/reviews/{id}/approve")
	if len(approve) != 1 {
		t.Fatalf("承認の経路のスパンが1つありません: %d", len(approve))
	}
	if strings.Contains(approve[0].Name(), reviewID) {
		t.Error("スパン名に承認レコードのIDが載っています")
	}
	if got, _ := attrOf(approve[0], "http.route"); got != "/v1/reviews/{id}/approve" {
		t.Errorf("http.route が違います: %q", got)
	}
	assertNoRawText(t, sr, "mystery_tool")
}

// TestTraceParentFromTraceparentHeader は、呼び出し元の traceparent ヘッダの文脈を
// 受け取ることを確かめる（スパンが呼び出し元のトレースにつながる）。
func TestTraceParentFromTraceparentHeader(t *testing.T) {
	h, sr := spanRecorderHarness(t, basePolicy)
	traceID := "4bf92f3577b34da6a3ce929d0e0e4736"
	parentID := "00f067aa0ba902b7"
	body := `{"phase":"pre_llm","user_input":"これは普通の入力です"}`
	req, err := http.NewRequest(http.MethodPost, h.ts.URL+"/v1/evaluate", strings.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+evaluatorKey)
	req.Header.Set("traceparent", "00-"+traceID+"-"+parentID+"-01")
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("審査できませんでした: %d", resp.StatusCode)
	}
	route := spansByName(t, sr, "POST /v1/evaluate")
	if len(route) != 1 {
		t.Fatalf("経路のスパンが1つありません: %d", len(route))
	}
	// 呼び出し元のトレースIDを親として受け取る。
	if got := route[0].Parent().TraceID().String(); got != traceID {
		t.Errorf("traceparent のトレースIDが親になっていません: %q", got)
	}
}
