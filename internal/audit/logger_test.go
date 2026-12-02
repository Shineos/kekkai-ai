package audit

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/Shineos/kekkai-ai/internal/store"
)

type nopWriter struct{}

func (nopWriter) AppendAudit(context.Context, store.AuditEvent) error { return nil }

// Run の前に Close しても panic しないこと。2026-12-02 の CI で、Run goroutine が
// 内部で cancel を代入する前に Close が走ると once.Do(nil) で落ちる race があった。
// stop チャネル方式への置き換えで、Run/Close の順序に依存しない作りにした（回帰防止）。
func TestCloseBeforeRunDoesNotPanic(t *testing.T) {
	l := New(nopWriter{}, slog.Default(), func() {})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := l.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Run がまだなので done は閉じない。ctx 期限のエラーを返すはず: %v", err)
	}
}
