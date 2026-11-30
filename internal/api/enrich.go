package api

import (
	"context"
	"time"

	"github.com/GuangxiZheng/kekkai-ai/internal/engine/model"
	"github.com/GuangxiZheng/kekkai-ai/internal/hitl"
)

const (
	// enrichTimeout は、応答のあとの詳細解析に待てる時間。リアルタイムの意味判定（既定500ミリ秒）より長い。
	enrichTimeout = 5 * time.Second
	// notifyHoldAfterRetry は、意味判定のやり直しをする承認レコードの通知を送り始めるまでの待ち時間。
	// やり直しは enrichTimeout 以内に終わるため、その結果（severity_hint、追記される理由）を通知に載せられる。
	notifyHoldAfterRetry = enrichTimeout + 2*time.Second
)

// notifyHold は、承認レコードの通知を送り始めるまでの待ち時間を返す。
func notifyHold(retries int) time.Duration {
	if retries > 0 {
		return notifyHoldAfterRetry
	}
	return 0
}

// wakeNotifier は、通知の送信待ちができたときに通知のワーカーを起こす。定期の確認（1分ごと）を待たずに送るため。
func (s *Server) wakeNotifier(prepared *hitl.Prepared) {
	if prepared != nil && !prepared.NotifyAt.IsZero() && s.opts.WakeNotifier != nil {
		s.opts.WakeNotifier()
	}
}

// enrichAsync は、意味判定に失敗して承認待ちになった項目について、応答のあとに意味判定をやり直す。
//
// 結果は承認レコードの matched_rules・evidence・理由文に追記する。承認待ちの判定自体は変えない。
// BLOCK に相当する結果が得られたときは、承認レコードに severity_hint: block を付ける。
// 実行は同時1件に限り、先の解析がまだ終わっていなければ諦める（リアルタイムの審査を待たせないため）。
// 推論サーバーへの同時リクエスト数は、通常の意味判定と同じ上限に収める（スロットを共有する）。
// そのため、リアルタイムの意味判定が上限まで動いているときは実行できず、追記は行われない。
// 失敗しても応答済みの審査には影響しないため、結果はログにだけ出す。
func (s *Server) enrichAsync(reviewID string, retry []model.RetryTask) {
	if reviewID == "" || len(retry) == 0 {
		return
	}
	select {
	case s.enrichSem <- struct{}{}:
	default:
		s.log.Info("詳細解析を省略しました（先の解析が終わっていません）", "review_id", reviewID)
		return
	}
	go func() {
		defer func() { <-s.enrichSem }()
		s.enrich(reviewID, retry)
	}()
}

func (s *Server) enrich(reviewID string, retry []model.RetryTask) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(s.ctx, enrichTimeout)
	defer cancel()
	var findings []hitl.EnrichFinding
	tried, failed := 0, 0
	for _, task := range retry {
		if ctx.Err() != nil {
			failed += len(retry) - tried
			break
		}
		tried++
		f, err := s.opts.Engine.Retry(ctx, s.opts.Policy, task)
		if err != nil {
			failed++
			continue
		}
		if f != nil {
			findings = append(findings, hitl.EnrichFinding{Kind: task.Kind, Index: task.Index, Finding: *f})
		}
	}
	if len(findings) > 0 {
		if err := s.opts.Reviews.Enrich(ctx, reviewID, findings, time.Now()); err != nil {
			s.log.Error("詳細解析の結果を承認レコードに追記できませんでした", "review_id", reviewID, "error", err.Error())
			return
		}
	}
	// 結果の内容（判定対象の文章）はログに出さない。件数だけを出す。
	s.log.Info("詳細解析を終えました", "review_id", reviewID, "tried", tried, "failed", failed, "appended", len(findings),
		"latency_ms", roundMS(float64(time.Since(start).Microseconds())/1000))
}
