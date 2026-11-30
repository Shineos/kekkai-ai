// Package llm は、llama.cpp サーバーへのクライアントを提供する。
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// 同時実行の上限に達したときに返すエラー。呼び出し元は待たずに失敗として扱う。
var ErrBusy = errors.New("llm: 同時実行の上限に達しました")

// warmTimeout は、モデルの初期化（初回の推論）に待てる時間。意味判定のタイムアウトとは別にする。
const warmTimeout = 60 * time.Second

// Client は、1つの llama.cpp サーバーへのクライアント。
type Client struct {
	base    string
	key     string
	keyFunc func() string // キーを接続時に求めるとき（ファイルに置かれたキーなど）
	http    *http.Client
	timeout time.Duration
	slots   chan struct{}
	// yield が true のときは、スロットが空いていなければ待たずに ErrBusy を返す（リアルタイムの審査を優先するため）。
	yield bool
}

// New はクライアントを作る。base は http または https の URL（パスを含まない）。
// slots は同時実行の上限（llama.cpp のスロット数と同じ数）。timeout は推論1回に待てる時間。
func New(base, key string, timeout time.Duration, slots int) (*Client, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("llm: URL は http:// または https:// で始まるサーバーのアドレスである必要があります")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("llm: URL にクエリや認証情報を含めることはできません")
	}
	if timeout <= 0 {
		timeout = 500 * time.Millisecond
	}
	if slots < 1 {
		slots = 1
	}
	return &Client{
		base: u.String(),
		key:  key,
		http: &http.Client{
			Timeout: warmTimeout + 2*time.Second,
			// リダイレクトを追わない。llama.cpp はリダイレクトで応答せず、追うと APIキーと判定対象の文章が
			// 設定とは違う宛先に送られるため。3xx はそのまま「200 以外の応答」として扱う。
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		timeout: timeout,
		slots:   make(chan struct{}, slots),
	}, nil
}

// SetKeyFunc は、リクエストのたびにAPIキーを求める関数を設定する。戻り値が空ならキーを送らない。
// キーをファイルで受け取るときに使う。読み直すかどうかは、渡す関数が決める。
func (c *Client) SetKeyFunc(fn func() string) { c.keyFunc = fn }

// WithTimeout は、推論1回に待てる時間だけを変えたクライアントを返す。
// 同時実行の上限（スロット）は元のクライアントと共有する。応答のあとの詳細解析のように、
// 通常より長く待つ呼び出しでも、リアルタイムの審査と同じ上限の中から実行するため。
// このクライアントは、リアルタイムの意味判定が上限まで動いているときは、待たずに ErrBusy を返す
// （リアルタイムの審査を優先するため）。元のクライアントは、呼び出し元のコンテキストの期限までスロットを待つ。
// APIキーを求める関数は、このメソッドを呼ぶ前に設定しておくこと。
func (c *Client) WithTimeout(timeout time.Duration) *Client {
	d := *c
	d.timeout = timeout
	d.yield = true
	return &d
}

func (c *Client) apiKey() string {
	if c.keyFunc != nil {
		return c.keyFunc()
	}
	return c.key
}

// TokenProb は、ある位置で生成され得たトークンと、その確率。
type TokenProb struct {
	Token string
	Prob  float64
}

// NextToken は、プロンプトの続きの1トークン位置の確率分布（確率の高い順に n 件）を返す。
//
// 確率を得るために温度は 1 にし、top_k・top_p・min_p による切り詰めを無効にする。
// 貪欲法（温度 0）では、選ばれたトークン以外の確率が返らないため。
// そのため、サーバーが生成したトークン（content）は使わず、呼び出し元はこの確率分布から判定する。
// grammar を指定すると、出力候補がその文法に合うトークンだけに制限され、
// その確率が 1 に正規化されて返る。
func (c *Client) NextToken(ctx context.Context, prompt, grammar string, n int) ([]TokenProb, error) {
	body := map[string]any{
		"prompt":              prompt,
		"n_predict":           1,
		"temperature":         1,
		"top_k":               0,
		"top_p":               1.0,
		"min_p":               0.0,
		"cache_prompt":        true,
		"post_sampling_probs": true,
		"n_probs":             n,
	}
	if grammar != "" {
		body["grammar"] = grammar
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	data, err := c.post(ctx, "/completion", raw, 0)
	if err != nil {
		return nil, err
	}
	var out completionJSON
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, serverError(data, "llm: 応答を解析できません")
	}
	if out.Error != nil {
		return nil, fmt.Errorf("llm: 推論サーバーのエラー: %s", out.Error.Message)
	}
	// 確率の形式は版によって違う。新しい形式 (top_probs) をまず読み、なければ旧形式 (probs) を読む。
	candidates := out.Probs
	if len(out.CompletionProbabilities) > 0 {
		first := out.CompletionProbabilities[0]
		candidates = first.TopProbs
		if len(candidates) == 0 {
			candidates = first.Probs
		}
	}
	probs := make([]TokenProb, 0, len(candidates))
	for _, p := range candidates {
		token := p.Token
		if token == "" {
			token = p.TokStr
		}
		probs = append(probs, TokenProb{Token: token, Prob: p.Prob})
	}
	return probs, nil
}

// ChatMessage は、チャット形式のリクエストのメッセージ1件。
type ChatMessage struct {
	Role    string // system、user、assistant
	Content string
}

// Generate は、プロンプトの続きを生成して、生成された文章で返す（判定の根拠の文章など）。
// 決定的な結果にするため温度は 0。stop の文字列のどれかが出てきたら、そこで生成を打ち切る
// （stop の文字列自体は文章に含まれない）。長さの上限は nPredict トークン。
func (c *Client) Generate(ctx context.Context, prompt string, nPredict int, stop []string) (string, error) {
	body := map[string]any{
		"prompt":       prompt,
		"n_predict":    nPredict,
		"temperature":  0,
		"cache_prompt": true,
		"stop":         stop,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	data, err := c.post(ctx, "/completion", raw, 0)
	if err != nil {
		return "", err
	}
	var out completionJSON
	if err := json.Unmarshal(data, &out); err != nil {
		return "", serverError(data, "llm: 応答を解析できません")
	}
	if out.Error != nil {
		return "", fmt.Errorf("llm: 推論サーバーのエラー: %s", out.Error.Message)
	}
	return out.Content, nil
}

// ChatRequest は、OpenAI 互換の /v1/chat/completions へのリクエスト。
// モデル固有のチャットテンプレートは、サーバーがモデルから読んで適用する。
type ChatRequest struct {
	Messages  []ChatMessage
	MaxTokens int
	Stop      []string
	Timeout   time.Duration // 待てる時間。0 ならクライアントの既定
}

// Chat は、チャット形式で推論サーバーに送る。モデルの応答の文章を返す。
func (c *Client) Chat(ctx context.Context, r ChatRequest) (string, error) {
	msgs := make([]map[string]string, 0, len(r.Messages))
	for _, m := range r.Messages {
		msgs = append(msgs, map[string]string{"role": m.Role, "content": m.Content})
	}
	body := map[string]any{
		"messages":     msgs,
		"temperature":  0,
		"cache_prompt": true,
	}
	if r.MaxTokens > 0 {
		body["max_tokens"] = r.MaxTokens
	}
	if len(r.Stop) > 0 {
		body["stop"] = r.Stop
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	data, err := c.post(ctx, "/v1/chat/completions", raw, r.Timeout)
	if err != nil {
		return "", err
	}
	var out chatJSON
	if err := json.Unmarshal(data, &out); err != nil {
		return "", serverError(data, "llm: 応答を解析できません")
	}
	if out.Error != nil {
		return "", fmt.Errorf("llm: 推論サーバーのエラー: %s", out.Error.Message)
	}
	if len(out.Choices) == 0 {
		return "", errors.New("llm: 応答に結果がありません")
	}
	return out.Choices[0].Message.Content, nil
}

// Warm は、プロンプトを評価させることで、モデルの初期化と計算グラフの構築を済ませる。
// 結果は使わない（トークンは生成させない）。初回の推論は特に時間がかかるため、
// 起動後に一度実行しておくと、最初の審査で意味判定のタイムアウトになりにくい。
// 通常の審査と違い、同時実行の上限を消費せず、長い時間待てる。
func (c *Client) Warm(ctx context.Context, prompt string) error {
	raw, err := json.Marshal(map[string]any{"prompt": prompt, "n_predict": 0, "cache_prompt": true})
	if err != nil {
		return err
	}
	_, err = c.send(ctx, "/completion", raw, warmTimeout)
	return err
}

// WarmChat は、チャット形式で Warm と同じことを行う。
func (c *Client) WarmChat(ctx context.Context, messages []ChatMessage) error {
	raw, err := json.Marshal(map[string]any{
		"messages": msgs(messages), "max_tokens": 1, "temperature": 0, "cache_prompt": true,
	})
	if err != nil {
		return err
	}
	_, err = c.send(ctx, "/v1/chat/completions", raw, warmTimeout)
	return err
}

func msgs(list []ChatMessage) []map[string]string {
	out := make([]map[string]string, 0, len(list))
	for _, m := range list {
		out = append(out, map[string]string{"role": m.Role, "content": m.Content})
	}
	return out
}

// Ping は推論サーバーの準備が整っているかを確認する。
func (c *Client) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/health", nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("llm: 推論サーバーの準備が整っていません（%d）", resp.StatusCode)
	}
	return nil
}

type tokenJSON struct {
	Token  string  `json:"token"`
	TokStr string  `json:"tok_str"`
	Prob   float64 `json:"prob"`
}

type errorJSON struct {
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type completionJSON struct {
	Content                 string `json:"content"`
	CompletionProbabilities []struct {
		TopProbs []tokenJSON `json:"top_probs"`
		Probs    []tokenJSON `json:"probs"`
	} `json:"completion_probabilities"`
	Probs []tokenJSON `json:"probs"`
	errorJSON
}

type chatJSON struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	errorJSON
}

// post は、スロットを1つ取ってからリクエストを送る。スロットが空いていなければ、ctx の期限まで待つ。
// timeout が 0 のときは、クライアントの既定の待ち時間を使う。
func (c *Client) post(ctx context.Context, path string, body []byte, timeout time.Duration) ([]byte, error) {
	release, err := c.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if timeout <= 0 {
		timeout = c.timeout
	}
	return c.send(ctx, path, body, timeout)
}

// acquire は、スロットを1つ取る。空いていなければ、ctx が期限を迎えるまで待つ。
// 1つの審査で、複数の意味ルールが同じ文章を判定することがある。ルールの数がスロット数を超えたときに
// 待たずに失敗すると、毎回フォールバック（承認待ち）になるため、審査の残り時間の間は待つ。
// yield のクライアント（応答のあとのやり直しなど）は、リアルタイムの審査を優先して待たない。
func (c *Client) acquire(ctx context.Context) (func(), error) {
	if c.yield {
		select {
		case c.slots <- struct{}{}:
			return func() { <-c.slots }, nil
		default:
			return nil, ErrBusy
		}
	}
	select {
	case c.slots <- struct{}{}:
		return func() { <-c.slots }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("llm: スロットが空くまで待てませんでした: %w", ctx.Err())
	}
}

// send は、推論サーバーにリクエストを送る。待てる時間は timeout。
func (c *Client) send(ctx context.Context, path string, body []byte, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key := c.apiKey(); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, classify(ctx, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, classify(ctx, err)
	}
	if resp.StatusCode != http.StatusOK {
		// 応答の本文はプロンプトの写しを含むことがあるため、エラーには出さない。
		return nil, fmt.Errorf("llm: 推論サーバーが %d を返しました", resp.StatusCode)
	}
	return data, nil
}

// serverError は、解析に失敗したときのエラーを組み立てる。
// 応答の本文には入力の写しが含まれ得るため、サーバーが返したエラーメッセージ以外は載せない。
func serverError(data []byte, msg string) error {
	var e errorJSON
	if err := json.Unmarshal(data, &e); err == nil && e.Error != nil {
		return fmt.Errorf("llm: 推論サーバーのエラー: %s", e.Error.Message)
	}
	return errors.New(msg)
}

// classify は、期限切れによる失敗を、呼び出し元が判定できる形にまとめる。
func classify(ctx context.Context, err error) error {
	if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		return fmt.Errorf("llm: タイムアウトしました: %w", err)
	}
	return err
}
