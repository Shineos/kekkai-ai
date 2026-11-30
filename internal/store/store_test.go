package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "data", "kekkai.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func payload(t *testing.T, v any) string {
	t.Helper()
	p, err := CanonicalJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// マイグレーションは繰り返し適用でき、新しいバージョンのデータベースは開かない。
func TestMigrations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "kekkai.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var mode string
	if err := s.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("ジャーナルモードが違います: %q %v", mode, err)
	}
	var fk int
	if err := s.db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Errorf("外部キーが有効になっていません: %d %v", fk, err)
	}
	s.Close()
	for i := 0; i < 2; i++ {
		s, err = Open(path)
		if err != nil {
			t.Fatalf("%d 回目の再オープンに失敗しました: %v", i+2, err)
		}
		s.Close()
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (999, '2026-11-25T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := Open(path); err == nil {
		t.Fatal("新しいバージョンのデータベースを開けました")
	}
}

// 監査ログのハッシュチェーン。起点、計算式、改ざんの検出。
func TestAuditChain(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		if err := s.AppendAudit(ctx, AuditEvent{Type: "evaluate.completed", EvaluationID: "evl_1", Payload: payload(t, map[string]any{"b": 1, "a": 2}), At: base.Add(time.Duration(i) * time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	recs, err := s.AuditRecords(ctx, 0, 100)
	if err != nil || len(recs) != 3 {
		t.Fatalf("監査レコードを読めません: %v %+v", err, recs)
	}
	genesis := sha256.Sum256([]byte("kekkai-audit-genesis-v1"))
	if recs[0].PrevHash != hex.EncodeToString(genesis[:]) {
		t.Errorf("チェーンの起点が違います: %s", recs[0].PrevHash)
	}
	if recs[0].Payload != `{"a":2,"b":1}` {
		t.Errorf("payload が正規化されていません: %s", recs[0].Payload)
	}
	for i, r := range recs {
		prev := recs[0].PrevHash
		if i > 0 {
			prev = recs[i-1].Hash
		}
		sum := sha256.Sum256([]byte(prev + "\n" + r.Payload))
		if r.PrevHash != prev || r.Hash != hex.EncodeToString(sum[:]) {
			t.Errorf("%d 番目のリンクがチェーンの計算式と違います", i)
		}
	}
	if checked, broken, err := s.VerifyAuditChain(ctx); err != nil || checked != 3 || broken != 0 {
		t.Errorf("検証結果が違います: checked=%d broken=%d err=%v", checked, broken, err)
	}
	// 古いレコードを削除しても、残った範囲は検証できる。
	if n, err := s.DeleteAuditBefore(ctx, recs[1].OccurredAt); err != nil || n != 1 {
		t.Fatalf("削除の結果が違います: n=%d err=%v", n, err)
	}
	if checked, broken, err := s.VerifyAuditChain(ctx); err != nil || checked != 2 || broken != 0 {
		t.Errorf("削除後の検証結果が違います: checked=%d broken=%d err=%v", checked, broken, err)
	}
	// レコードを書き換えると、その位置で検証が止まる。
	if _, err := s.db.Exec(`UPDATE audit_events SET payload = '{"a":9}' WHERE seq = ?`, recs[2].Seq); err != nil {
		t.Fatal(err)
	}
	if checked, broken, err := s.VerifyAuditChain(ctx); err != nil || checked != 1 || broken != recs[2].Seq {
		t.Errorf("改ざんを検出できません: checked=%d broken=%d err=%v", checked, broken, err)
	}
}

// 冪等性のための記録。request_id は一意。
func TestEvaluationRecords(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	now := time.Now()
	e := &Evaluation{ID: "evl_1", RequestID: "req-1", RequestHash: "h1", PolicyVersion: "p@1", Phase: "pre_llm", Decision: "BLOCK",
		ItemsJSON: "[]", ReasonsJSON: "[]", ResponseJSON: `{"decision":"BLOCK"}`, CreatedAt: now, LatencyMS: 0.5}
	if err := s.InsertEvaluation(ctx, e, &AuditEvent{Type: "evaluate.completed", Payload: payload(t, map[string]string{"decision": "BLOCK"})}); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertEvaluation(ctx, e, nil); !errors.Is(err, ErrConflict) {
		t.Errorf("同じ request_id を保存できました: %v", err)
	}
	// request_id のない審査は、何件でも保存できる。
	e.RequestID, e.ResponseJSON = "", ""
	for _, id := range []string{"evl_2", "evl_3"} {
		e.ID = id
		if err := s.InsertEvaluation(ctx, e, nil); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.EvaluationByRequestID(ctx, "req-1")
	if err != nil || got.ID != "evl_1" || got.ResponseJSON != `{"decision":"BLOCK"}` || got.Degraded {
		t.Fatalf("記録を読めません: %v %+v", err, got)
	}
	if _, err := s.EvaluationByRequestID(ctx, "req-2"); !errors.Is(err, ErrNotFound) {
		t.Errorf("存在しない request_id の扱いが違います: %v", err)
	}
	if n, err := s.DeleteEvaluationsBefore(ctx, now.Add(time.Hour)); err != nil || n != 3 {
		t.Errorf("削除の結果が違います: n=%d err=%v", n, err)
	}
	if n, err := s.DeleteEvaluationsBefore(ctx, now.Add(-time.Hour)); err != nil || n != 0 {
		t.Errorf("保持期間内のものを削除しました: n=%d err=%v", n, err)
	}
}

func newReview(id string, now time.Time) *Review {
	return &Review{ID: id, EvaluationID: "evl_" + id, PolicyVersion: "p@1", RequestHash: "h", Phase: "post_llm",
		ContextJSON: `{"user_id":"u1"}`, ReasonsJSON: `[{"rule":"tool.external_recipient","reason":"社外です"}]`,
		CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour)}
}

var reviewItems = []ReviewItem{{Index: 0, Kind: "tool_call", ToolCallID: "c1", Tool: "send_email", Decision: "HUMAN_REVIEW",
	RulesJSON: `["tool.external_recipient"]`, EvidenceJSON: `[{"rule":"tool.external_recipient","field":"args.to"}]`, Summary: "ツール: send_email / 宛先: a@example.com"}}

// 承認レコードの状態遷移。承認と却下は1回だけ成立する。
func TestReviewLifecycle(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	r := newReview("rev_1", now)
	created := AuditEvent{Type: "review.created", ReviewID: r.ID, Payload: payload(t, map[string]string{"review_id": r.ID})}
	if err := s.InsertReview(ctx, r, reviewItems, now, created); err != nil {
		t.Fatal(err)
	}
	got, items, err := s.GetReview(ctx, "rev_1")
	if err != nil || got.Status != StatusPending || got.DecidedAt != nil || len(items) != 1 || items[0].Summary != reviewItems[0].Summary {
		t.Fatalf("承認レコードを読めません: %v %+v %+v", err, got, items)
	}
	if got.ExpiresAt.Sub(got.CreatedAt) != 24*time.Hour {
		t.Errorf("有効期限が違います: %v", got.ExpiresAt)
	}
	if _, _, err := s.GetReview(ctx, "rev_none"); !errors.Is(err, ErrNotFound) {
		t.Errorf("存在しない承認IDの扱いが違います: %v", err)
	}
	if err := s.InsertReview(ctx, r, nil, time.Time{}, created); !errors.Is(err, ErrConflict) {
		t.Errorf("同じ承認IDを作成できました: %v", err)
	}

	decided := AuditEvent{Type: "review.decided", Payload: payload(t, map[string]string{"status": "approved"})}
	current, changed, err := s.DecideReview(ctx, "rev_1", StatusApproved, "yamada", "abcd1234", "確認済み", now.Add(time.Minute), decided)
	if err != nil || !changed || current != StatusApproved {
		t.Fatalf("承認に失敗しました: %v %s %v", err, current, changed)
	}
	// 承認済みのものをもう一度承認しても、状態は変わらない（200）。
	if current, changed, err = s.DecideReview(ctx, "rev_1", StatusApproved, "suzuki", "", "", now.Add(2*time.Minute), decided); err != nil || changed || current != StatusApproved {
		t.Errorf("再承認の扱いが違います: %v %s %v", err, current, changed)
	}
	// 承認済みのものを却下することはできない（409）。
	if current, changed, err = s.DecideReview(ctx, "rev_1", StatusRejected, "suzuki", "", "", now.Add(3*time.Minute), decided); err != nil || changed || current != StatusApproved {
		t.Errorf("承認後の却下の扱いが違います: %v %s %v", err, current, changed)
	}
	got, _, _ = s.GetReview(ctx, "rev_1")
	if got.DecidedBy != "yamada" || got.DecidedKeyFP != "abcd1234" || got.Comment != "確認済み" || got.DecidedAt == nil {
		t.Errorf("承認の記録が違います: %+v", got)
	}
	if _, _, err := s.DecideReview(ctx, "rev_none", StatusApproved, "yamada", "", "", now, decided); !errors.Is(err, ErrNotFound) {
		t.Errorf("存在しない承認IDの決定の扱いが違います: %v", err)
	}

	// 期限切れ。ハンドラーからの確認と、まとめての掃除。
	if err := s.InsertReview(ctx, newReview("rev_2", now), reviewItems, now, AuditEvent{Type: "review.created", Payload: "{}"}); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.ExpirePending(ctx, "rev_2", now.Add(23*time.Hour)); err != nil || changed {
		t.Errorf("有効期限内なのに期限切れにしました: %v %v", changed, err)
	}
	if changed, err := s.ExpirePending(ctx, "rev_2", now.Add(25*time.Hour)); err != nil || !changed {
		t.Errorf("期限切れにできません: %v %v", changed, err)
	}
	if current, changed, err := s.DecideReview(ctx, "rev_2", StatusApproved, "yamada", "", "", now.Add(26*time.Hour), decided); err != nil || changed || current != StatusExpired {
		t.Errorf("期限切れの承認の扱いが違います: %v %s %v", err, current, changed)
	}
	for _, id := range []string{"rev_3", "rev_4"} {
		if err := s.InsertReview(ctx, newReview(id, now), reviewItems, now, AuditEvent{Type: "review.created", Payload: "{}"}); err != nil {
			t.Fatal(err)
		}
	}
	if ids, err := s.ExpireReviews(ctx, now.Add(30*time.Hour)); err != nil || len(ids) != 2 {
		t.Errorf("まとめての期限切れが違います: %v %v", ids, err)
	}
	if n, err := s.CountPending(ctx); err != nil || n != 0 {
		t.Errorf("承認待ちの件数が違います: %d %v", n, err)
	}
	// 終状態になってからの日数で削除する。承認待ちは残す。
	if err := s.InsertReview(ctx, newReview("rev_5", now), reviewItems, now, AuditEvent{Type: "review.created", Payload: "{}"}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.DeleteReviewsBefore(ctx, now.Add(30*time.Second)); err != nil || n != 0 {
		t.Errorf("終状態になってからの日数が足りないものを削除しました: %d %v", n, err)
	}
	if n, err := s.DeleteReviewsBefore(ctx, now.Add(100*time.Hour)); err != nil || n != 4 {
		t.Errorf("削除の結果が違います: %d %v", n, err)
	}
	if got, _, err := s.GetReview(ctx, "rev_5"); err != nil || got.Status != StatusPending {
		t.Errorf("承認待ちのレコードが残っていません: %v %+v", err, got)
	}
	if _, _, err := s.GetReview(ctx, "rev_1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("削除済みの承認IDの扱いが違います: %v", err)
	}
	// 作成 5 件、決定 1 件、期限切れ 3 件。
	if checked, broken, err := s.VerifyAuditChain(ctx); err != nil || broken != 0 || checked != 9 {
		t.Errorf("監査ログが壊れています: checked=%d broken=%d err=%v", checked, broken, err)
	}
}

// 通知の送信待ち。再送の記録と、上限への到達。
func TestNotifications(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	for _, id := range []string{"rev_1", "rev_2"} {
		if err := s.InsertReview(ctx, newReview(id, now), reviewItems, now, AuditEvent{Type: "review.created", Payload: "{}"}); err != nil {
			t.Fatal(err)
		}
	}
	// 通知しない設定で作ったものは、送信待ちに入らない。
	if err := s.InsertReview(ctx, newReview("rev_3", now), reviewItems, time.Time{}, AuditEvent{Type: "review.created", Payload: "{}"}); err != nil {
		t.Fatal(err)
	}
	due, err := s.DueNotifications(ctx, now.Add(-time.Minute), 10)
	if err != nil || len(due) != 0 {
		t.Fatalf("時刻前に送信待ちに入っています: %v %+v", err, due)
	}
	due, err = s.DueNotifications(ctx, now, 10)
	if err != nil || len(due) != 2 || due[0].ReviewID != "rev_1" || due[0].ReviewStatus != StatusPending || due[0].Attempts != 0 {
		t.Fatalf("送信待ちが違います: %v %+v", err, due)
	}
	// 承認済みになった承認レコードは、状態とともにわかる。
	if _, _, err := s.DecideReview(ctx, "rev_1", StatusApproved, "yamada", "", "", now, AuditEvent{Type: "review.decided", Payload: "{}"}); err != nil {
		t.Fatal(err)
	}
	// 失敗したら再送の時刻を記録する。回数は増える。再送の時刻までは送信待ちに入らない。
	if err := s.NotificationsRetry(ctx, due[:1], now.Add(4*time.Second), "timeout"); err != nil {
		t.Fatal(err)
	}
	if early, err := s.DueNotifications(ctx, now, 10); err != nil || len(early) != 1 || early[0].ID != due[1].ID {
		t.Fatalf("再送の時刻前の送信待ちが違います: %v %+v", err, early)
	}
	due2, err := s.DueNotifications(ctx, now.Add(4*time.Second), 10)
	if err != nil || len(due2) != 2 || due2[0].ID != due[0].ID || due2[0].Attempts != 1 || due2[0].ReviewStatus != StatusApproved ||
		due2[1].ID != due[1].ID || due2[1].Attempts != 0 {
		t.Fatalf("再送の記録が違います: %v %+v", err, due2)
	}
	if err := s.NotificationsSent(ctx, due2, now, &AuditEvent{Type: "notify.sent", Payload: payload(t, map[string]int{"count": 2})}); err != nil {
		t.Fatal(err)
	}
	if due3, err := s.DueNotifications(ctx, now, 10); err != nil || len(due3) != 0 {
		t.Errorf("送信済みのものが残っています: %v %+v", err, due3)
	}
	// 再送の上限に達したものは、送信待ちから外れる。
	if err := s.InsertReview(ctx, newReview("rev_4", now), reviewItems, now, AuditEvent{Type: "review.created", Payload: "{}"}); err != nil {
		t.Fatal(err)
	}
	due4, err := s.DueNotifications(ctx, now.Add(5*time.Second), 10)
	if err != nil || len(due4) != 1 {
		t.Fatalf("送信待ちが違います: %v %+v", err, due4)
	}
	if err := s.NotificationsAbandoned(ctx, due4, now, "timeout", &AuditEvent{Type: "notify.failed", Payload: "{}"}); err != nil {
		t.Fatal(err)
	}
	if due5, err := s.DueNotifications(ctx, now.Add(time.Hour), 10); err != nil || len(due5) != 0 {
		t.Errorf("上限に達したものが残っています: %v %+v", err, due5)
	}
}
