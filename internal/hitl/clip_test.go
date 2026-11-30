package hitl

import (
	"strings"
	"testing"
)

// 切り詰めの切り目が、一体として表示される文字の並びの途中にならないこと。
// 濁点などの結合文字、異体字の指定、絵文字の肌の色、零幅文字で連結された絵文字、旗を作る地域指示子。
func TestClipKeepsClusters(t *testing.T) {
	for _, cluster := range []string{
		"か\u3099",              // 結合する濁点
		"\u2764\ufe0f",         // 異体字セレクタつきのハート
		"\U0001f44d\U0001f3fd", // 肌の色つきの絵文字（サムズアップ + 肌の色）
		"\U0001f468\u200d\U0001f469\u200d\U0001f467\u200d\U0001f466", // 零幅文字で連結された家族の絵文字
		"\U0001f1ef\U0001f1f5", // 旗（地域指示子2つ）
	} {
		s := strings.Repeat("あ", 5) + cluster + " 終"
		total := len([]rune(s))
		runes := []rune(cluster)
		for cut := 1; cut <= total; cut++ {
			got := clip(s, cut)
			if cut == total {
				if got != s {
					t.Errorf("%q: 上限が長さ以上のときはそのまま返すはずです: %q", cluster, got)
				}
				continue
			}
			rest := strings.TrimSuffix(got, "…")
			if !strings.HasSuffix(got, "…") || !strings.HasPrefix(s, rest) || rest != strings.TrimRight(rest, " \t\n\r") {
				t.Errorf("%q（%d 文字）: 結果が違います: %q", cluster, cut, got)
				continue
			}
			// 並びの一部だけが含まれていてはいけない（先頭 k 文字だけあって k+1 文目がない）。
			for k := 1; k < len(runes); k++ {
				if strings.Contains(rest, string(runes[:k])) && !strings.Contains(rest, string(runes[:k+1])) {
					t.Errorf("%q（%d 文字）: 文字の並びの途中で切っています: %q", cluster, cut, got)
					break
				}
			}
		}
	}
	// 区切りの空白で終わるときは、空白を取って「…」を付ける。
	if got := clip("abc def ghi", 4); got != "abc…" {
		t.Errorf("空白の扱いが違います: %q", got)
	}
}
