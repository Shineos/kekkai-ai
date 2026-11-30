package hitl

import (
	"context"
	"log/slog"
	"time"

	"github.com/GuangxiZheng/kekkai-ai/internal/audit"
	"github.com/GuangxiZheng/kekkai-ai/internal/store"
)

const (
	// sweepInterval は、有効期限の掃除と承認待ちの件数の更新の間隔。
	sweepInterval = 60 * time.Second
	// retentionSweepInterval は、保持期間を過ぎたデータの削除の間隔（1日に1回）。
	retentionSweepInterval = 24 * time.Hour
	// evaluationRetention は、冪等性のための審査の記録の保持期間。
	evaluationRetention = 24 * time.Hour
)

// Sweeper は、バックグラウンドで行う整理を担う。
//   - 1分ごと: 有効期限を過ぎた承認待ちを expired にする。承認待ちの件数をメトリクスに反映する。
//   - 1日に1回: 保持期間を過ぎた監査ログ、承認レコード（終状態のものだけ）、冪等性の記録を削除する。
type Sweeper struct {
	st        *store.Store
	log       *slog.Logger
	m         Metrics
	retention time.Duration
}

// NewSweeper は、整理を行うものを作る。retention は、監査ログと承認レコードの保持期間。
func NewSweeper(st *store.Store, log *slog.Logger, m Metrics, retention time.Duration) *Sweeper {
	return &Sweeper{st: st, log: log, m: m, retention: retention}
}

// Run は、起動直後に一度整理して、その後は一定の間隔で繰り返す。ctx がキャンセルされるまで続く。
func (s *Sweeper) Run(ctx context.Context) {
	s.sweepMinute(ctx)
	s.sweepRetention(ctx)
	minute := time.NewTicker(sweepInterval)
	daily := time.NewTicker(retentionSweepInterval)
	defer minute.Stop()
	defer daily.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-minute.C:
			s.sweepMinute(ctx)
		case <-daily.C:
			s.sweepRetention(ctx)
		}
	}
}

func (s *Sweeper) sweepMinute(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	now := time.Now()
	ids, err := s.st.ExpireReviews(ctx, now)
	if err != nil {
		s.log.Error("有効期限を過ぎた承認待ちの処理に失敗しました", "error", err.Error())
	}
	for range ids {
		s.m.ReviewInc(store.StatusExpired)
	}
	n, err := s.st.CountPending(ctx)
	if err != nil {
		s.log.Error("承認待ちの件数の取得に失敗しました", "error", err.Error())
		return
	}
	s.m.SetPending(n)
}

func (s *Sweeper) sweepRetention(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	now := time.Now()
	audit, err := s.st.DeleteAuditBefore(ctx, now.Add(-s.retention))
	if err != nil {
		s.log.Error("監査ログの削除に失敗しました", "error", err.Error())
	}
	reviews, err := s.st.DeleteReviewsBefore(ctx, now.Add(-s.retention))
	if err != nil {
		s.log.Error("承認レコードの削除に失敗しました", "error", err.Error())
	}
	evaluations, err := s.st.DeleteEvaluationsBefore(ctx, now.Add(-evaluationRetention))
	if err != nil {
		s.log.Error("審査の記録の削除に失敗しました", "error", err.Error())
	}
	if audit+reviews+evaluations > 0 {
		s.log.Info("保持期間を過ぎたデータを削除しました", "audit_events", audit, "reviews", reviews, "evaluations", evaluations)
	}
}

// PolicyLoaded は、起動時の監査イベント（policy.loaded）を作る。
// 主な内容は、ポリシーの版と、有効なルールの件数。
func PolicyLoaded(policyVersion string, toolCount, detectorCount, customRuleCount int, inputSafety bool) audit.Event {
	return audit.Event{
		Type: audit.PolicyLoaded,
		Payload: struct {
			PolicyVersion   string `json:"policy_version"`
			Tools           int    `json:"tools"`
			Detectors       int    `json:"detectors"`
			CustomRules     int    `json:"custom_rules"`
			InputSafetyRule bool   `json:"input_safety"`
		}{policyVersion, toolCount, detectorCount, customRuleCount, inputSafety},
	}
}
