package store

import (
	"context"
	"testing"
	"time"
)

// AuditLastSeq は、最後の seq を返す。保持期間を過ぎた記録を削除したあとは、件数とは一致しない。
// 監査イベントの外部への書き出しが開始位置を決めるのに使うため、削除の影響を受けないことを確かめる。
func TestAuditLastSeq(t *testing.T) {
	ctx := context.Background()
	s := openTest(t)
	if n, err := s.AuditLastSeq(ctx); err != nil || n != 0 {
		t.Fatalf("記録がないのに最後の seq が %d（%v）", n, err)
	}
	// 保存される時刻は秒の精度のため、基準も秒で切り捨てる（そうしないと削除の境界が揺れる）。
	base := time.Now().Truncate(time.Second).Add(-time.Hour)
	for i := 1; i <= 3; i++ {
		if err := s.AppendAudit(ctx, AuditEvent{Type: "t", Payload: "{}", At: base.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.AuditLastSeq(ctx); err != nil || n != 3 {
		t.Fatalf("最後の seq が %d（%v）", n, err)
	}
	// 古い2件を削除する。件数は1になるが、最後の seq は 3 のまま。
	if _, err := s.DeleteAuditBefore(ctx, base.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := s.AuditCount(ctx); err != nil || n != 1 {
		t.Fatalf("削除後の件数が %d（%v）", n, err)
	}
	if n, err := s.AuditLastSeq(ctx); err != nil || n != 3 {
		t.Fatalf("削除後に最後の seq が %d（%v）", n, err)
	}
}
