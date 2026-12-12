// Command kekkai は、Kekkai-AI の監査APIのサーバーを起動する。
//
//	kekkai                  サーバーを起動する（serve と同じ）
//	kekkai serve            サーバーを起動する
//	kekkai audit verify     監査ログのハッシュチェーンを検証する（--db でデータベースを指定）
//	kekkai notify preview  Slack通知の見本の JSON を標準出力に出す（送信しない。--policy でポリシーを指定）
//	kekkai notify test     Slack通知の見本を1通、設定した Webhook に送る（--policy でポリシーを指定）
//	kekkai probe readyz     自分の /readyz を確認する（コンテナのヘルスチェック用。healthz も指定できる）
//	kekkai version          導入しているバージョンを表示する（--version も指定できる）
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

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
	"github.com/Shineos/kekkai-ai/internal/otelx"
	"github.com/Shineos/kekkai-ai/internal/rules/jp_pii"
	"github.com/Shineos/kekkai-ai/internal/rules/safety"
	"github.com/Shineos/kekkai-ai/internal/rules/tools"
	"github.com/Shineos/kekkai-ai/internal/sso"
	"github.com/Shineos/kekkai-ai/internal/store"
)

// 停止処理の待ち時間。
const shutdownGrace = 10 * time.Second

// retryTimeout は、意味判定に失敗した判定を応答のあとにもう一度試すときに待てる時間。
// リアルタイムの意味判定（既定500ミリ秒）より長くする。スロットは通常の意味判定と共有し、同時1件に限る。
const retryTimeout = 5 * time.Second

// slackReplyTimeout は、Slackの承認ボタンの押下の結果を response_url に書き戻すときに待てる時間。
const slackReplyTimeout = 10 * time.Second

// discardLogger は、HTTPサーバー自身のエラーログの捨て先。
// ハンドラーのパニックは前段で捕捉して JSON のログに出す。サーバー自身のログは接続先の情報を含むため出さない。
var discardLogger = log.New(io.Discard, "", 0)

func main() {
	log := newLogger(os.Stdout)
	os.Exit(run(os.Args[1:], os.Getenv, log, os.Stdout))
}

// version は、リリースのワークフローが -X main.version で埋め込むバージョン（例: v0.3.0）。
// 埋め込まれていないビルドでは空で、そのときは buildVersion がビルド情報から推定する。
var version string

// buildVersion は、kekkai version が表示するバージョンを返す。
// リリースのバイナリは -X main.version の値を使い、それ以外はビルド情報から読む。
func buildVersion() string {
	if version != "" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	return moduleVersion(info)
}

// moduleVersion は、ビルド情報に記録されたバージョンを返す。go install pkg@version で入れた
// 場合はモジュール版（タグまたは擬似バージョン）になる。ローカルのビルドは (devel) なので
// dev とし、コミットの位置が分かれば併記する。
func moduleVersion(info *debug.BuildInfo) string {
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	var rev string
	modified := false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	if rev == "" {
		return "dev"
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if modified {
		return "dev (" + rev + ", modified)"
	}
	return "dev (" + rev + ")"
}

const usage = "使い方: kekkai [serve] | kekkai audit verify [--db <パス>] | kekkai notify preview|test [--policy <パス>] | kekkai probe readyz|healthz | kekkai mcp-gateway [フラグ...] -- <コマンド...> | kekkai version"

// run は、サブコマンドに応じて処理し、終了コードを返す。
func run(args []string, getenv func(string) string, log *slog.Logger, stdout io.Writer) int {
	cmd := "serve"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		if len(args) > 0 {
			fmt.Fprintln(os.Stderr, "使い方: kekkai serve")
			return 2
		}
		if err := serve(getenv, log); err != nil {
			log.Error("起動できませんでした", "error", err.Error())
			return 1
		}
		return 0
	case "audit":
		if len(args) == 0 || args[0] != "verify" {
			fmt.Fprintln(os.Stderr, "使い方: kekkai audit verify [--db <データベースのパス>]")
			return 2
		}
		return auditVerify(args[1:], getenv, stdout)
	case "notify":
		// Slack通知の文面の確認。見本の通知を見る（preview）、実際に送ってみる（test）。
		if len(args) == 0 || (args[0] != "preview" && args[0] != "test") {
			fmt.Fprintln(os.Stderr, "使い方: kekkai notify preview|test [--policy <パス>]")
			return 2
		}
		return notifyCommand(args[0], args[1:], getenv, stdout)
	case "probe":
		// 実行イメージにシェルがないため、ヘルスチェックは自分自身で行う。
		if len(args) != 1 {
			fmt.Fprintln(os.Stderr, "使い方: kekkai probe readyz|healthz")
			return 2
		}
		if err := probe(getenv, args[0]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "mcp-gateway":
		return mcpGatewayCommand(args)
	case "version", "--version", "-v":
		fmt.Fprintln(stdout, "kekkai "+buildVersion())
		return 0
	case "help", "-h", "--help":
		fmt.Fprintln(stdout, usage)
		return 0
	}
	fmt.Fprintf(os.Stderr, "知らないコマンドです: %s\n%s\n", cmd, usage)
	return 2
}

// probe は、このプロセスと同じコンテナで動いているサーバーの /readyz（または /healthz）を確認する。
// 200 なら nil を返す。待受アドレスは KEKKAI_LISTEN_ADDR から読む。
func probe(getenv func(string) string, target string) error {
	path := "/readyz"
	switch target {
	case "readyz":
	case "healthz":
		path = "/healthz"
	default:
		return errors.New("使い方: kekkai probe readyz|healthz")
	}
	addr := strings.TrimSpace(getenv(config.EnvListenAddr))
	if addr == "" {
		addr = ":8080"
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("KEKKAI_LISTEN_ADDR が host:port の形式ではありません")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+port+path, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s が %d を返しました", path, resp.StatusCode)
	}
	return nil
}

// newLogger は、標準出力に JSON を1行で出すロガーを作る。
// 項目名は ts、level、msg にそろえ、レベルは小文字で出す。
func newLogger(out io.Writer) *slog.Logger {
	h := slog.NewJSONHandler(out, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			switch a.Key {
			case slog.TimeKey:
				a.Key = "ts"
			case slog.LevelKey:
				if l, ok := a.Value.Any().(slog.Level); ok {
					a.Value = slog.StringValue(strings.ToLower(l.String()))
				}
			}
			return a
		},
	})
	return slog.New(h)
}

// addons は、意味判定アドオンの各役割について、準備状況を確認する関数と、初期化を済ませる関数。
// その役割の推論サーバーが設定されていないときは nil。
type addons struct {
	ruleJudgePing func(context.Context) error
	ruleJudgeWarm func(context.Context) error
	guardPing     func(context.Context) error
	guardWarm     func(context.Context) error
	// retry は、意味判定に失敗した判定を応答のあとにもう一度試すときに使う判定アダプタ（キーは役割）。
	retry map[string]semantic.Judge
}

// buildRegistry は、内蔵のルールパックと、設定があれば意味判定アドオンの判定アダプタを登録する。
// 登録はここだけが行う（init 関数による暗黙の登録はしない）。
// apiKey は、推論サーバーに送るAPIキーを返す関数（llmKeyFunc で作る）。
func buildRegistry(cfg *config.Config, apiKey func() string) (*engine.Registry, addons, error) {
	reg := engine.NewRegistry()
	reg.Add(jp_pii.Pack{})
	reg.Add(tools.Pack{})

	ad := addons{retry: map[string]semantic.Judge{}}
	if cfg.SemanticEnabled() {
		client, err := llm.New(cfg.LLMURL, "", cfg.LLMTimeout, cfg.LLMSlots)
		if err != nil {
			return nil, ad, fmt.Errorf("%s の値が不正です: %w", config.EnvLLMURL, err)
		}
		client.SetKeyFunc(apiKey)
		// 判定モデルのチャット形式は設定で選ぶ（Qwen3 系は思考をさせない形にする必要があるため）。検証は設定の読み込みで済んでいる。
		style, _ := semantic.ParseChatStyle(cfg.LLMChatStyle)
		// 2段階判定（確信度がしきい値未満のとき根拠の文を生成して再判定）は設定で有効にする。
		var opts []semantic.Option
		if cfg.LLMSecondPass {
			opts = append(opts, semantic.WithSecondPass(cfg.LLMSecondPassMinConf))
		}
		judge := semantic.NewRuleJudge(client, style, opts...)
		reg.RegisterJudge(judge)
		// キャッシュはスロットごとに持つため、スロットの数だけ並行に初期化する。
		ad.ruleJudgePing, ad.ruleJudgeWarm = client.Ping, func(ctx context.Context) error {
			return judge.WarmSlots(ctx, cfg.LLMSlots)
		}
		// 応答のあとのやり直しは、待てる時間だけを長くした同じクライアントで行う。
		// スロットを共有するため、リアルタイムの意味判定が上限まで動いているときは実行されない。
		ad.retry[semantic.RoleRuleJudge] = semantic.NewRuleJudge(client.WithTimeout(retryTimeout), style, opts...)
	}
	if cfg.GuardEnabled() {
		guard, err := llm.New(cfg.GuardLLMURL, "", cfg.LLMTimeout, cfg.GuardLLMSlots)
		if err != nil {
			return nil, ad, fmt.Errorf("%s の値が不正です: %w", config.EnvGuardLLMURL, err)
		}
		guard.SetKeyFunc(apiKey)
		reg.Add(safety.Pack{Client: guard})
		ad.guardPing = guard.Ping
		ad.guardWarm = func(ctx context.Context) error {
			return guard.WarmChat(ctx, []llm.ChatMessage{{Role: "user", Content: "初期化"}})
		}
		ad.retry[semantic.RoleInputGuard] = safety.NewInputGuard(guard.WithTimeout(retryTimeout))
	}
	return reg, ad, nil
}

// llmKeyFunc は、推論サーバーに送るAPIキーを返す関数を作る。
//
// KEKKAI_LLM_KEY が設定されていればそれを使う。なければ KEKKAI_LLM_KEY_FILE のファイルから読む
// （Compose の model-init が共有ボリュームに置いたものなど）。このファイルは、本体の起動より後に
// 用意されることがあるため、接続のたびに確かめ、読めたら以後は使い回す。
// どちらもなければ、キーを送らない。キーの値はログに出さない。
func llmKeyFunc(cfg *config.Config, log *slog.Logger) func() string {
	var (
		mu     sync.Mutex
		key    string
		loaded bool
		warned bool
	)
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		if loaded {
			return key
		}
		key = cfg.LLMKey
		if key == "" && cfg.LLMKeyFile != "" {
			raw, err := os.ReadFile(cfg.LLMKeyFile)
			if err != nil {
				if !warned {
					warned = true
					log.Warn("推論サーバーのAPIキーのファイルを読めませんでした（まだ用意されていない可能性があります）", "error", err.Error())
				}
				return ""
			}
			key = strings.TrimSpace(string(raw))
		}
		loaded = key != ""
		return key
	}
}

// usedAddons は、ポリシーが使っている役割の推論サーバーについてだけ、準備状況を確認する関数と
// 初期化を済ませる関数を返す（同じ順序で並ぶ）。
// 使っていない役割の推論サーバーが止まっていても、準備が整っていないことにはしない。
func usedAddons(pol *model.Policy, ad addons) (pingers, warmers []func(context.Context) error) {
	for _, r := range pol.CustomRules {
		if r.Action != model.ActionAllow {
			if ad.ruleJudgePing != nil {
				pingers, warmers = append(pingers, ad.ruleJudgePing), append(warmers, ad.ruleJudgeWarm)
			}
			break
		}
	}
	if pol.InputSafety.Enabled && ad.guardPing != nil {
		pingers, warmers = append(pingers, ad.guardPing), append(warmers, ad.guardWarm)
	}
	return pingers, warmers
}

// warmAddons は、推論サーバーの準備が整ったら、モデルの初期化を済ませておく。
// 初回の推論は特に時間がかかり、そのままだと最初の審査で意味判定のタイムアウトになるため。
// 失敗しても起動は続ける（その場合は最初の審査で意味判定がフォールバックになるだけ）。
func warmAddons(ctx context.Context, pingers, warmers []func(context.Context) error, log *slog.Logger) {
	for i := range warmers {
		for {
			if ctx.Err() != nil {
				return
			}
			if pingers[i](ctx) == nil {
				break
			}
			time.Sleep(2 * time.Second)
		}
		if err := warmers[i](ctx); err != nil {
			if ctx.Err() == nil {
				log.Warn("推論サーバーの初期化を済ませられませんでした（最初の意味判定が遅れる可能性があります）", "error", err.Error())
			}
			continue
		}
		log.Info("推論サーバーの初期化を済ませました", "role", i+1)
	}
}

// serve は、設定を読み込み、部品を組み立てて、サーバーを起動する。
// SIGTERM または SIGINT を受け取ったら、準備状態を外して処理中のリクエストの完了を待ち、
// 監査ログのキューを空にしてから終了する。
func serve(getenv func(string) string, log *slog.Logger) error {
	cfg, warnings, err := config.FromEnv()
	if err != nil {
		return err
	}
	for _, w := range warnings {
		log.Warn(w)
	}

	reg, ad, err := buildRegistry(cfg, llmKeyFunc(cfg, log))
	if err != nil {
		return err
	}
	pol, warnings, err := config.LoadPolicy(cfg.PolicyPath, reg, getenv)
	if err != nil {
		return err
	}
	for _, w := range warnings {
		log.Warn(w)
	}
	pingers, warmers := usedAddons(pol, ad)

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	m := metrics.New()
	aud := audit.New(st, log, m.AuditWriteFailure)

	// OpenTelemetry への書き出し（既定無効）。エンドポイントが設定されたときだけ組み立てる。
	// Prometheus のレジストリを橋渡しするため、本体が集計しているメトリクス（kekkai_*）が
	// OTLP のメトリクスとしても載る。無効のときはトレーサーが nil で、API層は何も組み込まない。
	tel, err := otelx.New(otelx.Options{
		Endpoint: cfg.OTLPEndpoint, Headers: cfg.OTLPHeaders,
		InsecureSkipVerify: cfg.OTLPTLSSkipVerify, MetricsInterval: cfg.OTLPMetricsInterval,
		ServiceVersion: buildVersion(), Registry: m.Registry(),
	})
	if err != nil {
		return fmt.Errorf("%s が不正です: %w", config.EnvOTLPEndpoint, err)
	}
	if tel != nil {
		// SDK が報告する書き出しの失敗を、本体のロガー（stdout の JSON）に出す。
		// 既定のままだと失敗は stderr に JSON でない書式で出る。
		otelx.LogExportFailures(log)
		log.Info("OpenTelemetry の書き出しを有効にしました", "endpoint", sanitizeURL(cfg.OTLPEndpoint))
	}

	// 管理画面の SSO（OIDC）。issuer が設定されたときだけ組み立てる（既定は無効で、API キーだけ）。
	// 起動時に IdP の検出文書を取りに行くが、失敗しても起動する（SSO のログインだけが使えず、
	// API キーによる審査・承認は影響を受けない。Manager が30秒ごとに再試行する）。
	var ssoManager *sso.Manager
	if cfg.OIDCIssuer != "" {
		ssoManager = sso.NewManager(sso.Config{
			Issuer: cfg.OIDCIssuer, ClientID: cfg.OIDCClientID, ClientSecret: cfg.OIDCClientSecret,
			Scopes: cfg.OIDCScopes, RolesClaim: cfg.OIDCRolesClaim,
			AdminRoles: cfg.OIDCAdminRoles, ApproverRoles: cfg.OIDCApproverRoles, ViewerRoles: cfg.OIDCViewerRoles,
		}, sso.NewHTTPClient(10*time.Second), log)
		log.Info("管理画面の SSO を有効にしました", "issuer", cfg.OIDCIssuer, "roles_claim", cfg.OIDCRolesClaim)
	}

	// 監査イベントの外部への書き出し（既定はしない）。otlp を選んだときは、OTLP のログとして書き出す。
	// 監査ログの書き込みの経路からは切り離されており、書き出し先の障害は判定・承認・監査ログの
	// 書き込みに影響しない（失敗した分は再送しない）。
	var auditExport *audit.Exporter
	var auditSink audit.Sink
	if cfg.AuditExport == "otlp" {
		logExp, err := otelx.NewLogExporter(otelx.Options{
			Endpoint: cfg.OTLPEndpoint, Headers: cfg.OTLPHeaders, InsecureSkipVerify: cfg.OTLPTLSSkipVerify,
			ServiceVersion: buildVersion(),
		})
		if err != nil {
			return fmt.Errorf("%s が不正です: %w", config.EnvOTLPEndpoint, err)
		}
		if logExp == nil {
			// 設定の読み込みで KEKKAI_OTLP_ENDPOINT のあり方は確認済みのため、通常は起こらない。
			return fmt.Errorf("%s に otlp を指定するときは %s が必要です", config.EnvAuditExport, config.EnvOTLPEndpoint)
		}
		auditSink = audit.NewOTLPSink(logExp)
		auditExport = audit.NewExporter(st, auditSink, log, m.AuditExportInc, cfg.AuditExportInterval)
		log.Info("監査イベントの書き出しを有効にしました", "method", "otlp",
			"endpoint", sanitizeURL(cfg.OTLPEndpoint), "interval", cfg.AuditExportInterval.String())
	}

	// 承認結果のコールバック（署名つき Webhook）。URL がなければ使わない。
	// URL の検証: https のみ、ホストあり。接続時には公開アドレス以外（環回・プライベートなど）を拒む。
	// 鍵（KEKKAI_CALLBACK_TOKEN）を設定しないと署名なしになるため、警告を出す。
	var cbNotifier *callback.Notifier
	if cfg.CallbackURL != "" {
		cbURL := cfg.CallbackURL
		if err := httpx.ValidateOutboundURL(cbURL); err != nil {
			return fmt.Errorf("%s が不正です: %w", config.EnvCallbackURL, err)
		}
		if cfg.CallbackToken == "" {
			log.Warn(fmt.Sprintf("%s が未設定のため、コールバックに署名を付けません（推奨しません）", config.EnvCallbackToken))
		}
		cbNotifier = callback.New(cbURL, cfg.CallbackToken, httpx.NewOutboundClient(notifyTimeout, nil), log)
		log.Info("承認結果のコールバックを有効にしました", "url", cfg.CallbackURL, "signed", cfg.CallbackToken != "")
	}
	// 承認用キーのラベル（指紋 → ラベル）。
	approverLabels := map[string]string{}
	if fps := httpx.NewKeySet(cfg.ApproverKeys).Fingerprints(); len(fps) > 0 {
		for i, label := range cfg.ApproverLabels {
			if i < len(fps) {
				approverLabels[fps[i]] = label
			}
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// 起動時の監査イベント（policy.loaded）は、他のどの記録より先に書く。
	loaded, err := audit.Record(hitl.PolicyLoaded(pol.Version(), len(pol.Tools), len(reg.DetectorNames()),
		len(pol.CustomRules), pol.InputSafety.Enabled))
	if err != nil {
		return err
	}
	if err := st.AppendAudit(ctx, loaded); err != nil {
		return fmt.Errorf("監査ログに書き込めません: %w", err)
	}

	eng := engine.New(reg, engine.Options{SemanticBudget: cfg.LLMTimeout, Observer: m, RetryJudges: ad.retry})
	// 認証は KeyRing: 静的なキー（環境変数）+ DB発行キー（api_keys テーブル。30秒のキャッシュ、
	// 発行・失効のAPIが即時に無効化する）。DB発行キーは種別（evaluator / approver）ごとに読む。
	evaluatorRing := httpx.NewKeyRing(httpx.NewKeySet(cfg.EvaluatorKeys),
		func(ctx context.Context) ([][]byte, error) { return st.ActiveAPIKeyHashes(ctx, store.KindEvaluator) },
		httpx.DefaultKeyRingTTL)
	approverRing := httpx.NewKeyRing(httpx.NewKeySet(cfg.ApproverKeys),
		func(ctx context.Context) ([][]byte, error) { return st.ActiveAPIKeyHashes(ctx, store.KindApprover) },
		httpx.DefaultKeyRingTTL)
	reviews := hitl.NewService(st, reg, log, m)
	if cbNotifier != nil {
		reviews.SetDecisionSink(cbNotifier.Enqueue)
	}
	// Slack通知のプロキシは、導入者が KEKKAI_SLACK_PROXY_URL で指定したときだけ使う（検証は設定の読み込みで済んでいる）。
	proxy, err := cfg.SlackProxy()
	if err != nil {
		return err
	}
	notifier := hitl.NewNotifier(st, reviews, pol.Notify, proxy, log, m)
	// Slackアプリの Signing Secret（KEKKAI_SLACK_SIGNING_KEY）を設定したときだけ、通知に承認ボタンを載せ、
	// /v1/slack/interactions で押下を受け付ける。押してよいユーザーは KEKKAI_SLACK_APPROVER_IDS で絞れる。
	buttons := cfg.SlackSigningKey != ""
	if buttons {
		notifier.EnableSlackButtons()
		log.Info("Slackの承認ボタンを有効にしました（Request URL を Slackアプリに登録してください）",
			"approver_ids", len(cfg.SlackApproverIDs) > 0)
	}
	sweeper := hitl.NewSweeper(st, log, m, time.Duration(cfg.RetentionDays)*24*time.Hour)

	srv := api.New(api.Options{
		Engine: eng, Policy: pol, Store: st, Reviews: reviews, Audit: aud, Metrics: m, Log: log,
		Evaluator: evaluatorRing,
		Approver:  approverRing,
		// 管理者キー（キーの発行・一覧・失効）。未設定なら管理API全体が 403（機能として無効）。
		Admin:          httpx.NewKeySet(cfg.AdminKeys),
		ApproverLabels: approverLabels,
		RateLimitRPS:   cfg.RateLimitRPS,
		// 審査ハンドラーの期限。意味判定のタイムアウトに、判定後の保存（承認レコードと監査イベントの
		// トランザクション）の分を上乗せする。保存の余裕は1秒では足りなかった（200件同時の書き込みが
		// 遅いCIランナーで期限切れになり、判定済みの HUMAN_REVIEW が 500 になった。2026-12-02）。
		// 応答の書き出し上限（WriteTimeout）は、この期限より大きく取る。
		EvaluateTimeout: cfg.LLMTimeout + 5*time.Second,
		Pingers:         pingers,
		WakeNotifier:    notifier.Wake, // 承認待ちができたら、定期の確認を待たずに通知を送る
		// Slackの承認ボタン。押下の結果の書き戻し（response_url）は、通知と同じプロキシ設定で送る。
		SlackSigningKey:  cfg.SlackSigningKey,
		SlackApproverIDs: cfg.SlackApproverIDs,
		SlackReplyClient: httpx.NewOutboundClient(slackReplyTimeout, proxy),
		// OpenTelemetry への書き出しが有効なときだけ、経路のスパンと伝播を組み込む（nil なら無効）。
		Tracer:     tel.Tracer(),
		Propagator: tel.Propagator(),
		// 管理画面の SSO（OIDC）。nil なら無効（API キーだけ。既存の動作）。
		SSO: ssoManager,
	})
	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		// WriteTimeout は審査ハンドラーの最悪完了時刻（EvaluateTimeout = 意味判定のタイムアウト + 1秒）
		// を超えていなければならない。意味判定のタイムアウト待ち（既定15秒）でフォールバック応答を
		// 書くとき、WriteTimeout 15秒が同時刻に接続を切るため、安全側の HUMAN_REVIEW が呼び出し元に
		// 届かない（2026-12-02 の負荷試験で実機確認。docs/internal/plans/2026-12-02-server-verification.md）。
		// 余裕をもって LLM タイムアウト + 6 秒とする。
		WriteTimeout:   cfg.LLMTimeout + 6*time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 1 << 16,
		ErrorLog:       discardLogger,
	}

	// シグナルを受け取ったら ctx がキャンセルされる。
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runCtx, stopRun := context.WithCancel(sigCtx)
	defer stopRun()

	var wg sync.WaitGroup
	start := func(f func(context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f(runCtx)
		}()
	}
	start(aud.Run)
	start(srv.RunRecorder)
	if ssoManager != nil {
		start(ssoManager.Run)
	}
	start(notifier.Run)
	if cbNotifier != nil {
		start(cbNotifier.Run)
	}
	start(sweeper.Run)
	if auditExport != nil {
		start(auditExport.Run)
	}
	start(func(ctx context.Context) { warmAddons(ctx, pingers, warmers, log) })

	errCh := make(chan error, 1)
	go func() { errCh <- httpSrv.ListenAndServe() }()
	// semantic_addon は「URLが設定されているか」ではなく「ポリシーが実際に意味判定アドオンを使うか」を
	// 表す。URLだけ設定して意味判定ルールを有効にしていない場合（コアのみ構成でllmサービスが
	// 停止しているときなど）、意味判定は一切行われないので false を出す。
	log.Info("kekkai を起動しました",
		"addr", cfg.ListenAddr, "policy_version", pol.Version(), "semantic_addon", len(pingers) > 0,
		"slack_notify", pol.Notify.Provider == "slack", "slack_proxy", httpx.ProxyAddress(proxy), "slack_buttons", buttons,
		"approver_keys", len(cfg.ApproverKeys) > 0, "admin_keys", len(cfg.AdminKeys) > 0, "otel", tel != nil, "audit_export", cfg.AuditExport, "pid", os.Getpid())

	var serveErr error
	select {
	case serveErr = <-errCh:
		if errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = nil
		}
	case <-sigCtx.Done():
		log.Info("停止のシグナルを受け取りました")
	}

	// 停止処理。準備状態を外して（/readyz が 503 になる）、処理中のリクエストの完了を待つ。
	srv.Stop()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer shutdownCancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Warn("処理中のリクエストの完了を待てませんでした", "error", err.Error())
		httpSrv.Close()
	}
	stopRun()
	wg.Wait()

	// 監査ログのキューに残った分を書いてから終了する。
	drainCtx, drainCancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer drainCancel()
	if err := aud.Close(drainCtx); err != nil {
		log.Warn("監査ログのキューを空にできませんでした", "error", err.Error())
	}
	// 監査イベントの書き出しの残りを書いてから、書き出し先を片付ける。
	// 書き出せなかった分は再送しない（監査ログ本体は残っている）。
	if auditExport != nil {
		auditExport.Drain(drainCtx)
		if err := auditSink.Shutdown(drainCtx); err != nil {
			log.Warn("監査イベントの書き出し先を片付けられませんでした", "error", err.Error())
		}
	}
	// テレメトリの残り（バッファのスパンと、最後のメトリクスの集計）を書き出してから終了する。
	// 失敗しても起動中の動作には影響しない（書き出しはベストエフォート）。
	if err := tel.Shutdown(shutdownCtx); err != nil {
		log.Warn("テレメトリの残りを書き出せませんでした", "error", err.Error())
	}
	log.Info("kekkai を停止しました")
	return serveErr
}

// sanitizeURL は、URLをログに出せる形（スキームとホストだけ）にする。認証情報を含む可能性があるため。
func sanitizeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// auditVerify は、監査ログのハッシュチェーンを検証する。壊れていれば 0 以外を返す。
func auditVerify(args []string, getenv func(string) string, stdout io.Writer) int {
	defaultDB := strings.TrimSpace(getenv(config.EnvDBPath))
	if defaultDB == "" {
		defaultDB = "/data/kekkai.db"
	}
	fs := flag.NewFlagSet("audit verify", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dbPath := fs.String("db", defaultDB, "データベースのパス")
	if err := fs.Parse(args); err != nil {
		fmt.Fprintln(os.Stderr, "使い方: kekkai audit verify [--db <データベースのパス>]")
		return 2
	}
	st, err := store.OpenReadOnly(*dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "データベースを開けません: %v\n", err)
		return 1
	}
	defer st.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	checked, broken, err := st.VerifyAuditChain(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "監査ログを読めません: %v\n", err)
		return 1
	}
	if broken != 0 {
		fmt.Fprintf(stdout, "NG: 監査ログのレコード %d でハッシュチェーンが壊れています（確認できた件数: %d）\n", broken, checked)
		return 1
	}
	fmt.Fprintf(stdout, "OK: 監査ログ %d 件のハッシュチェーンを確認しました\n", checked)
	return 0
}
