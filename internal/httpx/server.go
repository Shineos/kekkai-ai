package httpx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"runtime/debug"
	"strings"
	"time"
)

// parseMediaType は、Content-Type ヘッダーの値をメディアタイプ（小文字）にまとめる。
func parseMediaType(v string) (string, map[string]string, error) {
	mediaType, params, err := mime.ParseMediaType(v)
	return strings.ToLower(mediaType), params, err
}

// リクエスト本文の上限（256KiB）。
const MaxBodyBytes = 256 << 10

// エラーのコード。
const (
	CodeInvalidRequest    = "invalid_request"
	CodeUnauthorized      = "unauthorized"
	CodeForbidden         = "forbidden"
	CodeNotFound          = "not_found"
	CodeConflict          = "conflict"
	CodeRequestIDConflict = "request_id_conflict"
	CodePayloadTooLarge   = "payload_too_large"
	CodeUnsupportedMedia  = "unsupported_media_type"
	CodeRateLimited       = "rate_limited"
	CodeInternal          = "internal_error"
)

// RequestIDKey は、コンテキストに入っている、Kekkai-AI のリクエストID。
type requestIDKey struct{}

// RequestID は、このリクエストに付いたリクエストIDを返す。
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// HTTPMetrics は、HTTPリクエストの件数を記録するもの。
type HTTPMetrics interface {
	HTTPInc(route string, status int)
}

// Gate は、全ハンドラーの前段で共通に行う確認をまとめたもの。
// 順序は、パニックの捕捉、リクエストIDの付与、アクセスログ、本文の上限、認証、レート制限。
// Evaluator と Approver は KeyRing（静的なキー + DB発行キー）で、Admin は KeySet（環境変数固定）で確かめる。
type Gate struct {
	Evaluator *KeyRing
	Approver  *KeyRing
	Admin     *KeySet
	Limiter   *RateLimiter
	Log       *slog.Logger
	Metrics   HTTPMetrics
	// Now は、レート制限に使う時計（テストで切り替える）。
	Now func() time.Time
}

// アクセスに必要な権限。
type scope int

const (
	scopePublic    scope = iota // 認証不要（ヘルスチェック）
	scopeEvaluator              // 審査用キー
	scopeApprover               // 承認用キー
	scopeEither                 // 審査用キーか承認用キー
	scopeAdmin                  // 管理者キー（キーの発行・一覧・失効）
)

// adminDisabledBody は、管理APIが無効な環境（KEKKAI_ADMIN_KEYS 未設定）での応答。
const adminDisabledBody = `{"admin_disabled":true}`

// Wrap は、ハンドラーの前段に共通の確認を置く。
func (g *Gate) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			if rec := recover(); rec != nil {
				// パニックの値にはリクエストの値が含まれ得るため、値はログに出さない（種類だけ出す）。
				if sw.status == 0 {
					g.logError(r, "ハンドラーが異常終了しました", fmt.Errorf("panic (%T)", rec), debug.Stack())
					WriteError(sw, http.StatusInternalServerError, CodeInternal, "サーバー内部のエラーが発生しました。")
				}
			}
			g.access(r, sw, start)
		}()

		ctx := g.withRequestID(r)
		r = r.WithContext(ctx)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Request-ID", RequestID(ctx))

		need := requiredScope(r)
		keyFP := ""
		if need != scopePublic {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
			}
			var ok bool
			switch need {
			case scopeApprover:
				keyFP, ok = g.Approver.Authenticate(r)
				if !ok {
					if _, isEvaluator := g.Evaluator.Authenticate(r); isEvaluator {
						// 審査用キーで承認しようとした。必要な権限がないことを伝える。
						WriteError(sw, http.StatusForbidden, CodeForbidden, "承認用のAPIキーが必要です。")
						return
					}
				}
			case scopeEither:
				if keyFP, ok = g.Evaluator.Authenticate(r); !ok {
					keyFP, ok = g.Approver.Authenticate(r)
				}
			case scopeAdmin:
				// 管理API。キー（KEKKAI_ADMIN_KEYS）が未設定の環境では、キーの有無を確かめる前から
				// 機能として無効であることを伝える（403。監査にも載らない運用上の固定応答）。
				if g.Admin.Empty() {
					WriteRawJSON(sw, http.StatusForbidden, adminDisabledBody)
					return
				}
				keyFP, ok = g.Admin.Authenticate(r)
				if !ok {
					// 管理者キーではなかった。審査用・承認用のキーなら、必要な権限の種類を伝える。
					if _, isEvaluator := g.Evaluator.Authenticate(r); isEvaluator {
						WriteError(sw, http.StatusForbidden, CodeForbidden, "管理者用のAPIキーが必要です。")
						return
					}
					if _, isApprover := g.Approver.Authenticate(r); isApprover {
						WriteError(sw, http.StatusForbidden, CodeForbidden, "管理者用のAPIキーが必要です。")
						return
					}
				}
			default:
				keyFP, ok = g.Evaluator.Authenticate(r)
			}
			if !ok {
				// キーの有無を推測させないため、ヘッダーがない・形式が誤っている・キーが一致しないのいずれも同じ応答にする。
				WriteError(sw, http.StatusUnauthorized, CodeUnauthorized, "APIキーがありません。Authorization: Bearer <APIキー> を指定してください。")
				return
			}
			if !g.Limiter.Allow(keyFP, g.now()) {
				w.Header().Set("Retry-After", "1")
				WriteError(sw, http.StatusTooManyRequests, CodeRateLimited, "リクエスト数が上限を超えました。しばらく待ってから再送してください。")
				return
			}
		}
		next.ServeHTTP(sw, r)
	})
}

func (g *Gate) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// requiredScope は、リクエストの対象に必要な権限を求める。
func requiredScope(r *http.Request) scope {
	path := r.URL.Path
	switch {
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && (path == "/healthz" || path == "/readyz"):
		return scopePublic
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/v1/reviews/") &&
		(strings.HasSuffix(path, "/approve") || strings.HasSuffix(path, "/reject")):
		return scopeApprover
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/v1/reviews/") &&
		strings.HasSuffix(path, "/cancel"):
		return scopeEvaluator
	case r.Method == http.MethodGet && path == "/v1/reviews":
		return scopeApprover
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/reviews/"):
		return scopeEither
	case r.Method == http.MethodPost && path == "/v1/slack/interactions":
		// Slackのボタンの押下。APIキーの代わりに、Slackの署名（X-Slack-Signature）で確かめるため、
		// ここでは認証しない（ハンドラーで署名を検証する）。
		return scopePublic
	case strings.HasPrefix(path, "/admin"):
		// 軽量Web管理画面の静的ファイル。データは /v1/* のAPIがAPIキーで守るため、
		// 画面そのものは認証なしで配る（ログイン画面を表示するため）。GET 以外は route が 405 にする。
		return scopePublic
	case strings.HasPrefix(path, "/v1/admin/"):
		// キーの発行・一覧・失効。管理者キー（KEKKAI_ADMIN_KEYS）だけで行える操作。
		// 未設定の環境では Gate が 403（admin_disabled）を返す。
		return scopeAdmin
	case r.Method == http.MethodGet && (path == "/v1/summary" || path == "/v1/audit" || path == "/v1/evaluations"):
		// 管理画面のダッシュボードと監査ログと判定一覧。件数と識別情報だけで、審査対象の原文は含まないため、
		// 審査用キーでも承認用キーでも読める。
		return scopeEither
	}
	return scopeEvaluator
}

// withRequestID は、X-Request-ID ヘッダーを採用するか、生成して、コンテキストに入れる。
func (g *Gate) withRequestID(r *http.Request) context.Context {
	id := r.Header.Get("X-Request-ID")
	if id == "" || len(id) > 128 || strings.ContainsFunc(id, func(c rune) bool { return c < 0x21 || c > 0x7e }) {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			id = "req-0"
		} else {
			id = "req-" + hex.EncodeToString(b[:])
		}
	}
	return context.WithValue(r.Context(), requestIDKey{}, id)
}

// statusWriter は、ハンドラーが書いたステータスコードを記録する。
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// access は、アクセスログとメトリクスを記録する。リクエストの値（本文、クエリ、パス中のID）は出さない。
func (g *Gate) access(r *http.Request, sw *statusWriter, start time.Time) {
	status := sw.status
	if status == 0 {
		status = http.StatusOK
	}
	if g.Metrics != nil {
		g.Metrics.HTTPInc(routeLabel(r), status)
	}
	attrs := []any{
		"request_id", RequestID(r.Context()), "method", r.Method, "route", routeLabel(r),
		"status", status, "latency_ms", float64(time.Since(start).Microseconds()) / 1000,
	}
	if status >= 500 {
		g.Log.Error("http request", attrs...)
	} else {
		g.Log.Info("http request", attrs...)
	}
}

// LogError は、エラーをログに出す。呼び出し元は、エラーの文言にリクエストの値が含まれないことを確認すること。
func (g *Gate) LogError(r *http.Request, msg string, err error) {
	g.logError(r, msg, err, nil)
}

// routeLabel は、メトリクスとアクセスログに使うルートの名前を返す。
// ハンドラーまで届いたリクエストは、一致したパターン（"POST /v1/evaluate" など）を使う。
// 前段で拒んだリクエスト（認証エラーなど）は、パスの形から同じ名前を組み立てる。
// パス中の承認IDなど、値の部分はラベルに入れない。
func routeLabel(r *http.Request) string {
	if r.Pattern != "" {
		return r.Pattern
	}
	path := r.URL.Path
	var shape string
	switch {
	case path == "/healthz" || path == "/readyz" || path == "/metrics" || path == "/v1/evaluate" ||
		path == "/v1/slack/interactions" || path == "/v1/summary" || path == "/v1/audit" || path == "/v1/evaluations":
		shape = path
	case strings.HasPrefix(path, "/admin"):
		shape = "/admin"
	case path == "/v1/admin/keys":
		shape = "/v1/admin/keys"
	case strings.HasPrefix(path, "/v1/admin/keys/") && strings.HasSuffix(path, "/revoke"):
		shape = "/v1/admin/keys/{key_id}/revoke"
	case strings.HasPrefix(path, "/v1/reviews/"):
		shape = "/v1/reviews/{id}"
		// 承認と却下は、ハンドラーまで届いたときのパターンと同じ名前にする。
		if strings.HasSuffix(path, "/approve") {
			shape += "/approve"
		} else if strings.HasSuffix(path, "/reject") {
			shape += "/reject"
		}
	default:
		return "unmatched"
	}
	return r.Method + " " + shape
}

func (g *Gate) logError(r *http.Request, msg string, err error, stack []byte) {
	attrs := []any{"request_id", RequestID(r.Context()), "method", r.Method, "route", routeLabel(r)}
	if err != nil {
		attrs = append(attrs, "error", err.Error())
	}
	if stack != nil {
		attrs = append(attrs, "stack", string(stack))
	}
	g.Log.Error(msg, attrs...)
}

// ErrBodyTooLarge は、リクエスト本文が上限を超えたことを示す。
var ErrBodyTooLarge = errors.New("httpx: リクエスト本文が上限を超えました")

// ErrUnsupportedMedia は、Content-Type が application/json でないことを示す。
var ErrUnsupportedMedia = errors.New("httpx: Content-Type が application/json ではありません")

// ReadBody は、JSON のリクエスト本文を読む。上限超過（413）と Content-Type の誤り（415）を ErrBodyTooLarge、
// ErrUnsupportedMedia として返す。読めたバイト列は、リクエストのハッシュの計算にも使う。
func ReadBody(r *http.Request) ([]byte, error) {
	media, _, err := parseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return nil, ErrUnsupportedMedia
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) || errors.Is(err, ErrBodyTooLarge) {
			return nil, ErrBodyTooLarge
		}
		return nil, err
	}
	return body, nil
}

// WriteJSON は、JSON の応答を書く。
func WriteJSON(w http.ResponseWriter, status int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, CodeInternal, "サーバー内部のエラーが発生しました。")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	w.Write(raw)
}

// WriteRawJSON は、用意しておいた JSON をそのまま応答として書く。
func WriteRawJSON(w http.ResponseWriter, status int, raw string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	io.WriteString(w, raw)
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type errorBody struct {
	Error errorDetail `json:"error"`
}

// WriteError は、エラー形式の JSON を書く。
// message には、フィールド名までを出してよいが、リクエストの値は出さないこと。
func WriteError(w http.ResponseWriter, status int, code, message string) {
	raw, _ := json.Marshal(errorBody{errorDetail{Code: code, Message: message}})
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	w.Write(raw)
}
