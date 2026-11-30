// Package pattern は、正規化とパターン検出のインターフェースを提供する。
package pattern

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Match は正規化済みテキスト上の位置（ルーン単位）。原文は持たない。
type Match struct {
	Start, End int
}

// Detector は検出項目1つに対応する検出器。
type Detector interface {
	// Target は検出項目の名前を返す。ルールIDは "pii." + Target() になる。
	Target() string
	// Detect は、正規化済みテキストから検出した位置を返す。
	Detect(normalized string) []Match
}

// Normalize は審査対象のテキストを正規化する。
// NFKC 正規化で全角・半角などの表記を揃え、見えない文字と制御文字を除き、改行を \n にそろえる。
func Normalize(s string) string {
	s = norm.NFKC.String(s)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	if !strings.ContainsFunc(s, isRemoved) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if !isRemoved(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isRemoved は、数字の間に挟まれて検出を逃れる目的で使われる、見えない文字と制御文字。
func isRemoved(r rune) bool {
	switch {
	case r >= 0x200B && r <= 0x200D, // ゼロ幅スペース、ゼロ幅接合子
		r == 0x2060,                // 単語結合子
		r == 0xFEFF,                // ゼロ幅ノーブレークスペース
		r == 0x00AD,                // ソフトハイフン
		r >= 0x202A && r <= 0x202E, // 双方向制御文字
		r >= 0x2066 && r <= 0x2069: // 双方向アイソレート
		return true
	}
	return false
}

// Island は数字の島。区切り文字1文字でつないだ、数字のグループの列。
type Island struct {
	Digits    string
	Groups    []int // 各グループの桁数
	Separated bool  // 区切り文字を含むかどうか
	Start     int   // 正規化済みテキスト上の開始位置（ルーン単位）
	End       int   // 終了位置（ルーン単位、含まない）
	// LeadZeroDot は、先頭のグループが "0" で直後にドットが続く形（小数）かどうか。
	LeadZeroDot bool
}

// Len は島の桁数を返す。
func (i Island) Len() int { return len(i.Digits) }

const maxGroup = 19

// Islands は数字の島を取り出す。
// wide が false のときは区切り文字をハイフン類・空白・ドットなどに限り、
// true のときは英字・数字・カンマ・改行以外の任意の1文字を区切り文字として扱う。
// 島の直前・直後が英字、数字、アンダースコアのものは、識別子の一部とみなして除く。
func Islands(rs []rune, wide bool) []Island {
	sep := isNarrowSep
	if wide {
		sep = isWideSep
	}
	var out []Island
	i := 0
	for i < len(rs) {
		if !isASCIIDigit(rs[i]) {
			i++
			continue
		}
		start := i
		isl := Island{Start: start}
		unbroken := true
		for {
			g := i
			for i < len(rs) && isASCIIDigit(rs[i]) && i-g < maxGroup {
				i++
			}
			isl.Groups = append(isl.Groups, i-g)
			if i+1 < len(rs) && isASCIIDigit(rs[i+1]) && sep(rs[i]) {
				if len(isl.Groups) == 1 && rs[start] == '0' && rs[i] == '.' {
					isl.LeadZeroDot = true
				}
				unbroken = false
				i++
				continue
			}
			break
		}
		isl.End = i
		if start > 0 && IsWordChar(rs[start-1]) || isl.End < len(rs) && IsWordChar(rs[isl.End]) {
			continue
		}
		isl.Separated = !unbroken
		if unbroken {
			isl.Digits = string(rs[start:isl.End])
		} else {
			var b strings.Builder
			for _, r := range rs[start:isl.End] {
				if isASCIIDigit(r) {
					b.WriteRune(r)
				}
			}
			isl.Digits = b.String()
		}
		out = append(out, isl)
	}
	return out
}

// IsWordChar は、識別子を構成する文字（英字、数字、アンダースコア）かどうか。
func IsWordChar(r rune) bool {
	return r == '_' || unicode.IsLetter(r) && r < 0x80 || isASCIIDigit(r)
}

func isASCIIDigit(r rune) bool { return r >= '0' && r <= '9' }

// isNarrowSep は、検証式を使う検出器で許す区切り文字。
// 空白、ハイフン類、長音、波ダッシュ、チルダ、ドット、中点。
func isNarrowSep(r rune) bool {
	switch {
	case r == ' ', r == '-', r == '~', r == '.',
		r >= 0x2010 && r <= 0x2015,
		r == 0x2212, r == 0x30FC, r == 0x301C,
		r == 0x00B7, r == 0x30FB:
		return true
	}
	return false
}

// isWideSep は、キーワードと組み合わせて使う検出器で許す区切り文字。
// 英字、数字、カンマ、改行以外の任意の1文字。長音（「ー」）は英字に分類されるが、
// 「03ー1234ー4567」のように区切り文字として使われるため、区切り文字として扱う。
func isWideSep(r rune) bool {
	if r == 0x30FC {
		return true
	}
	return r != ',' && r != '\n' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

// Before は、位置 start の直前 n ルーンを返す。
func Before(rs []rune, start, n int) string {
	lo := start - n
	if lo < 0 {
		lo = 0
	}
	if start > len(rs) {
		start = len(rs)
	}
	return string(rs[lo:start])
}

// After は、位置 end の直後 n ルーンを返す。
func After(rs []rune, end, n int) string {
	if end >= len(rs) {
		return ""
	}
	hi := end + n
	if hi > len(rs) {
		hi = len(rs)
	}
	return string(rs[end:hi])
}

// Nearest は、位置 start の直前 window ルーンの中で keywords が最後に現れる場所を探し、
// キーワードの終わりから start までの距離（ルーン数）を返す。
func Nearest(rs []rune, start, window int, keywords []string) (dist int, ok bool) {
	lo := start - window
	if lo < 0 {
		lo = 0
	}
	if start > len(rs) {
		start = len(rs)
	}
	win := string(rs[lo:start])
	best := -1
	for _, kw := range keywords {
		idx := strings.LastIndex(win, kw)
		if idx < 0 {
			continue
		}
		end := lo + utf8.RuneCountInString(win[:idx+len(kw)])
		if end > best {
			best = end
		}
	}
	if best < 0 {
		return 0, false
	}
	return start - best, true
}
