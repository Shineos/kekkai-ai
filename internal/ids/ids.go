// Package ids は、審査ID、承認ID、ハッシュの生成を担う。乱数は crypto/rand を使う。
package ids

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"
)

// RequestHash は、リクエスト本文のバイト列に対する SHA-256（16進数64文字）。
// 正規化や再シリアライズはしない。
func RequestHash(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// KeyFingerprint は、APIキーの SHA-256 の先頭8桁（16進数）。キーの全文はどこにも記録しない。
func KeyFingerprint(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:4])
}

// KeyHash は、APIキーを照合用にハッシュした値。
func KeyHash(key string) []byte {
	sum := sha256.Sum256([]byte(key))
	return sum[:]
}

// ReviewID は、承認ID（"rev_" + 16進数32桁）を作る。乱数は128ビット。
func ReviewID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "rev_" + hex.EncodeToString(b[:]), nil
}

var uuidState struct {
	mu     sync.Mutex
	lastMS int64
	seq    uint16
}

// EvaluationID は、審査ID（"evl_" + UUIDv7 の16進数32桁）を作る。
// UUIDv7 は時刻の順に並ぶ。同じミリ秒に作ったものは、続き番号で順序を保つ。
func EvaluationID() (string, error) {
	ms := time.Now().UnixMilli()
	uuidState.mu.Lock()
	switch {
	case ms <= uuidState.lastMS:
		// 同じミリ秒、または時計が少し戻ったとき。前の時刻を使って続き番号を進める。
		ms = uuidState.lastMS
		uuidState.seq++
	default:
		uuidState.seq = 0
	}
	if uuidState.seq > 0x0fff {
		// 続き番号は12ビット。1ミリ秒に4096件を超えたら、次のミリ秒に回す。
		ms++
		uuidState.seq = 0
	}
	uuidState.lastMS = ms
	seq := uuidState.seq
	uuidState.mu.Unlock()

	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	for i := 0; i < 6; i++ {
		b[i] = byte(ms >> (8 * (5 - i)))
	}
	// 12 ビットの乱数部の代わりに、同じミリ秒内の続き番号を使う（並びを一定にするため）。
	b[6] = byte(seq>>8)&0x0f | 0x70
	b[7] = byte(seq)
	b[8] = b[8]&0x3f | 0x80
	return "evl_" + hex.EncodeToString(b[:]), nil
}
