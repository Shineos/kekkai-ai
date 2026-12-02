package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- テスト用の子プロセス（テストバイナリ自身を MCP サーバーとして再利用する） ---
//
// KEKKAI_TEST_MCP_CHILD=1 で起動されたとき、このテスト関数は本物の MCP サーバーのように
// stdin/stdout で応答する。終了時に os.Exit で抜けるため、テストフレームワークの出力
// （PASS 行など）がプロトコルのストリームを汚さない。

func TestHelperMCPChild(t *testing.T) {
	if os.Getenv("KEKKAI_TEST_MCP_CHILD") != "1" {
		t.Skip()
	}
	out := bufio.NewWriter(os.Stdout)
	write := func(raw []byte) {
		out.Write(raw)
		out.WriteByte('\n')
		out.Flush()
	}
	writeResult := func(id json.RawMessage, result any) {
		raw, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": json.RawMessage(id), "result": result,
		})
		write(raw)
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 16*1024), 1024*1024)
	for sc.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "tools/list":
			writeResult(req.ID, map[string]any{
				"tools": []map[string]string{{"name": "echo_tool"}, {"name": "sample_tool"}},
			})
		case "tools/call":
			var p struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if p.Name == "sample_tool" {
				// 子→クライアント要求（sampling）を出し、応答を待ってから結果を返す。
				write([]byte(`{"jsonrpc":"2.0","id":"srv-sample-1","method":"sampling/createMessage","params":{"maxTokens":1}}`))
				_ = readChildSide(os.Stdin)
				writeResult(req.ID, map[string]any{
					"content": []map[string]string{{"type": "text", "text": "sampled"}},
				})
				continue
			}
			args := string(p.Arguments)
			if args == "" {
				args = "{}"
			}
			writeResult(req.ID, map[string]any{
				"content": []map[string]string{{"type": "text", "text": "executed:" + p.Name + ":" + args}},
			})
		default:
			if len(req.ID) > 0 {
				writeResult(req.ID, map[string]any{"echo": req.Method})
			}
		}
	}
	os.Exit(0)
}

// readChildSide は、子プロセス側でクライアントからの1行（sampling 応答など）を読み捨てる。
func readChildSide(f *os.File) bool {
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 16*1024), 1024*1024)
	return sc.Scan()
}

// --- フェイクの Kekkai サーバー ---

type fakeKekkai struct {
	mu             sync.Mutex
	verdicts       []string // evaluate ごとに先頭から消費（空になったら最後の値を繰り返す）
	reviewStatuses []string // get_review ごとに先頭から消費（空になったら pending を返す）
	reviewHash     string   // get_review が返す request_hash（evaluate も同じ値を返す）
	reviewID       string
	evaluateStatus int
	evaluateCalls  int
	cancelCalls    int
	getReviewCalls int
}

func (f *fakeKekkai) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.URL.Path == "/v1/evaluate" && r.Method == http.MethodPost:
			f.evaluateCalls++
			if f.evaluateStatus != 0 && f.evaluateStatus != http.StatusOK {
				w.WriteHeader(f.evaluateStatus)
				return
			}
			d := "ALLOW"
			if len(f.verdicts) > 0 {
				d = f.verdicts[0]
				if len(f.verdicts) > 1 {
					f.verdicts = f.verdicts[1:]
				}
			}
			resp := map[string]any{"decision": d, "evaluation_id": "ev-1", "policy_version": "p", "degraded": false, "items": []any{}, "reasons": []any{}}
			if d == "BLOCK" {
				resp["reasons"] = []map[string]string{{"rule": "rule-1"}}
			}
			if d == "HUMAN_REVIEW" {
				resp["review_id"] = f.reviewID
				resp["request_hash"] = f.reviewHash
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(resp)
		case r.URL.Path == "/v1/reviews/rev-1" && r.Method == http.MethodGet:
			f.getReviewCalls++
			st := "pending"
			if len(f.reviewStatuses) > 0 {
				st = f.reviewStatuses[0]
				if len(f.reviewStatuses) > 1 {
					f.reviewStatuses = f.reviewStatuses[1:]
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"status": st, "request_hash": f.reviewHash})
		case r.URL.Path == "/v1/reviews/rev-1/cancel" && r.Method == http.MethodPost:
			f.cancelCalls++
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func (f *fakeKekkai) snapshot() (evaluate, cancel, getReview int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.evaluateCalls, f.cancelCalls, f.getReviewCalls
}

// setReviewStatuses は、get_review の応答列を差し替える（起動後のテストからも安全に呼べる）。
func (f *fakeKekkai) setReviewStatuses(s []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reviewStatuses = s
}

// --- ハーネス ---

type testClient struct {
	in    io.WriteCloser
	lines chan map[string]any
}

// startTestGateway は、ゲートウェイをパイプで囲んで起動し、クライアント側の操作子を返す。
func startTestGateway(t *testing.T, cfg Config) *testClient {
	t.Helper()
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	tc := &testClient{in: stdinW, lines: make(chan map[string]any, 64)}
	go func() {
		sc := bufio.NewScanner(stdoutR)
		sc.Buffer(make([]byte, 16*1024), 1024*1024)
		for sc.Scan() {
			if os.Getenv("KEKKAI_TEST_DEBUG") == "1" {
				fmt.Fprintln(os.Stderr, "[harness] line:", sc.Text())
			}
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				tc.lines <- m
			}
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = stdinW.Close()
	})
	go func() { _ = Run(ctx, cfg, stdinR, stdoutW) }()
	return tc
}

func (tc *testClient) send(t *testing.T, raw string) {
	t.Helper()
	if _, err := tc.in.Write([]byte(raw + "\n")); err != nil {
		t.Fatal(err)
	}
}

// sendWithID は、数値 id の要求を送り、その id を返す。
func (tc *testClient) sendWithID(t *testing.T, id int, method, params string) {
	t.Helper()
	paramsPart := ""
	if params != "" {
		paramsPart = `,"params":` + params
	}
	tc.send(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"%s"%s}`, id, method, paramsPart))
}

// waitLine は、述語に合う最初の応答行を待つ。
func (tc *testClient) waitLine(t *testing.T, pred func(m map[string]any) bool, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case m := <-tc.lines:
			if pred(m) {
				return m
			}
		case <-deadline:
			t.Fatalf("応答を待っている間にタイムアウトしました")
		}
	}
}

// waitResult は、指定した数値 id の result 付き応答を待つ。
func (tc *testClient) waitResult(t *testing.T, id float64, timeout time.Duration) map[string]any {
	return tc.waitLine(t, func(m map[string]any) bool {
		idv, _ := m["id"].(float64)
		return idv == id && m["result"] != nil
	}, timeout)
}

// waitError は、指定した数値 id の error 付き応答（または isError の結果）を待つ。
func (tc *testClient) waitIsError(t *testing.T, id float64, timeout time.Duration) map[string]any {
	return tc.waitLine(t, func(m map[string]any) bool {
		idv, _ := m["id"].(float64)
		if idv != id {
			return false
		}
		if m["error"] != nil {
			return true
		}
		result, ok := m["result"].(map[string]any)
		return ok && result["isError"] == true
	}, timeout)
}

// --- テスト本体 ---

func newGatewayConfig(t *testing.T, baseURL string) (Config, *fakeKekkai) {
	t.Helper()
	fk := &fakeKekkai{reviewID: "rev-1", reviewHash: "hash-1"}
	ts := httptest.NewServer(fk.handler())
	t.Cleanup(ts.Close)
	if baseURL == "" {
		baseURL = ts.URL
	}
	t.Setenv("KEKKAI_TEST_MCP_CHILD", "1")
	cfg := Config{
		BaseURL:            baseURL,
		EvaluatorKey:       "ev-key",
		ReviewTimeout:      2 * time.Second,
		EvaluateTimeout:    2 * time.Second,
		MaxMessageBytes:    256 * 1024,
		MaxConcurrentHolds: 32,
		Command:            []string{os.Args[0], "-test.run=TestHelperMCPChild"},
	}
	return cfg, fk
}

func TestPassthroughToolsList(t *testing.T) {
	cfg, _ := newGatewayConfig(t, "")
	tc := startTestGateway(t, cfg)
	tc.sendWithID(t, 1, "tools/list", "")
	resp := tc.waitResult(t, 1, 5*time.Second)
	tools := resp["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("tools/list の応答が違います: %v", resp)
	}
}

func TestAllowForwardsCall(t *testing.T) {
	cfg, fk := newGatewayConfig(t, "")
	fk.verdicts = []string{"ALLOW"}
	tc := startTestGateway(t, cfg)
	tc.sendWithID(t, 2, "tools/call", `{"name":"echo_tool","arguments":{"x":1}}`)
	resp := tc.waitResult(t, 2, 5*time.Second)
	result := resp["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)
	if !strings.Contains(content["text"].(string), "executed:echo_tool") {
		t.Fatalf("子プロセスの実行結果が届いていません: %v", resp)
	}
	if result["isError"] == true {
		t.Fatalf("ALLOW の呼び出しがエラーになっています: %v", resp)
	}
}

func TestBlockReturnsIsError(t *testing.T) {
	cfg, fk := newGatewayConfig(t, "")
	fk.verdicts = []string{"BLOCK"}
	tc := startTestGateway(t, cfg)
	tc.sendWithID(t, 3, "tools/call", `{"name":"echo_tool"}`)
	resp := tc.waitIsError(t, 3, 5*time.Second)
	result := resp["result"].(map[string]any)
	if result["kekkai_blocked"] != true {
		t.Fatalf("kekkai_blocked がありません: %v", resp)
	}
	content := result["content"].([]any)[0].(map[string]any)
	if !strings.Contains(content["text"].(string), "rule-1") {
		t.Fatalf("ルールIDが載っていません: %v", resp)
	}
}

func TestHumanReviewApprove(t *testing.T) {
	cfg, fk := newGatewayConfig(t, "")
	fk.verdicts = []string{"HUMAN_REVIEW"}
	fk.reviewStatuses = []string{"pending", "approved"}
	tc := startTestGateway(t, cfg)
	tc.sendWithID(t, 4, "tools/call", `{"name":"echo_tool"}`)
	resp := tc.waitResult(t, 4, 8*time.Second)
	result := resp["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)
	if !strings.Contains(content["text"].(string), "executed:echo_tool") {
		t.Fatalf("承認後に転送されていません: %v", resp)
	}
	if _, cancel, _ := fk.snapshot(); cancel != 0 {
		t.Fatalf("承認済みなのに cancel が呼ばれています: %d", cancel)
	}
}

func TestHumanReviewRejected(t *testing.T) {
	cfg, fk := newGatewayConfig(t, "")
	fk.verdicts = []string{"HUMAN_REVIEW"}
	fk.reviewStatuses = []string{"rejected"}
	tc := startTestGateway(t, cfg)
	tc.sendWithID(t, 5, "tools/call", `{"name":"echo_tool"}`)
	resp := tc.waitIsError(t, 5, 5*time.Second)
	result := resp["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)
	if !strings.Contains(content["text"].(string), "rejected") {
		t.Fatalf("却下の理由が載っていません: %v", resp)
	}
}

func TestHoldTimeoutCancelsReview(t *testing.T) {
	cfg, fk := newGatewayConfig(t, "")
	fk.verdicts = []string{"HUMAN_REVIEW"}
	cfg.ReviewTimeout = 300 * time.Millisecond
	tc := startTestGateway(t, cfg)
	tc.sendWithID(t, 6, "tools/call", `{"name":"echo_tool"}`)
	resp := tc.waitIsError(t, 6, 8*time.Second)
	result := resp["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)
	if !strings.Contains(content["text"].(string), "timed out") {
		t.Fatalf("タイムアウトの理由が載っていません: %v", resp)
	}
	// タイムアウト時に cancel が呼ばれる（呼ばないと実行されない承認が TTL の間残る）。
	_, cancel, _ := fk.snapshot()
	if cancel != 1 {
		t.Fatalf("タイムアウト時に cancel が呼ばれていません: %d", cancel)
	}
}

func TestCancelledNotificationCancelsHold(t *testing.T) {
	cfg, fk := newGatewayConfig(t, "")
	fk.verdicts = []string{"HUMAN_REVIEW"}
	tc := startTestGateway(t, cfg)
	tc.sendWithID(t, 7, "tools/call", `{"name":"echo_tool"}`)
	time.Sleep(200 * time.Millisecond) // 保留の登録を待つ
	tc.send(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`)
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, cancel, _ := fk.snapshot()
		if cancel == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cancelled 通知で cancel が呼ばれていません")
		}
		time.Sleep(50 * time.Millisecond)
	}
	select {
	case m := <-tc.lines:
		if _, isResult := m["result"]; isResult {
			t.Fatalf("キャンセル後に結果が届いています: %v", m)
		}
	case <-time.After(300 * time.Millisecond):
	}
}

func TestUnreachableFailClosed(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close() // すぐ閉じて接続拒否にする
	cfg, _ := newGatewayConfig(t, deadURL)
	tc := startTestGateway(t, cfg)
	tc.sendWithID(t, 8, "tools/call", `{"name":"echo_tool"}`)
	resp := tc.waitIsError(t, 8, 5*time.Second)
	result := resp["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)
	if !strings.Contains(content["text"].(string), "unavailable") {
		t.Fatalf("到達不能の理由が載っていません: %v", resp)
	}
}

func TestEvaluateNon2xxFailClosed(t *testing.T) {
	cfg, fk := newGatewayConfig(t, "")
	fk.evaluateStatus = http.StatusTooManyRequests
	tc := startTestGateway(t, cfg)
	tc.sendWithID(t, 9, "tools/call", `{"name":"echo_tool"}`)
	resp := tc.waitIsError(t, 9, 5*time.Second)
	result := resp["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)
	if !strings.Contains(content["text"].(string), "unavailable") {
		t.Fatalf("429 の理由が載っていません: %v", resp)
	}
}

func TestServerRequestPassthrough(t *testing.T) {
	cfg, fk := newGatewayConfig(t, "")
	fk.verdicts = []string{"ALLOW"}
	tc := startTestGateway(t, cfg)
	tc.sendWithID(t, 10, "tools/call", `{"name":"sample_tool"}`)
	sampling := tc.waitLine(t, func(m map[string]any) bool {
		method, _ := m["method"].(string)
		return method == "sampling/createMessage"
	}, 5*time.Second)
	if sampling["id"] != "srv-sample-1" {
		t.Fatalf("子→クライアント要求の id が違います: %v", sampling)
	}
	tc.send(t, `{"jsonrpc":"2.0","id":"srv-sample-1","result":{"model":"test-model"}}`)
	resp := tc.waitResult(t, 10, 5*time.Second)
	result := resp["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)
	if content["text"] != "sampled" {
		t.Fatalf("sampling 後の実行結果が違います: %v", resp)
	}
}

func TestIDTypesPreserved(t *testing.T) {
	cfg, _ := newGatewayConfig(t, "")
	tc := startTestGateway(t, cfg)
	// 子は送られた順に応答するため、到着順に受け取る（先行待ちで別 id の行を捨てない）。
	tc.send(t, `{"jsonrpc":"2.0","id":"str-7","method":"custom/echo"}`)
	respStr := tc.waitLine(t, func(m map[string]any) bool {
		s, isStr := m["id"].(string)
		return isStr && s == "str-7" && m["result"] != nil
	}, 5*time.Second)
	tc.sendWithID(t, 8, "custom/echo", "")
	respNum := tc.waitResult(t, 8, 5*time.Second)
	if idv, ok := respNum["id"].(float64); !ok || idv != 8 {
		t.Fatalf("数値 id が保持されていません: %v", respNum)
	}
	if _, ok := respStr["result"]; !ok {
		t.Fatalf("文字列 id の応答が届いていません: %v", respStr)
	}
}

func TestMessageTooLarge(t *testing.T) {
	cfg, _ := newGatewayConfig(t, "")
	cfg.MaxMessageBytes = 200
	tc := startTestGateway(t, cfg)
	big := strings.Repeat("a", 500)
	tc.send(t, `{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"echo_tool","arguments":{"blob":"`+big+`"}}}`)
	resp := tc.waitLine(t, func(m map[string]any) bool {
		errObj, ok := m["error"].(map[string]any)
		return ok && errObj["code"] == float64(-32603)
	}, 5*time.Second)
	if idv, ok := resp["id"]; ok && idv != nil {
		t.Fatalf("id は null であるべきですが: %v", resp)
	}
}

func TestMaxConcurrentHolds(t *testing.T) {
	cfg, fk := newGatewayConfig(t, "")
	fk.verdicts = []string{"HUMAN_REVIEW", "ALLOW"}
	cfg.MaxConcurrentHolds = 1
	tc := startTestGateway(t, cfg)
	tc.sendWithID(t, 12, "tools/call", `{"name":"echo_tool"}`)
	time.Sleep(200 * time.Millisecond) // 1件目が保留に入るのを待つ
	tc.sendWithID(t, 13, "tools/call", `{"name":"echo_tool"}`)
	resp := tc.waitIsError(t, 13, 5*time.Second)
	result := resp["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)
	if !strings.Contains(content["text"].(string), "too many concurrent") {
		t.Fatalf("同時保留上限の理由が載っていません: %v", resp)
	}
	// 1件目を承認して片付ける。
	fk.setReviewStatuses([]string{"approved"})
	tc.waitResult(t, 12, 5*time.Second)
}
