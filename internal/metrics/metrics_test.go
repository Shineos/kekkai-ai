package metrics

import (
	"math"
	"testing"

	"github.com/GuangxiZheng/kekkai-ai/internal/engine/model"
)

// Snapshot は、審査の件数と判定の内訳、承認待ちの件数を集める。
func TestSnapshot(t *testing.T) {
	m := New()
	m.ObserveEvaluation("post_llm", result(model.ActionAllow), 0.001)
	m.ObserveEvaluation("post_llm", result(model.ActionAllow), 0.002)
	m.ObserveEvaluation("pre_llm", result(model.ActionBlock), 0.05)
	m.ObserveEvaluation("pre_llm", result(model.ActionReview), 0.2)
	m.ReviewInc("approved")
	m.SetPending(3)
	m.NotifyInc("sent")
	m.NotifyInc("failed")
	m.AuditWriteFailure()

	snap := m.Snapshot()
	if snap.Evaluations != 4 || snap.Decisions["ALLOW"] != 2 || snap.Decisions["BLOCK"] != 1 || snap.Decisions["HUMAN_REVIEW"] != 1 {
		t.Errorf("判定の内訳が違います: evaluations=%v decisions=%v", snap.Evaluations, snap.Decisions)
	}
	if snap.Pending != 3 {
		t.Errorf("承認待ちの件数が違います: %v", snap.Pending)
	}
	if snap.ReviewsByStatus["approved"] != 1 {
		t.Errorf("承認レコードの内訳が違います: %v", snap.ReviewsByStatus)
	}
	if snap.Notifications["sent"] != 1 || snap.Notifications["failed"] != 1 {
		t.Errorf("通知の内訳が違います: %v", snap.Notifications)
	}
	if snap.AuditWriteFailures != 1 {
		t.Errorf("監査の書き込み失敗が違います: %v", snap.AuditWriteFailures)
	}
	// 処理時間の概算分位点。観測値（1,2,50,200ミリ秒）から、p50 は数ミリ秒台、p99 は 200ミリ秒に近い値になる。
	if snap.LatencyP50 <= 0 || snap.LatencyP50 > 0.005 {
		t.Errorf("p50 が想定外です: %v", snap.LatencyP50)
	}
	if snap.LatencyP99 < 0.05 || snap.LatencyP99 > 0.25 {
		t.Errorf("p99 が想定外です: %v", snap.LatencyP99)
	}
	if math.IsInf(snap.LatencyP99, 0) || math.IsNaN(snap.LatencyP99) {
		t.Errorf("p99 が無限大です: %v", snap.LatencyP99)
	}
}

// 何も記録していないときは、すべて 0（マップは nil でなく空で返す）。
func TestSnapshotEmpty(t *testing.T) {
	snap := New().Snapshot()
	if snap.Evaluations != 0 || snap.Pending != 0 || snap.LatencyP50 != 0 || snap.LatencyP99 != 0 {
		t.Errorf("空のスナップショットが 0 でありません: %+v", snap)
	}
}

// result は、アクションに対応する判定をもつ審査の結果を作る。
func result(action model.Action) *model.Result {
	dec, enforcing := action.DecisionOf()
	finding := model.Finding{RuleID: "test.rule"}
	if enforcing {
		finding.Decision = dec
	}
	return &model.Result{Items: []model.Item{{Index: 0, Kind: model.KindUserInput, Findings: []model.Finding{finding}}}}
}
