package structural

import (
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
	"golang.org/x/text/unicode/norm"
)

// NormalizeDomain は、ドメイン名を比較用の形に正規化する。
// NFKC 正規化、小文字化、末尾のドットの除去、IDNA 変換（日本語ドメインは punycode に寄せる）を行う。
// ドメインとして解釈できないもの（英字、数字、ハイフン、ドット以外を含むもの、空のラベルを含むもの）は false。
func NormalizeDomain(d string) (string, bool) {
	d = strings.ToLower(norm.NFKC.String(strings.TrimSpace(d)))
	d = strings.TrimSuffix(d, ".")
	if d == "" || len(d) > 253 {
		return "", false
	}
	for _, r := range d {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '.' {
			return "", false
		}
	}
	ascii, err := idna.New().ToASCII(d)
	if err != nil || ascii == "" {
		return "", false
	}
	for _, label := range strings.Split(ascii, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return "", false
			}
		}
	}
	return ascii, true
}

// Lookup は、args からドット区切りのパスで値を取り出す（"amount"、"payment.amount" など）。
// パスの途中がオブジェクトでなければ、値は見つからないものとする。
func Lookup(args map[string]any, path string) (any, bool) {
	parts := strings.Split(path, ".")
	var cur any = args
	for _, p := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[p]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// ParseAmount は、金額の値を数値に解釈する。
// 数値と、数値の文字列（カンマ、円記号、「円」、空白を含むもの）を受け付ける。
// 解釈できないときは false。
func ParseAmount(v any) (float64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, false
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case string:
		s := strings.NewReplacer(",", "", "¥", "", "円", "", " ", "", "\t", "", "\n", "").Replace(norm.NFKC.String(x))
		f, err := strconv.ParseFloat(s, 64)
		return f, err == nil
	}
	if n, ok := v.(interface{ Float64() (float64, error) }); ok {
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}
