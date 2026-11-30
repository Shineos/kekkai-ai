package api

import (
	"context"
	"net/http"

	"github.com/GuangxiZheng/kekkai-ai/internal/httpx"
)

// summaryHandler は、管理画面のダッシュボード用の集計を返す（GET /v1/summary）。
//
// 審査の件数・判定の内訳・処理時間・承認レコードの状態別件数は SQLite に保存した
// 実データから作る（監査ログと同じ実データのため、コンテナの再起動でも数値は変わらない）。
// 処理時間は、保存している審査の処理時間（ミリ秒）の概算分位点。
// 通知と監査ログの書き込み失敗だけはメモリ上のカウンタ（このプロセスの起動からの累積）で、
// 再起動すると 0 に戻る。
// 審査の内容は含まない（件数だけ）。
// 承認用キーでも審査用キーでも読める（管理画面は、審査用キーではダッシュボードと取り消し、
// 承認用キーではダッシュボードと承認・却下、という分担のため）。
func (s *Server) summaryHandler(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), reviewTimeout)
	defer cancel()

	// SQLite に保存した実データから集計する。
	decisions, err := s.opts.Store.CountEvaluationsByDecision(ctx)
	if err != nil {
		s.log.Error("審査の集計を読めませんでした", "error", err.Error())
		httpx.WriteError(w, http.StatusInternalServerError, httpx.CodeInternal, "集計を読めませんでした。")
		return
	}
	evaluations := 0
	for _, n := range decisions {
		evaluations += n
	}
	reviewsByStatus, err := s.opts.Store.CountReviewsByStatus(ctx)
	if err != nil {
		s.log.Error("承認レコードの集計を読めませんでした", "error", err.Error())
		httpx.WriteError(w, http.StatusInternalServerError, httpx.CodeInternal, "集計を読めませんでした。")
		return
	}
	pending := reviewsByStatus["pending"]

	// 処理時間の概算分位点。保存している審査の処理時間（ミリ秒）の昇順から読む。
	// 審査の記録が 0 件のときは 0 のまま（画面では「まだ審査がありません」と出す）。
	latencyP50MS, latencyP99MS := 0.0, 0.0
	if evaluations > 0 {
		if v, err := s.opts.Store.EvaluationLatencyMSAt(ctx, int64(float64(evaluations-1)*0.5)); err == nil {
			latencyP50MS = v
		} else {
			s.log.Error("処理時間の集計を読めませんでした", "error", err.Error())
		}
		if v, err := s.opts.Store.EvaluationLatencyMSAt(ctx, int64(float64(evaluations-1)*0.99)); err == nil {
			latencyP99MS = v
		} else {
			s.log.Error("処理時間の集計を読めませんでした", "error", err.Error())
		}
	}

	// 通知と監査ログの書き込み失敗は、このプロセスの起動からの累積（メモリ上のカウンタ）。
	snap := s.opts.Metrics.Snapshot()

	notifications := map[string]int{}
	for k, v := range snap.Notifications {
		notifications[k] = int(v)
	}

	httpx.WriteJSON(w, http.StatusOK, summaryJSON{
		Pending:            pending,
		Decisions:          decisions,
		Evaluations:        evaluations,
		LatencyP50MS:       latencyP50MS,
		LatencyP99MS:       latencyP99MS,
		ReviewsByStatus:    reviewsByStatus,
		Notifications:      notifications,
		AuditWriteFailures: int(snap.AuditWriteFailures),
	})
}

// summaryJSON は、GET /v1/summary の応答。
type summaryJSON struct {
	// Pending は、いま承認待ちの承認レコードの件数。
	Pending int `json:"pending"`
	// Decisions は、判定ごとの審査件数（SQLite に保存した全審査が対象）。
	Decisions map[string]int `json:"decisions"`
	// Evaluations は、保存している審査の記録の総件数。
	Evaluations int `json:"evaluations"`
	// LatencyP50MS / LatencyP99MS は、保存している審査の処理時間（ミリ秒）の概算分位点。
	LatencyP50MS float64 `json:"latency_p50_ms"`
	LatencyP99MS float64 `json:"latency_p99_ms"`
	// ReviewsByStatus は、承認レコードの現在の状態別件数。
	ReviewsByStatus map[string]int `json:"reviews_by_status"`
	// Notifications は、Slack通知の結果（このプロセスの起動からの累積）。
	Notifications map[string]int `json:"notifications"`
	// AuditWriteFailures は、監査ログの書き込みに失敗した回数（このプロセスの起動からの累積。0 が正常）。
	AuditWriteFailures int `json:"audit_write_failures"`
}
