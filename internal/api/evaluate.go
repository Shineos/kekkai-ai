package api

import (
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"log/slog"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"github.com/Shineos/kekkai-ai/internal/audit"
	"github.com/Shineos/kekkai-ai/internal/engine"
	"github.com/Shineos/kekkai-ai/internal/engine/model"
	"github.com/Shineos/kekkai-ai/internal/hitl"
	"github.com/Shineos/kekkai-ai/internal/httpx"
	"github.com/Shineos/kekkai-ai/internal/ids"
	"github.com/Shineos/kekkai-ai/internal/store"
)

// evaluate は、入力、回答、ツール呼び出しを審査して判定を返す（POST /v1/evaluate）。
//
// 判定が得られた場合は常に 200 で応答する。判定が得られなかった場合だけエラーを返す。
// 承認待ちのときは、承認レコードを応答より先に作る（review_id を応答に含めるため）。
// request_id つきの再送には、保存しておいた最初の応答をそのまま返す。
func (s *Server) evaluate(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), s.opts.EvaluateTimeout)
	defer cancel()

	body, ok := s.readJSONBody(w, r)
	if !ok {
		return
	}
	var req evaluateRequest
	if ferr := decodeBody(body, &req); ferr != nil {
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest, ferr.message)
		return
	}
	input, contextJSON, ferr := req.validate()
	if ferr != nil {
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeInvalidRequest, ferr.message)
		return
	}
	requestHash := ids.RequestHash(body)

	// 冪等性。同じ request_id のリクエストが同時に届いたときは、ここで直列にする。
	if req.RequestID != "" {
		stripe := &s.stripes[stripeIndex(req.RequestID)]
		stripe.Lock()
		defer stripe.Unlock()
		prior, err := s.opts.Store.EvaluationByRequestID(ctx, req.RequestID)
		switch {
		case err == nil:
			if prior.RequestHash != requestHash {
				httpx.WriteError(w, http.StatusConflict, httpx.CodeRequestIDConflict, "同じ request_id に異なる内容のリクエストを再送しました。")
				return
			}
			w.Header().Set("Idempotent-Replay", "true")
			httpx.WriteRawJSON(w, http.StatusOK, prior.ResponseJSON)
			return
		case !errors.Is(err, store.ErrNotFound):
			s.log.Error("冪等性の記録を読めません", "error", err.Error(), "request_id", httpx.RequestID(r.Context()))
			httpx.WriteError(w, http.StatusInternalServerError, httpx.CodeInternal, "サーバー内部のエラーが発生しました。")
			return
		}
	}

	evaluationID, err := ids.EvaluationID()
	if err != nil {
		s.internal(w, r, "審査IDを作成できません", err)
		return
	}
	start := time.Now()
	// 審査の実行。書き出しが有効なときは、判定を覆うスパンに結果を載せる（原文は載せない）。
	ctx, evalSpan := s.evaluateSpan(ctx)
	defer func() {
		if evalSpan != nil {
			evalSpan.End()
		}
	}()
	res, err := s.opts.Engine.Evaluate(ctx, s.opts.Policy, input)
	if evalSpan != nil {
		if err != nil {
			evalSpan.RecordError(err)
			evalSpan.SetStatus(codes.Error, "審査を完了できませんでした")
		}
		if res != nil {
			allReasons := engine.Reasons(res.Items)
			ruleIDs := make([]string, 0, len(allReasons))
			for _, reason := range allReasons {
				ruleIDs = append(ruleIDs, reason.Rule)
			}
			evalSpan.SetAttributes(
				attribute.StringSlice("kekkai.evaluate.rule_ids", ruleIDs),
				attribute.String("kekkai.evaluate.phase", input.Phase),
				attribute.String("kekkai.evaluate.decision", res.Decision().String()),
				attribute.Bool("kekkai.evaluate.degraded", res.Degraded),
			)
		}
	}
	elapsed := time.Since(start)
	latencyMS := float64(elapsed.Microseconds()) / 1000

	reasons := engine.Reasons(res.Items)
	resp := newEvaluateJSON(evaluationID, s.opts.Policy, res, reasons, latencyMS)
	s.opts.Metrics.ObserveEvaluation(input.Phase, res, elapsed.Seconds())

	var prepared *hitl.Prepared
	if res.Decision() == model.Review {
		prepared, err = s.opts.Reviews.Prepare(hitl.Create{
			EvaluationID: evaluationID, PolicyVersion: s.opts.Policy.Version(), Phase: input.Phase,
			RequestHash: requestHash, ContextJSON: contextJSON, Reasons: reasons, Items: res.Items,
			Policy: s.opts.Policy, Now: start, Notify: s.opts.Policy.Notify.Provider == "slack",
			// 意味判定のやり直し（応答のあとの詳細解析）がある場合は、その結果が通知に間に合うように少し待つ。
			NotifyAfter: notifyHold(len(res.Retry)),
		})
		if err != nil {
			s.internal(w, r, "承認レコードを準備できません", err)
			return
		}
		resp.ReviewID, resp.RequestHash = prepared.Review.ID, requestHash
		// 承認レコードができたら、そのIDを審査のスパンに載せる（スパンと承認レコードの対応）。
		if evalSpan != nil {
			evalSpan.SetAttributes(attribute.String("kekkai.evaluate.review_id", resp.ReviewID))
		}
	}
	respRaw, err := json.Marshal(resp)
	if err != nil {
		s.internal(w, r, "応答を作成できません", err)
		return
	}

	itemsJSON, reasonsJSON := recordJSON(resp)
	record := &store.Evaluation{
		ID: evaluationID, RequestID: req.RequestID, RequestHash: requestHash, PolicyVersion: s.opts.Policy.Version(),
		Phase: input.Phase, Decision: resp.Decision, Degraded: resp.Degraded, ContextJSON: contextJSON,
		ItemsJSON: itemsJSON, ReasonsJSON: reasonsJSON, ReviewID: resp.ReviewID,
		ResponseJSON: string(respRaw), CreatedAt: start, LatencyMS: latencyMS,
	}
	completed := audit.EvaluationCompleted{
		EvaluationID: evaluationID, Phase: input.Phase, Decision: resp.Decision, Degraded: resp.Degraded,
		PolicyVersion: s.opts.Policy.Version(), RequestID: req.RequestID, ReviewID: resp.ReviewID,
		LatencyMS: latencyMS, StageMS: res.StageMS, Items: completedItems(res), Context: audit.Executor{
			UserID: input.Context.UserID, TenantID: input.Context.TenantID, SessionID: input.Context.SessionID, Roles: input.Context.Roles,
		},
	}

	if req.RequestID != "" {
		// request_id つきのときは、審査の記録（再送に返す応答を含む）を応答より先に確定させる。
		// 承認レコードを作るときは、同じトランザクションで書く。
		var review *store.Review
		var items []store.ReviewItem
		var reviewEvent *store.AuditEvent
		var notifyAt time.Time
		if prepared != nil {
			review, items, reviewEvent, notifyAt = prepared.Review, prepared.Items, &prepared.Event, prepared.NotifyAt
		}
		evalEvent, err := audit.Record(audit.Event{Type: audit.EvaluateCompleted, EvaluationID: evaluationID, ReviewID: resp.ReviewID, Payload: completed})
		if err != nil {
			s.internal(w, r, "監査イベントを作成できません", err)
			return
		}
		if err := s.opts.Store.CommitEvaluation(ctx, record, review, items, notifyAt, reviewEvent, &evalEvent); err != nil {
			if errors.Is(err, store.ErrConflict) {
				httpx.WriteError(w, http.StatusConflict, httpx.CodeRequestIDConflict, "同じ request_id のリクエストが同時に処理されました。同じ内容でもう一度送ってください。")
				return
			}
			// 判定なしで応答しない。承認レコードが作られていない状態で応答すると、承認を待たずに実行されるため。
			s.internal(w, r, "審査の記録を保存できません", err)
			return
		}
		if prepared != nil {
			s.opts.Reviews.CountCreated()
			s.opts.Reviews.RefreshPending(ctx)
		}
	} else {
		if prepared != nil {
			if err := s.opts.Reviews.Commit(ctx, prepared); err != nil {
				s.internal(w, r, "承認レコードを作成できません", err)
				return
			}
		}
		// request_id のない審査の記録は、応答のあとに非同期で保存する。
		record.ResponseJSON = ""
		s.recorder.enqueue(record)
		s.opts.Audit.Emit(audit.Event{Type: audit.EvaluateCompleted, EvaluationID: evaluationID, ReviewID: resp.ReviewID, Payload: completed})
	}
	// 通知の送信待ちができたら、通知のワーカーを起こす。
	s.wakeNotifier(prepared)

	attrs := []any{
		"evaluation_id", evaluationID, "phase", input.Phase, "decision", resp.Decision, "degraded", resp.Degraded,
		"latency_ms", resp.LatencyMS, "matched_rules", len(reasons),
	}
	// 段階別の所要時間は、ハンドラーまで届いたかどうかにかかわらず記録できるときはオブジェクトとして出す。
	if len(res.StageMS) > 0 {
		attrs = append(attrs, "stage_ms", slog.GroupValue(stageAttrs(res.StageMS)...))
	}
	if resp.ReviewID != "" {
		attrs = append(attrs, "review_id", resp.ReviewID)
	}
	s.log.Info("evaluate completed", attrs...)
	httpx.WriteRawJSON(w, http.StatusOK, string(respRaw))

	// 意味判定に失敗して承認待ちになった項目があれば、応答のあとでもう一度判定を試す。
	s.enrichAsync(resp.ReviewID, res.Retry)
}

// stageAttrs は、段階別の所要時間（ミリ秒）をログの項目にする。
func stageAttrs(stageMS map[string]float64) []slog.Attr {
	attrs := make([]slog.Attr, 0, len(stageMS))
	for _, stage := range []string{engine.StageExpand, engine.StageDeterministic, engine.StageSemantic, engine.StageTotal} {
		if ms, ok := stageMS[stage]; ok {
			attrs = append(attrs, slog.Float64(stage, roundMS(ms)))
		}
	}
	return attrs
}

// completedItems は、監査イベントに記録する項目ごとの結果を作る。審査対象の原文は含めない。
func completedItems(res *model.Result) []audit.EvaluationItem {
	out := make([]audit.EvaluationItem, 0, len(res.Items))
	for _, it := range res.Items {
		item := audit.EvaluationItem{
			Index: it.Index, Kind: it.Kind, Tool: it.Tool, Decision: it.Decision().String(),
			MatchedRules: make([]string, 0, len(it.Findings)), ObservedCount: len(it.Observed),
		}
		for _, f := range it.Findings {
			item.MatchedRules = append(item.MatchedRules, f.RuleID)
		}
		out = append(out, item)
	}
	return out
}

// internal は、サーバー内部のエラーとして 500 を返す。エラーの文言はログに出すが、応答には出さない。
func (s *Server) internal(w http.ResponseWriter, r *http.Request, msg string, err error) {
	if r.Context().Err() != nil {
		s.log.Error(msg, "error", "ハンドラーの期限を超えました", "route", r.Pattern)
	} else {
		s.log.Error(msg, "error", err.Error(), "route", r.Pattern)
	}
	httpx.WriteError(w, http.StatusInternalServerError, httpx.CodeInternal, "サーバー内部のエラーが発生しました。")
}

func stripeIndex(requestID string) int {
	h := fnv.New32a()
	h.Write([]byte(requestID))
	return int(h.Sum32() % stripeCount)
}
