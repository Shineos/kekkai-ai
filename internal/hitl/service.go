// Package hitl は、承認フロー（Human-in-the-Loop）を担う。
// 承認レコードの作成と状態遷移、有効期限の管理、Slack通知を提供する。
// 承認レコードには、審査対象の原文を保存しない。保存するのは検出した個人情報をマスクした要約だけ。
package hitl

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/GuangxiZheng/kekkai-ai/internal/audit"
	"github.com/GuangxiZheng/kekkai-ai/internal/callback"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/model"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/pattern"
	"github.com/GuangxiZheng/kekkai-ai/internal/ids"
	"github.com/GuangxiZheng/kekkai-ai/internal/store"
)

// Metrics は、承認フローが記録するメトリクス。
type Metrics interface {
	ReviewInc(status string)
	NotifyInc(result string)
	SetPending(n int)
}

// DecisionSink は、承認・却下・取り消しが確定したときに呼ぶ先（承認結果のコールバック）。
// 空でもよい（コールバックしない構成）。
type DecisionSink func(callback.Event)

// Service は、承認レコードを扱う手続き。
type Service struct {
	st           *store.Store
	reg          *engine.Registry
	log          *slog.Logger
	m            Metrics
	decisionSink DecisionSink
}

// NewService は、承認フローの手続きを作る。
func NewService(st *store.Store, reg *engine.Registry, log *slog.Logger, m Metrics) *Service {
	return &Service{st: st, reg: reg, log: log, m: m}
}

// SetDecisionSink は、承認・却下・取り消しの確定時に呼ぶ先を設定する（承認結果のコールバック）。
// nil または未設定のときは呼ばない。
func (s *Service) SetDecisionSink(sink DecisionSink) { s.decisionSink = sink }

// Create は、承認レコードを1件作るときの材料。
type Create struct {
	EvaluationID  string
	PolicyVersion string
	Phase         string
	RequestHash   string
	ContextJSON   string // 検証済みの実行者の情報
	Reasons       []model.Reason
	Items         []model.Item
	Policy        *model.Policy
	Now           time.Time
	Notify        bool          // Slack通知の送信待ちに入れるか
	NotifyAfter   time.Duration // 通知の送信を始めるまでの待ち時間（Now から数える）
}

// reviewCreated は、review.created の監査イベントの内容。
type reviewCreated struct {
	ReviewID     string `json:"review_id"`
	EvaluationID string `json:"evaluation_id"`
	ExpiresAt    string `json:"expires_at"`
}

// reviewDecided は、review.decided の監査イベントの内容。キーの指紋を併記する。
type reviewDecided struct {
	ReviewID  string `json:"review_id"`
	Status    string `json:"status"`
	DecidedBy string `json:"decided_by"`
	KeyFP     string `json:"decided_key_fp"`
	Label     string `json:"approver_label,omitempty"` // 承認用キーのラベル（設定があれば）
}

// Prepared は、保存する前の承認レコード。
type Prepared struct {
	Review *store.Review
	Items  []store.ReviewItem
	Event  store.AuditEvent // review.created
	// NotifyAt は、Slack通知の送信待ちに入れるときの送信を始める時刻。零値なら通知しない。
	NotifyAt time.Time
}

// Prepare は、承認待ちの項目（判定が HUMAN_REVIEW の項目）から、保存する承認レコードを1件組み立てる。
// 承認レコードには、各項目のルール、evidence、マスク済みの要約を入れる。
// 保存は Commit で行う。request_id つきの審査では、審査の記録と同じトランザクションで保存するために分けている。
func (s *Service) Prepare(in Create) (*Prepared, error) {
	var items []store.ReviewItem
	for _, it := range in.Items {
		if it.Decision() != model.Review {
			continue
		}
		rules := make([]string, 0, len(it.Findings))
		for _, f := range it.Findings {
			rules = append(rules, f.RuleID)
		}
		evidence, err := json.Marshal(evidenceEntries(it.Findings))
		if err != nil {
			return nil, err
		}
		rulesJSON, err := json.Marshal(rules)
		if err != nil {
			return nil, err
		}
		items = append(items, store.ReviewItem{
			Index: it.Index, Kind: it.Kind, ToolCallID: it.ToolCallID, Tool: it.Tool,
			Decision: it.Decision().String(), RulesJSON: string(rulesJSON), EvidenceJSON: string(evidence),
			Summary: s.summary(in.Policy, &it),
		})
	}
	if len(items) == 0 {
		return nil, errors.New("hitl: 承認を必要とする項目がありません")
	}
	id, err := ids.ReviewID()
	if err != nil {
		return nil, err
	}
	reasonsJSON, err := json.Marshal(in.Reasons)
	if err != nil {
		return nil, err
	}
	expires := in.Now.Add(time.Duration(in.Policy.TTLHours) * time.Hour)
	ev, err := audit.Record(audit.Event{
		Type: audit.ReviewCreated, EvaluationID: in.EvaluationID, ReviewID: id,
		Payload: reviewCreated{ReviewID: id, EvaluationID: in.EvaluationID, ExpiresAt: expires.UTC().Format(time.RFC3339)},
	})
	if err != nil {
		return nil, err
	}
	r := &store.Review{
		ID: id, EvaluationID: in.EvaluationID, PolicyVersion: in.PolicyVersion, RequestHash: in.RequestHash,
		Phase: in.Phase, ContextJSON: in.ContextJSON, ReasonsJSON: string(reasonsJSON),
		CreatedAt: in.Now, ExpiresAt: expires,
	}
	var notifyAt time.Time
	if in.Notify {
		notifyAt = in.Now.Add(in.NotifyAfter)
	}
	return &Prepared{Review: r, Items: items, Event: ev, NotifyAt: notifyAt}, nil
}

// Commit は、組み立てた承認レコードを保存する。
// 監査イベント（review.created）と通知の送信待ちは、同じトランザクションで書く。
func (s *Service) Commit(ctx context.Context, p *Prepared) error {
	if err := s.st.InsertReview(ctx, p.Review, p.Items, p.NotifyAt, p.Event); err != nil {
		return err
	}
	s.CountCreated()
	s.RefreshPending(ctx)
	return nil
}

// CountCreated は、承認レコードが1件作られたことを記録する。
// 審査の記録と同じトランザクションで承認レコードを作ったときに、保存が済んでから呼ぶ。
func (s *Service) CountCreated() { s.m.ReviewInc(store.StatusPending) }

// RefreshPending は、承認待ちの件数をデータベースから数えてメトリクスに反映する。
// 承認待ちができたときと、承認・却下されたときに呼ぶ。定期的な反映（1分ごと）だけだと、
// できてから最大1分間は件数が増えないため。数えられなくても処理には影響しないので、警告だけを出す。
func (s *Service) RefreshPending(ctx context.Context) {
	n, err := s.st.CountPending(ctx)
	if err != nil {
		s.log.Warn("承認待ちの件数を数えられませんでした", "error", err.Error())
		return
	}
	s.m.SetPending(n)
}

// EnrichFinding は、応答のあとの詳細解析で得られた検出結果と、それが属する項目。
type EnrichFinding struct {
	Kind    string // 項目の種類（承認レコードの項目を特定するキー）
	Index   int    // API の項目の index（同上）
	Finding model.Finding
}

// reviewEnriched は、review.enriched の監査イベントの内容。
type reviewEnriched struct {
	ReviewID string   `json:"review_id"`
	Rules    []string `json:"rules"`
	Severity string   `json:"severity_hint,omitempty"`
}

// Enrich は、応答のあとの詳細解析の結果を承認レコードに追記する。
// 該当する項目の matched_rules と evidence に加え、承認レコードの理由文に加える。
// 承認待ちの判定自体は変えない。BLOCK に相当する結果があれば、severity_hint を付ける。
// 承認レコードがすでに承認・却下・期限切れのときは、何も追記しない。
func (s *Service) Enrich(ctx context.Context, reviewID string, findings []EnrichFinding, at time.Time) error {
	entries := make([]store.EnrichEntry, 0, len(findings))
	rules := make([]string, 0, len(findings))
	severity := ""
	for _, f := range findings {
		ev := make(map[string]any, len(f.Finding.Evidence)+1)
		for k, v := range f.Finding.Evidence {
			ev[k] = v
		}
		ev["rule"] = f.Finding.RuleID
		rawEvidence, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		// 理由文は、承認レコードの作成時と同じ形（model.Reason の JSON）で追記する。
		rawReason, err := json.Marshal(model.Reason{Rule: f.Finding.RuleID, Text: engine.ReasonText(f.Finding.Description, f.Finding.Decision)})
		if err != nil {
			return err
		}
		entries = append(entries, store.EnrichEntry{
			Kind: f.Kind, ItemIndex: f.Index, RuleID: f.Finding.RuleID, Decision: f.Finding.Decision.String(),
			Evidence: rawEvidence, Reason: rawReason,
		})
		rules = append(rules, f.Finding.RuleID)
		if f.Finding.Decision == model.Block {
			severity = "block"
		}
	}
	ev, err := audit.Record(audit.Event{Type: audit.ReviewEnriched, ReviewID: reviewID, Payload: reviewEnriched{ReviewID: reviewID, Rules: rules, Severity: severity}})
	if err != nil {
		return err
	}
	return s.st.EnrichReview(ctx, reviewID, entries, at, &ev)
}

// evidenceEntries は、補足情報のある検出結果を、API の evidence の形にする。
// 各要素は、ルールID（rule）と、その検出結果の補足情報（フィールド、件数、宛先ドメインなど）を持つオブジェクト。
// 検出した個人情報の原文は含まない。
func evidenceEntries(findings []model.Finding) []map[string]any {
	out := make([]map[string]any, 0, len(findings))
	for _, f := range findings {
		if len(f.Evidence) == 0 {
			continue
		}
		m := make(map[string]any, len(f.Evidence)+1)
		for k, v := range f.Evidence {
			m[k] = v
		}
		m["rule"] = f.RuleID
		out = append(out, m)
	}
	return out
}

// ItemView は、照会APIが返す承認待ちの項目。
type ItemView struct {
	Index        int              `json:"index"`
	Kind         string           `json:"kind"`
	ToolCallID   *string          `json:"tool_call_id,omitempty"`
	Tool         *string          `json:"tool,omitempty"`
	Decision     string           `json:"decision"`
	MatchedRules []string         `json:"matched_rules"`
	Evidence     []map[string]any `json:"evidence"`
	Summary      string           `json:"summary"`
}

// View は、承認レコードの全体像（照会APIの応答）。
type View struct {
	Review  *store.Review
	Items   []ItemView
	Reasons []model.Reason
	Context json.RawMessage
}

// List は、絞り込み条件に一致する承認レコードを、新しいものから返す。
// total は、limit と offset を無視したときの一致件数。一覧と総件数のあいだで承認レコードが
// 削除された（保持期間を過ぎた）ときは、total のほうが多くなることがある。
func (s *Service) List(ctx context.Context, f store.ReviewFilter) ([]*View, int, error) {
	reviews, total, err := s.st.ListReviews(ctx, f)
	if err != nil {
		return nil, 0, err
	}
	views := make([]*View, 0, len(reviews))
	for _, r := range reviews {
		// SkipItems は、一覧を軽くするモード（項目を読まず、items を応答に入れない）。
		var items []store.ReviewItem
		if !f.SkipItems {
			items, err = s.st.GetReviewItems(ctx, r.ID)
			if err != nil {
				return nil, 0, err
			}
		}
		v, err := s.buildView(ctx, r, items)
		if err != nil {
			return nil, 0, err
		}
		views = append(views, v)
	}
	return views, total, nil
}

// Get は、承認レコードを組み立てて返す。
func (s *Service) Get(ctx context.Context, id string) (*View, error) {
	r, items, err := s.st.GetReview(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.buildView(ctx, r, items)
}

// buildView は、承認レコードと項目を、応答の形（View）に組み立てる。
func (s *Service) buildView(ctx context.Context, r *store.Review, items []store.ReviewItem) (*View, error) {
	v := &View{Review: r, Items: make([]ItemView, 0, len(items))}
	if r.ReasonsJSON != "" {
		if err := json.Unmarshal([]byte(r.ReasonsJSON), &v.Reasons); err != nil {
			return nil, err
		}
	}
	v.Context = json.RawMessage(r.ContextJSON)
	if len(strings.TrimSpace(string(v.Context))) == 0 {
		v.Context = json.RawMessage("{}")
	}
	for _, it := range items {
		var rules []string
		var evidence []map[string]any
		if err := json.Unmarshal([]byte(it.RulesJSON), &rules); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(it.EvidenceJSON), &evidence); err != nil {
			return nil, err
		}
		view := ItemView{Index: it.Index, Kind: it.Kind, Decision: it.Decision, MatchedRules: rules, Evidence: evidence, Summary: it.Summary}
		if it.Kind == model.KindToolCall {
			// 審査の要求に tool_calls[].id がなかったときは、tool_call_id を省略する（evaluate の応答と同じ）。
			tool := it.Tool
			view.Tool = &tool
			if it.ToolCallID != "" {
				id := it.ToolCallID
				view.ToolCallID = &id
			}
		}
		v.Items = append(v.Items, view)
	}
	return v, nil
}

// Decision は、承認または却下の申告内容。
type Decision struct {
	Approver string // 申告された承認者名
	Comment  string
	KeyFP    string // 承認に使われたキーの指紋
	// Label は、キーの指紋に対応する承認用キーのラベル（KEKKAI_APPROVER_LABELS。設定があれば）。
	Label string
}

// Outcome は、承認または却下の要求の結果。
type Outcome int

const (
	// OutcomeChanged は、この要求で承認待ちが承認または却下された（200）。
	OutcomeChanged Outcome = iota
	// OutcomeSame は、すでに同じ状態だった（そのまま 200）。
	OutcomeSame
	// OutcomeConflict は、現在の状態と異なる結果にしようとした（409）。
	OutcomeConflict
)

// Decide は、承認待ちの承認レコードを承認（approve が真）または却下する。
// 承認は承認レコード単位。そのレコードに含まれる承認待ちの項目をすべて承認する。
// 有効期限を過ぎたものは、ここで expired にしてから競合として返す。
func (s *Service) Decide(ctx context.Context, id string, approve bool, in Decision, now time.Time) (*View, Outcome, error) {
	status := store.StatusRejected
	if approve {
		status = store.StatusApproved
	}
	if changed, err := s.st.ExpirePending(ctx, id, now); err != nil {
		return nil, 0, err
	} else if changed {
		s.m.ReviewInc(store.StatusExpired)
	}
	ev, err := audit.Record(audit.Event{
		Type: audit.ReviewDecided, ReviewID: id,
		Payload: reviewDecided{ReviewID: id, Status: status, DecidedBy: in.Approver, KeyFP: in.KeyFP, Label: in.Label},
	})
	if err != nil {
		return nil, 0, err
	}
	current, changed, err := s.st.DecideReview(ctx, id, status, in.Approver, in.KeyFP, in.Comment, now, ev)
	if err != nil {
		return nil, 0, err
	}
	outcome := OutcomeChanged
	if !changed {
		outcome = OutcomeConflict
		if current == status {
			outcome = OutcomeSame
		}
	} else {
		s.m.ReviewInc(status)
	}
	view, err := s.Get(ctx, id)
	if err != nil {
		return nil, 0, err
	}
	if changed {
		s.fireDecision(view, status, in.Approver, in.KeyFP, in.Label)
	}
	// 承認待ちでなくなったかもしれないので、件数を反映し直す。
	s.RefreshPending(ctx)
	// 自己承認の防止は提供しない。審査時の実行者と承認者が同じ名前のときは、警告だけを出す。（placeholder）
	var info notifierInfo
	if len(view.Context) > 0 {
		json.Unmarshal(view.Context, &info)
	}
	if info.UserID != "" && info.UserID == in.Approver {
		s.log.Warn("審査時の実行者と同じ名前の承認者が承認または却下しました（自己承認の可能性）", "review_id", id)
	}
	return view, outcome, nil
}

// Cancel は、呼び出し元（審査用キー）による承認待ちの取り消し。
// pending だけを cancelled にする。すでに承認・却下・期限切れのときは Conflict（呼び出し元は
// 照会で状態を見て扱う）。監査イベント review.cancelled を残し、メトリクスを更新する。
func (s *Service) Cancel(ctx context.Context, id, keyFP string, now time.Time) (*View, Outcome, error) {
	if changed, err := s.st.ExpirePending(ctx, id, now); err != nil {
		return nil, 0, err
	} else if changed {
		s.m.ReviewInc(store.StatusExpired)
	}
	ev, err := audit.Record(audit.Event{
		Type: audit.ReviewCancelled, ReviewID: id,
		Payload: reviewCancelled{ReviewID: id, KeyFP: keyFP},
	})
	if err != nil {
		return nil, 0, err
	}
	current, changed, err := s.st.DecideReview(ctx, id, store.StatusCancelled, "", keyFP, "", now, ev)
	if err != nil {
		return nil, 0, err
	}
	outcome := OutcomeChanged
	if !changed {
		outcome = OutcomeConflict
		if current == store.StatusCancelled {
			outcome = OutcomeSame
		}
	} else {
		s.m.ReviewInc(store.StatusCancelled)
	}
	view, err := s.Get(ctx, id)
	if err != nil {
		return nil, 0, err
	}
	s.RefreshPending(ctx)
	if changed {
		s.fireDecision(view, store.StatusCancelled, "", keyFP, "")
	}
	return view, outcome, nil
}

// fireDecision は、承認・却下・取り消しが確定したときに、コールバックの受け先を呼ぶ。
func (s *Service) fireDecision(v *View, status, decidedBy, keyFP, label string) {
	if s.decisionSink == nil {
		return
	}
	ev := callback.Event{
		Event:         "review." + strings.ToLower(status),
		ReviewID:      v.Review.ID,
		Status:        status,
		DecidedBy:     decidedBy,
		DecidedByFP:   keyFP,
		ApproverLabel: label,
		RequestHash:   v.Review.RequestHash,
		EvaluationID:  v.Review.EvaluationID,
		PolicyVersion: v.Review.PolicyVersion,
		SeverityHint:  v.Review.SeverityHint,
	}
	if v.Review.DecidedAt != nil {
		ev.DecidedAt = v.Review.DecidedAt.UTC().Format(time.RFC3339)
	}
	s.decisionSink(ev)
}

// reviewCancelled は、review.cancelled の監査イベントの内容。
type reviewCancelled struct {
	ReviewID string `json:"review_id"`
	KeyFP    string `json:"key_fp"`
}

// mask は、検出した個人情報をプレースホルダーに置き換える。検出できなかった個人情報は残る可能性がある。
func (s *Service) mask(text string) string {
	return engine.Mask(s.reg, pattern.Normalize(text))
}
