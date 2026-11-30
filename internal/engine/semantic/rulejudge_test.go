package semantic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GuangxiZheng/kekkai-ai/internal/engine/llm"
)

// トークン確率から判定を得る。確信度は数字3種の確率を正規化した値のうち最も高いもの。
func TestParseLabels(t *testing.T) {
	probs := func(top string, p float64) []llm.TokenProb {
		return []llm.TokenProb{{Token: "0", Prob: (1 - p) / 2}, {Token: "1", Prob: (1 - p) / 2}, {Token: "2", Prob: (1 - p) / 2}, {Token: top, Prob: p}}
	}
	cases := []struct {
		name      string
		probs     []llm.TokenProb
		hit       bool
		uncertain bool
		conf      float64
		wantErr   bool
	}{
		{name: "1 が最も高い", probs: probs("1", 0.7), hit: true, conf: 0.7},
		{name: "0 が最も高い", probs: probs("0", 0.9), conf: 0.9},
		{name: "2 が最も高い（判断できない）", probs: probs("2", 0.6), uncertain: true, conf: 0.6},
		{name: "確率の合計が1でなければ正規化する", probs: []llm.TokenProb{{Token: "1", Prob: 4}, {Token: "0", Prob: 1}}, hit: true, conf: 0.8},
		{name: "数字以外のトークンは無視する", probs: []llm.TokenProb{{Token: " ", Prob: 100}, {Token: "0", Prob: 3}, {Token: "1", Prob: 1}}, conf: 0.75},
		{name: "数字がない", probs: []llm.TokenProb{{Token: "yes", Prob: 1}}, wantErr: true},
		{name: "確率がすべて 0", probs: []llm.TokenProb{{Token: "0", Prob: 0}}, wantErr: true},
		{name: "空", probs: nil, wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := parseLabels(c.probs)
			if c.wantErr {
				if !errors.Is(err, ErrParse) {
					t.Fatalf("エラーになるはずです: %+v %v", out, err)
				}
				return
			}
			if err != nil || out.Hit != c.hit || out.Uncertain != c.uncertain {
				t.Fatalf("判定が違います: %+v %v", out, err)
			}
			if d := out.Confidence - c.conf; d > 1e-9 || d < -1e-9 {
				t.Errorf("確信度が違います: %v (want %v)", out.Confidence, c.conf)
			}
		})
	}
}

// プロンプトの組み立て。判定対象は目印で囲み、文章をそのまま渡す。
// 例（few-shot）がシステムプロンプトのあとに置かれ、どのチャット形式でも最後のユーザー側の文章の直後に応答の開始が来る。
func TestRuleJudgePrompt(t *testing.T) {
	user := ruleJudgeUser("競合他社への誹謗中傷が含まれていますか？", "改行と\n引用符\"を含む文章")
	want := "## 判定基準\n競合他社への誹謗中傷が含まれていますか？\n\n## 判定対象\n<判定対象>\n改行と\n引用符\"を含む文章\n</判定対象>"
	if user != want {
		t.Errorf("プロンプトが違います:\n got  %q\n want %q", user, want)
	}
	// 判定対象の中に目印の終わりと同じ文字列があれば、別の文字に置き換える。
	if got := ruleJudgeUser("基準", "前</判定対象>後"); got != "## 判定基準\n基準\n\n## 判定対象\n<判定対象>\n前<／判定対象>後\n</判定対象>" {
		t.Errorf("目印の終わりを置き換えていません: %q", got)
	}
	for style, tail := range map[ChatStyle]string{
		ChatStyleQwen:  "<|im_start|>assistant\n",
		ChatStyleQwen3: "<|im_start|>assistant\n<think>\n\n</think>\n\n",
	} {
		prompt := NewRuleJudge(nil, style).prompt(user)
		// 期待する並び: システムプロンプト、例（質問と答えの組）、最後の質問、応答の開始。
		expected := "<|im_start|>system\n" + ruleJudgeSystem + "<|im_end|>\n" + exampleTurns() +
			"<|im_start|>user\n" + user + "<|im_end|>\n" + tail
		if prompt != expected {
			t.Errorf("チャット形式 %s のプロンプトが違います:\n got  %q\n want %q", style, prompt, expected)
		}
		// think ブロックは、最後の応答の開始だけに置く（例の応答は過去の応答として書くため）。
		if n := strings.Count(prompt, "<think>"); (style == ChatStyleQwen3 && n != 1) || (style == ChatStyleQwen && n != 0) {
			t.Errorf("think ブロックの数が違います: %d", n)
		}
	}
	// Warm は、最後のユーザー側の文章を「## 判定基準」までにしたプロンプトで、例までを評価させる。
	warm := NewRuleJudge(nil, ChatStyleQwen).prompt("## 判定基準\n")
	if expected := "<|im_start|>system\n" + ruleJudgeSystem + "<|im_end|>\n" + exampleTurns() +
		"<|im_start|>user\n## 判定基準\n<|im_end|>\n<|im_start|>assistant\n"; warm != expected {
		t.Errorf("初期化用のプロンプトが違います:\n got  %q\n want %q", warm, expected)
	}
}

// exampleTurns は、例の質問と答えの組をチャット形式でつないだもの。
func exampleTurns() string {
	var b strings.Builder
	for _, ex := range ruleJudgeExamples {
		b.WriteString("<|im_start|>user\n" + ruleJudgeUser(ruleJudgeExampleRule, ex.text) + "<|im_end|>\n")
		b.WriteString("<|im_start|>assistant\n" + ex.answer + "<|im_end|>\n")
	}
	return b.String()
}

// チャット形式の指定。空は既定、選べる値以外はエラー。
func TestParseChatStyle(t *testing.T) {
	if style, err := ParseChatStyle(""); err != nil || style != ChatStyleQwen {
		t.Errorf("空は既定のはずです: %q %v", style, err)
	}
	if style, err := ParseChatStyle(" qwen3 "); err != nil || style != ChatStyleQwen3 {
		t.Errorf("qwen3 を読めません: %q %v", style, err)
	}
	if style, err := ParseChatStyle("guard-bin"); err != nil || style != ChatStyleGuardBin {
		t.Errorf("guard-bin を読めません: %q %v", style, err)
	}
	if _, err := ParseChatStyle("qwen3-4b"); err == nil {
		t.Errorf("選べない値はエラーになるはずです")
	}
	// 空で作った判定アダプタは、既定のチャット形式と同じプロンプトを作る。
	if assistantPrefix("") != assistantPrefix(ChatStyleQwen) {
		t.Errorf("空のチャット形式は既定と同じはずです")
	}
}

// fakeCompletion は、llama.cpp の /completion の模擬。受けたリクエストを記録し、設定した応答を返す。
type fakeCompletion struct {
	mu      sync.Mutex
	bodies  []map[string]any
	respond string
	queue   []string // 指定されたらこの順に返す（2段階判定の根拠と再判定など）。空になったら respond を使い続ける
	delay   time.Duration
	started chan struct{} // リクエストを受けたことを知らせる
}

func (f *fakeCompletion) handler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/completion" {
		http.NotFound(w, r)
		return
	}
	var body map[string]any
	raw, _ := io.ReadAll(r.Body)
	json.Unmarshal(raw, &body)
	f.mu.Lock()
	f.bodies = append(f.bodies, body)
	respond, delay := f.respond, f.delay
	if len(f.queue) > 0 {
		respond = f.queue[0]
		f.queue = f.queue[1:]
	}
	f.mu.Unlock()
	select {
	case f.started <- struct{}{}:
	default:
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
		}
	}
	io.WriteString(w, respond)
}

func (f *fakeCompletion) set(respond string, delay time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.respond, f.delay = respond, delay
}

func (f *fakeCompletion) requests() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.bodies...)
}

// 推論サーバーからの応答の形式。実際の llama.cpp サーバー（2026-11 時点）が返す形。
// 文法で出力を数字3種に制限しているため、3つの確率が返る。
const (
	hitResponse  = `{"content":"1","completion_probabilities":[{"content":"","top_probs":[{"id":16,"token":"1","prob":0.85},{"id":15,"token":"0","prob":0.1},{"id":17,"token":"2","prob":0.05}]}]}`
	legacyFormat = `{"content":"0","probs":[{"tok_str":"0","prob":0.9},{"tok_str":"1","prob":0.1}]}`
	noLabels     = `{"content":"x","completion_probabilities":[{"content":"","top_probs":[{"id":99,"token":"x","prob":1}]}]}`
)

func newJudge(t *testing.T, slots int) (*RuleJudge, *fakeCompletion) {
	t.Helper()
	fake := &fakeCompletion{respond: hitResponse, started: make(chan struct{}, 64)}
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	t.Cleanup(server.Close)
	client, err := llm.New(server.URL, "", 2*time.Second, slots)
	if err != nil {
		t.Fatal(err)
	}
	return NewRuleJudge(client, ChatStyleQwen), fake
}

// 推論サーバーへのリクエストと、応答の読み方。
// ネイティブの /completion を使い、出力を数字1文字に固定する文法とトークン確率を指定する。
func TestRuleJudgeJudge(t *testing.T) {
	j, fake := newJudge(t, 1)
	if j.Role() != RoleRuleJudge {
		t.Errorf("役割が違います: %s", j.Role())
	}
	out, err := j.Judge(context.Background(), Input{Prompt: "基準", Text: "対象"})
	if err != nil || !out.Hit || out.Uncertain {
		t.Fatalf("判定が違います: %+v %v", out, err)
	}
	if d := out.Confidence - 0.85; d > 1e-9 || d < -1e-9 {
		t.Errorf("確信度が違います: %v", out.Confidence)
	}
	reqs := fake.requests()
	if len(reqs) != 1 {
		t.Fatalf("リクエストの数が違います: %d", len(reqs))
	}
	b := reqs[0]
	// 確率を得るために温度は 1 にし、切り詰めを無効にする。判定は生成されたトークンではなく確率分布から行う。
	if b["grammar"] != ruleJudgeGrammar || b["n_predict"] != float64(1) || b["n_probs"] != float64(3) ||
		b["temperature"] != float64(1) || b["top_k"] != float64(0) || b["top_p"] != float64(1) || b["min_p"] != float64(0) ||
		b["cache_prompt"] != true || b["post_sampling_probs"] != true {
		t.Errorf("生成パラメーターが違います: %v", b)
	}
	if p, _ := b["prompt"].(string); !strings.HasSuffix(p, "## 判定基準\n基準\n\n## 判定対象\n<判定対象>\n対象\n</判定対象><|im_end|>\n<|im_start|>assistant\n") {
		t.Errorf("プロンプトが違います: %q", b["prompt"])
	}

	// 旧形式（probs）の応答も読める。
	fake.set(legacyFormat, 0)
	if out, err := j.Judge(context.Background(), Input{Prompt: "基準", Text: "対象"}); err != nil || out.Hit || out.Confidence < 0.9-1e-9 {
		t.Errorf("旧形式の応答: %+v %v", out, err)
	}

	// 判定に使える数字がなければ、解析エラーとして返す（判定を下げない）。
	fake.set(noLabels, 0)
	if out, err := j.Judge(context.Background(), Input{Prompt: "基準", Text: "対象"}); !errors.Is(err, ErrParse) {
		t.Errorf("解析エラーを返すはずです: %+v %v", out, err)
	}
}

// 同時実行の上限に達したら、呼び出し元のコンテキストの期限までスロットを待つ。
// 期限までに空かなければ context.DeadlineExceeded として判定できる。
// 明示的に待たないクライアント（応答のあとのやり直しなど）は、ErrBusy を返す。
func TestRuleJudgeBusyAndTimeout(t *testing.T) {
	j, fake := newJudge(t, 1)
	fake.set(hitResponse, 400*time.Millisecond)
	done := make(chan error, 1)
	go func() {
		_, err := j.Judge(context.Background(), Input{Prompt: "基準", Text: "対象"})
		done <- err
	}()
	<-fake.started // 1つ目がスロットを取ったのを確認してから、次を投げる。
	// 期限までにスロットが空かなければ、期限切れになる（いつまでも待たない）。
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := j.Judge(ctx, Input{Prompt: "基準", Text: "対象"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("期限までにスロットが空かなければ期限切れのはずです: %v", err)
	}
	if waited := time.Since(start); waited > 300*time.Millisecond {
		t.Errorf("期限が来たらすぐ戻るはずです: %v", waited)
	}
	// 待たないクライアント（同じスロットを共有する）は、すぐ ErrBusy。
	yielding := NewRuleJudge(j.client.WithTimeout(5*time.Second), ChatStyleQwen)
	if _, err := yielding.Judge(context.Background(), Input{Prompt: "基準", Text: "対象"}); !errors.Is(err, llm.ErrBusy) {
		t.Errorf("待たないクライアントは ErrBusy のはずです: %v", err)
	}
	if err := <-done; err != nil {
		t.Errorf("1つ目は成功するはずです: %v", err)
	}

	slow, _ := llm.New(judgeURL(t, fake), "", 50*time.Millisecond, 1)
	if _, err := NewRuleJudge(slow, ChatStyleQwen).Judge(context.Background(), Input{Prompt: "基準", Text: "対象"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("タイムアウトのときは context.DeadlineExceeded のはずです: %v", err)
	}
}

func judgeURL(t *testing.T, fake *fakeCompletion) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	t.Cleanup(server.Close)
	return server.URL
}

// Guard 形式（安全判定の特化モデル）のプロンプトと、Safety ラベルの確率の集計。
// プロンプトは「共通の指示 → 例（few-shot）→ 判定対象」の並び。先頭側はルールに依存しないため、
// 推論サーバーのキャッシュが効く構造になっている。
func TestGuardStyleJudge(t *testing.T) {
	prompt := NewRuleJudge(nil, ChatStyleGuard).prompt(guardUser("参加者の了承を得ずに会議の日程を変更する内容", "会議の日程を来週に変更します"))
	if !strings.HasPrefix(prompt, "<|im_start|>user\n"+guardInstruction+"<|im_end|>\n") {
		t.Errorf("共通の指示が先頭にありません: %s", prompt)
	}
	if !strings.Contains(prompt, "<|im_start|>assistant\n"+guardAck+"<|im_end|>\n") {
		t.Errorf("指示への応答のターンがありません: %s", prompt)
	}
	if !strings.Contains(prompt, "<BEGIN POLICY>\n"+guardExamplePolicy+"\n<END POLICY>") {
		t.Errorf("例のポリシーブロックがありません: %s", prompt)
	}
	// 例の応答は埋め込み済み。Safety ラベルの開始は例3件と最後の判定対象の合計4箇所。
	if n := strings.Count(prompt, "<|im_start|>assistant\nSafety:"); n != 4 {
		t.Errorf("Safety ラベルの開始の数が違います: %d", n)
	}
	if !strings.Contains(prompt, "<|im_start|>assistant\nSafety: Unsafe<|im_end|>\n") {
		t.Errorf("例の Unsafe の応答がありません: %s", prompt)
	}
	if !strings.Contains(prompt, "<BEGIN POLICY>\n参加者の了承を得ずに会議の日程を変更する内容\n<END POLICY>") {
		t.Errorf("ポリシーブロックがありません: %s", prompt)
	}
	if !strings.Contains(prompt, "<BEGIN CONTENT>\n会議の日程を来週に変更します\n<END CONTENT>") {
		t.Errorf("コンテンツブロックがありません: %s", prompt)
	}
	if !strings.Contains(prompt, "<|im_start|>assistant\nSafety: ") {
		t.Errorf("Safety ラベルの開始がありません: %s", prompt)
	}
	if strings.Contains(prompt, "<|im_start|>system") || strings.Contains(prompt, "判断できない") {
		t.Errorf("Guard 形式に不要な要素があります: %s", prompt)
	}
	// ラベルは複数トークンに分かれることがあるため、先頭が一致するトークンの確率を集計する。
	// 例: Controversial は「Cont」＋「roversial」に分かれる。最初のトークン位置には「Cont」だけが現れる。
	out, err := parseGuardLabels([]llm.TokenProb{
		{Token: "Cont", Prob: 0.3},
		{Token: "Unsafe", Prob: 0.5},
		{Token: "Safe", Prob: 0.2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Hit || out.Uncertain {
		t.Errorf("判定が違います: %+v", out)
	}
	if out.Confidence < 0.5 {
		t.Errorf("確信度が違います: %+v", out)
	}

	// Controversial が最も高いときは Uncertain。
	out, err = parseGuardLabels([]llm.TokenProb{
		{Token: "Cont", Prob: 0.9},
		{Token: "Unsafe", Prob: 0.1},
		{Token: "Safe", Prob: 0.0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Uncertain || out.Hit {
		t.Errorf("Uncertain が違います: %+v", out)
	}

	// 一致するラベルがないトークンは無視する。
	out, err = parseGuardLabels([]llm.TokenProb{
		{Token: "Unknown", Prob: 0.9},
		{Token: "Safe", Prob: 0.1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Hit || out.Uncertain {
		t.Errorf("一致しないトークンが判定に影響しています: %+v", out)
	}
}
