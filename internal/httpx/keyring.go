package httpx

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"sync"
	"time"
)

// DefaultKeyRingTTL は、DB発行キーのキャッシュの有効期間（設計 §5）。
// 発行・失効のAPIは Invalidate で即時に無効化するため、この期限は
// 「無効化を忘れたときのねんごろさ」の上限になる。
const DefaultKeyRingTTL = 30 * time.Second

// keyRingLoadTimeout は、DBからアクティブキーの一覧を読むときの待ち時間の上限。
const keyRingLoadTimeout = 2 * time.Second

// KeyRing は、静的なキーの集合（KeySet。環境変数）と、DBで発行・失効される動的なキーを
// 合成して認証に使うもの。動的なキーのハッシュ一覧は、有効期間つきのキャッシュで保持する
// （何もしないと認証のたびにDBを読むことになるため）。
// メモリ上では、静的・動的ともに SHA-256 のハッシュとしてだけ保持する。
type KeyRing struct {
	static *KeySet
	// load は、アクティブなDB発行キーのハッシュ（SHA-256 の生バイト）一覧を読む関数。
	// nil のときは、静的なキーだけを確かめる。
	load func(context.Context) ([][]byte, error)
	ttl  time.Duration
	// Now は、キャッシュの期限の判定に使う時計（テストで切り替える）。
	Now func() time.Time

	mu     sync.Mutex
	cached [][]byte  // 最後に読んだアクティブキーのハッシュ一覧
	loaded time.Time // cached を読んだ時刻。零値なら未読
}

// NewKeyRing は、静的なキーの集合と、DB発行キーの読み込み関数を合成して作る。
// static と load はどちらも nil を許す（その場合理由を区別せず一致しない）。
// ttl が 0 以下のときは DefaultKeyRingTTL を使う。
func NewKeyRing(static *KeySet, load func(context.Context) ([][]byte, error), ttl time.Duration) *KeyRing {
	if ttl <= 0 {
		ttl = DefaultKeyRingTTL
	}
	return &KeyRing{static: static, load: load, ttl: ttl}
}

// Authenticate は、リクエストのベアラートークンが、静的なキーか、アクティブなDB発行キーの
// どちらかと一致するかを調べる。一致したときは、キーの指紋（SHA-256 の先頭8桁）を返す。
// しなかったときは、理由を区別しない。比較は定時間で行い、どのキーに一致したかも
// 処理時間から分からないようにする（KeySet.Authenticate と同じ規約）。
func (k *KeyRing) Authenticate(r *http.Request) (string, bool) {
	if k == nil {
		return "", false
	}
	token, ok := bearerToken(r)
	if !ok {
		return "", false
	}
	sum := sha256.Sum256([]byte(token))
	matched := 0
	if k.static != nil {
		for _, h := range k.static.hashes {
			matched |= subtle.ConstantTimeCompare(sum[:], h)
		}
	}
	for _, h := range k.dynamicHashes(r.Context()) {
		matched |= subtle.ConstantTimeCompare(sum[:], h)
	}
	if matched != 1 {
		return "", false
	}
	return hex.EncodeToString(sum[:4]), true
}

// dynamicHashes は、アクティブなDB発行キーのハッシュ一覧を返す。
// キャッシュが有効な間は読み直さない。期限切れのときだけ読み、読めなかったときは
// 前回のキャッシュを使う（DBの一時的な障害で、既存のキーが認証できなくならないように）。
func (k *KeyRing) dynamicHashes(ctx context.Context) [][]byte {
	if k.load == nil {
		return nil
	}
	now := time.Now()
	if k.Now != nil {
		now = k.Now()
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if now.Sub(k.loaded) < k.ttl {
		return k.cached
	}
	lctx, cancel := context.WithTimeout(ctx, keyRingLoadTimeout)
	defer cancel()
	hashes, err := k.load(lctx)
	if err != nil {
		// 読めないときは、期限切れのキャッシュをそのまま使う。
		return k.cached
	}
	k.cached, k.loaded = hashes, now
	return k.cached
}

// Invalidate は、DB発行キーのキャッシュを破棄する。キーの発行・失効の直後に呼ぶことで、
// 次の認証が最新の一覧で行われる（失効がキャッシュの期限まで遅れないようにする。設計 §5）。
func (k *KeyRing) Invalidate() {
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.loaded = time.Time{} // 次の dynamicHashes で必ず読み直す
}
