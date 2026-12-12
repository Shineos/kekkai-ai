package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Shineos/kekkai-ai/internal/admin"
	"github.com/Shineos/kekkai-ai/internal/audit"
	"github.com/Shineos/kekkai-ai/internal/engine"
	"github.com/Shineos/kekkai-ai/internal/engine/model"
	"github.com/Shineos/kekkai-ai/internal/hitl"
	"github.com/Shineos/kekkai-ai/internal/httpx"
	"github.com/Shineos/kekkai-ai/internal/metrics"
	"github.com/Shineos/kekkai-ai/internal/sso"
	"github.com/Shineos/kekkai-ai/internal/store"

	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// reviewTimeout は、承認レコードの照会・承認・却下のハンドラーの期限。
const reviewTimeout = 5 * time.Second

// stripeCount は、同じ request_id の同時到着を直列化するためのロックの数。
const stripeCount = 64

// Options は、サーバーが使う部品。
type Options struct {
	Engine  *engine.Engine
	Policy  *model.Policy
	Store   *store.Store
	Reviews *hitl.Service
	Audit   *audit.Logger
	Metrics *metrics.Metrics
	Log     *slog.Logger
	// Evaluator と Approver は KeyRing（静的なキー + DB発行キー）。
	// DB発行キーはキャッシュされるため、キーの発行・失効のハンドラーは Invalidate で即時に反映させる。
	Evaluator *httpx.KeyRing
	Approver  *httpx.KeyRing
	// Admin は、管理者キー（KEKKAI_ADMIN_KEYS。環境変数固定。DBには保存しない）。
	// 未設定（空）のときは、管理API（/v1/admin/*）は前段で 403（admin_disabled）を返す。
	Admin *httpx.KeySet
	// RateLimitRPS は、APIキーごとの毎秒のリクエスト数の上限。
	RateLimitRPS float64
	// EvaluateTimeout は、審査のハンドラーの期限（意味判定のタイムアウト + 保存の余裕5秒）。
	EvaluateTimeout time.Duration
	// Pingers は、準備が整ったかを確認する追加の確認（意味判定アドオンのヘルスチェック）。
	Pingers []func(context.Context) error
	// WakeNotifier は、承認待ちができて通知の送信待ちに入ったときに呼ぶ（Slack通知のワーカーを起こす）。
	// 通知しない設定のときは nil でよい。
	WakeNotifier func()
	// ApproverLabels は、承認用キーの指紋（8桁）に対応するラベル（KEKKAI_APPROVER_LABELS。設定があれば）。
	// 監査イベントとコールバックに載せる。
	ApproverLabels map[string]string
	// SlackSigningKey は、Slackアプリの Signing Secret。設定すると /v1/slack/interactions を有効にする
	// （通知に載せた承認ボタンの押下を受け付ける）。未設定のときは、そのパスは 404 を返す。
	SlackSigningKey string
	// SlackApproverIDs は、承認ボタンを押してよい Slack ユーザーID（KEKKAI_SLACK_APPROVER_IDS）。
	// 空のときは誰でも押せる。
	SlackApproverIDs []string
	// SlackReplyClient は、押下の結果を response_url に書き戻すときに使う HTTPクライアント。
	// 通常 httpx.NewOutboundClient(timeout, slackProxy)。nil なら新しく作る（テストでは差し替える）。
	SlackReplyClient *http.Client
	// Tracer は、OpenTelemetry への書き出しが有効なときのトレーサー。/v1 の経路ごとのスパンと、
	// 審査のスパン（判定・適用ルールID・承認レコードのID。原文は載せない）を作る。
	// nil のときは書き出しが無効で、スパンの作成も伝播の処理も経路に現れない（既定）。
	Tracer trace.Tracer
	// Propagator は、呼び出し元の分散トレースの文脈（W3C Trace Context）を受け取る伝播。
	// Tracer と一緒に設定する。nil のときは伝播を受け取らない。
	Propagator propagation.TextMapPropagator
	// SSO は、OIDC のサインイン（管理画面）の処理。nil なら SSO 無効（既定。API キーだけ）。
	SSO SSOProvider
}

// SSOProvider は、OIDC のサインインに必要な処理（sso.Manager が満たす。テストでは差し替える）。
type SSOProvider interface {
	AuthConfig() (sso.AuthConfig, error)
	Exchange(ctx context.Context, code, verifier, redirectURI, nonce string) (sso.Identity, string, time.Time, error)
	Verify(ctx context.Context, raw string) (sso.Identity, error)
	AdminEnabled() bool
}

// Server は、HTTP のハンドラー一式。
type Server struct {
	opts      Options
	log       *slog.Logger
	ready     *readiness
	stripes   [stripeCount]sync.Mutex
	recorder  *recorder
	mux       *http.ServeMux
	gate      *httpx.Gate
	ctx       context.Context    // サーバーの寿命。Stop でキャンセルされる
	cancel    context.CancelFunc // ctx の取消
	enrichSem chan struct{}      // 応答のあとの詳細解析の実行を同時1件に限る
	authSem   chan struct{}      // POST /auth/token の同時実行を 4 件に限る
}

// New は、サーバーを作る。
func New(o Options) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		opts: o, log: o.Log, ready: &readiness{pingers: o.Pingers}, recorder: newRecorder(o.Store, o.Log),
		ctx: ctx, cancel: cancel, enrichSem: make(chan struct{}, 1),
		authSem: make(chan struct{}, authTokenConcurrency),
	}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /healthz", s.healthz)
	s.mux.HandleFunc("GET /readyz", s.readyz)
	s.mux.Handle("GET /metrics", o.Metrics.Handler())
	// 軽量Web管理画面（シングルバイナリ内蔵）。/admin は /admin/ への別名。
	s.mux.Handle("GET /admin/", http.StripPrefix("/admin", admin.Handler()))
	s.mux.HandleFunc("GET /admin", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin/", http.StatusMovedPermanently)
	})
	// SSO（OIDC)の入口。サインイン前の画面が読む設定と、認可コードの交換。どちらも認証不要。
	s.mux.HandleFunc("GET /auth/config", s.authConfig)
	s.mux.HandleFunc("POST /auth/token", s.authToken)
	// /v1 の経路は registerV1 で登録する（書き出しが有効なときだけ、経路ごとのスパンを載せる）。
	s.registerV1("POST /v1/evaluate", s.evaluate)
	s.registerV1("GET /v1/me", s.meHandler)
	s.registerV1("GET /v1/reviews", s.listReviews)
	s.registerV1("GET /v1/reviews/{id}", s.getReview)
	s.registerV1("POST /v1/reviews/{id}/approve", s.decideHandler(true))
	s.registerV1("POST /v1/reviews/{id}/reject", s.decideHandler(false))
	s.registerV1("POST /v1/reviews/{id}/cancel", s.cancelHandler)
	// キーの発行・一覧・失効。管理者キーだけが使える（未設定の環境では前段が 403 を返す）。
	s.registerV1("POST /v1/admin/keys", s.createKeyHandler)
	s.registerV1("GET /v1/admin/keys", s.listKeysHandler)
	s.registerV1("POST /v1/admin/keys/{key_id}/revoke", s.revokeKeyHandler)
	s.registerV1("POST /v1/slack/interactions", s.slackInteractions)
	s.registerV1("GET /v1/summary", s.summaryHandler)
	s.registerV1("GET /v1/audit", s.auditHandler)
	s.registerV1("GET /v1/evaluations", s.evaluationsHandler)
	// SSO が未設定（nil）のときは nil のまま。Gate は API キーだけを確かめる（既存の動作）。
	// nil の具体型をインターフェースに入れると非 nil になるため、明示的に変換する。
	var ssoVerifier httpx.SSOVerifier
	if o.SSO != nil {
		ssoVerifier = o.SSO
	}
	s.gate = &httpx.Gate{
		Evaluator: o.Evaluator, Approver: o.Approver, Admin: o.Admin, Limiter: httpx.NewRateLimiter(o.RateLimitRPS),
		Log: o.Log, Metrics: o.Metrics,
		SSO: ssoVerifier,
	}
	return s
}

// Handler は、共通の確認（認証、レート制限など）を前段に置いたハンドラーを返す。
func (s *Server) Handler() http.Handler { return s.gate.Wrap(http.HandlerFunc(s.route)) }

// RunRecorder は、request_id のない審査の記録を非同期で保存するワーカーを起動する。
// ctx がキャンセルされたら、キューに残った分を書いてから戻る。
func (s *Server) RunRecorder(ctx context.Context) { s.recorder.Run(ctx) }

// Stop は、停止処理の開始を知らせる。以後 /readyz は 503 を返し、応答のあとの詳細解析は中断される。
func (s *Server) Stop() {
	s.ready.stopping.Store(true)
	s.cancel()
}

// route は、パスとメソッドを確認してからハンドラーに渡す。
// 知らないパスは 404、パスは知っているがメソッドが違うときは 405 を、JSON のエラー形式で返す。
func (s *Server) route(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/healthz" || r.URL.Path == "/readyz" || r.URL.Path == "/metrics":
		if !allow(w, r, http.MethodGet, http.MethodHead) {
			return
		}
	case r.URL.Path == "/auth/config":
		if !allow(w, r, http.MethodGet) {
			return
		}
	case r.URL.Path == "/auth/token":
		if !allow(w, r, http.MethodPost) {
			return
		}
	case r.URL.Path == "/v1/me":
		if !allow(w, r, http.MethodGet) {
			return
		}
	case r.URL.Path == "/v1/evaluate":
		if !allow(w, r, http.MethodPost) {
			return
		}
	case r.URL.Path == "/v1/reviews":
		if !allow(w, r, http.MethodGet) {
			return
		}
	case r.URL.Path == "/v1/admin/keys":
		if !allow(w, r, http.MethodGet, http.MethodPost) {
			return
		}
	case r.URL.Path == "/v1/slack/interactions":
		if !allow(w, r, http.MethodPost) {
			return
		}
	case r.URL.Path == "/v1/summary" || r.URL.Path == "/v1/audit" || r.URL.Path == "/v1/evaluations":
		if !allow(w, r, http.MethodGet) {
			return
		}
	case strings.HasPrefix(r.URL.Path, "/admin"):
		// 画面そのものは認証なし（ログイン画面を表示するため）。データは /v1/* のAPIが守る。
		if !allow(w, r, http.MethodGet, http.MethodHead) {
			return
		}
	case strings.HasPrefix(r.URL.Path, "/v1/reviews/"):
		// /v1/reviews/{id} か、/v1/reviews/{id}/approve もしくは /reject の形だけを受け付ける。
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/reviews/"), "/")
		switch {
		case len(parts) == 1 && parts[0] != "":
			if !allow(w, r, http.MethodGet) {
				return
			}
		case len(parts) == 2 && parts[0] != "" && (parts[1] == "approve" || parts[1] == "reject" || parts[1] == "cancel"):
			if !allow(w, r, http.MethodPost) {
				return
			}
		default:
			httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "指定したパスは存在しません。")
			return
		}
	case strings.HasPrefix(r.URL.Path, "/v1/admin/keys/"):
		// /v1/admin/keys/{key_id}/revoke の形だけを受け付ける。
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/admin/keys/"), "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] != "revoke" {
			httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "指定したパスは存在しません。")
			return
		}
		if !allow(w, r, http.MethodPost) {
			return
		}
	default:
		httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "指定したパスは存在しません。")
		return
	}
	s.mux.ServeHTTP(w, r)
}

func allow(w http.ResponseWriter, r *http.Request, methods ...string) bool {
	for _, m := range methods {
		if r.Method == m {
			return true
		}
	}
	w.Header().Set("Allow", strings.Join(methods, ", "))
	httpx.WriteError(w, http.StatusMethodNotAllowed, httpx.CodeInvalidRequest, "このパスでは指定されたメソッドを受け付けません。")
	return false
}

func writeOK(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"status":"ok"}`))
}

func writeUnavailable(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	w.Write([]byte(`{"status":"unavailable"}`))
}

// healthz は、プロセスが起動していれば 200 を返す。
func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) { writeOK(w) }

// readyz は、ポリシーの読み込みとデータベースへの接続、意味判定アドオンの準備が整っていれば 200 を返す。
// 整っていない間は 503。
func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.opts.Store.Ping(ctx); err != nil {
		s.log.Error("データベースに接続できません", "error", err.Error())
		writeUnavailable(w)
		return
	}
	if err := s.ready.check(ctx, time.Now()); err != nil {
		writeUnavailable(w)
		return
	}
	writeOK(w)
}

// readyCache は、意味判定アドオンのヘルスチェックの結果を使い回す時間。
const readyCache = 2 * time.Second

// readiness は、停止処理中かどうかと、意味判定アドオンの準備の状態を持つ。
type readiness struct {
	stopping atomic.Bool
	pingers  []func(context.Context) error
	mu       sync.Mutex
	checked  time.Time
	lastErr  error
}

func (r *readiness) check(ctx context.Context, now time.Time) error {
	if r.stopping.Load() {
		return errors.New("停止処理中です")
	}
	if len(r.pingers) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// 直近の確認が成功している間は、推論サーバーに問い合わせない。失敗しているときは毎回確かめる。
	if r.lastErr == nil && now.Sub(r.checked) < readyCache {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	for _, p := range r.pingers {
		if err := p(ctx); err != nil {
			r.checked, r.lastErr = now, err
			return err
		}
	}
	r.checked, r.lastErr = now, nil
	return nil
}

// recorder は、request_id のない審査の記録を、応答のあとに非同期で保存する。
// ALLOW の経路をデータベースのコミットで遅くしないため。
// 保存できなくても審査の結果には影響しない（監査に必要な情報は監査ログが持つ）。
type recorder struct {
	st  *store.Store
	ch  chan *store.Evaluation
	log *slog.Logger
}

const (
	recorderQueue   = 10000
	recorderBatch   = 500
	recorderRetries = 3
	// recorderDrain は、停止するときにキューに残った記録を書くために待てる時間。
	recorderDrain = 10 * time.Second
)

func newRecorder(st *store.Store, log *slog.Logger) *recorder {
	return &recorder{st: st, ch: make(chan *store.Evaluation, recorderQueue), log: log}
}

func (r *recorder) enqueue(e *store.Evaluation) {
	select {
	case r.ch <- e:
	default:
		r.log.Warn("審査の記録の保存が追いついていないため、この記録を省略しました", "evaluation_id", e.ID)
	}
}

// Run は、キューから取り出した記録をまとめて保存する。ctx がキャンセルされたら、
// キューに残った分を書いてから戻る。
func (r *recorder) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			r.drain()
			return
		case first := <-r.ch:
			// ためている分をまとめて取り出し、1回のコミットで書く。
			r.flush(ctx, r.take([]*store.Evaluation{first}))
		}
	}
}

// take は、batch に、キューに溜まっている記録をまとめて取り出したものを返す。
func (r *recorder) take(batch []*store.Evaluation) []*store.Evaluation {
	for len(batch) < recorderBatch {
		select {
		case e := <-r.ch:
			batch = append(batch, e)
		default:
			return batch
		}
	}
	return batch
}

// drain は、停止のときにキューに残った記録を書く。呼び出し元のコンテキストはすでに取り消されているため、
// 待ち時間は自分で決める。書けなかった分は監査ログが持つ（審査の記録は再送の判定と集計にだけ使う）。
func (r *recorder) drain() {
	ctx, cancel := context.WithTimeout(context.Background(), recorderDrain)
	defer cancel()
	for {
		batch := r.take(nil)
		if len(batch) == 0 || ctx.Err() != nil {
			return
		}
		r.flush(ctx, batch)
	}
}

func (r *recorder) flush(ctx context.Context, batch []*store.Evaluation) {
	var err error
	for attempt := 1; attempt <= recorderRetries; attempt++ {
		// キューから取り出した記録は必ず書く。停止処理などの取消で書き込みを中断すると、その分が失われるため。
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		err = r.st.InsertEvaluations(wctx, batch)
		cancel()
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			// 呼び出し元が待つ のをやめた。キューに戻して、あとで書く（drain が引き受ける）。
			for _, e := range batch {
				r.enqueue(e)
			}
			return
		}
		time.Sleep(time.Duration(attempt) * 50 * time.Millisecond)
	}
	r.log.Error("審査の記録を保存できませんでした", "count", len(batch), "error", err.Error())
}
