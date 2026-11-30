package callback

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// 署名の検証。X-Kekkai-Signature は「t=<unix>,v1=<HMAC-SHA256(token, "<unix>.<body>")>」の形。
// 呼び出し元の検証と同じ手順で一致すること。
func TestSign(t *testing.T) {
	token := "callback-token-0123456789abcdef"
	body := []byte(`{"event":"review.approved"}`)
	ts := "1771000000"
	sig := Sign(token, ts, body)
	if got := "t=" + ts + ",v1="; !strings.HasPrefix(sig, got) {
		t.Fatalf("署名の形が違います: %s", sig)
	}
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(ts + "." + string(body)))
	want := hex.EncodeToString(mac.Sum(nil))
	if !strings.HasSuffix(sig, want) {
		t.Errorf("署名が違います: %s（期待 …%s）", sig, want[len(want)-12:])
	}
	if other := Sign("another-token", ts, body); other == sig {
		t.Errorf("別の鍵で同じ署名になりました")
	}
}

// コールバックの送信。署名と本文が届き、2xx で成功とみなす。
// 失敗のときは間隔を伸ばして再試行し、上限に達したら諦める。
func TestDelivery(t *testing.T) {
	var mu sync.Mutex
	var bodies, signatures []string
	attempt := 0
	failures := 1 // 最初の1回だけ失敗させる
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		signatures = append(signatures, r.Header.Get("X-Kekkai-Signature"))
		attempt++
		cur := attempt
		mu.Unlock()
		if cur <= failures {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	n := New(srv.URL, "callback-token-0123456789abcdef", srv.Client(), testLogger())
	n.backoff = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go n.Run(ctx)
	n.Enqueue(Event{Event: "review.approved", ReviewID: "rev_a", Status: "approved", DecidedBy: "yamada",
		DecidedByFP: "fp01", DecidedAt: "2026-11-26T00:00:00Z", RequestHash: "hash-1",
		EvaluationID: "evl_1", PolicyVersion: "p@1"})
	n.Enqueue(Event{Event: "review.cancelled", ReviewID: "rev_b", Status: "cancelled"})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := len(bodies) >= 3
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	// 2 イベント目は 1 回で成功。1 イベント目は失敗→再試行で計 2 回。合計 3 リクエスト。
	if len(bodies) != 3 {
		t.Fatalf("リクエスト数が違います: %d（%v）", len(bodies), bodies)
	}
	var ev1, ev2 Event
	if err := json.Unmarshal([]byte(bodies[0]), &ev1); err != nil || ev1.ReviewID != "rev_a" || ev1.RequestHash != "hash-1" {
		t.Fatalf("1 リクエスト目が違います: %v %s", err, bodies[0])
	}
	if err := json.Unmarshal([]byte(bodies[2]), &ev2); err != nil || ev2.ReviewID != "rev_b" || ev2.Status != "cancelled" {
		t.Errorf("2 リクエスト目が違います: %v %s", err, bodies[2])
	}
	if !verifySig(signatures[0], "callback-token-0123456789abcdef", bodies[0]) {
		t.Errorf("署名の検証に失敗しました: %s", signatures[0])
	}
	if !verifySig(signatures[1], "callback-token-0123456789abcdef", bodies[1]) {
		t.Errorf("再試行の署名の検証に失敗しました: %s", signatures[1])
	}
}

// どこにも届かないURLでも、再試行の上限で諦めて Run が止まらないこと。
func TestDeliveryGivesUp(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	url := closed.URL
	closed.Close() // つながらないサーバー
	n := New(url, "token", closed.Client(), testLogger())
	n.backoff = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		n.Run(ctx)
		close(done)
	}()
	n.Enqueue(Event{Event: "review.approved", ReviewID: "rev_x", Status: "approved"})
	time.Sleep(200 * time.Millisecond) // 諦めるまで待つ
	select {
	case n.queue <- Event{Event: "review.approved", ReviewID: "rev_y", Status: "approved"}:
	default:
		t.Fatal("キューが詰まっています")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run が止まりません")
	}
}

// verifySig は、受け取り側の検証と同じ手順で署名を確かめる。
func verifySig(header, token, body string) bool {
	var ts, macHex string
	for _, part := range strings.Split(header, ",") {
		k, v, found := strings.Cut(part, "=")
		if !found {
			continue
		}
		switch k {
		case "t":
			ts = v
		case "v1":
			macHex = v
		}
	}
	if ts == "" || macHex == "" {
		return false
	}
	m := hmac.New(sha256.New, []byte(token))
	m.Write([]byte(ts + "." + body))
	return hmac.Equal([]byte(macHex), []byte(hex.EncodeToString(m.Sum(nil))))
}
