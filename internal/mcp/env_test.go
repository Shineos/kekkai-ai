package mcp

import (
	"io"
	"runtime"
	"strings"
	"testing"
)

func TestChildEnvironmentStripsCredentials(t *testing.T) {
	base := []string{
		"PATH=/usr/bin:/bin",
		"KEKKAI_EVALUATOR_KEY=secret",
		"KEKKAI_APPROVER_KEYS=approver",
		"KEKKAI_ADMIN_KEYS=admin",
		"HOME=/home/u",
	}
	got := ChildEnvironment(base, nil, false)
	want := []string{"PATH=/usr/bin:/bin", "HOME=/home/u"}
	if len(got) != len(want) {
		t.Fatalf("環境変数の数が違います: %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: %q ではなく %q", i, want[i], got[i])
		}
	}
}

func TestChildEnvironmentPassesOnlyRequestedKEKKAINames(t *testing.T) {
	base := []string{
		"PATH=/usr/bin:/bin",
		"KEKKAI_EVALUATOR_KEY=secret",
		"KEKKAI_CUSTOM=ok",
		"OTHER=1",
	}
	got := ChildEnvironment(base, []string{"KEKKAI_CUSTOM"}, false)
	joined := strings.Join(got, "\n")
	if !strings.Contains(joined, "KEKKAI_CUSTOM=ok") {
		t.Errorf("--pass-env で指定した変数がありません: %v", got)
	}
	if strings.Contains(joined, "KEKKAI_EVALUATOR_KEY") {
		t.Errorf("審査用キーが残っています: %v", got)
	}
	// KEKKAI_* 以外は通常どおり引き継ぐ。
	if !strings.Contains(joined, "OTHER=1") {
		t.Errorf("KEKKAI_* 以外の変数が落ちています: %v", got)
	}
}

func TestChildEnvironmentInheritReturnsNil(t *testing.T) {
	if got := ChildEnvironment([]string{"KEKKAI_EVALUATOR_KEY=secret"}, nil, true); got != nil {
		t.Fatalf("全継承のときは nil を返すべきです: %v", got)
	}
}

func TestValidEnvName(t *testing.T) {
	for _, name := range []string{"KEKKAI_FOO", "_X", "A1", "lower_case"} {
		if !ValidEnvName(name) {
			t.Errorf("%q は有効なはずです", name)
		}
	}
	for _, name := range []string{"", "1A", "A-B", "A B", "A=B"} {
		if ValidEnvName(name) {
			t.Errorf("%q は無効なはずです", name)
		}
	}
}

// startChild が組み立てた環境を子プロセスに渡すことを確認する（/usr/bin/env で一覧を出す）。
func TestStartChildUsesProvidedEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("/usr/bin/env を使うテストです")
	}
	child, err := startChild([]string{"/usr/bin/env"}, []string{"PATH=/usr/bin:/bin", "HOME=/home/u"})
	if err != nil {
		t.Fatalf("起動できません: %v", err)
	}
	out, err := io.ReadAll(child.stdout)
	if err != nil {
		t.Fatalf("出力を読めません: %v", err)
	}
	_ = child.cmd.Wait()
	got := string(out)
	if !strings.Contains(got, "HOME=/home/u") {
		t.Errorf("渡した環境変数がありません: %q", got)
	}
	if strings.Contains(got, "KEKKAI_") {
		t.Errorf("KEKKAI_* が継承されています: %q", got)
	}
}
