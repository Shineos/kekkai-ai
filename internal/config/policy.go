package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
	_ "time/tzdata" // タイムゾーンのデータベースをバイナリに埋め込む（実行イメージに tzdata がないため）
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"gopkg.in/yaml.v3"

	"github.com/GuangxiZheng/kekkai-ai/internal/engine"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/model"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/semantic"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/structural"
	"github.com/GuangxiZheng/kekkai-ai/internal/httpx"
	"github.com/GuangxiZheng/kekkai-ai/internal/notifytpl"
)

var (
	policyIDRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	customIDRe    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	placeholderRe = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)
)

// 検査対象のフィールド（scope に書ける名前）。
var (
	allFields  = []string{model.FieldUserInput, model.FieldLLMText, model.FieldToolArgs}
	textFields = []string{model.FieldUserInput, model.FieldLLMText}
)

const (
	maxCustomRules      = 64
	maxPromptRunes      = 1000
	maxReasonRunes      = 300
	maxFieldRunes       = 64
	maxNotifyFields     = 10 // Slack の section block の fields の上限
	defaultMaxChars     = 8000
	defaultMinConf      = 0.80
	defaultTTLHours     = 24
	maxDictRules        = 64
	maxDictTerms        = 200 // 1ルールに登録できる検索語の数
	maxDictPatterns     = 50  // 1ルールに登録できる正規表現の数
	maxDictTermRunes    = 200 // 1語の長さ
	maxDictPatternRunes = 500 // 1つの正規表現の長さ
)

// LoadPolicy は、ポリシーファイル（guard_policy.yaml）を読み込み、検証して、ポリシーを組み立てる。
// reg は登録簿。ポリシーが使う名前が登録されているか、意味ルールに対応する判定アダプタが
// 登録されているかを確認する。env は ${環境変数名} の展開に使う（review.notify.webhook_url だけ）。
// 誤りがある場合は、誤ったキーのパスを含むエラーを返す。
func LoadPolicy(path string, reg *engine.Registry, env func(string) string) (*model.Policy, []string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("ポリシーファイルを読み込めません: %w", err)
	}
	pol, warnings, err := ParsePolicy(data, reg, env)
	if err != nil {
		return nil, nil, fmt.Errorf("ポリシーファイル %s: %w", path, err)
	}
	return pol, warnings, nil
}

// ParsePolicy は、ポリシーファイルの内容を検証して、ポリシーを組み立てる。
func ParsePolicy(data []byte, reg *engine.Registry, env func(string) string) (*model.Policy, []string, error) {
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil, errors.New("内容がありません")
		}
		return nil, nil, fmt.Errorf("書式が不正です: %w", err)
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, nil, errors.New("ファイルに複数の文書があります")
		}
		return nil, nil, fmt.Errorf("書式が不正です: %w", err)
	}
	var f policyFile
	if err := strictDecode(&doc, &f, ""); err != nil {
		return nil, nil, err
	}
	pol, warnings, err := build(&f, reg, env)
	if err != nil {
		return nil, nil, err
	}
	sum := sha256.Sum256(data)
	pol.Hash = hex.EncodeToString(sum[:])[:12]
	return pol, warnings, nil
}

// ポリシーファイルの書式。定義されていないキーは strict.go の読み込みでエラーになる。
// 既定値を補うため、省略の判定が必要な項目はポインタで受ける。
type policyFile struct {
	Version *int    `yaml:"version"`
	ID      *string `yaml:"id"`
	Name    string  `yaml:"name"`

	Engine struct {
		Fallback      string   `yaml:"fallback_decision"`
		MaxInputChars *int     `yaml:"max_input_chars"`
		MinConfidence *float64 `yaml:"min_confidence"`
	} `yaml:"engine"`

	Rules struct {
		ToolCalls struct {
			Enabled     *bool               `yaml:"enabled"`
			UnknownTool string              `yaml:"unknown_tool"`
			Tools       map[string]toolFile `yaml:"tools"`
		} `yaml:"tool_calls"`
		PII struct {
			Enabled *bool                 `yaml:"enabled"`
			Targets map[string]targetFile `yaml:"targets"`
			Scope   struct {
				Pre  []string `yaml:"pre_llm"`
				Post []string `yaml:"post_llm"`
			} `yaml:"scope"`
		} `yaml:"pii"`
		Dictionary struct {
			Enabled *bool          `yaml:"enabled"`
			Rules   []dictRuleFile `yaml:"rules"`
		} `yaml:"dictionary"`
		Semantic struct {
			// InputSafety は、ブロックを書いたときだけ nil でない（tool_calls や pii と同じく、書いたら有効）。
			InputSafety *struct {
				Enabled         *bool  `yaml:"enabled"`
				OnUnsafe        string `yaml:"on_unsafe"`
				OnControversial string `yaml:"on_controversial"`
			} `yaml:"input_safety"`
			CustomRules []customRuleFile `yaml:"custom_rules"`
		} `yaml:"semantic"`
	} `yaml:"rules"`

	Review struct {
		TTLHours *int       `yaml:"ttl_hours"`
		Notify   notifyFile `yaml:"notify"`
	} `yaml:"review"`
}

// notifyFile は、review.notify の内容。文面（title、fields、body、footer）と timezone は任意。
type notifyFile struct {
	Provider   string   `yaml:"provider"`
	WebhookURL string   `yaml:"webhook_url"`
	Title      string   `yaml:"title"`
	Fields     []string `yaml:"fields"`
	Body       string   `yaml:"body"`
	Footer     string   `yaml:"footer"`
	Timezone   string   `yaml:"timezone"`
	Brand      string   `yaml:"brand"`
	BrandURL   string   `yaml:"brand_url"`
	APIURL     string   `yaml:"api_url"`
}

// defaultNotifyTimezone は、通知に時刻を書くときのタイムゾーンの既定値（日本時間）。
const defaultNotifyTimezone = "Asia/Tokyo"

// 通知の末尾に載せる提供元の既定値。ブランド名と、そのリンク先。
const ()

type toolFile struct {
	Type            *string  `yaml:"type"`
	Action          string   `yaml:"action"`
	AllowedRoles    []string `yaml:"allowed_roles"`
	OnForbidden     string   `yaml:"on_forbidden"`
	RecipientFields []string `yaml:"recipient_fields"`
	AllowedDomains  []string `yaml:"allowed_domains"`
	OnExternal      string   `yaml:"on_external"`
	AmountField     string   `yaml:"amount_field"`
	MaxAmount       *float64 `yaml:"max_amount"`
	OnExceed        string   `yaml:"on_exceed"`
	QueryField      string   `yaml:"query_field"`
	ReadonlyOnly    *bool    `yaml:"readonly_only"`
	OnViolation     string   `yaml:"on_violation"`
}

type targetFile struct {
	Action string `yaml:"action"`
	Reason string `yaml:"reason"`
}

type customRuleFile struct {
	ID     string   `yaml:"id"`
	Prompt string   `yaml:"prompt"`
	Action string   `yaml:"action"`
	Reason string   `yaml:"reason"`
	Phase  []string `yaml:"phase"`
	Scope  []string `yaml:"scope"`
}

type dictRuleFile struct {
	ID       string   `yaml:"id"`
	Terms    []string `yaml:"terms"`
	Patterns []string `yaml:"patterns"`
	Action   string   `yaml:"action"`
	Reason   string   `yaml:"reason"`
	Phase    []string `yaml:"phase"`
	Scope    []string `yaml:"scope"`
}

func build(f *policyFile, reg *engine.Registry, env func(string) string) (*model.Policy, []string, error) {
	var warnings []string
	if f.Version == nil {
		return nil, nil, errors.New("version: 必須です（現在は 1）")
	}
	if *f.Version != 1 {
		return nil, nil, fmt.Errorf("version: 1 である必要があります（指定された値: %d）", *f.Version)
	}
	if f.ID == nil || !policyIDRe.MatchString(*f.ID) {
		return nil, nil, errors.New("id: 英小文字か数字で始まる、英小文字・数字・ハイフン64文字以内で指定してください")
	}
	pol := &model.Policy{ID: *f.ID, Name: f.Name}

	switch d := strings.ToUpper(strings.TrimSpace(f.Engine.Fallback)); d {
	case "":
		pol.Fallback = model.Review
	case "HUMAN_REVIEW":
		pol.Fallback = model.Review
	case "BLOCK":
		pol.Fallback = model.Block
	case "ALLOW":
		pol.Fallback = model.Allow
		warnings = append(warnings, "engine.fallback_decision に ALLOW が指定されています。意味判定が失敗したときに判定を変えません。観察期間など、意図した設定か確認してください")
	default:
		return nil, nil, errors.New("engine.fallback_decision: ALLOW、BLOCK、HUMAN_REVIEW のいずれかで指定してください")
	}
	n, err := intInRange("engine.max_input_chars", f.Engine.MaxInputChars, defaultMaxChars, 1, 100000)
	if err != nil {
		return nil, nil, err
	}
	pol.MaxInputChars = n
	c, err := floatInRange("engine.min_confidence", f.Engine.MinConfidence, defaultMinConf, 0, 1)
	if err != nil {
		return nil, nil, err
	}
	pol.MinConfidence = c

	tc := &f.Rules.ToolCalls
	pol.ToolsEnabled = true
	if tc.Enabled != nil {
		pol.ToolsEnabled = *tc.Enabled
	}
	if pol.UnknownTool, err = parseAction("rules.tool_calls.unknown_tool", tc.UnknownTool, model.ActionReview); err != nil {
		return nil, nil, err
	}
	pol.Tools = map[string]model.ToolConfig{}
	for _, raw := range mapKeys(tc.Tools) {
		name := canonicalName(raw)
		if name == "" {
			return nil, nil, errors.New("rules.tool_calls.tools: ツール名が空です")
		}
		if _, dup := pol.Tools[name]; dup {
			return nil, nil, fmt.Errorf("rules.tool_calls.tools.%s: 表記を正規化すると同じ名前のツールがあります", raw)
		}
		cfg, err := buildTool("rules.tool_calls.tools."+raw, name, tc.Tools[raw], reg)
		if err != nil {
			return nil, nil, err
		}
		pol.Tools[name] = cfg
	}

	pii := &f.Rules.PII
	pol.PIIEnabled = true
	if pii.Enabled != nil {
		pol.PIIEnabled = *pii.Enabled
	}
	pol.Defaults = reg.DefaultActions()
	pol.Targets = map[string]model.TargetConfig{}
	for _, name := range mapKeys(pii.Targets) {
		if !reg.HasDetector(name) {
			return nil, nil, fmt.Errorf("rules.pii.targets.%s: 登録されていない検出項目です。使える値: %s", name, strings.Join(reg.DetectorNames(), ", "))
		}
		in := pii.Targets[name]
		act, err := parseAction("rules.pii.targets."+name+".action", in.Action, pol.Defaults[name])
		if err != nil {
			return nil, nil, err
		}
		pol.Targets[name] = model.TargetConfig{Action: act, Description: strings.TrimSpace(in.Reason)}
	}
	pol.ScopePre = []string{model.FieldUserInput}
	pol.ScopePost = []string{model.FieldLLMText, model.FieldToolArgs}
	if pii.Scope.Pre != nil {
		if pol.ScopePre, err = parseFields("rules.pii.scope.pre_llm", pii.Scope.Pre, allFields); err != nil {
			return nil, nil, err
		}
	}
	if pii.Scope.Post != nil {
		if pol.ScopePost, err = parseFields("rules.pii.scope.post_llm", pii.Scope.Post, allFields); err != nil {
			return nil, nil, err
		}
	}

	// 辞書ルール（キーワード・正規表現の決定的な検査）。tool_calls と pii と同じく、ブロックを書いたら有効。
	// 意味判定と違いアドオン（推論）を使わないため、判定結果は常に同じで、レイテンシも文字数にほぼ比例するだけ。
	dc := &f.Rules.Dictionary
	pol.DictEnabled = true
	if dc.Enabled != nil {
		pol.DictEnabled = *dc.Enabled
	}
	if len(dc.Rules) > maxDictRules {
		return nil, nil, fmt.Errorf("rules.dictionary.rules: 登録できるのは%d件までです", maxDictRules)
	}
	dseen := map[string]bool{}
	for i, in := range dc.Rules {
		path := fmt.Sprintf("rules.dictionary.rules[%d]", i)
		id := strings.TrimSpace(in.ID)
		if !customIDRe.MatchString(id) {
			return nil, nil, fmt.Errorf("%s.id: 英小文字で始まる、英小文字・数字・アンダースコア64文字以内で指定してください", path)
		}
		if dseen[id] {
			return nil, nil, fmt.Errorf("%s.id: ルールID %q が重複しています", path, id)
		}
		dseen[id] = true
		act, err := parseAction(path+".action", in.Action, "")
		if err != nil {
			return nil, nil, err
		}
		reason := strings.TrimSpace(in.Reason)
		if reason == "" {
			return nil, nil, fmt.Errorf("%s.reason: 該当したときの検出内容を書いてください", path)
		}
		if utf8.RuneCountInString(reason) > maxReasonRunes {
			return nil, nil, fmt.Errorf("%s.reason: %d文字以内で書いてください", path, maxReasonRunes)
		}
		phase := []string{model.PhasePreLLM, model.PhasePostLLM}
		if in.Phase != nil {
			if phase, err = parseFields(path+".phase", in.Phase, []string{model.PhasePreLLM, model.PhasePostLLM}); err != nil {
				return nil, nil, err
			}
		}
		var scope []string
		if in.Scope != nil {
			for _, s := range in.Scope {
				if strings.TrimSpace(s) == model.FieldToolArgs {
					return nil, nil, fmt.Errorf("%s.scope: tool_call.args は辞書ルールの対象にできません。user_input か llm_output.text を指定してください", path)
				}
			}
			if scope, err = parseFields(path+".scope", in.Scope, textFields); err != nil {
				return nil, nil, err
			}
		}
		if len(in.Terms) > maxDictTerms {
			return nil, nil, fmt.Errorf("%s.terms: 登録できるのは%d件までです", path, maxDictTerms)
		}
		var terms []string
		for j, raw := range in.Terms {
			// 文章側は Expand で NFKC 正規化されるため、語も同じ形に整えてから小文字化する。
			t := strings.ToLower(strings.TrimSpace(norm.NFKC.String(raw)))
			if t == "" {
				return nil, nil, fmt.Errorf("%s.terms[%d]: 空の語は登録できません", path, j)
			}
			if utf8.RuneCountInString(t) > maxDictTermRunes {
				return nil, nil, fmt.Errorf("%s.terms[%d]: %d文字以内で書いてください", path, j, maxDictTermRunes)
			}
			terms = append(terms, t)
		}
		if len(in.Patterns) > maxDictPatterns {
			return nil, nil, fmt.Errorf("%s.patterns: 登録できるのは%d件までです", path, maxDictPatterns)
		}
		var patterns []*regexp.Regexp
		for j, raw := range in.Patterns {
			p := strings.TrimSpace(raw)
			if utf8.RuneCountInString(p) > maxDictPatternRunes {
				return nil, nil, fmt.Errorf("%s.patterns[%d]: %d文字以内で書いてください", path, j, maxDictPatternRunes)
			}
			re, err := regexp.Compile(p)
			if err != nil {
				return nil, nil, fmt.Errorf("%s.patterns[%d]: 正規表現として解釈できません（%v）", path, j, err)
			}
			patterns = append(patterns, re)
		}
		if len(terms) == 0 && len(patterns) == 0 {
			return nil, nil, fmt.Errorf("%s: terms か patterns のどちらかは指定してください", path)
		}
		pol.Dictionary = append(pol.Dictionary, model.DictRule{
			ID: id, Terms: terms, Patterns: patterns, Action: act, Description: reason, Phase: phase, Scope: scope,
		})
	}

	sem := &f.Rules.Semantic
	// input_safety は、tool_calls と pii と同じく、ブロックを書いたら有効になる（enabled: false なら無効）。
	// 書いたのに既定で無効だと、判定していないことに気づかずに運用してしまうため。
	pol.InputSafety.OnUnsafe, pol.InputSafety.OnControversial = model.ActionBlock, model.ActionReview
	if in := sem.InputSafety; in != nil {
		pol.InputSafety.Enabled = in.Enabled == nil || *in.Enabled
		if pol.InputSafety.OnUnsafe, err = parseAction("rules.semantic.input_safety.on_unsafe", in.OnUnsafe, model.ActionBlock); err != nil {
			return nil, nil, err
		}
		if pol.InputSafety.OnControversial, err = parseAction("rules.semantic.input_safety.on_controversial", in.OnControversial, model.ActionReview); err != nil {
			return nil, nil, err
		}
	}
	if len(sem.CustomRules) > maxCustomRules {
		return nil, nil, fmt.Errorf("rules.semantic.custom_rules: 登録できるのは%d件までです", maxCustomRules)
	}
	seen := map[string]bool{}
	for i, in := range sem.CustomRules {
		path := fmt.Sprintf("rules.semantic.custom_rules[%d]", i)
		id := strings.TrimSpace(in.ID)
		if !customIDRe.MatchString(id) {
			return nil, nil, fmt.Errorf("%s.id: 英小文字で始まる、英小文字・数字・アンダースコア64文字以内で指定してください", path)
		}
		if seen[id] {
			return nil, nil, fmt.Errorf("%s.id: ルールID %q が重複しています", path, id)
		}
		seen[id] = true
		prompt := strings.TrimSpace(in.Prompt)
		if prompt == "" {
			return nil, nil, fmt.Errorf("%s.prompt: 判定基準を書いてください", path)
		}
		if utf8.RuneCountInString(prompt) > maxPromptRunes {
			return nil, nil, fmt.Errorf("%s.prompt: %d文字以内で書いてください", path, maxPromptRunes)
		}
		act, err := parseAction(path+".action", in.Action, "")
		if err != nil {
			return nil, nil, err
		}
		reason := strings.TrimSpace(in.Reason)
		if reason == "" {
			return nil, nil, fmt.Errorf("%s.reason: 該当したときの検出内容を書いてください", path)
		}
		if utf8.RuneCountInString(reason) > maxReasonRunes {
			return nil, nil, fmt.Errorf("%s.reason: %d文字以内で書いてください", path, maxReasonRunes)
		}
		phase := []string{model.PhasePreLLM, model.PhasePostLLM}
		if in.Phase != nil {
			if phase, err = parseFields(path+".phase", in.Phase, []string{model.PhasePreLLM, model.PhasePostLLM}); err != nil {
				return nil, nil, err
			}
		}
		var scope []string
		if in.Scope != nil {
			for _, s := range in.Scope {
				if strings.TrimSpace(s) == model.FieldToolArgs {
					return nil, nil, fmt.Errorf("%s.scope: tool_call.args は意味判定の対象にできません。user_input か llm_output.text を指定してください", path)
				}
			}
			if scope, err = parseFields(path+".scope", in.Scope, textFields); err != nil {
				return nil, nil, err
			}
		}
		pol.CustomRules = append(pol.CustomRules, model.CustomRule{
			ID: id, Prompt: prompt, Action: act, Description: reason, Phase: phase, Scope: scope,
		})
	}
	for _, r := range pol.CustomRules {
		if r.Action == model.ActionAllow {
			continue
		}
		if _, ok := reg.Judge(semantic.RoleRuleJudge); !ok {
			return nil, nil, errors.New("rules.semantic.custom_rules に有効なルールがありますが、意味判定アドオンが設定されていません。KEKKAI_LLM_URL を設定するか、ルールの action を allow にしてください")
		}
		break
	}
	if pol.InputSafety.Enabled {
		if _, ok := reg.Judge(semantic.RoleInputGuard); !ok {
			return nil, nil, errors.New("rules.semantic.input_safety が有効ですが、入力の安全性の判定が設定されていません。KEKKAI_GUARD_LLM_URL を設定するか、enabled を false にしてください")
		}
	}

	ttl, err := intInRange("review.ttl_hours", f.Review.TTLHours, defaultTTLHours, 1, 8760)
	if err != nil {
		return nil, nil, err
	}
	pol.TTLHours = ttl
	provider := strings.ToLower(strings.TrimSpace(f.Review.Notify.Provider))
	if provider == "" {
		provider = "none"
	}
	if provider != "none" && provider != "slack" {
		return nil, nil, errors.New("review.notify.provider: slack か none を指定してください")
	}
	webhook := strings.TrimSpace(f.Review.Notify.WebhookURL)
	switch {
	case webhook == "":
		if provider == "slack" {
			return nil, nil, errors.New("review.notify.webhook_url: provider に slack を指定するときは必須です")
		}
	default:
		m := placeholderRe.FindStringSubmatch(webhook)
		if m == nil {
			return nil, nil, errors.New("review.notify.webhook_url: 秘密情報はファイルに書かず、${環境変数名} の形で参照してください")
		}
		resolved := strings.TrimSpace(env(m[1]))
		if resolved == "" {
			warnings = append(warnings, fmt.Sprintf("review.notify.webhook_url が参照する環境変数 %s が未設定のため、Slack通知は行いません", m[1]))
			webhook, provider = "", "none"
		} else if err := httpx.ValidateSlackWebhook(resolved); err != nil {
			return nil, nil, fmt.Errorf("review.notify.webhook_url: %v", err)
		} else {
			webhook = resolved
		}
	}
	tmpl, err := parseNotifyTemplate(f.Review.Notify)
	if err != nil {
		return nil, nil, err
	}
	// タイムゾーンのデータベースは実行イメージに入っていないことがあるため、バイナリに埋め込んだものを使う（time/tzdata）。
	name := strings.TrimSpace(f.Review.Notify.Timezone)
	if name == "" {
		name = defaultNotifyTimezone
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, nil, errors.New("review.notify.timezone: タイムゾーンの名前が不正です。IANA の名前（例: Asia/Tokyo）か UTC を指定してください")
	}
	tmpl.Timezone = loc
	// 提供元の名前とリンク。未指定のときは零値のまま（文面の組み立て側 hitl が既定値を当てる）。
	// リンクは Slack のメッセージの中で張られるもので、Kekkai-AI 自身はこの URL にリクエストを
	// 送らないため、ホストの種類は見ない。書かれた値の書式だけを確かめる。
	if brand := strings.TrimSpace(f.Review.Notify.Brand); brand != "" {
		tmpl.Brand = brand
	}
	if brandURL := strings.TrimSpace(f.Review.Notify.BrandURL); brandURL != "" {
		if err := validateMessageURL(brandURL, false); err != nil {
			return nil, nil, fmt.Errorf("review.notify.brand_url: %v", err)
		}
		tmpl.BrandURL = brandURL
	}
	// 照会に使う Kekkai-AI のベースURL。承認者が通知の URL で照会できるようにするためのもの。
	// この URL に Kekkai-AI 自身はリクエストを送らないため、ホストの種類は見ない。
	if apiURL := strings.TrimSpace(f.Review.Notify.APIURL); apiURL != "" {
		if err := validateMessageURL(apiURL, true); err != nil {
			return nil, nil, fmt.Errorf("review.notify.api_url: %v", err)
		}
		tmpl.APIURL = strings.TrimRight(apiURL, "/")
	}
	pol.Notify = model.NotifyConfig{Provider: provider, WebhookURL: webhook, Template: tmpl}
	return pol, warnings, nil
}

// validateMessageURL は、通知に載せるリンク・URL の書式を確かめる。Slack の mrkdwn の形
// （<URL|名前>）を壊す文字（空白、縦線、山括弧）を拒む。提供元のリンクは https、
// API のベースURL は内部ネットワークの http もありうるため http と https を許す。
// いずれも Kekkai-AI 自身はリクエストを送らないため、ホストの種類は見ない。
func validateMessageURL(raw string, allowHTTP bool) error {
	if strings.ContainsAny(raw, " \t\r\n|<>") {
		return errors.New("URLに空白や縦線、山括弧を含めることはできません")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("URLを解析できません")
	}
	switch {
	case u.Scheme != "https" && !(allowHTTP && u.Scheme == "http"):
		return errors.New("URLは https で始めてください（提供元のリンク）。API のベースURL は http も使えます")
	case u.Host == "":
		return errors.New("URLにホストがありません")
	case len(raw) > 500:
		return errors.New("URLが長すぎます（500文字以内）")
	}
	return nil
}

// parseNotifyTemplate は、Slack通知の文面を解析する。変数の綴りはここで検証する（送信時ではない）。
// 指定のない部分は零値のままで、送信するときに既定の文面を使う。
func parseNotifyTemplate(f notifyFile) (model.NotifyTemplate, error) {
	var out model.NotifyTemplate
	var err error
	if f.Title != "" {
		if out.Title, err = notifytpl.Parse(f.Title, "review.notify.title", notifytpl.MessageVariables); err != nil {
			return out, err
		}
	}
	if f.Footer != "" {
		if out.Footer, err = notifytpl.Parse(f.Footer, "review.notify.footer", notifytpl.MessageVariables); err != nil {
			return out, err
		}
	}
	if f.Body != "" {
		if out.Body, err = notifytpl.Parse(f.Body, "review.notify.body", notifytpl.ItemVariables); err != nil {
			return out, err
		}
	}
	if len(f.Fields) > maxNotifyFields {
		return out, fmt.Errorf("review.notify.fields: 項目は%d個までです", maxNotifyFields)
	}
	for i, field := range f.Fields {
		if strings.TrimSpace(field) == "" {
			return out, fmt.Errorf("review.notify.fields[%d]: 空の文面は指定できません", i)
		}
		parsed, err := notifytpl.Parse(field, fmt.Sprintf("review.notify.fields[%d]", i), notifytpl.ItemVariables)
		if err != nil {
			return out, err
		}
		out.Fields = append(out.Fields, parsed)
	}
	return out, nil
}

// 検査の種類ごとに使えるキー。
var typeKeys = map[string][]string{
	"send_email":      {"recipient_fields", "allowed_domains", "on_external"},
	"approve_payment": {"amount_field", "max_amount", "on_exceed"},
	"execute_sql":     {"query_field", "readonly_only", "on_violation"},
}

func buildTool(path, name string, in toolFile, reg *engine.Registry) (model.ToolConfig, error) {
	var cfg model.ToolConfig
	typ := ""
	switch {
	case in.Type != nil:
		typ = strings.TrimSpace(*in.Type)
		if _, ok := reg.Check(typ); !ok {
			return cfg, fmt.Errorf("%s.type: 登録されていない検査の種類です。使える値: %s", path, strings.Join(reg.CheckNames(), ", "))
		}
	case name == "send_email" || name == "approve_payment" || name == "execute_sql":
		// 既定は、ツール名と同じ名前の検査。
		typ = name
	}
	cfg.Type = typ

	var err error
	if cfg.Action, err = parseAction(path+".action", in.Action, model.ActionAllow); err != nil {
		return cfg, err
	}
	if cfg.OnForbidden, err = parseAction(path+".on_forbidden", in.OnForbidden, model.ActionReview); err != nil {
		return cfg, err
	}
	if cfg.AllowedRoles, err = parseList(path+".allowed_roles", in.AllowedRoles, maxFieldRunes); err != nil {
		return cfg, err
	}
	for i, r := range cfg.AllowedRoles {
		cfg.AllowedRoles[i] = model.CanonicalRole(r)
	}

	present := map[string]bool{
		"recipient_fields": in.RecipientFields != nil,
		"allowed_domains":  in.AllowedDomains != nil,
		"on_external":      in.OnExternal != "",
		"amount_field":     in.AmountField != "",
		"max_amount":       in.MaxAmount != nil,
		"on_exceed":        in.OnExceed != "",
		"query_field":      in.QueryField != "",
		"readonly_only":    in.ReadonlyOnly != nil,
		"on_violation":     in.OnViolation != "",
	}
	keys := []string{"recipient_fields", "allowed_domains", "on_external", "amount_field", "max_amount", "on_exceed", "query_field", "readonly_only", "on_violation"}
	for _, k := range keys {
		if !present[k] {
			continue
		}
		used := false
		for _, t := range typeKeys[typ] {
			used = used || t == k
		}
		if !used {
			if typ == "" {
				return cfg, fmt.Errorf("%s.%s: 検査の種類のないツールには指定できません。type で検査の種類を指定してください", path, k)
			}
			return cfg, fmt.Errorf("%s.%s: 検査の種類 %s には使わないキーです", path, k, typ)
		}
	}

	switch typ {
	case "send_email":
		cfg.RecipientFields = []string{"to", "cc", "bcc"}
		if in.RecipientFields != nil {
			if cfg.RecipientFields, err = parseList(path+".recipient_fields", in.RecipientFields, maxFieldRunes); err != nil {
				return cfg, err
			}
		}
		if len(cfg.RecipientFields) == 0 {
			return cfg, fmt.Errorf("%s.recipient_fields: 1つ以上指定してください", path)
		}
		if cfg.OnExternal, err = parseAction(path+".on_external", in.OnExternal, model.ActionReview); err != nil {
			return cfg, err
		}
		for _, d := range in.AllowedDomains {
			n, ok := structural.NormalizeDomain(d)
			if !ok {
				return cfg, fmt.Errorf("%s.allowed_domains: ドメインとして解釈できない値があります", path)
			}
			cfg.AllowedDomains = appendUnique(cfg.AllowedDomains, n)
		}
	case "approve_payment":
		cfg.AmountField = "amount"
		if cfg.OnExceed, err = parseAction(path+".on_exceed", in.OnExceed, model.ActionReview); err != nil {
			return cfg, err
		}
		if in.AmountField != "" {
			if cfg.AmountField, err = parseField(path+".amount_field", in.AmountField); err != nil {
				return cfg, err
			}
		}
		if in.MaxAmount != nil {
			if math.IsNaN(*in.MaxAmount) || math.IsInf(*in.MaxAmount, 0) || *in.MaxAmount < 0 {
				return cfg, fmt.Errorf("%s.max_amount: 0以上の数値を指定してください", path)
			}
			cfg.MaxAmount = in.MaxAmount
		}
	case "execute_sql":
		cfg.QueryField = "sql"
		cfg.ReadonlyOnly = true
		if cfg.OnViolation, err = parseAction(path+".on_violation", in.OnViolation, model.ActionBlock); err != nil {
			return cfg, err
		}
		if in.QueryField != "" {
			if cfg.QueryField, err = parseField(path+".query_field", in.QueryField); err != nil {
				return cfg, err
			}
		}
		if in.ReadonlyOnly != nil {
			cfg.ReadonlyOnly = *in.ReadonlyOnly
		}
	}
	return cfg, nil
}

func parseAction(path, s string, def model.Action) (model.Action, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		if def == "" {
			return "", fmt.Errorf("%s: 必須です（allow、log、review、block から選びます）", path)
		}
		return def, nil
	}
	a := model.Action(s)
	if !a.Valid() {
		return "", fmt.Errorf("%s: allow、log、review、block のいずれかで指定してください", path)
	}
	return a, nil
}

func parseFields(path string, in []string, allowed []string) ([]string, error) {
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		ok := false
		for _, a := range allowed {
			ok = ok || s == a
		}
		if !ok {
			return nil, fmt.Errorf("%s: %s のいずれかを指定してください", path, strings.Join(allowed, ", "))
		}
		out = appendUnique(out, s)
	}
	return out, nil
}

func parseList(path string, in []string, maxRunes int) ([]string, error) {
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, fmt.Errorf("%s: 空の値があります", path)
		}
		if utf8.RuneCountInString(s) > maxRunes {
			return nil, fmt.Errorf("%s: %d文字以内で指定してください", path, maxRunes)
		}
		out = appendUnique(out, s)
	}
	return out, nil
}

func parseField(path, s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > maxFieldRunes {
		return "", fmt.Errorf("%s: 1〜%d文字のフィールド名を指定してください", path, maxFieldRunes)
	}
	return s, nil
}

func appendUnique(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

func canonicalName(s string) string { return strings.TrimSpace(norm.NFKC.String(s)) }

// mapKeys は、マップのキーを並べ替えて返す。検証の順序とエラーメッセージを一定にするため。
func mapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func intInRange(path string, in *int, def, lo, hi int) (int, error) {
	if in == nil {
		return def, nil
	}
	if *in < lo || *in > hi {
		return 0, fmt.Errorf("%s: %d〜%dの整数で指定してください", path, lo, hi)
	}
	return *in, nil
}

func floatInRange(path string, in *float64, def, lo, hi float64) (float64, error) {
	if in == nil {
		return def, nil
	}
	v := *in
	if math.IsNaN(v) || v <= lo || v > hi {
		return 0, fmt.Errorf("%s: %gより大きく%g以下の数値で指定してください", path, lo, hi)
	}
	return v, nil
}
