package model

import (
	"regexp"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/GuangxiZheng/kekkai-ai/internal/notifytpl"
)

// Policy は、検証を終えたポリシー（guard_policy.yaml）の内容。
type Policy struct {
	ID   string
	Name string
	Hash string // ポリシーファイルのバイト列の SHA-256 の先頭12桁

	Fallback      Decision // 意味判定が失敗したときに適用する判定
	MaxInputChars int      // 意味判定に渡す文章の上限（文字数）
	MinConfidence float64  // 意味判定の確信度のしきい値

	ToolsEnabled bool
	UnknownTool  Action
	Tools        map[string]ToolConfig

	PIIEnabled bool
	Targets    map[string]TargetConfig
	// Defaults は、検出項目の既定のアクション。Targets に設定がない検出項目に使う。
	// 登録簿にある検出項目が入る。
	Defaults  map[string]Action
	ScopePre  []string // pre_llm で検査するフィールド
	ScopePost []string // post_llm で検査するフィールド

	InputSafety InputSafetyConfig
	CustomRules []CustomRule

	// Dictionary は、キーワードと正規表現で文章を検査する辞書ルール（決定的な検査。アドオン不要）。
	DictEnabled bool
	Dictionary  []DictRule

	TTLHours int
	Notify   NotifyConfig
}

// Version は、レスポンスの policy_version に載せる値を返す。
func (p *Policy) Version() string { return p.ID + "@" + p.Hash }

// ToolConfig は、ツール1つに対する構造検査の設定。
type ToolConfig struct {
	Type         string // send_email、approve_payment、execute_sql のいずれか。空なら種別ごとの検査を行わない
	Action       Action // 呼び出し単位のアクション
	AllowedRoles []string
	OnForbidden  Action

	RecipientFields []string // send_email
	AllowedDomains  []string
	OnExternal      Action

	AmountField string // approve_payment
	MaxAmount   *float64
	OnExceed    Action

	QueryField   string // execute_sql
	ReadonlyOnly bool
	OnViolation  Action
}

// TargetConfig は、検出項目1つに対する設定。
type TargetConfig struct {
	Action      Action
	Description string // 検出内容の上書き。空なら既定の文を使う
}

// InputSafetyConfig は、入力の安全性の判定の設定。
type InputSafetyConfig struct {
	Enabled         bool
	OnUnsafe        Action
	OnControversial Action
}

// CustomRule は、日本語で記述した業務ルール。
type CustomRule struct {
	ID          string
	Prompt      string
	Action      Action
	Description string
	Phase       []string
	Scope       []string
}

// DictRule は、キーワード（部分一致）と正規表現で文章を検査する辞書ルール。
// 意味判定（アドオンの推論）を使わない決定的な検査で、判定結果は常に同じになる。
type DictRule struct {
	ID string
	// Terms は、検索語（部分一致）。設定時に NFKC 正規化と小文字化を済ませた値が入る。
	// 文章側も小文字化してから比較するため、英語の大文字小文字の違いは吸収する。
	Terms []string
	// Patterns は、コンパイル済みの正規表現（Go の regexp = RE2。線形時間で、
	// 悪意のあるパターンでも解析時間が爆発しない）。大文字小文字は区別する。
	Patterns    []*regexp.Regexp
	Action      Action
	Description string // 該当したときの検出内容（ポリシーの reason）
	Phase       []string
	Scope       []string // 空なら phase に応じた既定（pre_llm は user_input、post_llm は llm_output.text）
}

// NotifyConfig は、承認待ちの通知の設定。
type NotifyConfig struct {
	Provider   string // none または slack
	WebhookURL string
	Template   NotifyTemplate
}

// NotifyTemplate は、Slack通知の文面。導入者がポリシーで書き換えられる。
// 指定のない部分（零値）は既定の文面を使う。
type NotifyTemplate struct {
	Title  notifytpl.Template   // 通知全体の見出し（plain_text）
	Fields []notifytpl.Template // 承認レコードごとの項目（2段組）
	Body   notifytpl.Template   // 承認レコードごとの本文（mrkdwn）
	Footer notifytpl.Template   // 通知全体の注記（mrkdwn）
	// Brand は、通知の末尾（context）に載せる提供元の名前。空なら載せない。
	Brand string
	// BrandURL は、Brand に張るリンク。空ならリンクなしの平文になる。
	BrandURL string
	// APIURL は、Kekkai-AI の API のベースURL（承認者が照会に使う）。空なら照会はパスだけで示す。
	APIURL string
	// Timezone は、{created_at}、{expires_at} の時刻を書くときのタイムゾーン。
	// nil なら既定（review.notify.timezone の既定値と同じ日本時間）。
	Timezone *time.Location
}

// SemanticEnabled は、意味ルールが1つでも有効かどうか。
func (p *Policy) SemanticEnabled() bool {
	if p.InputSafety.Enabled {
		return true
	}
	for _, r := range p.CustomRules {
		if r.Action != ActionAllow {
			return true
		}
	}
	return false
}

// HasTools は、構造検査の対象になるツールの定義があるかどうか。
func (p *Policy) HasTools() bool { return p.ToolsEnabled && len(p.Tools) > 0 }

// Target は、検出項目の設定を返す。ポリシーに設定がなければ既定のアクションを使う。
// 登録されていない検出項目のときは、第2戻り値が false。
func (p *Policy) Target(name string) (TargetConfig, bool) {
	if c, ok := p.Targets[name]; ok {
		return c, true
	}
	a, ok := p.Defaults[name]
	return TargetConfig{Action: a}, ok
}

// RoleAllowed は、実行者のロールが許可ロールに含まれるかどうか。
// allowed_roles が設定されていないときは、すべてのロールを許可する。
// ロールの比較は、正規化して小文字化したうえで行う。
func (c ToolConfig) RoleAllowed(roles []string) bool {
	if len(c.AllowedRoles) == 0 {
		return true
	}
	for _, r := range roles {
		for _, a := range c.AllowedRoles {
			if CanonicalRole(r) == a {
				return true
			}
		}
	}
	return false
}

// CanonicalRole は、ロール名を比較用の形に正規化する（NFKC 正規化、前後の空白の除去、小文字化）。
func CanonicalRole(s string) string {
	s = strings.TrimSpace(norm.NFKC.String(s))
	return strings.ToLower(s)
}
