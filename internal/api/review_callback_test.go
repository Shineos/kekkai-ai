package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/GuangxiZheng/kekkai-ai/internal/callback"
	"github.com/GuangxiZheng/kekkai-ai/internal/httpx"
)

// fakeCallback は、コールバックの受け先の模擬。届いたイベントを記録する。
type fakeCallback struct {
	mu     sync.Mutex
	events []callback.Event
}

func (f *fakeCallback) record(ev callback.Event) {
	f.mu.Lock()
	f.events = append(f.events, ev)
	f.mu.Unlock()
}

func (f *fakeCallback) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.events)
}

func (f *fakeCallback) last() callback.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.events[len(f.events)-1]
}

// 承認・却下・取り消しが確定したときに、コールバックが1回呼ばれること。
// 同じ状態への再要求（冪等の復唱）では呼ばれないこと。ラベルを設定したら、イベントに載ること。
func TestReviewDecisionCallback(t *testing.T) {
	// ラベルを指紋に対応させるため、api.Options.ApproverLabels を差し替える。
	h := newHarness(t, basePolicy, false, 50)
	const approverLabel = "承認者A"
	approverKeyFingerprint := httpx.NewKeySet([]string{approverKey}).Fingerprints()[0]
	h.setApproverLabels(map[string]string{approverKeyFingerprint: approverLabel})

	fake := &fakeCallback{}
	h.setDecisionCallback(fake.record)

	noReqID := func() string {
		return strings.Replace(externalEmail, `"request_id":"0f3b1a7e-5c2d-4e8f-9a6b-1d2c3e4f5a6b",`, "", 1)
	}
	v := h.evaluate(noReqID()).json(t)
	id, _ := v["review_id"].(string)

	// 承認で 1 回。
	if g := h.do(http.MethodPost, "/v1/reviews/"+id+"/approve", approverKey, `{"approver":"yamada.taro"}`); g.status != http.StatusOK {
		t.Fatalf("承認: %d %s", g.status, g.body)
	}
	// 再承認（冪等の復唱）では呼ばれない。
	if g := h.do(http.MethodPost, "/v1/reviews/"+id+"/approve", approverKey, `{"approver":"yamada.taro"}`); g.status != http.StatusOK {
		t.Fatalf("再承認: %d %s", g.status, g.body)
	}
	if fake.count() != 1 {
		t.Fatalf("コールバックの回数が違います: %d", fake.count())
	}
	ev := fake.last()
	if ev.Event != "review.approved" || ev.ReviewID != id || ev.Status != "approved" || ev.DecidedBy != "yamada.taro" || ev.ApproverLabel != approverLabel {
		t.Errorf("承認のイベントが違います: %+v", ev)
	}
	if ev.RequestHash == "" || ev.DecidedAt == "" {
		t.Errorf("request_hash と decided_at がありません: %+v", ev)
	}

	// 別の承認待ちを作り、却下と取り消しでも1回ずつ呼ばれること。
	r := h.evaluate(noReqID())
	id2, _ := r.json(t)["review_id"].(string)
	if g := h.do(http.MethodPost, "/v1/reviews/"+id2+"/reject", approverKey, `{"approver":"suzuki"}`); g.status != http.StatusOK {
		t.Fatalf("却下: %d %s", g.status, g.body)
	}
	if fake.count() != 2 || fake.last().Event != "review.rejected" {
		t.Errorf("却下のイベントが違います: %+v", fake.last())
	}
	r = h.evaluate(noReqID())
	id3, _ := r.json(t)["review_id"].(string)
	if g := h.do(http.MethodPost, "/v1/reviews/"+id3+"/cancel", evaluatorKey, ""); g.status != http.StatusOK {
		t.Fatalf("取り消し: %d %s", g.status, g.body)
	}
	if fake.count() != 3 || fake.last().Event != "review.cancelled" || fake.last().Status != "cancelled" {
		t.Errorf("取り消しのイベントが違います: %+v", fake.last())
	}

	// イベントの JSON に、審査対象の原文が入っていないこと。
	for _, ev := range func() []callback.Event {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.events
	}() {
		raw, _ := json.Marshal(ev)
		for _, secret := range []string{"tanaka@external.com", "顧客リスト"} {
			if strings.Contains(string(raw), secret) {
				t.Errorf("コールバックに原文が含まれています: %s", raw)
			}
		}
	}
}
