package notifytpl

import (
	"strings"
	"testing"
)

func TestParseAndRender(t *testing.T) {
	tpl, err := Parse("承認 {count}件（{others}）{{確定}}", "t", []string{"count", "others"})
	if err != nil {
		t.Fatal(err)
	}
	if got := tpl.Render(map[string]string{"count": "3", "others": "1"}, nil); got != "承認 3件（1）{確定}" {
		t.Errorf("展開結果が違います: %q", got)
	}
	// 値は escape を通す。文面そのものは加工しない。
	tpl, err = Parse("{a}&", "t", []string{"a"})
	if err != nil {
		t.Fatal(err)
	}
	if got := tpl.Render(map[string]string{"a": "<x>"}, func(s string) string { return strings.ReplaceAll(s, "<", "&lt;") }); got != "&lt;x>&" {
		t.Errorf("エスケープの対象が違います: %q", got)
	}
}

func TestParseErrors(t *testing.T) {
	for _, c := range []struct{ source, want string }{
		{"{nome}", "t: 変数 {nome} はここでは使えません。使える変数は {a}, {b} です"},
		{"{a", "t: 「{」に対応する「}」がありません"},
		{"{}", "t: 「{}」の中に変数名がありません"},
	} {
		if _, err := Parse(c.source, "t", []string{"b", "a"}); err == nil || err.Error() != c.want {
			t.Errorf("%q: エラーが違います: %v", c.source, err)
		}
	}
	// 使える変数はどの順で渡しても、メッセージでは揃えて並べる。
	if _, err := Parse("{ summary }", "t", ItemVariables); err != nil {
		t.Errorf("前後に空白がある変数名を受け付けません: %v", err)
	}
}

func TestZero(t *testing.T) {
	tpl, err := Parse("", "t", MessageVariables)
	if err != nil || !tpl.IsZero() || tpl.Render(nil, nil) != "" {
		t.Errorf("空の文面: %v %q", err, tpl.Render(nil, nil))
	}
	if tpl, _ := Parse("x", "t", MessageVariables); tpl.IsZero() || tpl.Source() != "x" {
		t.Errorf("指定のある文面が未指定になっています")
	}
}
