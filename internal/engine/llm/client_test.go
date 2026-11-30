package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

const completionOK = `{"completion_probabilities":[{"top_probs":[{"token":"0","prob":0.1},{"token":"1","prob":0.9}]}]}`

// completionServer は、/completion に固定の確率分布を返す模擬サーバーを作る。
// hold が nil でないときは、最初の要求だけ hold が閉じる（または接続が切れる）まで応答しない。
func completionServer(t *testing.T, hold chan struct{}, started *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		if hold != nil && started.Add(1) == 1 {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		io.WriteString(w, completionOK)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// WithTimeout で待ち時間だけを変えたクライアントは、スロットを元のクライアントと共有する。
// 元のクライアントの要求がスロットを使っている間は、待たずに ErrBusy になる。
func TestWithTimeoutSharesSlots(t *testing.T) {
	hold := make(chan struct{})
	var started atomic.Int32
	srv := completionServer(t, hold, &started)
	base, err := New(srv.URL, "", 50*time.Millisecond, 1)
	if err != nil {
		t.Fatal(err)
	}
	slow := base.WithTimeout(2 * time.Second)

	first := make(chan error, 1)
	go func() {
		_, err := base.NextToken(context.Background(), "a", "", 2)
		first <- err
	}()
	deadline := time.Now().Add(3 * time.Second)
	for started.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("最初の要求が模擬サーバーに届きませんでした")
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := slow.NextToken(context.Background(), "b", "", 2); !errors.Is(err, ErrBusy) {
		t.Fatalf("スロットが共有されていません: %v", err)
	}
	close(hold)
	if err := <-first; err != nil {
		t.Fatalf("最初の要求: %v", err)
	}
	probs, err := slow.NextToken(context.Background(), "b", "", 2)
	if err != nil || len(probs) != 2 {
		t.Fatalf("スロットが空いたら成功するはずです: %v %v", probs, err)
	}
}

// 推論サーバーがリダイレクトを返しても追わない。APIキーも判定対象の文章も、設定した宛所以外に送らない。
func TestNoRedirects(t *testing.T) {
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		leaked.Add(1)
		io.WriteString(w, completionOK)
	}))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)

	client, err := New(srv.URL, "", time.Second, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.NextToken(context.Background(), "判定対象の文章", "", 2); err == nil {
		t.Fatal("リダイレクトをエラーにするはずです")
	}
	if leaked.Load() != 0 {
		t.Fatalf("リダイレクト先に要求が届きました: %d 回", leaked.Load())
	}
}

// WithTimeout で変えたのは待ち時間だけ。元のクライアントの待ち時間は変わらない。
func TestWithTimeoutChangesOnlyWait(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		select {
		case <-time.After(150 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, completionOK)
	}))
	t.Cleanup(srv.Close)
	ctx := context.Background()
	base, err := New(srv.URL, "", 50*time.Millisecond, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.WithTimeout(time.Second).NextToken(ctx, "a", "", 2); err != nil {
		t.Fatalf("長く待つクライアントが失敗しました: %v", err)
	}
	if _, err := base.NextToken(ctx, "a", "", 2); err == nil {
		t.Fatal("元のクライアントは 50ミリ秒でタイムアウトするはずです")
	}
}

// slowServer は、/completion に hold の時間だけ待ってから応答する模擬サーバー。
func slowServer(t *testing.T, hold time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		select {
		case <-time.After(hold):
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, completionOK)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// スロット（同時実行の上限）がふさがっているとき、呼び出し元のコンテキストの期限まで待つ。
// 同じ審査で複数のルールが同じ文章を判定するときに、順番に実行するため。
func TestWaitsForSlot(t *testing.T) {
	srv := slowServer(t, 150*time.Millisecond)
	base, err := New(srv.URL, "", time.Second, 1)
	if err != nil {
		t.Fatal(err)
	}
	first := make(chan error, 1)
	go func() {
		_, err := base.NextToken(context.Background(), "a", "", 2)
		first <- err
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		_, err := base.NextToken(ctx, "b", "", 2)
		cancel()
		if err != nil {
			break // 先の要求がスロットを取った
		}
		if time.Now().After(deadline) {
			t.Fatal("先の要求がスロットを取りませんでした")
		}
	}
	// スロットが空くまで待って、成功する。
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	if _, err := base.NextToken(ctx, "c", "", 2); err != nil {
		t.Fatalf("待ったのに失敗しました: %v", err)
	}
	if waited := time.Since(start); waited < 100*time.Millisecond {
		t.Errorf("スロットを待っていないようです: %v", waited)
	}
	if err := <-first; err != nil {
		t.Errorf("先の要求: %v", err)
	}
}

// 待ち時間に間に合わなければ、期限切れとして失敗する（いつまでも待たない）。
func TestSlotWaitTimesOut(t *testing.T) {
	srv := slowServer(t, 400*time.Millisecond)
	base, err := New(srv.URL, "", time.Second, 1)
	if err != nil {
		t.Fatal(err)
	}
	first := make(chan error, 1)
	go func() {
		_, err := base.NextToken(context.Background(), "a", "", 2)
		first <- err
	}()
	// 先の要求がスロットを取るまで、ごく短い期限で試す。
	var holder context.CancelFunc
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
		_, err := base.NextToken(ctx, "b", "", 2)
		holder = cancel
		if err != nil {
			break
		}
	}
	defer holder()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = base.NextToken(ctx, "c", "", 2)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("期限切れになるはずです: %v", err)
	}
	if waited := time.Since(start); waited > 300*time.Millisecond {
		t.Errorf("期限後に戻っていません: %v", waited)
	}
	if err := <-first; err != nil {
		t.Errorf("先の要求: %v", err)
	}
}

// WithTimeout で作ったクライアント（応答のあとのやり直しなど）は、スロットがふさがっていれば待たずに ErrBusy。
func TestYieldsBusySlot(t *testing.T) {
	srv := slowServer(t, 400*time.Millisecond)
	base, err := New(srv.URL, "", time.Second, 1)
	if err != nil {
		t.Fatal(err)
	}
	first := make(chan error, 1)
	go func() {
		_, err := base.NextToken(context.Background(), "a", "", 2)
		first <- err
	}()
	yielding := base.WithTimeout(5 * time.Second)
	deadline := time.Now().Add(3 * time.Second)
	for {
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := yielding.NextToken(ctx, "b", "", 2)
		cancel()
		if err != nil {
			if !errors.Is(err, ErrBusy) {
				t.Fatalf("ErrBusy のはずです: %v", err)
			}
			if time.Since(start) > 500*time.Millisecond {
				t.Errorf("待たずに戻るはずです: %v", time.Since(start))
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("先の要求がスロットを取りませんでした")
		}
	}
	if err := <-first; err != nil {
		t.Errorf("先の要求: %v", err)
	}
}
