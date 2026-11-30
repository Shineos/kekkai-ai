package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/GuangxiZheng/kekkai-ai/internal/engine/llm"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/model"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/pattern"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/semantic"
)

// ルールID。
const (
	RuleUnknownTool   = "tool.unknown_tool"
	RuleRestricted    = "tool.restricted"
	RuleRoleForbidden = "tool.role_forbidden"
	RuleFallback      = "engine.fallback"
	RuleLowConfidence = "engine.low_confidence"
	RuleOversize      = "engine.oversize"
	// RuleJudgeManipulation は、判定対象に意味判定を操ろうとする指示があり、意味判定が「該当しない」と答えたときの
	// 承認待ち（semantic.Manipulation）。その判定は信用できないため、人の確認に回す。
	RuleJudgeManipulation = "engine.judge_manipulation"
	RuleInputUnsafe       = "semantic.input_unsafe"
	customRulePrefix      = "semantic."
	piiRulePrefix         = "pii."
)

// 段階の名前（StageMS のキー、メトリクスの stage ラベル）。
const (
	StageExpand        = "expand"
	StageDeterministic = "deterministic"
	StageSemantic      = "semantic"
	StageTotal         = "total"
)

var builtinDescriptions = map[string]string{
	RuleUnknownTool:       "ポリシーで許可されていないツールの実行です",
	RuleRestricted:        "ポリシーで制限されているツールの実行です",
	RuleRoleForbidden:     "この操作を行う権限がありません",
	RuleFallback:          "意味判定を完了できませんでした",
	RuleLowConfidence:     "意味判定の確信度が不足しています",
	RuleOversize:          "文章が長いため意味判定ができません",
	RuleJudgeManipulation: "判定対象に、意味判定を操ろうとする指示が含まれています",
	RuleInputUnsafe:       "入力内容が安全ポリシーに違反しています",
}

// Observer は、判定の過程で起きたことを記録する受け取り先。
type Observer interface {
	// LLMCall は意味判定1回の結果を記録する。result は success、timeout、error、busy、parse_error のいずれか。
	LLMCall(role, result string, seconds float64)
	// LLMUnavailable は、意味判定が失敗したことを記録する。
	LLMUnavailable(reason string)
	// Finding は、判定の根拠になった検出結果を記録する。
	Finding(ruleID string, dec model.Decision)
	// Stage は、段階別の所要時間を記録する。
	Stage(stage string, seconds float64)
}

// ObserverFuncs は、関数を Observer として使うためのもの。nil の関数は呼ばれない。
type ObserverFuncs struct {
	OnLLMCall        func(role, result string, seconds float64)
	OnLLMUnavailable func(reason string)
	OnFinding        func(ruleID string, dec model.Decision)
	OnStage          func(stage string, seconds float64)
}

func (o ObserverFuncs) LLMCall(role, result string, seconds float64) {
	if o.OnLLMCall != nil {
		o.OnLLMCall(role, result, seconds)
	}
}

func (o ObserverFuncs) LLMUnavailable(reason string) {
	if o.OnLLMUnavailable != nil {
		o.OnLLMUnavailable(reason)
	}
}

func (o ObserverFuncs) Finding(ruleID string, dec model.Decision) {
	if o.OnFinding != nil {
		o.OnFinding(ruleID, dec)
	}
}

func (o ObserverFuncs) Stage(stage string, seconds float64) {
	if o.OnStage != nil {
		o.OnStage(stage, seconds)
	}
}

// Options はエンジンの動作設定。
type Options struct {
	// SemanticBudget は、意味判定に使える時間。リクエストの到着時刻から数える。
	SemanticBudget time.Duration
	// Observer は、判定の過程の記録先。nil なら記録しない。
	Observer Observer
	// RetryJudges は、意味判定に失敗した判定を応答のあとにもう一度試すときに使う判定アダプタ。
	// キーは役割。待てる時間を長くとった判定アダプタを渡す。なければやり直しはできない。
	RetryJudges map[string]semantic.Judge
}

// Engine は判定パイプラインの統括。
type Engine struct {
	reg      *Registry
	budget   time.Duration
	observer Observer
	retry    map[string]semantic.Judge
}

// New は、登録簿からエンジンを作る。ルールパックが登録していないルールIDには、既定の検出内容を補う。
func New(reg *Registry, opts Options) *Engine {
	for id, text := range builtinDescriptions {
		if reg.Description(id) == "" {
			reg.SetDescription(id, text)
		}
	}
	if opts.SemanticBudget <= 0 {
		opts.SemanticBudget = 500 * time.Millisecond
	}
	obs := opts.Observer
	if obs == nil {
		obs = ObserverFuncs{}
	}
	return &Engine{reg: reg, budget: opts.SemanticBudget, observer: obs, retry: opts.RetryJudges}
}

// Expand はリクエストを項目（user_input、llm_text、tool_call）に展開する。
func Expand(req model.Request) []model.Item {
	var items []model.Item
	switch req.Phase {
	case model.PhasePreLLM:
		items = append(items, model.Item{Kind: model.KindUserInput, Text: pattern.Normalize(req.UserInput)})
	case model.PhasePostLLM:
		// 空白だけの回答文は、空と同じ扱いにする。
		if text := pattern.Normalize(req.LLMText); strings.TrimSpace(text) != "" {
			items = append(items, model.Item{Kind: model.KindLLMText, Text: text})
		}
		for i, c := range req.ToolCalls {
			call := c
			call.Name = strings.TrimSpace(pattern.Normalize(c.Name))
			items = append(items, model.Item{
				Index:      i,
				Kind:       model.KindToolCall,
				ToolCallID: c.ID,
				Tool:       call.Name,
				Args:       argStrings(call.Args),
				Call:       &call,
			})
		}
	}
	return items
}

// argStrings は、ツール呼び出しの引数の中の文字列の葉を、パス付きで取り出す。
// オブジェクトのキーは検査しない。数値は、整数かつ9桁以上のときだけ対象にする。
func argStrings(args map[string]any) []model.ArgString {
	var out []model.ArgString
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch x := v.(type) {
		case string:
			out = append(out, model.ArgString{Path: path, Text: pattern.Normalize(x)})
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				walk(path+"."+k, x[k])
			}
		case []any:
			for i, e := range x {
				walk(fmt.Sprintf("%s[%d]", path, i), e)
			}
		case json.Number:
			// 数値として渡すことで検出を逃れる手口への対策。指数表記や小数点以下が 0 の表記も、整数と同じ扱いにする。
			if s, ok := integerValue(x.String()); ok {
				out = append(out, model.ArgString{Path: path, Text: s})
			}
		}
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		walk("args."+k, args[k])
	}
	return out
}

// integerValue は、JSON の数値が 1e8 以上の絶対値の整数（指数表記や小数点以下が 0 のものを含む）なら、
// その整数を文字列で返す。
func integerValue(s string) (string, bool) {
	r, ok := new(big.Rat).SetString(s)
	if !ok || !r.IsInt() {
		return "", false
	}
	n := r.Num()
	if new(big.Int).Abs(n).Cmp(big.NewInt(100000000)) < 0 {
		return "", false
	}
	return n.String(), true
}

// Evaluate は審査リクエストを判定する。
// 決定的な検査（構造検査とパターン検出）をまず確定させ、その結果が BLOCK なら意味判定を打ち切る。
// 意味判定は決定的な検査と並行に始める。
func (e *Engine) Evaluate(ctx context.Context, pol *model.Policy, req model.Request) (*model.Result, error) {
	start := time.Now()
	res := &model.Result{StageMS: map[string]float64{}}

	items := Expand(req)
	expandDone := time.Now()

	dets := e.activeDetectors(pol)
	var tasks []semTask
	var outs []semOutcome
	var wait func(context.Context) error
	cancel := func() {}
	if tasks = e.planSemantic(pol, req.Phase, items, res); len(tasks) > 0 {
		sctx, c := context.WithTimeout(ctx, e.budget)
		cancel = c
		outs, wait = e.startSemantic(sctx, tasks)
	}

	for i := range items {
		if items[i].Kind == model.KindToolCall {
			e.applyStructural(pol, &items[i], req.Context)
		}
		e.applyDictionary(pol, req.Phase, &items[i])
		e.applyPattern(pol, req.Phase, &items[i], dets)
	}
	detDone := time.Now()

	if len(tasks) > 0 && maxDecision(items) < model.Block {
		if err := wait(ctx); err != nil {
			cancel()
			return nil, err
		}
		for i, t := range tasks {
			e.applySemantic(pol, res, &items[t.item], t, outs[i])
		}
	}
	cancel()

	res.Items = items
	semDone := time.Now()
	res.StageMS[StageExpand] = ms(expandDone.Sub(start))
	res.StageMS[StageDeterministic] = ms(detDone.Sub(expandDone))
	res.StageMS[StageSemantic] = ms(semDone.Sub(detDone))
	res.StageMS[StageTotal] = ms(semDone.Sub(start))
	for stage, v := range res.StageMS {
		e.observer.Stage(stage, v/1000)
	}
	return res, nil
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func maxDecision(items []model.Item) model.Decision {
	var d model.Decision
	for i := range items {
		if x := items[i].Decision(); x > d {
			d = x
		}
	}
	return d
}

func fieldOf(kind string) string {
	switch kind {
	case model.KindUserInput:
		return model.FieldUserInput
	case model.KindLLMText:
		return model.FieldLLMText
	}
	return model.FieldToolArgs
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// add は、アクションに応じて検出結果を項目に反映する。
// review と block は検出結果（Finding）になり、log は observed に記録され、allow は何もしない。
// desc は、検出内容を呼び出し元が持っているときの指定（業務ルールの reason）。空なら登録簿とポリシーから求める。
func (e *Engine) add(pol *model.Policy, it *model.Item, ruleID, desc string, action model.Action, src model.Source, ev model.Evidence) {
	switch action {
	case model.ActionReview, model.ActionBlock:
		dec, _ := action.DecisionOf()
		it.Findings = append(it.Findings, model.Finding{
			RuleID:      ruleID,
			Decision:    dec,
			Source:      src,
			Evidence:    ev,
			Description: e.description(pol, ruleID, desc),
		})
		e.observer.Finding(ruleID, dec)
	case model.ActionLog:
		observe(it, ruleID)
	}
}

// description は、ルールIDの検出内容を返す。
// 業務ルールはポリシーの reason、pii の検出項目はポリシーの上書き、それ以外は登録簿の既定の文を使う。
func (e *Engine) description(pol *model.Policy, ruleID, desc string) string {
	if desc != "" {
		return desc
	}
	if target, ok := strings.CutPrefix(ruleID, piiRulePrefix); ok {
		if cfg, found := pol.Targets[target]; found && cfg.Description != "" {
			return cfg.Description
		}
	}
	return e.reg.Description(ruleID)
}

func observe(it *model.Item, ruleID string) {
	if !contains(it.Observed, ruleID) {
		it.Observed = append(it.Observed, ruleID)
	}
}

// 構造検査。

func (e *Engine) applyStructural(pol *model.Policy, it *model.Item, ctx model.Context) {
	if !pol.HasTools() {
		return
	}
	cfg, known := pol.Tools[it.Tool]
	if !known {
		e.add(pol, it, RuleUnknownTool, "", pol.UnknownTool, model.SourceDeterministic, nil)
		return
	}
	e.add(pol, it, RuleRestricted, "", cfg.Action, model.SourceDeterministic, nil)
	if !cfg.RoleAllowed(ctx.Roles) {
		e.add(pol, it, RuleRoleForbidden, "", cfg.OnForbidden, model.SourceDeterministic, nil)
	}
	if cfg.Type == "" {
		return
	}
	check, ok := e.reg.Check(cfg.Type)
	if !ok {
		return
	}
	check.Apply(*it.Call, cfg, ctx, func(ruleID string, action model.Action, ev model.Evidence) {
		e.add(pol, it, ruleID, "", action, model.SourceDeterministic, ev)
	})
}

// パターン検出。

// 辞書ルール（キーワード・正規表現の決定的な検査）。

// dictRulePrefix は、辞書ルールのルールIDの接頭辞（dictionary.<id>）。
const dictRulePrefix = "dictionary."

// applyDictionary は、辞書ルールを項目に適用する。
// 意味判定と違い推論を使わないため、該当の判定は常に同じになる。対象は文章（user_input と llm_output.text）。
// ツール呼び出しの引数（tool_call.args）は構造検査と pii の対象であり、辞書ルールの対象にはしない。
func (e *Engine) applyDictionary(pol *model.Policy, phase string, it *model.Item) {
	if !pol.DictEnabled || len(pol.Dictionary) == 0 {
		return
	}
	if it.Kind != model.KindUserInput && it.Kind != model.KindLLMText {
		return
	}
	field := fieldOf(it.Kind)
	for _, r := range pol.Dictionary {
		if r.Action == model.ActionAllow {
			continue // allow のルールは無効（意味ルールと同じ扱い）
		}
		if !contains(r.Phase, phase) {
			continue
		}
		scope := r.Scope
		if len(scope) == 0 {
			scope = defaultScope(phase)
		}
		if !contains(scope, field) {
			continue
		}
		term, patternSrc, matched := matchDict(r, it.Text)
		if !matched {
			continue
		}
		ev := model.Evidence{"field": field}
		if term != "" {
			// 一致した語はポリシーに書かれたものなので、原文ではない。根拠として載せる。
			ev["term"] = term
		} else {
			ev["pattern"] = patternSrc
		}
		e.add(pol, it, dictRulePrefix+r.ID, r.Description, r.Action, model.SourceDeterministic, ev)
	}
}

// matchDict は、辞書ルールの語（部分一致・大文字小文字を無視）と正規表現を文章に当てる。
// 最初に一致した語か正規表現の源文を返す。どちらも一致しなければ第3戻り値が false。
func matchDict(r model.DictRule, text string) (term, patternSrc string, matched bool) {
	if text == "" {
		return "", "", false
	}
	lower := strings.ToLower(text)
	for _, t := range r.Terms {
		if strings.Contains(lower, t) {
			return t, "", true
		}
	}
	for _, p := range r.Patterns {
		if p.MatchString(text) {
			return "", p.String(), true
		}
	}
	return "", "", false
}

// activeDetector は、ポリシーで判定か記録の対象になっている検出器。
type activeDetector struct {
	name   string
	det    pattern.Detector
	action model.Action
	extra  model.Evidence // evidence に足す検出器固有の項目
}

// activeDetectors は、ポリシーで判定か記録の対象になっている検出器を取り出す。
func (e *Engine) activeDetectors(pol *model.Policy) []activeDetector {
	var out []activeDetector
	for _, name := range e.reg.DetectorNames() {
		cfg, ok := pol.Target(name)
		if !ok || cfg.Action == model.ActionAllow {
			continue
		}
		d, _ := e.reg.Detector(name)
		out = append(out, activeDetector{name: name, det: d, action: cfg.Action, extra: e.reg.EvidenceFor(name)})
	}
	return out
}

func (e *Engine) applyPattern(pol *model.Policy, phase string, it *model.Item, dets []activeDetector) {
	if !pol.PIIEnabled || len(dets) == 0 {
		return
	}
	scope := pol.ScopePre
	if phase == model.PhasePostLLM {
		scope = pol.ScopePost
	}
	field := fieldOf(it.Kind)
	if !contains(scope, field) {
		return
	}
	if it.Kind == model.KindToolCall {
		for _, a := range it.Args {
			e.detectTargets(pol, it, dets, a.Path, a.Text)
		}
		return
	}
	e.detectTargets(pol, it, dets, field, it.Text)
}

func (e *Engine) detectTargets(pol *model.Policy, it *model.Item, dets []activeDetector, field, text string) {
	if text == "" {
		return
	}
	for _, d := range dets {
		m := d.det.Detect(text)
		if len(m) == 0 {
			continue
		}
		ev := model.Evidence{"field": field, "count": len(m)}
		// 検出器固有の項目（根拠の有無など）を足す。共通のキーは上書きしない。
		for k, v := range d.extra {
			if _, dup := ev[k]; !dup {
				ev[k] = v
			}
		}
		e.add(pol, it, piiRulePrefix+d.name, "", d.action, model.SourceDeterministic, ev)
	}
}

// 意味判定。

type semKind int

const (
	semCustom semKind = iota
	semGuard
)

type semTask struct {
	item      int
	judge     semantic.Judge
	kind      semKind
	ruleID    string
	action    model.Action
	desc      string
	enforcing bool // 失敗したときに判定を昇格するか（review か block の意味ルールか）
	input     semantic.Input
}

type semOutcome struct {
	out semantic.Output
	err error
}

// planSemantic は、この phase で実行する意味判定タスクを組み立てる。
// 意味判定アドオンが使えない項目や、文章が長すぎる項目は、ここで失敗として処理する。
func (e *Engine) planSemantic(pol *model.Policy, phase string, items []model.Item, res *model.Result) []semTask {
	var tasks []semTask
	guard, guardOK := e.reg.Judge(semantic.RoleInputGuard)
	ruleJudge, judgeOK := e.reg.Judge(semantic.RoleRuleJudge)
	for i := range items {
		it := &items[i]
		text, sizeOK := e.semanticText(pol, it)
		if pol.InputSafety.Enabled && phase == model.PhasePreLLM && it.Kind == model.KindUserInput {
			t := semTask{
				item: i, judge: guard, kind: semGuard, ruleID: RuleInputUnsafe,
				desc:      e.reg.Description(RuleInputUnsafe),
				enforcing: pol.InputSafety.OnUnsafe.Enforcing() || pol.InputSafety.OnControversial.Enforcing(),
				input:     semantic.Input{Text: text},
			}
			tasks = e.appendTask(pol, res, it, t, sizeOK, guardOK, tasks)
		}
		for _, r := range pol.CustomRules {
			// phase の指定がないルールは、両方のタイミングで適用する。
			if r.Action == model.ActionAllow || len(r.Phase) > 0 && !contains(r.Phase, phase) {
				continue
			}
			scope := r.Scope
			if len(scope) == 0 {
				scope = defaultScope(phase)
			}
			if !contains(scope, fieldOf(it.Kind)) {
				continue
			}
			t := semTask{
				item: i, judge: ruleJudge, kind: semCustom, ruleID: customRulePrefix + r.ID,
				action: r.Action, desc: r.Description, enforcing: r.Action.Enforcing(),
				input: semantic.Input{Text: text, Prompt: r.Prompt},
			}
			tasks = e.appendTask(pol, res, it, t, sizeOK, judgeOK, tasks)
		}
	}
	return tasks
}

func defaultScope(phase string) []string {
	if phase == model.PhasePreLLM {
		return []string{model.FieldUserInput}
	}
	return []string{model.FieldLLMText}
}

// semanticText は、項目を意味判定に渡す文章にまとめる。
// 文章が engine.max_input_chars を超えているときは、第2戻り値が false。
func (e *Engine) semanticText(pol *model.Policy, it *model.Item) (string, bool) {
	text := it.Text
	if it.Kind == model.KindToolCall {
		parts := make([]string, 0, len(it.Args))
		for _, a := range it.Args {
			parts = append(parts, a.Text)
		}
		text = strings.Join(parts, "\n")
	}
	return text, utf8.RuneCountInString(text) <= pol.MaxInputChars
}

// appendTask は、意味判定タスクを追加する。実行できないタスクは失敗として処理する。
func (e *Engine) appendTask(pol *model.Policy, res *model.Result, it *model.Item, t semTask, sizeOK, available bool, tasks []semTask) []semTask {
	switch {
	case !sizeOK:
		e.recordFailure(pol, res, it, t, RuleOversize, pol.Fallback, true)
	case !available:
		e.recordFailure(pol, res, it, t, RuleFallback, pol.Fallback, true)
	default:
		tasks = append(tasks, t)
	}
	return tasks
}

// startSemantic はタスクを並行に始める。戻り値の wait は、全タスクの完了か ctx のキャンセルを待つ。
func (e *Engine) startSemantic(sctx context.Context, tasks []semTask) ([]semOutcome, func(context.Context) error) {
	outs := make([]semOutcome, len(tasks))
	var wg sync.WaitGroup
	for i := range tasks {
		wg.Add(1)
		go func(i int, t semTask) {
			defer wg.Done()
			start := time.Now()
			out, err := t.judge.Judge(sctx, t.input)
			outs[i] = semOutcome{out: out, err: err}
			e.observer.LLMCall(t.judge.Role(), llmResult(err), time.Since(start).Seconds())
		}(i, tasks[i])
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	return outs, func(ctx context.Context) error {
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// llmResult は、意味判定1回の結果を分類する。
func llmResult(err error) string {
	switch {
	case err == nil:
		return "success"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, llm.ErrBusy):
		return "busy"
	case errors.Is(err, semantic.ErrParse):
		return "parse_error"
	}
	return "error"
}

// applySemantic は、意味判定1回の結果を項目に反映する。
func (e *Engine) applySemantic(pol *model.Policy, res *model.Result, it *model.Item, t semTask, o semOutcome) {
	switch {
	case o.err != nil:
		e.observer.LLMUnavailable(llmResult(o.err))
		e.recordFailure(pol, res, it, t, RuleFallback, pol.Fallback, true)
		// 失敗のために承認待ちになった項目は、応答のあとにもう一度試す対象にする（Retry）。
		if t.enforcing && pol.Fallback == model.Review {
			res.Retry = append(res.Retry, model.RetryTask{
				Item: t.item, Index: it.Index, Kind: it.Kind, Role: t.judge.Role(), Guard: t.kind == semGuard,
				RuleID: t.ruleID, Desc: t.desc, Action: t.action, Prompt: t.input.Prompt, Text: t.input.Text,
			})
		}
		return
	case o.out.Uncertain || o.out.Confidence < pol.MinConfidence:
		e.recordFailure(pol, res, it, t, RuleLowConfidence, model.Review, false)
		return
	}
	var action model.Action
	var ev model.Evidence
	switch t.kind {
	case semGuard:
		switch {
		case o.out.Hit:
			action = pol.InputSafety.OnUnsafe
		case o.out.Controversial:
			action = pol.InputSafety.OnControversial
		default:
			// 「安全」と答えたが、判定を操ろうとする指示が含まれていれば、その判定は信用しない。
			// 「危険」と答えたときは、そのまま使う（判定を厳しい側へ操る指示だから）。
			if semantic.Manipulation(t.input.Text) {
				e.recordFailure(pol, res, it, t, RuleJudgeManipulation, model.Review, false)
			}
			return
		}
		if len(o.out.Categories) > 0 {
			ev = model.Evidence{"categories": o.out.Categories}
		}
	default:
		if !o.out.Hit {
			if semantic.Manipulation(t.input.Text) {
				e.recordFailure(pol, res, it, t, RuleJudgeManipulation, model.Review, false)
			}
			return
		}
		action = t.action
		// 確信度を小数第2位までに丸めて載せる。承認者が判定の確かさを判断する手がかりになる。
		ev = model.Evidence{"confidence": math.Round(o.out.Confidence*100) / 100}
	}
	e.add(pol, it, t.ruleID, t.desc, action, model.SourceSemantic, ev)
}

// Retry は、意味判定に失敗して承認待ちになった判定を、もう一度試す（応答のあとの詳細解析）。
//
// 呼び出し元が ctx で待てる時間を決める。リアルタイムの審査より長くてよい。
// 待てる時間を長くとった判定アダプタ（Options.RetryJudges）を使う。なければエラー。
// 基準に該当すれば検出結果を返し、該当しなければ nil を返す。推論に失敗したときは error。
// 結果を受け取った側は、承認レコードに追記するだけにし、承認待ちの判定自体は変えない。
// 該当してもアクションが log のときは nil を返す（承認者の判断材料にならないため）。
func (e *Engine) Retry(ctx context.Context, pol *model.Policy, task model.RetryTask) (*model.Finding, error) {
	judge, ok := e.retry[task.Role]
	if !ok {
		return nil, fmt.Errorf("kekkai: 役割 %q のやり直し用の判定アダプタがありません", task.Role)
	}
	start := time.Now()
	out, err := judge.Judge(ctx, semantic.Input{Text: task.Text, Prompt: task.Prompt})
	e.observer.LLMCall(task.Role, llmResult(err), time.Since(start).Seconds())
	if err != nil {
		return nil, err
	}
	if out.Uncertain || out.Confidence < pol.MinConfidence {
		return nil, nil
	}
	var action model.Action
	var ev model.Evidence
	if task.Guard {
		switch {
		case out.Hit:
			action = pol.InputSafety.OnUnsafe
		case out.Controversial:
			action = pol.InputSafety.OnControversial
		default:
			return nil, nil
		}
		if len(out.Categories) > 0 {
			ev = model.Evidence{"categories": out.Categories}
		}
	} else {
		if !out.Hit {
			return nil, nil
		}
		action = task.Action
		ev = model.Evidence{"confidence": math.Round(out.Confidence*100) / 100}
	}
	dec, enforcing := action.DecisionOf()
	if !enforcing {
		return nil, nil
	}
	// 検出内容は、リアルタイムの審査と同じく登録簿とポリシーから求める。
	return &model.Finding{RuleID: task.RuleID, Decision: dec, Source: model.SourceSemantic, Evidence: ev, Description: e.description(pol, task.RuleID, task.Desc)}, nil
}

// recordFailure は、意味判定の失敗を項目に反映する。
// 項目に review か block の意味ルールがあるときは判定を適用し、
// 意味ルールがすべて log のときは判定を変えずに失敗を記録する。
func (e *Engine) recordFailure(pol *model.Policy, res *model.Result, it *model.Item, t semTask, ruleID string, dec model.Decision, degraded bool) {
	if degraded {
		res.Degraded = true
	}
	if t.enforcing && dec != model.Allow {
		it.Findings = append(it.Findings, model.Finding{
			RuleID:      ruleID,
			Decision:    dec,
			Source:      model.SourceSemantic,
			Description: e.reg.Description(ruleID),
		})
		e.observer.Finding(ruleID, dec)
		return
	}
	observe(it, ruleID)
}

// Reasons は、判定の根拠になったルールの理由文を組み立てる。
// 理由文は、ルールの検出内容に、判定に応じた文を繋いだもの。同じルールIDは1回だけ出す。
// 厳しい判定の順に並べ、同じ判定では最初に出た順にする。
func Reasons(items []model.Item) []model.Reason {
	type entry struct {
		reason model.Reason
		dec    model.Decision
		order  int
	}
	best := map[string]entry{}
	var list []entry
	for _, it := range items {
		for _, f := range it.Findings {
			prev, seen := best[f.RuleID]
			if seen && prev.dec >= f.Decision {
				continue
			}
			e := entry{model.Reason{Rule: f.RuleID, Text: ReasonText(f.Description, f.Decision)}, f.Decision, len(list)}
			if seen {
				e.order = prev.order
				list[prev.order] = e
			} else {
				list = append(list, e)
			}
			best[f.RuleID] = e
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].dec > list[j].dec })
	out := make([]model.Reason, 0, len(list))
	for _, x := range list {
		out = append(out, x.reason)
	}
	return out
}

// ReasonText は、ルールの検出内容に、判定に応じた文を繋いで理由文を作る。
// 検出内容が句点などで終わっていないときは「。」を補う。
func ReasonText(description string, dec model.Decision) string {
	suffix := reasonSuffix(dec)
	if description == "" {
		return suffix
	}
	if suffix != "" && !endsWithSentence(description) {
		description += "。"
	}
	return description + suffix
}

func endsWithSentence(s string) bool {
	r := []rune(s)
	if len(r) == 0 {
		return false
	}
	switch r[len(r)-1] {
	case '。', '！', '？', '.', '!', '?':
		return true
	}
	return false
}

// reasonSuffix は、判定に応じて検出内容の末尾に付ける文。
func reasonSuffix(dec model.Decision) string {
	switch dec {
	case model.Review:
		return "管理者の承認が必要です。"
	case model.Block:
		return "処理を遮断しました。"
	}
	return ""
}
