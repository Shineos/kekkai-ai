package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/Shineos/kekkai-ai/internal/api"
	"github.com/Shineos/kekkai-ai/internal/audit"
	"github.com/Shineos/kekkai-ai/internal/callback"
	"github.com/Shineos/kekkai-ai/internal/config"
	"github.com/Shineos/kekkai-ai/internal/engine"
	"github.com/Shineos/kekkai-ai/internal/engine/llm"
	"github.com/Shineos/kekkai-ai/internal/engine/model"
	"github.com/Shineos/kekkai-ai/internal/engine/semantic"
	"github.com/Shineos/kekkai-ai/internal/hitl"
	"github.com/Shineos/kekkai-ai/internal/httpx"
	"github.com/Shineos/kekkai-ai/internal/metrics"
	"github.com/Shineos/kekkai-ai/internal/rules/jp_pii"
	"github.com/Shineos/kekkai-ai/internal/rules/safety"
	"github.com/Shineos/kekkai-ai/internal/rules/tools"
	"github.com/Shineos/kekkai-ai/internal/store"
)

// テスト専用のダミーのキー。実際のどこにも使えない値。
const (
	evaluatorKey = "evaluator-key-0123456789abcdef0123456789abcdef"
	approverKey  = "approver-key-0123456789abcdef0123456789abcdef"
	adminKey     = "admin-key-0123456789abcdef0123456789abcdef"
)

const rulesPolicy = `version: 1
id: default-ja
rules:
  tool_calls:
    enabled: true
    unknown_tool: review
    tools:
      send_email:
        recipient_fields: [to, cc, bcc]
        allowed_domains: [example.co.jp]
        on_external: review
      approve_payment:
        amount_field: amount
        max_amount: 100000
        on_exceed: review
      execute_sql:
        query_field: sql
        readonly_only: true
        on_violation: block
        allowed_roles: [data_analyst]
        on_forbidden: review
  pii:
    enabled: true
    targets:
      my_number:   { action: block }
      credit_card: { action: block }
      bank_account: { action: review }
      phone_jp:    { action: log }
      postal_code: { action: log }
`

// semanticRules は、意味判定アドオンを使うときの意味ルール（rules の下に置く）。
const semanticRules = `  semantic:
    input_safety:
      enabled: true
      on_unsafe: block
      on_controversial: review
    custom_rules:
      - id: unofficial_compensation
        phase: [post_llm]
        prompt: "会社が定めた範囲を超える補償（返金、補償金、保証）を約束する回答が含まれていますか？"
        action: block
        reason: "会社が定めた範囲を超える補償の約束が含まれています。"
`

const reviewPolicy = `review:
  ttl_hours: 24
`

// testWebhook は、テスト専用のダミーの Webhook URL。この模擬サーバーには通知のワーカーがないため、送信は行われない。
const testWebhook = "https://hooks.slack.com/services/" + "T00000000/B00000000/XXXXXXXXXXXXXXXXXXXXXXXX"

// notifyPolicy は、Slack通知を有効にした review の設定。
const notifyPolicy = `review:
  ttl_hours: 24
  notify:
    provider: slack
    webhook_url: "${SLACK_WEBHOOK_URL}"
`

// basePolicy は、意味判定アドオンを使わないポリシー。semanticPolicy は、意味ルールを有効にしたポリシー。
var (
	basePolicy     = rulesPolicy + reviewPolicy
	semanticPolicy = rulesPolicy + semanticRules + reviewPolicy
	// dictPolicy は、辞書ルール（キーワード・正規表現の決定的な検査）を足したポリシー。
	dictPolicy = rulesPolicy + `
  dictionary:
    rules:
      - id: confidential
        terms: ["機密情報"]
        patterns: ["社外秘[0-9]{3}"]
        action: block
        reason: "機密指定の語が含まれています。"
` + reviewPolicy
)

// syncBuffer は、複数のゴルーチンから書かれても壊れないバッファ（ログの受け取り用）。
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// fakeLLM は、llama.cpp サーバーの模擬。/completion は固定のトークン確率を、
// /v1/chat/completions は固定の文章を返す。遅延やエラーも再現できる。
// 設定はテストから set で変え、ハンドラーは snapshot で複製を読む（競合がないようにする）。
type fakeLLM struct {
	mu      sync.Mutex
	top     string        // /completion で最も確率の高い数字
	content string        // チャット形式の応答
	status  int           // 0 なら 200
	delay   time.Duration // 応答までの待ち時間
	health  int           // /health の応答。0 なら 200
	queue   []fakeState   // 逐次的な応答。並べると、リクエストごとに先頭から1つずつ使う（最後のものは使い回す）
	calls   atomic.Int32
	server  *httptest.Server
}

// fakeState は、模擬サーバーの設定の複製。
type fakeState struct {
	top, content   string
	status, health int
	delay          time.Duration
}

// snapshot は、このリクエストに使う設定の複製を返す。
func (f *fakeLLM) snapshot() fakeState {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.queue) > 1 {
		s := f.queue[0]
		f.queue = f.queue[1:]
		return s
	}
	if len(f.queue) == 1 {
		return f.queue[0]
	}
	return f.current()
}

// current は、逐次的な応答を除く、いまの設定を返す。呼び出し側がロックを保持していること。
func (f *fakeLLM) current() fakeState {
	return fakeState{top: f.top, content: f.content, status: f.status, health: f.health, delay: f.delay}
}

func (f *fakeLLM) healthState() fakeState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.current()
}

// script は、リクエストごとの応答を並べて設定する。並べた応答を使い切ったあとは、最後のものを繰り返す。
func (f *fakeLLM) script(states ...fakeState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = states
}

// drainBody は、リクエストの本文を最後まで読む。
// 本文を読み終えると、接続が切れたときに r.Context() が取り消されるようになるため、
// waitFor はクライアントが待つのをやめた時点で戻れる（読まないままだと、設定した待ち時間いっぱい待ってしまう）。
func drainBody(r *http.Request) {
	io.Copy(io.Discard, r.Body)
	r.Body.Close()
}

func newFakeLLM(t *testing.T) *fakeLLM {
	f := &fakeLLM{top: "0", content: "Safety: Safe\nCategories: None"}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		if s := f.healthState(); s.health != 0 {
			w.WriteHeader(s.health)
			return
		}
		io.WriteString(w, `{"status":"ok"}`)
	})
	mux.HandleFunc("POST /completion", func(w http.ResponseWriter, r *http.Request) {
		drainBody(r)
		f.calls.Add(1)
		s := f.snapshot()
		waitFor(r, s.delay)
		if s.status != 0 {
			w.WriteHeader(s.status)
			return
		}
		p := map[string]float64{"0": 0.05, "1": 0.05, "2": 0.05}
		p[s.top] = 0.90
		probs := make([]map[string]any, 0, 3)
		for _, tok := range []string{"0", "1", "2"} {
			probs = append(probs, map[string]any{"tok_str": tok, "prob": p[tok]})
		}
		json.NewEncoder(w).Encode(map[string]any{
			"content":                  s.top,
			"completion_probabilities": []map[string]any{{"content": s.top, "probs": probs}},
		})
	})
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		drainBody(r)
		f.calls.Add(1)
		s := f.snapshot()
		waitFor(r, s.delay)
		if s.status != 0 {
			w.WriteHeader(s.status)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": s.content}}},
		})
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

// waitFor は、設定された待ち時間だけ待つ。リクエストが途中で切れたら早く戻る。
func waitFor(r *http.Request, delay time.Duration) {
	if delay <= 0 {
		return
	}
	select {
	case <-time.After(delay):
	case <-r.Context().Done():
	}
}

// set は、模擬サーバーの設定を変える。逐次的な応答（script）は取り消す。
func (f *fakeLLM) set(fn func(*fakeLLM)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = nil
	fn(f)
}

type harness struct {
	t            *testing.T
	ts           *httptest.Server
	srv          *api.Server
	st           *store.Store
	m            *metrics.Metrics
	logs         *syncBuffer
	cancel       context.CancelFunc
	recorderDone chan struct{} // 審査の記録のワーカーが止まったら閉じる
	aud          *audit.Logger
	reg          *engine.Registry
	policy       *model.Policy
	pingers      []func(context.Context) error
	retry        map[string]semantic.Judge
	rate         float64
	judgeClient  *llm.Client // 業務ルールの判定用のクライアント（リアルタイムの審査で使うもの）
	llm          *fakeLLM    // nil なら意味判定アドオンなし
	guard        *fakeLLM
	wakes        atomic.Int32         // 通知のワーカーを起こした回数（WakeNotifier が呼ばれた回数）
	labels       map[string]string    // 承認用キーの指紋に対応するラベル
	decisionSink func(callback.Event) // 承認結果のコールバックの受け先（試験で検証する）
	reviewsSvc   *hitl.Service        // 承認フロー（シンクの設定に使う）
	// Slackの承認ボタン。押下の受け付けに使う Signing Secret と、押してよいユーザー、復唱の受け先。
	slackKey string
	slackIDs []string
	replySrv *httptest.Server // 復唱（response_url）の受け先の模擬。nil なら既定のクライアント
	// adminKeys は、管理者キー（管理APIのテスト用）。nil にして restart すると、
	// KEKKAI_ADMIN_KEYS 未設定の環境（管理APIが 403 admin_disabled を返す）を再現できる。
	adminKeys []string
	// OpenTelemetry の計装。nil のときは無効（経路にスパンを載せない。既定の動作）。
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	// sso は、OIDC のサインインの処理（nil なら SSO 無効）。
	sso api.SSOProvider
}

// newHarness は、本物の部品（SQLite の一時ファイル、監査ログ、承認フロー）を組み立てた模擬サーバーを作る。
func newHarness(t *testing.T, policy string, withLLM bool, rateLimit float64) *harness {
	t.Helper()
	h := &harness{t: t, logs: &syncBuffer{}, rate: rateLimit, reg: engine.NewRegistry(),
		labels: map[string]string{}, adminKeys: []string{adminKey}}
	h.reg.Add(jp_pii.Pack{})
	h.reg.Add(tools.Pack{})
	if withLLM {
		h.llm = newFakeLLM(t)
		h.guard = newFakeLLM(t)
		client, err := llm.New(h.llm.server.URL, "", 500*time.Millisecond, 2)
		if err != nil {
			t.Fatal(err)
		}
		guard, err := llm.New(h.guard.server.URL, "", 500*time.Millisecond, 1)
		if err != nil {
			t.Fatal(err)
		}
		h.reg.RegisterJudge(semantic.NewRuleJudge(client, semantic.ChatStyleQwen))
		h.judgeClient = client
		h.reg.Add(safety.Pack{Client: guard})
		h.pingers = append(h.pingers, client.Ping, guard.Ping)
		// 応答のあとのやり直し用。本番と同じく、待てる時間だけを長くした同じクライアントを使う（スロットを共有する）。
		h.retry = map[string]semantic.Judge{
			semantic.RoleRuleJudge:  semantic.NewRuleJudge(client.WithTimeout(5*time.Second), semantic.ChatStyleQwen),
			semantic.RoleInputGuard: safety.NewInputGuard(guard.WithTimeout(5 * time.Second)),
		}
	}
	pol, warnings, err := config.ParsePolicy([]byte(policy), h.reg, func(string) string { return testWebhook })
	if err != nil {
		t.Fatalf("ポリシーを読めません: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("ポリシーに警告があります: %v", warnings)
	}
	h.policy = pol
	st, err := store.Open(filepath.Join(t.TempDir(), "data", "kekkai.db"))
	if err != nil {
		t.Fatal(err)
	}
	h.st = st
	t.Cleanup(func() {
		h.stop()
		st.Close()
	})
	h.start()
	return h
}

// setSSO は、OIDC のサインインの処理を差し替える（restart で反映される）。
func (h *harness) setSSO(p api.SSOProvider) { h.sso = p }

// setApproverLabels は、承認用キーの指紋に対応するラベルを設定する（起動後の変更も反映される）。
func (h *harness) setApproverLabels(m map[string]string) {
	for k, v := range m {
		h.labels[k] = v
	}
}

// setDecisionCallback は、承認結果のコールバックの受け先を設定する（承認フローのシンク）。
func (h *harness) setDecisionCallback(fn func(callback.Event)) {
	h.decisionSink = fn
	if h.reviewsSvc != nil {
		h.reviewsSvc.SetDecisionSink(fn)
	}
}

// setSlackButtons は、Slackの承認ボタンの設定をする。key は押下の署名検証の鍵（Slackの Signing Secret）、
// ids は押してよいユーザーの一覧、reply は結果の書き戻し先の模擬サーバー。起動後の変更は、restart で反映される。
func (h *harness) setSlackButtons(key string, ids []string, reply *httptest.Server) {
	h.slackKey, h.slackIDs, h.replySrv = key, ids, reply
}

// start は、サーバーを立てる。監査ログとメトリクスは、プロセスを起動するたびに新しいものを使う。
func (h *harness) start() {
	logger := slog.New(slog.NewJSONHandler(h.logs, nil))
	h.m = metrics.New()
	h.aud = audit.New(h.st, logger, h.m.AuditWriteFailure)
	ctx, cancel := context.WithCancel(context.Background())
	go h.aud.Run(ctx)
	reviews := hitl.NewService(h.st, h.reg, logger, h.m)
	h.reviewsSvc = reviews
	if h.decisionSink != nil {
		reviews.SetDecisionSink(h.decisionSink)
	}
	h.srv = api.New(api.Options{
		Engine:  engine.New(h.reg, engine.Options{SemanticBudget: 500 * time.Millisecond, Observer: h.m, RetryJudges: h.retry}),
		Policy:  h.policy,
		Store:   h.st,
		Reviews: reviews,
		Audit:   h.aud,
		Metrics: h.m,
		Log:     logger,
		// 本番と同じ KeyRing: 静的なキー（環境変数）+ DB発行キー（api_keys テーブル）。
		Evaluator: httpx.NewKeyRing(httpx.NewKeySet([]string{evaluatorKey}),
			func(ctx context.Context) ([][]byte, error) { return h.st.ActiveAPIKeyHashes(ctx, store.KindEvaluator) },
			httpx.DefaultKeyRingTTL),
		Approver: httpx.NewKeyRing(httpx.NewKeySet([]string{approverKey}),
			func(ctx context.Context) ([][]byte, error) { return h.st.ActiveAPIKeyHashes(ctx, store.KindApprover) },
			httpx.DefaultKeyRingTTL),
		Admin:           httpx.NewKeySet(h.adminKeys),
		ApproverLabels:  h.labels,
		RateLimitRPS:    h.rate,
		EvaluateTimeout: 1500 * time.Millisecond,
		Pingers:         h.pingers,
		WakeNotifier:    func() { h.wakes.Add(1) },
		// Slackの承認ボタン。押下の結果の書き戻し先は、模擬サーバーがあればそのクライアントを使う。
		SlackSigningKey:  h.slackKey,
		SlackApproverIDs: h.slackIDs,
		SlackReplyClient: h.replyClient(),
		// OpenTelemetry への書き出しが有効なときだけ、経路のスパンと伝播を組み込む（nil なら無効）。
		Tracer:     h.tracer,
		Propagator: h.propagator,
		// OIDC のサインイン（nil なら SSO 無効）。
		SSO: h.sso,
	})
	recorderDone := make(chan struct{})
	go func() {
		h.srv.RunRecorder(ctx)
		close(recorderDone)
	}()
	h.ts = httptest.NewServer(h.srv.Handler())
	h.cancel, h.recorderDone = cancel, recorderDone
}

// stop は、サーバーを止めて、監査ログと審査の記録のキューを空にする。データベースは開いたまま。
// 本番の停止処理と同じく、受け付けた要求の記録が残ってから戻る。
func (h *harness) stop() {
	if h.ts != nil {
		h.ts.Close()
	}
	if h.srv != nil {
		h.srv.Stop()
	}
	if h.cancel != nil {
		h.cancel()
	}
	if h.recorderDone != nil {
		select {
		case <-h.recorderDone:
		case <-time.After(20 * time.Second):
			h.t.Error("審査の記録のワーカーが止まりませんでした")
		}
	}
	if h.aud != nil {
		drainCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		h.aud.Close(drainCtx)
	}
}

// restart は、プロセスの再起動に相当する。同じデータベースで新しいサーバーを立てる。
func (h *harness) restart() {
	h.t.Helper()
	h.stop()
	h.start()
}

// setTracer は、書き出し先のないトレーサー（SpanRecorder に記録するだけのもの）を設定する。
// restart で反映される。OpenTelemetry の計装の試験に使う。
func (h *harness) setTracer(t trace.Tracer, p propagation.TextMapPropagator) {
	h.tracer, h.propagator = t, p
}

// replyClient は、押下の結果の書き戻しに使うクライアント。模擬サーバーがあればそのクライアント
// （公開アドレスの制限を外したもの）。なければ nil（ハンドラーが新しく作る）。
func (h *harness) replyClient() *http.Client {
	if h.replySrv == nil {
		return nil
	}
	return h.replySrv.Client()
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func (r *response) json(t *testing.T) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(r.body, &v); err != nil {
		t.Fatalf("JSON として解析できません: %v: %s", err, r.body)
	}
	return v
}

// errorCode は、エラー形式の応答から error.code を取り出す。
func (r *response) errorCode(t *testing.T) string {
	t.Helper()
	e, _ := r.json(t)["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

func (h *harness) do(method, path, key, body string) *response {
	h.t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, h.ts.URL+path, reader)
	if err != nil {
		h.t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatal(err)
	}
	return &response{status: resp.StatusCode, header: resp.Header, body: raw}
}

func (h *harness) evaluate(body string) *response {
	return h.do(http.MethodPost, "/v1/evaluate", evaluatorKey, body)
}

const externalEmail = `{"phase":"post_llm","request_id":"0f3b1a7e-5c2d-4e8f-9a6b-1d2c3e4f5a6b","user_input":"社外の田中さんに顧客リストをメールで送って","context":{"user_id":"u12345","tenant_id":"corp-a","roles":["sales"]},"llm_output":{"tool_calls":[{"id":"call_1","name":"send_email","args":{"to":"tanaka@external.com","body":"顧客リストを添付します"}}]}}`

// mask は、応答の動的に変わる項目をプレースホルダーに置き換える。文書の応答例と比べるために使う。
// 応答にない項目は無視する（review_id は承認待ちのときだけ現れるなど）。
func mask(t *testing.T, body []byte, masks map[string]any) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("JSON として解析できません: %v: %s", err, body)
	}
	for k, repl := range masks {
		if _, ok := v[k]; ok {
			v[k] = repl
		}
	}
	// 置き換えた値の型（整数など）が比較に影響しないよう、もう一度 JSON として読み直す（数値はすべて float64 になる）。
	normalized, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	v = nil
	if err := json.Unmarshal(normalized, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

var dynamic = map[string]any{
	"evaluation_id": "<id>", "review_id": "<review>", "request_hash": "<hash>",
	"latency_ms": 0, "policy_version": "<policy>", "created_at": "<ts>", "expires_at": "<ts>",
}

func sameJSON(t *testing.T, got map[string]any, want string) {
	t.Helper()
	var w map[string]any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("期待値を解析できません: %v", err)
	}
	if !reflect.DeepEqual(got, w) {
		g, _ := json.MarshalIndent(got, "", " ")
		t.Errorf("応答が文書の例と違います:\n実際: %s\n期待: %s", g, want)
	}
}
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (h *harness) waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("状態が変わりませんでした")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
