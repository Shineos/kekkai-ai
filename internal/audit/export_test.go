package audit

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Shineos/kekkai-ai/internal/store"
)

// exportReaderFake は、監査ログの模擬。seq の昇順で並んだ記録を返す。
type exportReaderFake struct {
	mu           sync.Mutex
	records      []store.AuditRecord
	lastSeqCalls atomic.Int64 // AuditLastSeq が呼ばれた回数（ワーカーが開始位置を決めたかの確認用）
}

// add は、次の seq で記録を1件追加する。
func (f *exportReaderFake) add(eventType string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, store.AuditRecord{Seq: int64(len(f.records) + 1), Type: eventType, Payload: "{}"})
}

func (f *exportReaderFake) AuditLastSeq(context.Context) (int64, error) {
	f.lastSeqCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	return int64(len(f.records)), nil
}

func (f *exportReaderFake) AuditRecords(_ context.Context, after int64, limit int) ([]store.AuditRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.AuditRecord
	for _, r := range f.records {
		if r.Seq > after {
			out = append(out, r)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}

// sinkFake は、書き出しの受け先の模擬。fail が true のあいだは失敗する。
type sinkFake struct {
	fail atomic.Bool
	mu   sync.Mutex
	seqs []int64 // 書き出せた順
}

func (s *sinkFake) Export(_ context.Context, records []store.AuditRecord) error {
	if s.fail.Load() {
		return errors.New("collector down")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range records {
		s.seqs = append(s.seqs, r.Seq)
	}
	return nil
}

func (s *sinkFake) Shutdown(context.Context) error { return nil }

// exported は、書き出せた seq を順に返す。
func (s *sinkFake) exported() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seqs)
}

// exportCounter は、書き出しの結果（exported / dropped）の件数を集計する。
type exportCounter struct {
	exported atomic.Int64
	dropped  atomic.Int64
}

func (c *exportCounter) add(result string, n int) {
	if result == dropped {
		c.dropped.Add(int64(n))
		return
	}
	c.exported.Add(int64(n))
}

func newTestExporter(r *exportReaderFake, sink Sink, counts *exportCounter) *Exporter {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewExporter(r, sink, log, counts.add, 5*time.Millisecond)
}

// start は、書き出しのワーカーを起動し、それを止める関数を返す（テストの終了時にも止める）。
func start(t *testing.T, e *Exporter) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		e.Run(ctx)
		close(done)
	}()
	var once sync.Once
	stop = func() {
		t.Helper()
		once.Do(func() {
			cancel()
			<-done
		})
	}
	t.Cleanup(stop)
	return stop
}

// waitUntil は、条件が成り立つまで待つ（3秒で諦める）。
func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("状態が変わりませんでした")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// 書き出しは、起動より後の記録だけを、seq の昇順で行う。止めたあとに増えた分は Drain で書き出す。
func TestExporterExportsNewRecordsInOrder(t *testing.T) {
	r := &exportReaderFake{}
	r.add(PolicyLoaded) // 起動より前の記録。書き出さない。
	sink := &sinkFake{}
	var counts exportCounter
	e := newTestExporter(r, sink, &counts)
	stop := start(t, e)
	waitUntil(t, func() bool { return r.lastSeqCalls.Load() >= 1 }) // 開始位置が決まってから記録を増やす

	r.add(ReviewCreated) // seq 2
	r.add(ReviewDecided) // seq 3
	waitUntil(t, func() bool { return len(sink.exported()) == 2 })
	r.add(NotifySent) // seq 4
	waitUntil(t, func() bool { return len(sink.exported()) == 3 })

	// 止めたあと（次の確認の前）に増えた分は、Drain で書き出す。
	stop()
	r.add(NotifyFailed) // seq 5
	e.Drain(context.Background())

	if got := sink.exported(); !slices.Equal(got, []int64{2, 3, 4, 5}) {
		t.Errorf("書き出した seq が違います: %v", got)
	}
	if counts.exported.Load() != 4 || counts.dropped.Load() != 0 {
		t.Errorf("結果の集計が違います: exported=%d dropped=%d", counts.exported.Load(), counts.dropped.Load())
	}
}

// 書き出しに失敗した分は再送しない。回復後の記録だけを書き出す。
func TestExporterDropsFailedBatch(t *testing.T) {
	r := &exportReaderFake{}
	r.add(PolicyLoaded)
	sink := &sinkFake{}
	sink.fail.Store(true)
	var counts exportCounter
	stop := start(t, newTestExporter(r, sink, &counts))
	waitUntil(t, func() bool { return r.lastSeqCalls.Load() >= 1 }) // 開始位置が決まってから記録を増やす

	r.add(ReviewCreated) // 書き出し先が失敗しているあいだの記録
	r.add(ReviewDecided)
	waitUntil(t, func() bool { return counts.dropped.Load() >= 2 })

	sink.fail.Store(false)
	r.add(NotifySent) // seq 4
	waitUntil(t, func() bool { return len(sink.exported()) == 1 })
	stop()

	if got := sink.exported(); !slices.Equal(got, []int64{4}) {
		t.Errorf("失敗した分を再送しています: %v", got)
	}
	if counts.dropped.Load() != 2 || counts.exported.Load() != 1 {
		t.Errorf("結果の集計が違います: exported=%d dropped=%d", counts.exported.Load(), counts.dropped.Load())
	}
}

// Run が始まる前に Drain しても、何も書き出さない（開始位置がまだ決まっていないため）。
func TestExporterDrainBeforeRun(t *testing.T) {
	r := &exportReaderFake{}
	r.add(PolicyLoaded)
	sink := &sinkFake{}
	var counts exportCounter
	newTestExporter(r, sink, &counts).Drain(context.Background())
	if got := sink.exported(); len(got) != 0 {
		t.Errorf("開始位置が決まる前に書き出しています: %v", got)
	}
}
