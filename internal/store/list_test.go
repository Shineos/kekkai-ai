package store

import (
	"context"
	"testing"
	"time"
)

// 一覧の照会。新しい順、絞り込み（状態・依頼者・ツール・深刻度）、総件数とページング。
func TestListReviews(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)

	mk := func(id, requester string, at time.Time) {
		r := newReview(id, at)
		r.ContextJSON = `{"user_id":"` + requester + `"}`
		ev := AuditEvent{Type: "review.created", ReviewID: r.ID, Payload: payload(t, map[string]string{"review_id": r.ID})}
		if err := s.InsertReview(ctx, r, reviewItems, at, ev); err != nil {
			t.Fatal(err)
		}
	}
	// 3件（新しい順で rev_c、rev_b、rev_a）。
	mk("rev_a", "u1", base)
	mk("rev_b", "u2", base.Add(time.Minute))
	mk("rev_c", "u1", base.Add(2*time.Minute))

	list := func(f ReviewFilter) ([]string, int) {
		rs, total, err := s.ListReviews(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(rs))
		for _, r := range rs {
			ids = append(ids, r.ID)
		}
		return ids, total
	}

	// 状態なし＝全件、新しい順。
	ids, total := list(ReviewFilter{Limit: 10})
	if total != 3 || len(ids) != 3 || ids[0] != "rev_c" || ids[1] != "rev_b" || ids[2] != "rev_a" {
		t.Fatalf("全件: total=%d ids=%v", total, ids)
	}
	// 依頼者。
	ids, total = list(ReviewFilter{Requester: "u1", Limit: 10})
	if total != 2 || len(ids) != 2 || ids[0] != "rev_c" || ids[1] != "rev_a" {
		t.Fatalf("依頼者: total=%d ids=%v", total, ids)
	}
	if ids, total = list(ReviewFilter{Requester: "u9", Limit: 10}); total != 0 || len(ids) != 0 {
		t.Fatalf("いない依頼者: total=%d ids=%v", total, ids)
	}
	// ツール（review_items の tool）。
	ids, total = list(ReviewFilter{Tool: "send_email", Limit: 10})
	if total != 3 {
		t.Fatalf("ツール: total=%d", total)
	}
	if _, total = list(ReviewFilter{Tool: "unknown_tool", Limit: 10}); total != 0 {
		t.Fatalf("いないツール: total=%d", total)
	}
	// ページング。total は limit と offset を無視した件数。
	ids, total = list(ReviewFilter{Limit: 2})
	if total != 3 || len(ids) != 2 || ids[0] != "rev_c" {
		t.Fatalf("1ページ目: total=%d ids=%v", total, ids)
	}
	ids, total = list(ReviewFilter{Limit: 2, Offset: 2})
	if total != 3 || len(ids) != 1 || ids[0] != "rev_a" {
		t.Fatalf("2ページ目: total=%d ids=%v", total, ids)
	}
	// 状態。pending 以外の絞り込み。
	if _, total = list(ReviewFilter{Status: StatusApproved, Limit: 10}); total != 0 {
		t.Fatalf("approved: total=%d", total)
	}
	if _, _, err := s.DecideReview(ctx, "rev_a", StatusApproved, "yamada", "fp01", "", base.Add(3*time.Minute), AuditEvent{Type: "review.decided", Payload: "{}"}); err != nil {
		t.Fatal(err)
	}
	ids, total = list(ReviewFilter{Status: StatusApproved, Limit: 10})
	if total != 1 || len(ids) != 1 || ids[0] != "rev_a" {
		t.Fatalf("approved の絞り込み: total=%d ids=%v", total, ids)
	}
	// 依頼者と状態の組み合わせ。
	ids, total = list(ReviewFilter{Status: StatusPending, Requester: "u1", Limit: 10})
	if total != 1 || len(ids) != 1 || ids[0] != "rev_c" {
		t.Fatalf("pending かつ依頼者: total=%d ids=%v", total, ids)
	}
	// 深刻度。付いていないものは一致しない。
	if _, total = list(ReviewFilter{Severity: "block", Limit: 10}); total != 0 {
		t.Fatalf("深刻度（未付与）: total=%d", total)
	}
}
