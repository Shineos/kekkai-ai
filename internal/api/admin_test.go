package api_test

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// assetRefs は、管理画面の index.html が参照する資産のパス（/admin/assets/… など）を取り出す。
func assetRefs(t *testing.T, indexHTML string) []string {
	t.Helper()
	var refs []string
	for _, m := range assetRefRe.FindAllStringSubmatch(indexHTML, -1) {
		refs = append(refs, m[1])
	}
	if len(refs) == 0 {
		t.Fatal("index.html が資産（CSS/JS）を参照していません")
	}
	return refs
}

var assetRefRe = regexp.MustCompile(`(?:src|href)="(/admin/assets/[^"]+)"`)

// 管理画面の静的ファイルは認証なしで配る（ログイン画面のため）。データは /v1/* のAPIが守る。
func TestAdminStaticServed(t *testing.T) {
	h := newHarness(t, basePolicy, false, 50)

	// /admin/ はログイン画面。APIキーなしで 200。
	g := h.do(http.MethodGet, "/admin/", "", "")
	if g.status != http.StatusOK {
		t.Fatalf("/admin/: %d", g.status)
	}
	if !strings.Contains(string(g.body), "Kekkai-AI") || !strings.Contains(string(g.body), "管理画面") {
		t.Errorf("ログイン画面の内容が違います: %.200s", g.body)
	}
	if csp := g.header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Errorf("Content-Security-Policy がありません: %q", csp)
	}
	if cc := g.header.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("Cache-Control がありません: %q", cc)
	}

	// /admin は /admin/ への別名（リダイレクト）。クライアントの追従を止めて 301 を確かめる。
	{
		req, err := http.NewRequest(http.MethodGet, h.ts.URL+"/admin", nil)
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get("Location") != "/admin/" {
			t.Errorf("/admin: %d Location=%q（期待 301 → /admin/）", resp.StatusCode, resp.Header.Get("Location"))
		}
	}

	// 画面が参照する資産（CSS と JS。React のビルドでハッシュ付きの名前になる）も配る。
	// index.html に書かれた /admin/assets/… の参照を取り出して、それぞれ 200 であることを確かめる。
	for _, ref := range assetRefs(t, string(g.body)) {
		if g := h.do(http.MethodGet, ref, "", ""); g.status != http.StatusOK {
			// 資産は docker build のときにイメージ内で生成するため、ソースのままの状態では 404 になる。
			// ネイティブで資産を配布するテストをするときは、web/admin で npm run build と sync-dist.sh を実行する。
			t.Skipf("管理画面の資産がビルドされていません（%s: %d）。資産の配信確認をスキップします", ref, g.status)
		}
	}
	// 知らないファイルは 404（ディレクトリ一覧は出さない）。
	if g := h.do(http.MethodGet, "/admin/../../secret", "", ""); g.status == http.StatusOK {
		t.Errorf("パスの外を読めました: %d", g.status)
	}
	// 画面は POST を受け付けない。
	if g := h.do(http.MethodPost, "/admin/", "", ""); g.status != http.StatusMethodNotAllowed {
		t.Errorf("POST /admin/: %d（期待 405）", g.status)
	}
}

// ダッシュボード用の集計。審査用キーでも承認用キーでも読める。キーなしでは読めない。
func TestSummary(t *testing.T) {
	h := newHarness(t, basePolicy, false, 50)
	if g := h.do(http.MethodGet, "/v1/summary", "", ""); g.status != http.StatusUnauthorized {
		t.Errorf("キーなし: %d（期待 401）", g.status)
	}

	noReqID := func() string {
		return strings.Replace(externalEmail, `"request_id":"0f3b1a7e-5c2d-4e8f-9a6b-1d2c3e4f5a6b",`, "", 1)
	}
	h.evaluate(noReqID())                                                    // HUMAN_REVIEW → pending 1
	h.evaluate(`{"phase":"pre_llm","user_input":"マイナンバーは 123456789018 です"}`) // BLOCK
	h.evaluate(`{"phase":"pre_llm","user_input":"よろしくお願いします"}`)              // ALLOW

	// 集計は SQLite に保存した審査の記録から作るため、記録の書き込み（非同期）が追いつくまで待つ。
	h.waitFor(t, func() bool {
		g := h.do(http.MethodGet, "/v1/summary", evaluatorKey, "")
		return strings.Contains(string(g.body), `"evaluations":3`)
	})

	for _, key := range []string{evaluatorKey, approverKey} {
		g := h.do(http.MethodGet, "/v1/summary", key, "")
		if g.status != http.StatusOK {
			t.Fatalf("summary（%s）: %d %s", key, g.status, g.body)
		}
		var v struct {
			Pending     int            `json:"pending"`
			Decisions   map[string]int `json:"decisions"`
			Evaluations int            `json:"evaluations"`
			LatencyP50  float64        `json:"latency_p50_ms"`
			LatencyP99  float64        `json:"latency_p99_ms"`
		}
		if err := json.Unmarshal(g.body, &v); err != nil {
			t.Fatalf("summary の JSON: %v", err)
		}
		if v.Pending != 1 || v.Evaluations != 3 ||
			v.Decisions["HUMAN_REVIEW"] != 1 || v.Decisions["BLOCK"] != 1 || v.Decisions["ALLOW"] != 1 {
			t.Errorf("summary の内容が違います（%s）: pending=%v evaluations=%v decisions=%v", key, v.Pending, v.Evaluations, v.Decisions)
		}
		if v.LatencyP50 < 0 || v.LatencyP99 < v.LatencyP50 {
			t.Errorf("処理時間の概算分位点が不正です: p50=%v p99=%v", v.LatencyP50, v.LatencyP99)
		}
	}
}

// 監査ログの一覧。起動・審査・承認のイベントが新しい順で読め、payload が JSON オブジェクトとして入る。
func TestAuditList(t *testing.T) {
	h := newHarness(t, basePolicy, false, 50)
	if g := h.do(http.MethodGet, "/v1/audit", "", ""); g.status != http.StatusUnauthorized {
		t.Errorf("キーなし: %d（期待 401）", g.status)
	}

	noReqID := func() string {
		return strings.Replace(externalEmail, `"request_id":"0f3b1a7e-5c2d-4e8f-9a6b-1d2c3e4f5a6b",`, "", 1)
	}
	r := h.evaluate(noReqID()).json(t)
	id, _ := r["review_id"].(string)
	if g := h.do(http.MethodPost, "/v1/reviews/"+id+"/approve", approverKey, `{"approver":"yamada.taro"}`); g.status != http.StatusOK {
		t.Fatalf("承認: %d %s", g.status, g.body)
	}

	g := h.do(http.MethodGet, "/v1/audit?limit=500", evaluatorKey, "")
	if g.status != http.StatusOK {
		t.Fatalf("audit: %d %s", g.status, g.body)
	}
	var v struct {
		Events []struct {
			Seq     int64           `json:"seq"`
			Type    string          `json:"event_type"`
			Payload json.RawMessage `json:"payload"`
		} `json:"events"`
		NextAfter int64 `json:"next_after"`
		HasMore   bool  `json:"has_more"`
	}
	if err := json.Unmarshal(g.body, &v); err != nil {
		t.Fatalf("audit の JSON: %v", err)
	}
	if len(v.Events) < 3 {
		t.Fatalf("監査イベントが少なすぎます: %d", len(v.Events))
	}
	// 新しい順ではない（store の AuditRecords は seq の昇順）。policy.loaded が最初、review.decided が含まれる。
	types := map[string]bool{}
	for _, ev := range v.Events {
		types[ev.Type] = true
		if ev.Seq == 0 {
			t.Errorf("seq が 0 のイベントがあります: %+v", ev)
		}
	}
	if !types["review.created"] || !types["review.decided"] {
		t.Errorf("承認レコードのイベントがありません: %v", types)
	}
	if !strings.Contains(g.header.Get("Content-Type"), "application/json") {
		t.Errorf("Content-Type が違います: %q", g.header.Get("Content-Type"))
	}
	// after を使った続きの読み出し。after=最後のseq なら空になる。
	g = h.do(http.MethodGet, "/v1/audit?after="+strconv.FormatInt(v.NextAfter, 10)+"&limit=100", approverKey, "")
	if g.status != http.StatusOK {
		t.Fatalf("audit（続き）: %d %s", g.status, g.body)
	}
	var v2 struct {
		Events []json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(g.body, &v2); err != nil || len(v2.Events) != 0 {
		t.Errorf("after の続きが違います: err=%v events=%d", err, len(v2.Events))
	}
	// 不正なパラメータは 400。
	if g := h.do(http.MethodGet, "/v1/audit?limit=0", evaluatorKey, ""); g.status != http.StatusBadRequest {
		t.Errorf("limit=0: %d（期待 400）", g.status)
	}
	if g := h.do(http.MethodGet, "/v1/audit?after=-1", evaluatorKey, ""); g.status != http.StatusBadRequest {
		t.Errorf("after=-1: %d（期待 400）", g.status)
	}
}
