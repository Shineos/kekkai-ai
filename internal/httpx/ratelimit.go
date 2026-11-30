package httpx

import (
	"sync"
	"time"
)

// RateLimiter は、APIキーごとのレート制限（トークンバケット）。
// 毎秒 rps 個のトークンを補充し、バースト（まとめて受け付ける数）はその2倍とする。
type RateLimiter struct {
	rps   float64
	burst float64

	mu        sync.Mutex
	buckets   map[string]*bucket
	lastSwept time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

const (
	// maxBuckets は、保持するバケットの数の上限。これを超えたら、使われていないものから捨てる。
	maxBuckets = 100000
	// bucketIdle は、この時間使われていないバケットを捨てる。
	bucketIdle = 10 * time.Minute
)

// NewRateLimiter は、毎秒 rps リクエストのレート制限を作る。
func NewRateLimiter(rps float64) *RateLimiter {
	if rps <= 0 {
		rps = 1
	}
	return &RateLimiter{rps: rps, burst: rps * 2, buckets: map[string]*bucket{}}
}

// Allow は、キー（APIキーの指紋）からのリクエスト1件を受け付けるかどうか。
func (l *RateLimiter) Allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now)
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= maxBuckets {
			return false // 保有数の上限に達している。新しいキーは受け付けない。
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rps)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// sweep は、しばらく使われていないバケットを捨てる。呼び出し側がロックを保持していること。
func (l *RateLimiter) sweep(now time.Time) {
	if now.Sub(l.lastSwept) < time.Minute {
		return
	}
	l.lastSwept = now
	for key, b := range l.buckets {
		if now.Sub(b.last) > bucketIdle {
			delete(l.buckets, key)
		}
	}
}
