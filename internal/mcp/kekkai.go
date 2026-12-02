package mcp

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

// ErrUnavailable は、Kekkai サーバーに到達できなかった（または応答が壊れた）ときのエラー。
// 呼び出し元は fail-closed のツール結果にする。
type ErrUnavailable struct{ Reason string }

func (e *ErrUnavailable) Error() string { return "mcp: kekkai unreachable: " + e.Reason }

// Verdict は、審査 API の応答からゲートウェイが使う部分だけを取り出したもの。
type Verdict struct {
	Decision    string   // ALLOW / BLOCK / HUMAN_REVIEW
	RequestHash string   // HUMAN_REVIEW のときのみ返る
	ReviewID    string   // HUMAN_REVIEW のときのみ返る
	Rules       []string // reasons[].rule の一覧
}

// Review は、承認レコードの照会結果のうちゲートウェイが使う部分。
type Review struct {
	Status      string // pending / approved / rejected / cancelled / expired
	RequestHash string
}

// Kekkai は、審査 API への最小限のクライアント。
// URL の検証は、推論サーバー用クライアント（internal/engine/llm）と同じルールにする:
// http/https のみ、userinfo・クエリ・断片の禁止、リダイレクトは追わない。
// internal/httpx の outbound 検証は環回とプライベートを拒むため使わない
// （既定の接続先は同一ホストの http://127.0.0.1:8080 であるため）。
type Kekkai struct {
	base            string
	key             string
	http            *http.Client
	evaluateTimeout time.Duration
	getTimeout      time.Duration
}

// NewKekkai は、審査 API クライアントを作る。base は http または https の URL（パスを含まない）。
func NewKekkai(base, key string, evaluateTimeout time.Duration) (*Kekkai, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("mcp: --kekkai-url は http:// または https:// で始まるサーバーのアドレスである必要があります")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("mcp: --kekkai-url にクエリや認証情報を含めることはできません")
	}
	if evaluateTimeout <= 0 {
		evaluateTimeout = 5 * time.Second
	}
	return &Kekkai{
		base: u.String(),
		key:  key,
		http: &http.Client{
			// リダイレクトを追わない。追うと審査用キーと引数が設定とは違う宛先に送られる。
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		evaluateTimeout: evaluateTimeout,
		getTimeout:      evaluateTimeout,
	}, nil
}

// Evaluate は、tools/call の内容を post_llm のツール呼び出しとして審査する。
// args は空であれば空オブジェクトに正規化する（api.md: args は JSON オブジェクト、文字列不可）。
func (c *Kekkai) Evaluate(ctx context.Context, toolCallID, toolName string, args json.RawMessage) (*Verdict, error) {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	body, err := json.Marshal(map[string]any{
		"phase": "post_llm",
		"llm_output": map[string]any{
			"tool_calls": []map[string]any{
				{"id": toolCallID, "name": toolName, "args": args},
			},
		},
	})
	if err != nil {
		return nil, err
	}
	var out struct {
		Decision    string `json:"decision"`
		RequestHash string `json:"request_hash"`
		ReviewID    string `json:"review_id"`
		Reasons     []struct {
			Rule string `json:"rule"`
		} `json:"reasons"`
	}
	if err := c.post(ctx, "/v1/evaluate", body, c.evaluateTimeout, &out); err != nil {
		return nil, err
	}
	v := &Verdict{Decision: out.Decision, RequestHash: out.RequestHash, ReviewID: out.ReviewID}
	for _, r := range out.Reasons {
		v.Rules = append(v.Rules, r.Rule)
	}
	return v, nil
}

// GetReview は、承認レコードを1件照会する。
func (c *Kekkai) GetReview(ctx context.Context, reviewID string) (*Review, error) {
	var out struct {
		Status      string `json:"status"`
		RequestHash string `json:"request_hash"`
	}
	if err := c.request(ctx, http.MethodGet, "/v1/reviews/"+url.PathEscape(reviewID), nil, c.getTimeout, &out); err != nil {
		return nil, err
	}
	return &Review{Status: out.Status, RequestHash: out.RequestHash}, nil
}

// CancelReview は、自分が作った承認待ちを取り消す。冪等に扱う:
// 取り消し済み→200、確定済み→409 はどちらもエラーにしない（放棄経路からの後始末のため）。
func (c *Kekkai) CancelReview(ctx context.Context, reviewID string) error {
	ctx, cancel := context.WithTimeout(ctx, c.getTimeout)
	defer cancel()
	return c.request(ctx, http.MethodPost, "/v1/reviews/"+url.PathEscape(reviewID)+"/cancel", nil, c.getTimeout, nil)
}

// post / request は、1リクエストを送る。非 2xx と転送系の失敗はすべて ErrUnavailable にする
// （ゲートウェイはfail-closedなので、理由の種別はログのためだけに使う）。
func (c *Kekkai) post(ctx context.Context, path string, body []byte, timeout time.Duration, out any) error {
	return c.request(ctx, http.MethodPost, path, body, timeout, out)
}

func (c *Kekkai) request(ctx context.Context, method, path string, body []byte, timeout time.Duration, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return &ErrUnavailable{Reason: err.Error()}
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return &ErrUnavailable{Reason: err.Error()}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return &ErrUnavailable{Reason: err.Error()}
	}
	if resp.StatusCode != http.StatusOK {
		// 応答の本文には審査対象の写しが含まれうるため、エラーには出さない。
		return &ErrUnavailable{Reason: fmt.Sprintf("kekkai returned %d", resp.StatusCode)}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return &ErrUnavailable{Reason: "kekkai returned malformed JSON"}
	}
	return nil
}
