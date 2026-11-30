// Package engine は、審査リクエストを判定するパイプラインと、拡張点の登録簿を提供する。
package engine

import (
	"fmt"
	"sort"

	"github.com/GuangxiZheng/kekkai-ai/internal/engine/model"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/pattern"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/semantic"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/structural"
)

// Registry は拡張点の登録簿。登録は起動時に一度だけ行い、あとは読み出し専用にする。
type Registry struct {
	detectors    map[string]pattern.Detector
	checks       map[string]structural.Check
	judges       map[string]semantic.Judge
	descriptions map[string]string
	defaults     map[string]model.Action
	placeholders map[string]string
	evidence     map[string]model.Evidence
}

// Pack はルールパック。内蔵ルールを目的ごとにまとめたもの。
type Pack interface {
	Name() string
	Register(r *Registry)
}

// DetectorMeta は、検出器の付随情報。
type DetectorMeta struct {
	// DefaultAction は、ポリシーに検出項目の設定がないときのアクション。
	DefaultAction model.Action
	// Placeholder は、要約の中で検出した範囲を置き換える文字列。
	Placeholder string
	// Evidence は、この検出器の検出結果の evidence に足す項目（検出器ごとの固有の情報）。
	// engine が足す共通の項目（field、count）と重複するキーは上書きしないこと。
	Evidence model.Evidence
}

// NewRegistry は空の登録簿を作る。
func NewRegistry() *Registry {
	return &Registry{
		detectors:    map[string]pattern.Detector{},
		checks:       map[string]structural.Check{},
		judges:       map[string]semantic.Judge{},
		descriptions: map[string]string{},
		defaults:     map[string]model.Action{},
		placeholders: map[string]string{},
		evidence:     map[string]model.Evidence{},
	}
}

// Add はルールパックを登録する。
func (r *Registry) Add(p Pack) { p.Register(r) }

// RegisterDetector は検出器を登録する。同じ名前がすでにあるときはパニックする。
func (r *Registry) RegisterDetector(d pattern.Detector, meta DetectorMeta) {
	name := d.Target()
	if _, dup := r.detectors[name]; dup {
		panic(fmt.Sprintf("kekkai: 検出器 %q が重複して登録されています", name))
	}
	if !meta.DefaultAction.Valid() {
		panic(fmt.Sprintf("kekkai: 検出器 %q の既定のアクションが定義にありません", name))
	}
	r.detectors[name] = d
	r.defaults[name] = meta.DefaultAction
	r.placeholders[name] = meta.Placeholder
	if len(meta.Evidence) > 0 {
		r.evidence[name] = meta.Evidence
	}
}

// RegisterCheck は検査の種類を登録する。同じ名前がすでにあるときはパニックする。
func (r *Registry) RegisterCheck(c structural.Check) {
	name := c.Type()
	if _, dup := r.checks[name]; dup {
		panic(fmt.Sprintf("kekkai: 検査の種類 %q が重複して登録されています", name))
	}
	r.checks[name] = c
}

// RegisterJudge は判定アダプタを登録する。同じ名前がすでにあるときはパニックする。
func (r *Registry) RegisterJudge(j semantic.Judge) {
	role := j.Role()
	if _, dup := r.judges[role]; dup {
		panic(fmt.Sprintf("kekkai: 判定アダプタ %q が重複して登録されています", role))
	}
	r.judges[role] = j
}

// SetDescription は、ルールIDに既定の検出内容を登録する。上書きはできない。
func (r *Registry) SetDescription(ruleID, text string) {
	if _, dup := r.descriptions[ruleID]; dup {
		panic(fmt.Sprintf("kekkai: ルールID %q の検出内容が重複して登録されています", ruleID))
	}
	r.descriptions[ruleID] = text
}

// Description は、ルールIDの既定の検出内容を返す。登録がなければ空文字列。
func (r *Registry) Description(ruleID string) string { return r.descriptions[ruleID] }

// Detector は登録済みの検出器を返す。
func (r *Registry) Detector(name string) (pattern.Detector, bool) {
	d, ok := r.detectors[name]
	return d, ok
}

// Placeholder は、検出項目の要約用のプレースホルダーを返す。
func (r *Registry) Placeholder(name string) string { return r.placeholders[name] }

// EvidenceFor は、検出器が evidence に足す項目（DetectorMeta.Evidence）。なければ nil。
func (r *Registry) EvidenceFor(name string) model.Evidence { return r.evidence[name] }

// Check は登録済みの検査の種類を返す。
func (r *Registry) Check(name string) (structural.Check, bool) {
	c, ok := r.checks[name]
	return c, ok
}

// Judge は登録済みの判定アダプタを返す。
func (r *Registry) Judge(role string) (semantic.Judge, bool) {
	j, ok := r.judges[role]
	return j, ok
}

// DetectorNames は登録済みの検出器の名前を並べ替えて返す。
func (r *Registry) DetectorNames() []string {
	keys := make([]string, 0, len(r.detectors))
	for k := range r.detectors {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// CheckNames は登録済みの検査の種類の名前を並べ替えて返す。
func (r *Registry) CheckNames() []string {
	keys := make([]string, 0, len(r.checks))
	for k := range r.checks {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// DefaultActions は、検出項目の既定のアクションの一覧を返す。
func (r *Registry) DefaultActions() map[string]model.Action {
	out := make(map[string]model.Action, len(r.defaults))
	for k, v := range r.defaults {
		out[k] = v
	}
	return out
}

// HasDetector は、検出項目が登録されているかどうか。
func (r *Registry) HasDetector(name string) bool {
	_, ok := r.detectors[name]
	return ok
}

// DetectAll は、登録済みの全検出器を正規化済みテキストに対して実行する。要約のマスクに使う。
// ポリシーの設定（アクションや scope）は見ない。
func (r *Registry) DetectAll(normalized string) map[string][]pattern.Match {
	out := map[string][]pattern.Match{}
	for _, name := range r.DetectorNames() {
		if m := r.detectors[name].Detect(normalized); len(m) > 0 {
			out[name] = m
		}
	}
	return out
}
