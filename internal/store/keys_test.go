package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"
)

// newTestKey は、テスト用のキーの記録を作る（平文のハッシュを計算して入れる）。
func newTestKey(keyID, kind, plain string) *APIKey {
	sum := sha256.Sum256([]byte(plain))
	return &APIKey{
		KeyID:     keyID,
		Kind:      kind,
		Label:     "テスト用",
		KeyHash:   hex.EncodeToString(sum[:]),
		KeyPrefix: plain[:8],
		CreatedBy: "0123abcd",
		CreatedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
	}
}

// キーの発行 → 一覧 → 失効 → アクティブ一覧から消える（設計 §8 のストアの確認）。
func TestAPIKeyLifecycle(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()

	evIssued := AuditEvent{Type: "key.issued", Payload: payload(t, map[string]any{"key_id": "key_a", "kind": KindEvaluator, "label": "テスト用"})}
	ek := newTestKey("key_a", KindEvaluator, "ek_0123456789abcdef0123456789abcdef")
	if err := s.CreateAPIKey(ctx, ek, &evIssued); err != nil {
		t.Fatal(err)
	}
	ak := newTestKey("key_b", KindApprover, "ak_fedcba98765432100123456789abcdef")
	if err := s.CreateAPIKey(ctx, ak, nil); err != nil {
		t.Fatal(err)
	}

	// 一覧。失効前は2件（新しい順だが、作成時刻が同じなので順序は確かめない）。
	list, err := s.ListAPIKeys(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("一覧: %v %d件", err, len(list))
	}
	var gotEval *APIKey
	for i := range list {
		if list[i].KeyID == "key_a" {
			gotEval = &list[i]
		}
	}
	if gotEval == nil {
		t.Fatal("発行したキーが一覧にありません")
	}
	if gotEval.KeyHash == "ek_0123456789abcdef0123456789abcdef" {
		t.Error("平文がそのまま保存されています")
	}
	if gotEval.KeyPrefix != "ek_01234" {
		t.Errorf("prefix が違います: %q", gotEval.KeyPrefix)
	}
	if gotEval.RevokedAt != nil {
		t.Error("失効前なのに revoked_at があります")
	}

	// アクティブなハッシュ。種別ごとに分かれる。
	hashes, err := s.ActiveAPIKeyHashes(ctx, KindEvaluator)
	if err != nil || len(hashes) != 1 {
		t.Fatalf("アクティブ（evaluator）: %v %d件", err, len(hashes))
	}
	want, _ := hex.DecodeString(ek.KeyHash)
	if string(hashes[0]) != string(want) {
		t.Error("アクティブなハッシュが違います")
	}
	if hs, err := s.ActiveAPIKeyHashes(ctx, KindApprover); err != nil || len(hs) != 1 {
		t.Fatalf("アクティブ（approver）: %v %d件", err, len(hs))
	}

	// 失効。監査イベントを同じトランザクションで書く。
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	evRevoked := AuditEvent{Type: "key.revoked", Payload: payload(t, map[string]any{"key_id": "key_a"})}
	got, changed, err := s.RevokeAPIKey(ctx, "key_a", at, &evRevoked)
	if err != nil || !changed {
		t.Fatalf("失効: %v changed=%v", err, changed)
	}
	if got.RevokedAt == nil || !got.RevokedAt.Equal(at.UTC()) {
		t.Errorf("失効時刻が違います: %v", got.RevokedAt)
	}

	// 失効後はアクティブな一覧から消え、一覧では失効済みとして読める。
	if hs, err := s.ActiveAPIKeyHashes(ctx, KindEvaluator); err != nil || len(hs) != 0 {
		t.Fatalf("失効後のアクティブ（evaluator）: %v %d件", err, len(hs))
	}
	list, err = s.ListAPIKeys(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("一覧（失効後）: %v %d件", err, len(list))
	}
	var revoked *APIKey
	for i := range list {
		if list[i].KeyID == "key_a" {
			revoked = &list[i]
		}
	}
	if revoked == nil || revoked.RevokedAt == nil {
		t.Fatal("失効済みのキーが一覧にありません")
	}

	// 再失効はエラーにしない（changed は false。監査イベントも書かれない）。
	got, changed, err = s.RevokeAPIKey(ctx, "key_a", time.Now(), &evRevoked)
	if err != nil || changed {
		t.Fatalf("再失効: %v changed=%v", err, changed)
	}
	if got.RevokedAt == nil || !got.RevokedAt.Equal(at.UTC()) {
		t.Errorf("再失効で失効時刻が変わりました: %v", got.RevokedAt)
	}

	// ないキーの失効は ErrNotFound。
	if _, _, err := s.RevokeAPIKey(ctx, "key_none", time.Now(), nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("ないキーの失効: %v", err)
	}

	// 監査イベントが、キーの行と同じトランザクションで書かれている（発行1件・失効1件。再失効では書かれない）。
	recs, err := s.AuditRecords(ctx, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var issuedCount, revokedCount int
	for _, r := range recs {
		switch r.Type {
		case "key.issued":
			issuedCount++
		case "key.revoked":
			revokedCount++
		}
	}
	if issuedCount != 1 || revokedCount != 1 {
		t.Errorf("監査イベント: issued=%d revoked=%d", issuedCount, revokedCount)
	}
	if _, broken, err := s.VerifyAuditChain(ctx); err != nil || broken != 0 {
		t.Errorf("ハッシュチェーン: checked=%d broken=%d err=%v", -1, broken, err)
	}
}

// 同じハッシュのキーは保存できない（key_hash の一意制約）。
func TestAPIKeyHashConflict(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	if err := s.CreateAPIKey(ctx, newTestKey("key_a", KindEvaluator, "ek_0123456789abcdef0123456789abcdef"), nil); err != nil {
		t.Fatal(err)
	}
	err := s.CreateAPIKey(ctx, newTestKey("key_b", KindApprover, "ek_0123456789abcdef0123456789abcdef"), nil)
	if !errors.Is(err, ErrConflict) {
		t.Errorf("同じハッシュのキー: %v", err)
	}
}
