package main

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/Shineos/kekkai-ai/internal/store"
)

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// 監査ログの検証コマンド。整合していれば 0、壊れていれば 1 を返す。
func TestAuditVerify(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "data", "kekkai.db")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := st.AppendAudit(context.Background(), store.AuditEvent{Type: "evaluate.completed", Payload: `{"decision":"ALLOW"}`}); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	getenv := func(string) string { return "" }

	var out bytes.Buffer
	if code := run([]string{"audit", "verify", "--db", db}, getenv, testLogger(), &out); code != 0 || !strings.Contains(out.String(), "OK: 監査ログ 3 件") {
		t.Errorf("検証: code=%d out=%q", code, out.String())
	}
	// KEKKAI_DB_PATH を既定値として使う。
	if code := run([]string{"audit", "verify"}, func(string) string { return db }, testLogger(), &out); code != 0 {
		t.Errorf("既定のパス: code=%d out=%q", code, out.String())
	}

	// レコードを書き換えると壊れた位置を知らせて 1。
	raw, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE audit_events SET payload = '{"decision":"BLOCK"}' WHERE seq = 2`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	out.Reset()
	if code := run([]string{"audit", "verify", "--db", db}, getenv, testLogger(), &out); code != 1 || !strings.Contains(out.String(), "NG: 監査ログのレコード 2 で") {
		t.Errorf("改ざん: code=%d out=%q", code, out.String())
	}

	// データベースがなければ 1。
	out.Reset()
	if code := run([]string{"audit", "verify", "--db", filepath.Join(dir, "missing.db")}, getenv, testLogger(), &out); code != 1 {
		t.Errorf("存在しないDB: code=%d out=%q", code, out.String())
	}
}

// 導入しているバージョンの表示。
func TestVersionCommand(t *testing.T) {
	var out bytes.Buffer
	for _, args := range [][]string{{"version"}, {"--version"}, {"-v"}} {
		out.Reset()
		if code := run(args, func(string) string { return "" }, testLogger(), &out); code != 0 || !strings.HasPrefix(out.String(), "kekkai ") {
			t.Errorf("%v: code=%d out=%q", args, code, out.String())
		}
	}
	// -X main.version で埋め込まれた値を優先する。
	saved := version
	version = "v9.9.9-test"
	defer func() { version = saved }()
	out.Reset()
	if code := run([]string{"version"}, func(string) string { return "" }, testLogger(), &out); code != 0 || out.String() != "kekkai v9.9.9-test\n" {
		t.Errorf("埋め込み: code=%d out=%q", code, out.String())
	}
	// 埋め込まれていないときは、go install pkg@version ならモジュール版、ローカルビルドならコミットの位置。
	rev := []debug.BuildSetting{{Key: "vcs.revision", Value: "0123456789abcdef0123"}}
	modified := append(rev[:1:1], debug.BuildSetting{Key: "vcs.modified", Value: "true"})
	cases := []struct {
		name string
		info *debug.BuildInfo
		want string
	}{
		{"go install pkg@version", &debug.BuildInfo{Main: debug.Module{Version: "v0.3.0"}}, "v0.3.0"},
		{"ローカルビルド（コミットの位置なし）", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, "dev"},
		{"ローカルビルド", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}, Settings: rev}, "dev (0123456789ab)"},
		{"未コミットのローカルビルド", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}, Settings: modified}, "dev (0123456789ab, modified)"},
	}
	for _, c := range cases {
		if got := moduleVersion(c.info); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

// コマンドの解釈。
func TestRunCommands(t *testing.T) {
	var out bytes.Buffer
	for _, args := range [][]string{{"frobnicate"}, {"audit"}, {"audit", "check"}, {"serve", "extra", "args"}, {"notify"}, {"notify", "send"}} {
		if code := run(args, func(string) string { return "" }, testLogger(), &out); code != 2 {
			t.Errorf("%v: code=%d", args, code)
		}
	}
	if code := run([]string{"help"}, func(string) string { return "" }, testLogger(), &out); code != 0 || !strings.Contains(out.String(), "使い方") {
		t.Errorf("help: code=%d out=%q", code, out.String())
	}
	if code := run([]string{"--help"}, func(string) string { return "" }, testLogger(), &out); code != 0 {
		t.Errorf("--help: code=%d", code)
	}
	// 審査用キーがなければ起動できない（終了コード1）。
	if code := run(nil, func(string) string { return "" }, testLogger(), &out); code != 1 {
		t.Errorf("キーなしの起動: code=%d", code)
	}
}

// ログは JSON 1行で、項目名は ts、level、msg。レベルは小文字。
func TestNewLogger(t *testing.T) {
	var buf bytes.Buffer
	log := newLogger(&buf)
	log.Info("起動しました", "policy_version", "default-ja@abc")
	log.Warn("警告")
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("1行ごとの出力ではありません: %q", lines)
	}
	if !strings.HasPrefix(lines[0], "{") || !strings.Contains(lines[0], `"msg":"起動しました"`) ||
		!strings.Contains(lines[0], `"level":"info"`) || !strings.Contains(lines[0], `"ts":"`) || !strings.Contains(lines[0], `"policy_version":"default-ja@abc"`) {
		t.Errorf("ログの形式が違います: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"level":"warn"`) || !strings.Contains(lines[1], `"msg":"警告"`) {
		t.Errorf("ログの形式が違います: %s", lines[1])
	}
}
