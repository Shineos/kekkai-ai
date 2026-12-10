package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// 承認待ちの一覧（GET /v1/reviews）。承認用キーでのみ読め、絞り込みとページングができる。
func TestReviewList(t *testing.T) {
	h := newHarness(t, basePolicy, false, 50)

	// 3件の承認待ちを作る。依頼者が違うものを含める。
	base := strings.Replace(externalEmail, `"request_id":"0f3b1a7e-5c2d-4e8f-9a6b-1d2c3e4f5a6b"`, `"request_id":"req-list-%d"`, 1)
	ids := make([]string, 0, 3)
	for i := 1; i <= 3; i++ {
		req := strings.Replace(base, "%d", string(rune('0'+i)), 1)
		switch i {
		case 2, 3:
			req = strings.Replace(req, `"user_id":"u12345"`, `"user_id":"u22222"`, 1)
		}
		v := h.evaluate(req).json(t)
		id, _ := v["review_id"].(string)
		if v["decision"] != "HUMAN_REVIEW" || id == "" {
			t.Fatalf("承認待ちができませんでした: %v", v["decision"])
		}
		ids = append(ids, id)
	}

	// 認証。キーなしは 401、審査用キーは 403（一覧は承認用キーでのみ読める）。
	if g := h.do(http.MethodGet, "/v1/reviews", "", ""); g.status != http.StatusUnauthorized {
		t.Errorf("キーなし: %d", g.status)
	}
	if g := h.do(http.MethodGet, "/v1/reviews", evaluatorKey, ""); g.status != http.StatusForbidden {
		t.Errorf("審査用キー: %d %s", g.status, g.body)
	}

	// 既定（status の指定なし）は pending のみ、新しい順。
	g := h.do(http.MethodGet, "/v1/reviews", approverKey, "")
	if g.status != http.StatusOK {
		t.Fatalf("%d %s", g.status, g.body)
	}
	v := g.json(t)
	reviews, _ := v["reviews"].([]any)
	if total, _ := v["total"].(float64); total != 3 || len(reviews) != 3 {
		t.Fatalf("total=%v reviews=%d", v["total"], len(reviews))
	}
	first, _ := reviews[0].(map[string]any)
	if first["status"] != "pending" || first["review_id"] != ids[len(ids)-1] {
		t.Errorf("新しい順ではありません: %v", first["review_id"])
	}
	if _, ok := first["items"].([]any); !ok {
		t.Errorf("項目がありません: %v", first)
	}

	// 依頼者で絞る。
	g = h.do(http.MethodGet, "/v1/reviews?requester=u22222", approverKey, "")
	v = g.json(t)
	if total, _ := v["total"].(float64); total != 2 || len(v["reviews"].([]any)) != 2 {
		t.Errorf("依頼者: total=%v", v["total"])
	}

	// ページング。total は limit と offset を無視した件数。
	g = h.do(http.MethodGet, "/v1/reviews?limit=2&offset=2", approverKey, "")
	v = g.json(t)
	reviews, _ = v["reviews"].([]any)
	total, _ := v["total"].(float64)
	limit, _ := v["limit"].(float64)
	offset, _ := v["offset"].(float64)
	if total != 3 || len(reviews) != 1 || limit != 2 || offset != 2 {
		t.Errorf("ページング: total=%v reviews=%d limit=%v offset=%v", total, len(reviews), limit, offset)
	}

	// 状態と誤った値。
	if g := h.do(http.MethodGet, "/v1/reviews?status=approved", approverKey, ""); g.status != http.StatusOK {
		t.Errorf("approved: %d %s", g.status, g.body)
	}
	if v := h.do(http.MethodGet, "/v1/reviews?status=approved", approverKey, "").json(t); len(v["reviews"].([]any)) != 0 {
		t.Errorf("approved の一覧に承認待ちが入っています")
	}
	if g := h.do(http.MethodGet, "/v1/reviews?status=maybe", approverKey, ""); g.status != http.StatusBadRequest || g.errorCode(t) != "invalid_request" {
		t.Errorf("status の誤り: %d %s", g.status, g.body)
	}
	if g := h.do(http.MethodGet, "/v1/reviews?limit=abc", approverKey, ""); g.status != http.StatusBadRequest {
		t.Errorf("limit の誤り: %d", g.status)
	}
	if g := h.do(http.MethodGet, "/v1/reviews?limit=101", approverKey, ""); g.status != http.StatusBadRequest {
		t.Errorf("limit の上限: %d", g.status)
	}

	// 承認すると pending の一覧から外れ、approved の一覧に現れる。
	if g := h.do(http.MethodPost, "/v1/reviews/"+ids[0]+"/approve", approverKey, `{"approver":"yamada"}`); g.status != http.StatusOK {
		t.Fatalf("承認: %d %s", g.status, g.body)
	}
	pendingTotal := func() float64 {
		v := h.do(http.MethodGet, "/v1/reviews?status=pending", approverKey, "").json(t)
		n, _ := v["total"].(float64)
		return n
	}
	approvedTotal := func() float64 {
		v := h.do(http.MethodGet, "/v1/reviews?status=approved", approverKey, "").json(t)
		n, _ := v["total"].(float64)
		return n
	}
	if n := pendingTotal(); n != 2 {
		t.Errorf("承認後の pending: total=%v", n)
	}
	if n := approvedTotal(); n != 1 {
		t.Errorf("approved: total=%v", n)
	}
}

// 追加の絞り込みと、軽い一覧のモード（include_items=false）。
// 作成時刻の範囲、承認IDの前方一致、項目を含めない一覧。
func TestReviewListFilters(t *testing.T) {
	h := newHarness(t, basePolicy, false, 50)
	for i := 1; i <= 3; i++ {
		req := strings.Replace(externalEmail, `"request_id":"0f3b1a7e-5c2d-4e8f-9a6b-1d2c3e4f5a6b"`, `"request_id":"req-filters-%d"`, 1)
		req = strings.Replace(req, "%d", string(rune('0'+i)), 1)
		if v := h.evaluate(req).json(t); v["decision"] != "HUMAN_REVIEW" {
			t.Fatalf("承認待ちになるはずです: %v", v["decision"])
		}
	}
	g := h.do(http.MethodGet, "/v1/reviews", approverKey, "")
	v := g.json(t)
	first := v["reviews"].([]any)[0].(map[string]any)
	id, _ := first["review_id"].(string)

	// 3 件が秒の境界をまたぐことがあるため、実際の作成時刻の最小・最大を使う。
	// 端の値は実在するので、境界を含むこと（>= / <=）も同時に確かめられる。
	var minTS, maxTS string
	for _, item := range v["reviews"].([]any) {
		ts, _ := item.(map[string]any)["created_at"].(string)
		if minTS == "" || ts < minTS {
			minTS = ts
		}
		if maxTS == "" || ts > maxTS {
			maxTS = ts
		}
	}
	if minTS == "" {
		t.Fatal("created_at を取得できませんでした")
	}

	// 承認IDの前方一致。
	total := func(query string) float64 {
		v := h.do(http.MethodGet, "/v1/reviews"+query, approverKey, "").json(t)
		n, _ := v["total"].(float64)
		return n
	}
	if g := h.do(http.MethodGet, "/v1/reviews?id_prefix="+id[:8], approverKey, ""); g.status != http.StatusOK {
		t.Fatalf("id_prefix %q: %d %s", id[:8], g.status, g.body)
	}
	if n := total("?id_prefix=" + id[:8]); n != 1 {
		t.Errorf("id_prefix: total=%v", n)
	}
	if n := total("?id_prefix=zzzz"); n != 0 {
		t.Errorf("一致しない前方一致: total=%v", n)
	}
	// 文字種の誤りは 400（半角英数字と _ 以外）。
	// （%zz のような不正なパーセント符号は、Go の URL 解析の段階でクエリ全体が捨てられるため届かない）
	for _, bad := range []string{"rev!x", strings.Repeat("a", 65)} {
		if g := h.do(http.MethodGet, "/v1/reviews?id_prefix="+bad, approverKey, ""); g.status != http.StatusBadRequest {
			t.Errorf("id_prefix %q: %d", bad, g.status)
		}
	}

	// 作成時刻の範囲。境界を含む（端の値は実在する）。
	if g := h.do(http.MethodGet, "/v1/reviews?created_after="+minTS+"&created_before="+maxTS, approverKey, ""); g.status != http.StatusOK {
		t.Fatalf("created の範囲: %d %s", g.status, g.body)
	}
	if n := total("?created_after=" + minTS + "&created_before=" + maxTS); n != 3 {
		t.Errorf("作成時刻の範囲: total=%v", n)
	}
	if n := total("?created_after=" + minTS); n != 3 {
		t.Errorf("作成時刻の下限（境界を含む）: total=%v", n)
	}
	if n := total("?created_before=" + maxTS); n != 3 {
		t.Errorf("作成時刻の上限（境界を含む）: total=%v", n)
	}
	if n := total("?created_after=2027-01-01T00:00:00Z"); n != 0 {
		t.Errorf("未来の作成時刻: total=%v", n)
	}
	if g := h.do(http.MethodGet, "/v1/reviews?created_after=nonsense", approverKey, ""); g.status != http.StatusBadRequest {
		t.Errorf("作成時刻の誤り: %d", g.status)
	}

	// 軽い一覧（include_items=false）。items が応答に入らず、単一の照会では items が載る。
	g = h.do(http.MethodGet, "/v1/reviews?include_items=false", approverKey, "")
	if strings.Contains(string(g.body), `"items"`) {
		t.Errorf("軽い一覧に items があります: %s", g.body)
	}
	if v := g.json(t); len(v["reviews"].([]any)) != 3 {
		t.Errorf("軽い一覧: %s", g.body)
	}
	reviewID := id
	g = h.do(http.MethodGet, "/v1/reviews/"+reviewID, evaluatorKey, "")
	if !strings.Contains(string(g.body), `"items"`) {
		t.Errorf("単一の照会に items がありません: %s", g.body)
	}
	// include_items の誤りは 400。
	if g := h.do(http.MethodGet, "/v1/reviews?include_items=maybe", approverKey, ""); g.status != http.StatusBadRequest {
		t.Errorf("include_items の誤り: %d", g.status)
	}
}

// 一覧の応答の形。単一の照会と同じ承認レコードが、reviews の配列に入る。
func TestReviewListShape(t *testing.T) {
	h := newHarness(t, basePolicy, false, 50)
	h.evaluate(externalEmail)
	g := h.do(http.MethodGet, "/v1/reviews?limit=1", approverKey, "")
	var v struct {
		Reviews []struct {
			ReviewID string `json:"review_id"`
			Status   string `json:"status"`
			Items    []any  `json:"items"`
			Reasons  []any  `json:"reasons"`
		} `json:"reviews"`
		Total  int `json:"total"`
		Limit  int `json:"limit"`
		Offset int `json:"offset"`
	}
	if err := json.Unmarshal(g.body, &v); err != nil {
		t.Fatalf("JSON として解析できません: %v: %s", err, g.body)
	}
	if v.Total != 1 || v.Limit != 1 || len(v.Reviews) != 1 || v.Reviews[0].Status != "pending" || len(v.Reviews[0].Items) != 1 || len(v.Reviews[0].Reasons) != 1 {
		t.Errorf("一覧の形が違います: %s", g.body)
	}
}

// 承認待ちの取り消し（POST /v1/reviews/{id}/cancel）。審査用キーで、pending だけを cancelled にする。
func TestReviewCancel(t *testing.T) {
	h := newHarness(t, basePolicy, false, 50)
	v := h.evaluate(externalEmail).json(t)
	id, _ := v["review_id"].(string)

	// 認証。キーなしは 401、承認用キーは 403（取り消しは呼び出し元＝審査用キーの操作）。
	if g := h.do(http.MethodPost, "/v1/reviews/"+id+"/cancel", "", ""); g.status != http.StatusUnauthorized {
		t.Errorf("キーなし: %d", g.status)
	}
	// 取り消しは呼び出し元＝審査用キーの操作。承認用キーでは一致するキーがないため 401。
	if g := h.do(http.MethodPost, "/v1/reviews/"+id+"/cancel", approverKey, ""); g.status != http.StatusUnauthorized {
		t.Errorf("承認用キー: %d", g.status)
	}
	// 取り消し。pending → cancelled。
	if g := h.do(http.MethodPost, "/v1/reviews/"+id+"/cancel", evaluatorKey, ""); g.status != http.StatusOK {
		t.Fatalf("取り消し: %d %s", g.status, g.body)
	}
	g := h.do(http.MethodPost, "/v1/reviews/"+id+"/cancel", evaluatorKey, "")
	v = g.json(t)
	if v["status"] != "cancelled" {
		t.Errorf("取り消し後の状態が違います: %v", v["status"])
	}
	// 再取り消しは 200、承認は 409。
	if g := h.do(http.MethodPost, "/v1/reviews/"+id+"/cancel", evaluatorKey, ""); g.status != http.StatusOK {
		t.Errorf("再取り消し: %d %s", g.status, g.body)
	}
	if g := h.do(http.MethodPost, "/v1/reviews/"+id+"/approve", approverKey, `{"approver":"yamada"}`); g.status != http.StatusConflict {
		t.Errorf("取り消し済みの承認: %d", g.status)
	}
	// pending の一覧から外れ、cancelled の一覧に現れる。
	if v := h.do(http.MethodGet, "/v1/reviews?status=pending", approverKey, "").json(t); totalOf(t, v) != 0 {
		t.Errorf("取り消し後の pending: %v", v["total"])
	}
	if v := h.do(http.MethodGet, "/v1/reviews?status=cancelled", approverKey, "").json(t); totalOf(t, v) != 1 {
		t.Errorf("cancelled の一覧: %v", v["total"])
	}
	// 存在しない承認IDは 404。
	if g := h.do(http.MethodPost, "/v1/reviews/rev_00000000000000000000000000000000/cancel", evaluatorKey, ""); g.status != http.StatusNotFound {
		t.Errorf("存在しない承認ID: %d", g.status)
	}
	// 監査イベントに review.cancelled が残る。
	recs, _ := h.st.AuditRecords(t.Context(), 0, 1000)
	found := false
	for _, rec := range recs {
		if rec.Type == "review.cancelled" {
			found = true
		}
	}
	if !found {
		t.Errorf("監査イベント review.cancelled がありません")
	}
}

// totalOf は、一覧の応答から total を取り出す。
func totalOf(t *testing.T, v map[string]any) int {
	t.Helper()
	n, _ := v["total"].(float64)
	return int(n)
}
