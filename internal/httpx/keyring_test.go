package httpx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http/httptest"
	"testing"
	"time"
)

// keyRingEnv は、静的なキー1つと DB発行キー1つを持つ KeyRing と、その読み込み関数の模擬。
type keyRingEnv struct {
	ring   *KeyRing
	dbKey  string
	hashes [][]byte // DBから返すアクティブキーのハッシュ一覧（失効の再現で書き換える）
	err    error    // nil でなければ、読み込みが失敗したものとする
	calls  int      // 読み込み関数が呼ばれた回数（キャッシュの確認用）
	now    time.Time
}

// newKeyRingEnv は、静的なキー（ek_env…）と DB発行キー（ek_db…）を用意する。
func newKeyRingEnv() *keyRingEnv {
	dbKey := "ek_db0123456789abcdef0123456789abcdef"
	sum := sha256.Sum256([]byte(dbKey))
	e := &keyRingEnv{
		dbKey:  dbKey,
		hashes: [][]byte{sum[:]},
		now:    time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC),
	}
	e.ring = NewKeyRing(NewKeySet([]string{"ek_env0123456789abcdef0123456789abcdef"}),
		func(context.Context) ([][]byte, error) {
			e.calls++
			if e.err != nil {
				return nil, e.err
			}
			return e.hashes, nil
		}, 30*time.Second)
	e.ring.Now = func() time.Time { return e.now }
	return e
}

func authRing(e *keyRingEnv, key string) (string, bool) {
	r := httptest.NewRequest("POST", "/v1/evaluate", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	return e.ring.Authenticate(r)
}

// 認証の確認: env キーも DB発行キーも通り、知らないキーは通らない。
// 指紋は env・DB で同じ規約（SHA-256 の先頭8桁）。
func TestKeyRingAuthenticate(t *testing.T) {
	e := newKeyRingEnv()
	fp, ok := authRing(e, e.dbKey)
	if !ok {
		t.Fatal("DB発行キーで認証できません")
	}
	sum := sha256.Sum256([]byte(e.dbKey))
	if fp != hex.EncodeToString(sum[:4]) {
		t.Errorf("指紋が違います: %q", fp)
	}
	if _, ok := authRing(e, "ek_env0123456789abcdef0123456789abcdef"); !ok {
		t.Error("環境変数のキーで認証できません")
	}
	if _, ok := authRing(e, "ek_unknown"); ok {
		t.Error("知らないキーで認証できてしまいました")
	}
	// 読み込みは最初の1回だけ（キャッシュ）。
	if e.calls != 1 {
		t.Errorf("DBを読んだ回数: %d", e.calls)
	}
}

// キャッシュの有効期間内は読み直さず、期限が過ぎたら読み直す。
func TestKeyRingCacheTTL(t *testing.T) {
	e := newKeyRingEnv()
	for i := 0; i < 3; i++ {
		if _, ok := authRing(e, e.dbKey); !ok {
			t.Fatal("認証できません")
		}
	}
	if e.calls != 1 {
		t.Fatalf("有効期間内に読み直しています: %d回", e.calls)
	}
	e.now = e.now.Add(31 * time.Second)
	if _, ok := authRing(e, e.dbKey); !ok {
		t.Fatal("期限後に認証できません")
	}
	if e.calls != 2 {
		t.Errorf("期限後の読み直し: %d回", e.calls)
	}
}

// 失効・発行の即時反映: Invalidate のあとは、キャッシュの期限が残っていても最新の一覧で確かめる。
func TestKeyRingInvalidate(t *testing.T) {
	e := newKeyRingEnv()
	if _, ok := authRing(e, e.dbKey); !ok {
		t.Fatal("認証できません")
	}
	// 失効した（DB発行キーがアクティブでなくなった）。
	e.hashes = nil
	// Invalidate しないままでは、キャッシュが効いたまま残る。
	e.now = e.now.Add(10 * time.Second)
	if _, ok := authRing(e, e.dbKey); !ok {
		t.Fatal("キャッシュが残っている間に認証できなくなりました")
	}
	// Invalidate すると即時に反映される。
	e.ring.Invalidate()
	if _, ok := authRing(e, e.dbKey); ok {
		t.Error("失効したキーで認証できてしまいました")
	}
	if e.calls != 2 {
		t.Errorf("読み直しの回数: %d", e.calls)
	}
	// 発行の即時反映も同じ経路（Invalidate のあとの読み直しで、新しいキーが通る）。
	newKey := "ek_new0123456789abcdef0123456789abcdef"
	sum := sha256.Sum256([]byte(newKey))
	e.hashes = [][]byte{sum[:]}
	e.ring.Invalidate()
	if _, ok := authRing(e, newKey); !ok {
		t.Error("発行したキーで認証できません")
	}
}

// DBが読めないときは、前回のキャッシュで認証を続ける（既存のキーが使えなくならないように）。
// キャッシュが空のときは、静的なキーだけが通る。
func TestKeyRingLoaderError(t *testing.T) {
	e := newKeyRingEnv()
	if _, ok := authRing(e, e.dbKey); !ok {
		t.Fatal("認証できません")
	}
	e.err = errors.New("DBに接続できません")
	e.now = e.now.Add(31 * time.Second)
	if _, ok := authRing(e, e.dbKey); !ok {
		t.Error("DBの障害中に既存のキーで認証できなくなりました")
	}
	// キャッシュが空のまま読めないときは、静的なキーだけが通る。
	e2 := newKeyRingEnv()
	e2.err = errors.New("DBに接続できません")
	if _, ok := authRing(e2, "ek_env0123456789abcdef0123456789abcdef"); !ok {
		t.Error("静的なキーで認証できません")
	}
	if _, ok := authRing(e2, e2.dbKey); ok {
		t.Error("読めないDB発行キーで認証できてしまいました")
	}
}
