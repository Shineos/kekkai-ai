package api_test

import (
	"net/http"
	"strings"
	"testing"
)

// pendingGauge は、メトリクスの承認待ち件数（kekkai_reviews_pending）の行を返す。
func pendingGauge(h *harness) string {
	m := h.do(http.MethodGet, "/metrics", evaluatorKey, "")
	for _, line := range strings.Split(string(m.body), "\n") {
		if strings.HasPrefix(line, "kekkai_reviews_pending") {
			return line
		}
	}
	return "kekkai_reviews_pending なし"
}

// 承認待ち件数のメトリクスは、承認待ちができたときと、承認・却下されたときにすぐ更新される。
// 1分ごとの定期更新だけだと、承認待ちができてから最大1分間は件数が増えないため。
// この模擬サーバーには定期更新のワーカーがないので、この試験で増減すれば、その場で更新されていることが分かる。
func TestPendingGauge(t *testing.T) {
	h := newHarness(t, basePolicy, false, 50)
	if got := pendingGauge(h); got != "kekkai_reviews_pending 0" {
		t.Fatalf("初期状態: %s", got)
	}

	// request_id のない審査で承認待ちができる。
	withoutID := strings.Replace(externalEmail, `"request_id":"0f3b1a7e-5c2d-4e8f-9a6b-1d2c3e4f5a6b",`, "", 1)
	r := h.evaluate(withoutID)
	first, _ := r.json(t)["review_id"].(string)
	if got := pendingGauge(h); got != "kekkai_reviews_pending 1" {
		t.Errorf("作成（request_id なし）: %s", got)
	}
	// request_id つきの審査（審査の記録と同じトランザクションで承認レコードを作る）でも同じ。
	r = h.evaluate(externalEmail)
	second, _ := r.json(t)["review_id"].(string)
	if got := pendingGauge(h); got != "kekkai_reviews_pending 2" {
		t.Errorf("作成（request_id あり）: %s", got)
	}
	// 同じ request_id の再送は承認レコードを作らないので、増えない。
	h.evaluate(externalEmail)
	if got := pendingGauge(h); got != "kekkai_reviews_pending 2" {
		t.Errorf("再送: %s", got)
	}

	// 承認と却下で減る。
	if g := h.do(http.MethodPost, "/v1/reviews/"+first+"/approve", approverKey, `{"approver":"yamada"}`); g.status != http.StatusOK {
		t.Fatalf("承認: %d %s", g.status, g.body)
	}
	if got := pendingGauge(h); got != "kekkai_reviews_pending 1" {
		t.Errorf("承認後: %s", got)
	}
	if g := h.do(http.MethodPost, "/v1/reviews/"+second+"/reject", approverKey, `{"approver":"yamada"}`); g.status != http.StatusOK {
		t.Fatalf("却下: %d %s", g.status, g.body)
	}
	if got := pendingGauge(h); got != "kekkai_reviews_pending 0" {
		t.Errorf("却下後: %s", got)
	}
	// 許可になる審査では変わらない。
	h.evaluate(`{"phase":"pre_llm","user_input":"こんにちは"}`)
	if got := pendingGauge(h); got != "kekkai_reviews_pending 0" {
		t.Errorf("許可: %s", got)
	}
}
