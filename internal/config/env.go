// Package config は、環境変数とポリシーファイルの読み込みと検証を担う。
package config

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"

	"github.com/Shineos/kekkai-ai/internal/engine/semantic"
	"github.com/Shineos/kekkai-ai/internal/httpx"
	"github.com/Shineos/kekkai-ai/internal/sso"
)

// 環境変数の名前。
const (
	EnvEvaluatorKeys = "KEKKAI_EVALUATOR_KEYS"
	EnvApproverKeys  = "KEKKAI_APPROVER_KEYS"
	// EnvAdminKeys は、管理者キー（カンマ区切り）。キーの発行・一覧・失効の管理APIだけに使う。
	// DBには保存しない（ブートストラップ鍵）。未設定のときは管理API全体が 403（機能として無効）。
	EnvAdminKeys     = "KEKKAI_ADMIN_KEYS"
	EnvListenAddr    = "KEKKAI_LISTEN_ADDR"
	EnvPolicyPath    = "KEKKAI_POLICY_PATH"
	EnvDBPath        = "KEKKAI_DB_PATH"
	EnvRateLimitRPS  = "KEKKAI_RATE_LIMIT_RPS"
	EnvRetentionDays = "KEKKAI_RETENTION_DAYS"
	EnvLLMURL        = "KEKKAI_LLM_URL"
	EnvGuardLLMURL   = "KEKKAI_GUARD_LLM_URL"
	EnvLLMKey        = "KEKKAI_LLM_KEY"
	EnvLLMKeyFile    = "KEKKAI_LLM_KEY_FILE"
	EnvLLMTimeoutMS  = "KEKKAI_LLM_TIMEOUT_MS"
	EnvLLMChatStyle  = "KEKKAI_LLM_CHAT_STYLE"
	// EnvLLMSecondPass は、意味判定の2段階判定（確信度がしきい値未満のとき根拠の文を生成して再判定）の有効化。
	EnvLLMSecondPass = "KEKKAI_LLM_SECOND_PASS"
	// EnvLLMSecondPassMinConf は、2段階判定を起こす確信度のしきい値。
	EnvLLMSecondPassMinConf = "KEKKAI_LLM_SECOND_PASS_MIN_CONF"
	EnvLLMSlots             = "KEKKAI_LLM_SLOTS"
	EnvGuardLLMSlots        = "KEKKAI_GUARD_LLM_SLOTS"
	EnvSlackWebhookURL      = "SLACK_WEBHOOK_URL"
	// EnvSlackProxyURL は、Slack通知をプロキシ経由で送るときのプロキシのURL。汎用の HTTPS_PROXY などは読み込まない。
	EnvSlackProxyURL = "KEKKAI_SLACK_PROXY_URL"
	// EnvSlackSigningKey は、Slackアプリの Signing Secret。承認ボタンの押下（インタラクティブ機能）の
	// 署名検証に使う。設定すると、通知に承認ボタンを載せ、/v1/slack/interactions を有効にする。
	EnvSlackSigningKey = "KEKKAI_SLACK_SIGNING_KEY"
	// EnvSlackApproverIDs は、承認ボタンを押してよい Slack ユーザーID（カンマ区切り）。
	// 未設定のときは、チャンネルに流れた通知のボタンを誰でも押せる。
	EnvSlackApproverIDs = "KEKKAI_SLACK_APPROVER_IDS"
	// EnvCallbackURL は、承認結果のコールバック（署名つき Webhook）の送信先。
	EnvCallbackURL = "KEKKAI_CALLBACK_URL"
	// EnvCallbackToken は、コールバックの署名の鍵（HMAC-SHA256）。URL を設定したときは推奨。
	EnvCallbackToken = "KEKKAI_CALLBACK_TOKEN"
	// EnvApproverLabels は、承認用キーのラベル（カンマ区切り。キーと同じ順）。
	EnvApproverLabels = "KEKKAI_APPROVER_LABELS"
	// EnvOTLPEndpoint は、OpenTelemetry の書き出しの基点のURL（OTLP/HTTP。例: http://localhost:4318）。
	// 未設定のときは書き出しを行わない（既定無効。スパンもメトリクスも外部には送らない）。
	EnvOTLPEndpoint = "KEKKAI_OTLP_ENDPOINT"
	// EnvOTLPHeaders は、書き出しのリクエストに載せるヘッダ（カンマ区切りの key=value）。
	// 監視基盤の認証（例: Authorization=Bearer ...）に使う。値は認証情報を含みうるため、ログには出さない。
	EnvOTLPHeaders = "KEKKAI_OTLP_HEADERS"
	// EnvOTLPTLSSkipVerify は、https の書き先のサーバー証明書の検証を省く（自己署名のオンプレ収集器向け）。
	EnvOTLPTLSSkipVerify = "KEKKAI_OTLP_TLS_SKIP_VERIFY"
	// EnvOTLPMetricsIntervalMS は、メトリクスの書き出しの間隔（ミリ秒。既定60000＝60秒）。
	EnvOTLPMetricsIntervalMS = "KEKKAI_OTLP_METRICS_INTERVAL_MS"
	// EnvAuditExport は、監査イベントの外部への書き出し。otlp を指定すると、OTLP のログとして書き出す。
	// 未設定のときは書き出さない。otlp を指定するには KEKKAI_OTLP_ENDPOINT が要る。
	EnvAuditExport = "KEKKAI_AUDIT_EXPORT"
	// EnvAuditExportIntervalMS は、監査イベントの書き出しを確認する間隔（ミリ秒。既定5000＝5秒）。
	EnvAuditExportIntervalMS = "KEKKAI_AUDIT_EXPORT_INTERVAL_MS"

	// EnvOIDCIssuer は、管理画面のサインインに使う OIDC の issuer。未設定のときは SSO 無効。
	EnvOIDCIssuer = "KEKKAI_OIDC_ISSUER"
	// EnvOIDCClientID は、OAuth クライアント ID。
	EnvOIDCClientID = "KEKKAI_OIDC_CLIENT_ID"
	// EnvOIDCClientSecret は、クライアントシークレット（Google など、要求する IdP で使う）。
	EnvOIDCClientSecret = "KEKKAI_OIDC_CLIENT_SECRET"
	// EnvOIDCClientSecretFile は、クライアントシークレットを読むファイル（Compose のシークレット向け）。
	EnvOIDCClientSecretFile = "KEKKAI_OIDC_CLIENT_SECRET_FILE"
	// EnvOIDCScopes は、認可リクエストの scope（カンマ区切り。既定 openid,profile,email）。
	EnvOIDCScopes = "KEKKAI_OIDC_SCOPES"
	// EnvOIDCRolesClaim は、ロールの値を持つクレームの名前（既定 groups。realm_access.roles のような
	// ドット区切りのネストも指定できる）。
	EnvOIDCRolesClaim = "KEKKAI_OIDC_ROLES_CLAIM"
	// EnvOIDCAdminRoles / EnvOIDCApproverRoles / EnvOIDCViewerRoles は、ロールに対応するクレームの値
	// （カンマ区切り。完全一致）。管理 > 承認 > 閲覧の順に優先する。
	EnvOIDCAdminRoles    = "KEKKAI_OIDC_ADMIN_ROLES"
	EnvOIDCApproverRoles = "KEKKAI_OIDC_APPROVER_ROLES"
	EnvOIDCViewerRoles   = "KEKKAI_OIDC_VIEWER_ROLES"
)

const (
	defaultListenAddr = ":8080"
	// DefaultPolicyPath は、KEKKAI_POLICY_PATH が未設定のときに読むポリシーファイル。
	DefaultPolicyPath    = "/app/guard_policy.yaml"
	defaultDBPath        = "/data/kekkai.db"
	defaultRateLimitRPS  = 50
	defaultRetentionDays = 90
	defaultLLMTimeoutMS  = 500
	// defaultSecondPassMinConf は、2段階判定を起こす確信度の既定のしきい値。
	defaultSecondPassMinConf = 0.75
	defaultLLMSlots          = 2
	defaultGuardLLMSlots     = 1
	// minKeyLength より短いAPIキーには、起動時に警告を出す。
	minKeyLength = 32
	// defaultOTLPMetricsIntervalMS は、メトリクスの書き出しの間隔の既定値（60秒）。
	defaultOTLPMetricsIntervalMS = 60000
	// otlpMetricsIntervalLimits は、メトリクスの書き出しの間隔の下限と上限（ミリ秒）。
	otlpMetricsIntervalMinMS = 1000
	otlpMetricsIntervalMaxMS = 3600000
	// defaultAuditExportIntervalMS は、監査イベントの書き出しを確認する間隔の既定値（5秒）。
	defaultAuditExportIntervalMS = 5000
	// auditExportIntervalMinMS と auditExportIntervalMaxMS は、その間隔の下限と上限（ミリ秒）。
	auditExportIntervalMinMS = 1000
	auditExportIntervalMaxMS = 600000
)

// Config は、プロセスの動作設定（環境変数から読むもの）。
// 秘密情報（APIキー、推論サーバーのキー、Webhook URL、プロキシの認証情報）は環境変数からだけ読み、ログには出さない。
type Config struct {
	ListenAddr    string
	PolicyPath    string
	DBPath        string
	EvaluatorKeys []string
	ApproverKeys  []string
	// AdminKeys は、管理者キー（キーの発行・一覧・失効に使う。空なら管理APIは無効）。
	AdminKeys     []string
	RateLimitRPS  float64
	RetentionDays int

	// 意味判定アドオン。URL が空なら、その役割のアドオンは使わない。
	LLMURL      string
	GuardLLMURL string
	// LLMKey は推論サーバーのAPIキー。LLMKey が空のときは、LLMKeyFile のファイルから読む
	//（Compose が共有ボリュームに置いたものなど）。両方なければキーを送らない。
	LLMKey     string
	LLMKeyFile string
	LLMTimeout time.Duration
	// LLMChatStyle は、業務ルールの判定モデルのチャット形式（KEKKAI_LLM_CHAT_STYLE）。空なら既定。
	// 選べる値と既定は semantic.ParseChatStyle が決める。
	LLMChatStyle  string
	LLMSecondPass bool
	// LLMSecondPassMinConf は、2段階判定を起こす確信度のしきい値（0より大きく1未満）。
	LLMSecondPassMinConf float64
	LLMSlots             int
	GuardLLMSlots        int
	SlackWebhookURL      string
	// SlackProxyURL は、Slack通知をプロキシ経由で送るときのプロキシのURL（空なら直接接続）。
	// 認証情報を含むことがあるため、ログには出さない（出すときは httpx.ProxyAddress を使う）。
	SlackProxyURL string
	// SlackSigningKey は、Slackアプリの Signing Secret（ボタンの押下の署名検証に使う。空なら承認ボタンを使わない）。
	SlackSigningKey string
	// SlackApproverIDs は、承認ボタンを押してよい Slack ユーザーID（空なら誰でも押せる）。
	SlackApproverIDs []string
	// CallbackURL は、承認結果のコールバックの送信先（空ならコールバックしない）。
	CallbackURL string
	// CallbackToken は、コールバックの署名の鍵（空なら署名なし。推奨しない）。
	CallbackToken string
	// ApproverLabels は、承認用キー（KEKKAI_APPROVER_KEYS と同じ順）のラベル。
	ApproverLabels []string
	// OTLPEndpoint は、OpenTelemetry の書き出しの基点のURL（空なら書き出しをしない。既定無効）。
	OTLPEndpoint string
	// OTLPHeaders は、書き出しのリクエストに載せるヘッダ。値は認証情報を含みうるため、ログには出さない。
	OTLPHeaders map[string]string
	// OTLPTLSSkipVerify は、https の書き先のサーバー証明書の検証を省く。
	OTLPTLSSkipVerify bool
	// OTLPMetricsInterval は、メトリクスの書き出しの間隔（エンドポイント未設定のときは 0）。
	OTLPMetricsInterval time.Duration
	// AuditExport は、監査イベントの外部への書き出しの方法（otlp。空なら書き出さない）。
	AuditExport string
	// AuditExportInterval は、監査イベントの書き出しを確認する間隔（書き出さないときは 0）。
	AuditExportInterval time.Duration

	// OIDCIssuer は、管理画面のサインインに使う OIDC の issuer（空なら SSO 無効）。
	OIDCIssuer string
	// OIDCClientID は、OAuth クライアント ID。
	OIDCClientID string
	// OIDCClientSecret は、クライアントシークレット。認証情報のためログには出さない。
	OIDCClientSecret string
	// OIDCScopes は、認可リクエストの scope。
	OIDCScopes []string
	// OIDCRolesClaim は、ロールの値を持つクレームの名前。
	OIDCRolesClaim string
	// OIDCAdminRoles / OIDCApproverRoles / OIDCViewerRoles は、ロールに対応するクレームの値。
	OIDCAdminRoles    []string
	OIDCApproverRoles []string
	OIDCViewerRoles   []string
}

// SlackProxy は、Slack通知が使うプロキシを返す。設定がなければ nil（直接接続）。
// 設定の読み込み時に検証済みのため、エラーは返らないはずだが、誤りは呼び出し元で扱えるように返す。
func (c *Config) SlackProxy() (*url.URL, error) {
	proxy, err := httpx.ParseProxy(c.SlackProxyURL)
	if err != nil {
		return nil, fmt.Errorf("%s が不正です: %w", EnvSlackProxyURL, err)
	}
	return proxy, nil
}

// FromEnv は環境変数から設定を読み込み、検証する。
// 第2戻り値は、起動は続けるが確認が必要な事柄の警告。
func FromEnv() (*Config, []string, error) {
	get := func(name string) string { return strings.TrimSpace(os.Getenv(name)) }
	var warnings []string

	c := &Config{
		ListenAddr:      get(EnvListenAddr),
		PolicyPath:      get(EnvPolicyPath),
		DBPath:          get(EnvDBPath),
		LLMURL:          get(EnvLLMURL),
		GuardLLMURL:     get(EnvGuardLLMURL),
		LLMKey:          get(EnvLLMKey),
		LLMKeyFile:      get(EnvLLMKeyFile),
		LLMChatStyle:    get(EnvLLMChatStyle),
		SlackWebhookURL: get(EnvSlackWebhookURL),
		SlackProxyURL:   get(EnvSlackProxyURL),
		SlackSigningKey: get(EnvSlackSigningKey),
		CallbackURL:     get(EnvCallbackURL),
		CallbackToken:   get(EnvCallbackToken),
	}
	// 値そのものは認証情報を含みうるため、エラーメッセージには出さない。
	if _, err := httpx.ParseProxy(c.SlackProxyURL); err != nil {
		return nil, nil, fmt.Errorf("%s が不正です: %w", EnvSlackProxyURL, err)
	}
	if c.ListenAddr == "" {
		c.ListenAddr = defaultListenAddr
	}
	if c.PolicyPath == "" {
		c.PolicyPath = DefaultPolicyPath
	}
	if c.DBPath == "" {
		c.DBPath = defaultDBPath
	}

	var err error
	if c.EvaluatorKeys, err = splitKeys(EnvEvaluatorKeys, os.Getenv(EnvEvaluatorKeys)); err != nil {
		return nil, nil, err
	}
	if len(c.EvaluatorKeys) == 0 {
		return nil, nil, fmt.Errorf("%s が設定されていません。審査用のAPIキーを設定してください", EnvEvaluatorKeys)
	}
	if c.ApproverKeys, err = splitKeys(EnvApproverKeys, os.Getenv(EnvApproverKeys)); err != nil {
		return nil, nil, err
	}
	// 管理者キー。未設定のままでも起動する（管理APIが 403 を返す無効状態。既存の動作は変わらない）。
	if c.AdminKeys, err = splitKeys(EnvAdminKeys, os.Getenv(EnvAdminKeys)); err != nil {
		return nil, nil, err
	}
	// 承認用キーのラベル。キーと同じ順で、数は一致させる（少ないときは後ろのキーにラベルなし）。
	if raw := get(EnvApproverLabels); raw != "" {
		for _, label := range strings.Split(raw, ",") {
			if label = strings.TrimSpace(label); label != "" {
				c.ApproverLabels = append(c.ApproverLabels, label)
			}
		}
		if len(c.ApproverLabels) > len(c.ApproverKeys) {
			return nil, nil, fmt.Errorf("%s が承認用キーの数（%d）より多いです", EnvApproverLabels, len(c.ApproverKeys))
		}
	}
	// 承認ボタンを押してよい Slack ユーザーID（カンマ区切り）。未設定なら誰でも押せるため、警告を出す。
	if raw := get(EnvSlackApproverIDs); raw != "" {
		for _, id := range strings.Split(raw, ",") {
			if id = strings.TrimSpace(id); id == "" {
				continue
			}
			if strings.ContainsFunc(id, func(r rune) bool { return r <= 0x20 || r == 0x7f || r == ',' }) {
				return nil, nil, fmt.Errorf("%s に、空白や制御文字を含むユーザーIDがあります", EnvSlackApproverIDs)
			}
			c.SlackApproverIDs = append(c.SlackApproverIDs, id)
		}
	}
	if c.SlackSigningKey != "" && len(c.SlackApproverIDs) == 0 {
		warnings = append(warnings, fmt.Sprintf("%s が未設定のため、通知が流れたチャンネルのメンバーは誰でも承認ボタンで承認できます。承認できる人を限定するには、SlackのユーザーIDを設定してください", EnvSlackApproverIDs))
	}
	for _, pair := range []struct {
		name string
		keys []string
	}{{EnvEvaluatorKeys, c.EvaluatorKeys}, {EnvApproverKeys, c.ApproverKeys}, {EnvAdminKeys, c.AdminKeys}} {
		for _, k := range pair.keys {
			if len(k) < minKeyLength {
				warnings = append(warnings, fmt.Sprintf("%s に%d文字未満の短いキーがあります。推測を防ぐため、%d文字以上のランダムな値を推奨します", pair.name, minKeyLength, minKeyLength))
				break
			}
		}
	}

	if c.RateLimitRPS, err = floatEnv(get(EnvRateLimitRPS), defaultRateLimitRPS, 0.001, 100000, EnvRateLimitRPS); err != nil {
		return nil, nil, err
	}
	if c.RetentionDays, err = intEnv(get(EnvRetentionDays), defaultRetentionDays, 1, 36500, EnvRetentionDays); err != nil {
		return nil, nil, err
	}
	ms, err := intEnv(get(EnvLLMTimeoutMS), defaultLLMTimeoutMS, 1, 60000, EnvLLMTimeoutMS)
	if err != nil {
		return nil, nil, err
	}
	c.LLMTimeout = time.Duration(ms) * time.Millisecond
	if _, err := semantic.ParseChatStyle(c.LLMChatStyle); err != nil {
		return nil, nil, fmt.Errorf("%s が不正です: %w", EnvLLMChatStyle, err)
	}
	// 2段階判定。値は「1」「true」「yes」のいずれか。しきい値は 0〜1 の範囲（既定 0.75）。
	switch v := strings.ToLower(get(EnvLLMSecondPass)); v {
	case "", "0", "false", "no":
		c.LLMSecondPass = false
	case "1", "true", "yes":
		c.LLMSecondPass = true
	default:
		return nil, nil, fmt.Errorf("%s には 1、true、yes のいずれかを指定してください", EnvLLMSecondPass)
	}
	if c.LLMSecondPassMinConf, err = floatEnv(get(EnvLLMSecondPassMinConf), defaultSecondPassMinConf, 0.01, 0.99, EnvLLMSecondPassMinConf); err != nil {
		return nil, nil, err
	}
	if c.LLMSlots, err = intEnv(get(EnvLLMSlots), defaultLLMSlots, 1, 64, EnvLLMSlots); err != nil {
		return nil, nil, err
	}
	if c.GuardLLMSlots, err = intEnv(get(EnvGuardLLMSlots), defaultGuardLLMSlots, 1, 64, EnvGuardLLMSlots); err != nil {
		return nil, nil, err
	}
	// OpenTelemetry の書き出し。エンドポイントが未設定のときは何も読まずに既定無効のままとする。
	// エンドポイントは https か http で、ホストが要る。収集器は内部ネットワークにあることが普通のため、
	// プライベートと環回のアドレスも認める（Slackやコールバックの送信先の制約とは違う。設定するのは導入者）。
	if c.OTLPEndpoint = get(EnvOTLPEndpoint); c.OTLPEndpoint != "" {
		u, perr := url.Parse(c.OTLPEndpoint)
		if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, nil, fmt.Errorf("%s には http か https のURLを指定してください", EnvOTLPEndpoint)
		}
		if c.OTLPHeaders, perr = splitHeaderPairs(EnvOTLPHeaders, get(EnvOTLPHeaders)); perr != nil {
			return nil, nil, perr
		}
		// URLに認証情報を書かせない。書き出しの失敗のメッセージにはURLが現れるため、
		// ログに認証情報を出さないようにする。認証は KEKKAI_OTLP_HEADERS で指定する。
		if u.User != nil {
			return nil, nil, fmt.Errorf("%s のURLに認証情報（user:password@）は書けません。%s を使ってください", EnvOTLPEndpoint, EnvOTLPHeaders)
		}
		switch v := strings.ToLower(get(EnvOTLPTLSSkipVerify)); v {
		case "", "0", "false", "no":
		case "1", "true", "yes":
			c.OTLPTLSSkipVerify = true
		default:
			return nil, nil, fmt.Errorf("%s には 1、true、yes のいずれかを指定してください", EnvOTLPTLSSkipVerify)
		}
		ms, merr := intEnv(get(EnvOTLPMetricsIntervalMS), defaultOTLPMetricsIntervalMS, otlpMetricsIntervalMinMS, otlpMetricsIntervalMaxMS, EnvOTLPMetricsIntervalMS)
		if merr != nil {
			return nil, nil, merr
		}
		c.OTLPMetricsInterval = time.Duration(ms) * time.Millisecond
	}
	// 監査イベントの外部への書き出し。otlp は OTLP のログとして書き出すので、OTLP の基点が要る。
	// 既定は書き出さない（監査イベントには実行者のIDなどが載るため、明示的に選ぶ）。
	switch c.AuditExport = strings.ToLower(get(EnvAuditExport)); c.AuditExport {
	case "":
	case "otlp":
		if c.OTLPEndpoint == "" {
			return nil, nil, fmt.Errorf("%s に otlp を指定するときは %s が必要です", EnvAuditExport, EnvOTLPEndpoint)
		}
		ms, aerr := intEnv(get(EnvAuditExportIntervalMS), defaultAuditExportIntervalMS, auditExportIntervalMinMS, auditExportIntervalMaxMS, EnvAuditExportIntervalMS)
		if aerr != nil {
			return nil, nil, aerr
		}
		c.AuditExportInterval = time.Duration(ms) * time.Millisecond
	default:
		return nil, nil, fmt.Errorf("%s には otlp を指定してください", EnvAuditExport)
	}
	// OIDC SSO（管理画面のサインイン）。issuer が未設定なら SSO 無効で、既存の動作は変わらない。
	if c.OIDCIssuer = get(EnvOIDCIssuer); c.OIDCIssuer != "" {
		if err := sso.ValidateIssuer(c.OIDCIssuer); err != nil {
			return nil, nil, fmt.Errorf("%s が不正です: %w", EnvOIDCIssuer, err)
		}
		if c.OIDCClientID = get(EnvOIDCClientID); c.OIDCClientID == "" {
			return nil, nil, fmt.Errorf("%s を設定するときは %s が必要です", EnvOIDCIssuer, EnvOIDCClientID)
		}
		secret := get(EnvOIDCClientSecret)
		secretFile := get(EnvOIDCClientSecretFile)
		if secret != "" && secretFile != "" {
			return nil, nil, fmt.Errorf("%s と %s は、どちらか一方だけを設定してください", EnvOIDCClientSecret, EnvOIDCClientSecretFile)
		}
		if secretFile != "" {
			raw, rerr := os.ReadFile(secretFile)
			if rerr != nil {
				return nil, nil, fmt.Errorf("%s のファイルを読めません（パスはログに出しません）", EnvOIDCClientSecretFile)
			}
			secret = strings.TrimSpace(string(raw))
			if secret == "" {
				return nil, nil, fmt.Errorf("%s のファイルが空です", EnvOIDCClientSecretFile)
			}
		}
		c.OIDCClientSecret = secret
		// scope。既定は openid profile email。openid は必須（ID トークンを受け取るため）。
		if raw := get(EnvOIDCScopes); raw != "" {
			for _, s := range strings.Split(raw, ",") {
				if s = strings.TrimSpace(s); s != "" {
					c.OIDCScopes = append(c.OIDCScopes, s)
				}
			}
		} else {
			c.OIDCScopes = []string{"openid", "profile", "email"}
		}
		hasOpenID := false
		for _, s := range c.OIDCScopes {
			if s == "openid" {
				hasOpenID = true
			}
		}
		if !hasOpenID {
			return nil, nil, fmt.Errorf("%s には openid を含めてください", EnvOIDCScopes)
		}
		if c.OIDCRolesClaim = get(EnvOIDCRolesClaim); c.OIDCRolesClaim == "" {
			c.OIDCRolesClaim = "groups"
		}
		// ロールの値。3つとも空なら、誰もサインインできないため設定の誤りとする。
		if c.OIDCAdminRoles, err = splitKeys(EnvOIDCAdminRoles, get(EnvOIDCAdminRoles)); err != nil {
			return nil, nil, err
		}
		if c.OIDCApproverRoles, err = splitKeys(EnvOIDCApproverRoles, get(EnvOIDCApproverRoles)); err != nil {
			return nil, nil, err
		}
		if c.OIDCViewerRoles, err = splitKeys(EnvOIDCViewerRoles, get(EnvOIDCViewerRoles)); err != nil {
			return nil, nil, err
		}
		if len(c.OIDCAdminRoles)+len(c.OIDCApproverRoles)+len(c.OIDCViewerRoles) == 0 {
			return nil, nil, fmt.Errorf("%s / %s / %s のうち、少なくとも1つに値を設定してください", EnvOIDCAdminRoles, EnvOIDCApproverRoles, EnvOIDCViewerRoles)
		}
		// 同じ値を複数のロールに割り当てると、どちらになるか分からないため誤りとする。
		seen := map[string]string{}
		for _, pair := range []struct {
			name  string
			roles []string
		}{{EnvOIDCAdminRoles, c.OIDCAdminRoles}, {EnvOIDCApproverRoles, c.OIDCApproverRoles}, {EnvOIDCViewerRoles, c.OIDCViewerRoles}} {
			for _, v := range pair.roles {
				if prev, dup := seen[v]; dup {
					return nil, nil, fmt.Errorf("%s と %s に同じ値が設定されています", prev, pair.name)
				}
				seen[v] = pair.name
			}
		}
	}
	return c, warnings, nil
}

// splitHeaderPairs は、カンマ区切りの key=value のペアをヘッダの map にする。
// キーはヘッダ名として有効な文字だけ、値は改行などの制御文字を含まないことを確認する。
// 同じキーが2回現れたときは誤りとする。値そのものはエラーメッセージに出さない（認証情報を含みうるため）。
func splitHeaderPairs(name, raw string) (map[string]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	headers := make(map[string]string)
	for _, pair := range strings.Split(raw, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		key, value, ok := strings.Cut(pair, "=")
		if !ok {
			return nil, fmt.Errorf("%s は key=value をカンマで並べて指定してください", name)
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if !httpguts.ValidHeaderFieldName(key) {
			return nil, fmt.Errorf("%s のヘッダ名が不正です", name)
		}
		if !httpguts.ValidHeaderFieldValue(value) {
			return nil, fmt.Errorf("%s のヘッダの値に改行などの不正な文字があります", name)
		}
		// 同じヘッダ名（大文字小文字を区別しない）の重複は誤りとする。先に正規化してから重複を見る。
		key = http.CanonicalHeaderKey(key)
		if _, dup := headers[key]; dup {
			return nil, fmt.Errorf("%s に同じヘッダ名が2回あります", name)
		}
		headers[key] = value
	}
	return headers, nil
}

// splitKeys は、カンマ区切りのキーを読む。キーの中に空白や制御文字があってはいけない。
func splitKeys(name, raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var keys []string
	for _, k := range strings.Split(raw, ",") {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if strings.ContainsFunc(k, func(r rune) bool { return r <= 0x20 || r == 0x7f || r == ',' }) {
			return nil, fmt.Errorf("%s に、空白や制御文字を含むキーがあります", name)
		}
		keys = append(keys, k)
	}
	return keys, nil
}

func floatEnv(s string, def, lo, hi float64, name string) (float64, error) {
	if s == "" {
		return def, nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < lo || v > hi {
		return 0, fmt.Errorf("%s は %g 〜 %g の数値で指定してください", name, lo, hi)
	}
	return v, nil
}

func intEnv(s string, def, lo, hi int, name string) (int, error) {
	if s == "" {
		return def, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < lo || v > hi {
		return 0, fmt.Errorf("%s は %d 〜 %d の整数で指定してください", name, lo, hi)
	}
	return v, nil
}

// SemanticEnabled は、意味判定アドオン（業務ルールの判定用）を使うかどうか。
func (c *Config) SemanticEnabled() bool { return c.LLMURL != "" }

// GuardEnabled は、入力の安全性の判定用の推論サーバーを使うかどうか。
func (c *Config) GuardEnabled() bool { return c.GuardLLMURL != "" }
