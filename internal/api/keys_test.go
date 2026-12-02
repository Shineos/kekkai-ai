package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Shineos/kekkai-ai/internal/audit"
)

// findKeyEvent は、監査ログから指定した種別のイベントを探す（テストの確認用）。
func findKeyEvent(t *testing.T, h *harness, eventType string) []map[string]any {
	t.Helper()
	recs, err := h.st.AuditRecords(t.Context(), 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, r := range recs {
		if r.Type != eventType {
			continue
		}
		var v map[string]any
		if err := json.Unmarshal([]byte(r.Payload), &v); err != nil {
			t.Fatalf("監査イベントの payload を解析できません: %v", err)
		}
		out = append(out, v)
	}
	return out
}

// 管理APIが無効な環境（KEKKAI_ADMIN_KEYS 未設定）では、403 {admin_disabled:true} を返す。
// 既存のAPI（/v1/evaluations など）は変わらず使える。
func TestAdminKeysDisabled(t *testing.T) {
	h := newHarness(t, basePolicy, false, 50)
	h.adminKeys = nil
	h.restart()

	g := h.do(http.MethodGet, "/v1/admin/keys", adminKey, "")
	if g.status != http.StatusForbidden {
		t.Fatalf("無効環境での一覧: %d（期待 403）", g.status)
	}
	var body map[string]any
	if err := json.Unmarshal(g.body, &body); err != nil {
		t.Fatalf("JSON として解析できません: %v: %s", err, g.body)
	}
	if v, ok := body["admin_disabled"].(bool); !ok || !v {
		t.Errorf("応答に admin_disabled:true がありません: %s", g.body)
	}
	if _, hasErr := body["error"]; hasErr {
		t.Errorf("admin_disabled 応答に error が混ざっています: %s", g.body)
	}
	if g := h.do(http.MethodPost, "/v1/admin/keys", adminKey, `{"kind":"evaluator","label":"x"}`); g.status != http.StatusForbidden {
		t.Errorf("無効環境での発行: %d（期待 403）", g.status)
	}
	// 既存のAPIは無効化しない（設計 §2）。
	if g := h.do(http.MethodGet, "/v1/evaluations", evaluatorKey, ""); g.status != http.StatusOK {
		t.Errorf("既存APIへの影響: %d（期待 200）", g.status)
	}
}

// 管理APIは管理者キーが必要。キーなし・形式違いは 401、審査用・承認用キーは 403。
func TestAdminKeysAuth(t *testing.T) {
	h := newHarness(t, basePolicy, false, 50)

	if g := h.do(http.MethodGet, "/v1/admin/keys", "", ""); g.status != http.StatusUnauthorized {
		t.Errorf("キーなし: %d（期待 401）", g.status)
	}
	if g := h.do(http.MethodGet, "/v1/admin/keys", "wrong-key", ""); g.status != http.StatusUnauthorized {
		t.Errorf("キー不一致: %d（期待 401）", g.status)
	}
	if g := h.do(http.MethodGet, "/v1/admin/keys", evaluatorKey, ""); g.status != http.StatusForbidden {
		t.Errorf("審査用キー: %d（期待 403）", g.status)
	}
	if g := h.do(http.MethodGet, "/v1/admin/keys", approverKey, ""); g.status != http.StatusForbidden {
		t.Errorf("承認用キー: %d（期待 403）", g.status)
	}
	if g := h.do(http.MethodPost, "/v1/admin/keys", evaluatorKey, `{"kind":"evaluator","label":"x"}`); g.status != http.StatusForbidden {
		t.Errorf("審査用キーでの発行: %d（期待 403）", g.status)
	}
	// DB発行キーでも管理APIは使えない（admin は env 固定。権限昇格の経路を作らない）。
	// 審査用・承認用のキーとして有効なため、前段は必要な権限の種類を伝える（403）。
	g := h.do(http.MethodPost, "/v1/admin/keys", adminKey, `{"kind":"evaluator","label":"x"}`)
	if g.status != http.StatusCreated {
		t.Fatalf("発行: %d（期待 201）: %s", g.status, g.body)
	}
	var issued map[string]any
	if err := json.Unmarshal(g.body, &issued); err != nil {
		t.Fatal(err)
	}
	plain := issued["key"].(string)
	if g := h.do(http.MethodPost, "/v1/admin/keys", plain, `{"kind":"evaluator","label":"y"}`); g.status != http.StatusForbidden {
		t.Errorf("DB発行キーでの発行: %d（期待 403）", g.status)
	}
}

// kind と label のバリデーション。
func TestAdminKeysValidation(t *testing.T) {
	h := newHarness(t, basePolicy, false, 50)

	for name, tc := range map[string]struct {
		body   string
		status int
	}{
		// 本文が空（Content-Type なし）のときは、既存のAPIと同じく 415。
		"本文なし":      {"", http.StatusUnsupportedMediaType},
		"空オブジェクト":   {`{}`, http.StatusBadRequest},
		"kindなし":    {`{"label":"x"}`, http.StatusBadRequest},
		"kind不正":    {`{"kind":"admin","label":"x"}`, http.StatusBadRequest},
		"labelなし":   {`{"kind":"evaluator"}`, http.StatusBadRequest},
		"label空":    {`{"kind":"evaluator","label":"  "}`, http.StatusBadRequest},
		"label長すぎ":  {`{"kind":"evaluator","label":"` + strings.Repeat("あ", 101) + `"}`, http.StatusBadRequest},
		"label制御文字": {"{\"kind\":\"evaluator\",\"label\":\"a\\tb\"}", http.StatusBadRequest},
	} {
		if g := h.do(http.MethodPost, "/v1/admin/keys", adminKey, tc.body); g.status != tc.status {
			t.Errorf("%s: %d（期待 %d）: %s", name, g.status, tc.status, g.body)
		}
	}
	// 100文字のラベルは受け付ける。
	g := h.do(http.MethodPost, "/v1/admin/keys", adminKey, `{"kind":"evaluator","label":"`+strings.Repeat("あ", 100)+`"}`)
	if g.status != http.StatusCreated {
		t.Errorf("100文字のラベル: %d（期待 201）", g.status)
	}
}

// 発行 → 平文が1回だけ応答に現れる → 発行したキーで認証が通る → 一覧に平文はない →
// 失効 → 即時に認証できなくなる → 監査イベント（key.issued / key.revoked）が記録される。
func TestAdminKeysLifecycle(t *testing.T) {
	h := newHarness(t, basePolicy, false, 50)

	// 審査用キーを発行する。
	g := h.do(http.MethodPost, "/v1/admin/keys", adminKey, `{"kind":"evaluator","label":"MCPゲートウェイ用"}`)
	if g.status != http.StatusCreated {
		t.Fatalf("発行: %d（期待 201）: %s", g.status, g.body)
	}
	var issued map[string]any
	if err := json.Unmarshal(g.body, &issued); err != nil {
		t.Fatal(err)
	}
	plain := issued["key"].(string)
	keyID := issued["key_id"].(string)
	if !strings.HasPrefix(plain, "ek_") || len(plain) != 35 { // ek_ + 16進数32桁
		t.Errorf("平文の形式が違います: 長さ %d", len(plain))
	}
	if issued["key_prefix"] != plain[:8] {
		t.Errorf("prefix が平文の先頭8桁ではありません: %v", issued["key_prefix"])
	}
	if !strings.HasPrefix(keyID, "key_") {
		t.Errorf("key_id の形式が違います: %v", keyID)
	}
	// 平文は応答の中に1回だけ現れる。
	if n := strings.Count(string(g.body), plain); n != 1 {
		t.Errorf("平文が応答に %d 回現れています（期待 1）", n)
	}
	if issued["created_at"] == "" {
		t.Error("created_at がありません")
	}

	// 発行したキーで既存API（審査用キーの権限）が使える。
	if g := h.do(http.MethodGet, "/v1/evaluations", plain, ""); g.status != http.StatusOK {
		t.Errorf("発行したキーでの認証: %d（期待 200）", g.status)
	}

	// 一覧。平文は返さない（prefix のみ）。
	g = h.do(http.MethodGet, "/v1/admin/keys", adminKey, "")
	if g.status != http.StatusOK {
		t.Fatalf("一覧: %d（期待 200）", g.status)
	}
	if strings.Contains(string(g.body), plain) {
		t.Error("一覧の応答に平文が含まれています")
	}
	var list struct {
		Keys []struct {
			KeyID     string  `json:"key_id"`
			Kind      string  `json:"kind"`
			Label     string  `json:"label"`
			KeyPrefix string  `json:"key_prefix"`
			CreatedBy string  `json:"created_by"`
			CreatedAt string  `json:"created_at"`
			RevokedAt *string `json:"revoked_at"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(g.body, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Keys) != 1 || list.Keys[0].KeyID != keyID {
		t.Fatalf("一覧の内容が違います: %s", g.body)
	}
	if list.Keys[0].Kind != "evaluator" || list.Keys[0].KeyPrefix != plain[:8] {
		t.Errorf("一覧の種別・prefix が違います: %s", g.body)
	}
	if list.Keys[0].CreatedBy == "" || list.Keys[0].RevokedAt != nil {
		t.Errorf("一覧の作成者・状態が違います: %s", g.body)
	}

	// 失効。応答は key_id と revoked_at。
	g = h.do(http.MethodPost, "/v1/admin/keys/"+keyID+"/revoke", adminKey, "")
	if g.status != http.StatusOK {
		t.Fatalf("失効: %d（期待 200）: %s", g.status, g.body)
	}
	var revoked map[string]any
	if err := json.Unmarshal(g.body, &revoked); err != nil {
		t.Fatal(err)
	}
	if revoked["key_id"] != keyID || revoked["revoked_at"] == "" {
		t.Errorf("失効の応答が違います: %s", g.body)
	}
	// 失効は即時（キャッシュの期限を待たない）。
	if g := h.do(http.MethodGet, "/v1/evaluations", plain, ""); g.status != http.StatusUnauthorized {
		t.Errorf("失効後の認証: %d（期待 401）", g.status)
	}
	// 再失効はエラーにしない（結果は同じため）。
	if g := h.do(http.MethodPost, "/v1/admin/keys/"+keyID+"/revoke", adminKey, ""); g.status != http.StatusOK {
		t.Errorf("再失効: %d（期待 200）", g.status)
	}
	// ないキーの失効は 404。
	if g := h.do(http.MethodPost, "/v1/admin/keys/key_none/revoke", adminKey, ""); g.status != http.StatusNotFound {
		t.Errorf("ないキーの失効: %d（期待 404）", g.status)
	}

	// 監査イベント。payload に key_id・kind・label・管理者キーの指紋。平文は出さない。
	issuedEvents := findKeyEvent(t, h, audit.KeyIssued)
	if len(issuedEvents) != 1 {
		t.Fatalf("key.issued の件数: %d", len(issuedEvents))
	}
	if issuedEvents[0]["key_id"] != keyID || issuedEvents[0]["kind"] != "evaluator" ||
		issuedEvents[0]["label"] != "MCPゲートウェイ用" || issuedEvents[0]["admin_key_fp"] == "" {
		t.Errorf("key.issued の内容が違います: %v", issuedEvents[0])
	}
	revokedEvents := findKeyEvent(t, h, audit.KeyRevoked)
	if len(revokedEvents) != 1 { // 再失効では書かれない
		t.Fatalf("key.revoked の件数: %d", len(revokedEvents))
	}
	// 監査ログに平文が残っていないことを、監査レコード全体で確かめる。
	recs, err := h.st.AuditRecords(t.Context(), 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if strings.Contains(r.Payload, plain) {
			t.Error("監査ログに平文が含まれています")
		}
	}
	// ハッシュチェーンは壊れていない。
	if _, broken, err := h.st.VerifyAuditChain(t.Context()); err != nil || broken != 0 {
		t.Errorf("ハッシュチェーン: broken=%d err=%v", broken, err)
	}
}

// 承認用キーの発行と失効。発行した承認用キーは一覧の取得（GET /v1/reviews）ができ、
// 失効するとできなくなる。
func TestAdminKeysApproverKind(t *testing.T) {
	h := newHarness(t, basePolicy, false, 50)

	g := h.do(http.MethodPost, "/v1/admin/keys", adminKey, `{"kind":"approver","label":"承認チーム"}`)
	if g.status != http.StatusCreated {
		t.Fatalf("発行: %d（期待 201）: %s", g.status, g.body)
	}
	var issued map[string]any
	if err := json.Unmarshal(g.body, &issued); err != nil {
		t.Fatal(err)
	}
	plain := issued["key"].(string)
	if !strings.HasPrefix(plain, "ak_") {
		t.Errorf("承認用キーの接頭辞が違います: %v", issued["key_prefix"])
	}
	if g := h.do(http.MethodGet, "/v1/reviews?limit=1", plain, ""); g.status != http.StatusOK {
		t.Errorf("発行した承認用キーでの一覧: %d（期待 200）", g.status)
	}
	// 審査用キーの権限（/v1/reviews/{id} は両方）と、承認専用の操作には使えない。
	if g := h.do(http.MethodGet, "/v1/evaluations", plain, ""); g.status != http.StatusOK {
		t.Errorf("発行した承認用キーでの判定一覧: %d（期待 200）", g.status)
	}
	keyID := issued["key_id"].(string)
	if g := h.do(http.MethodPost, "/v1/admin/keys/"+keyID+"/revoke", adminKey, ""); g.status != http.StatusOK {
		t.Fatalf("失効: %d", g.status)
	}
	if g := h.do(http.MethodGet, "/v1/reviews?limit=1", plain, ""); g.status != http.StatusUnauthorized {
		t.Errorf("失効後の承認用キー: %d（期待 401）", g.status)
	}
}
