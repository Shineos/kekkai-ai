// Package jp_pii は、日本の個人情報の検出器をまとめたルールパック。
package jp_pii

import (
	"strings"
	"unicode/utf8"

	"github.com/GuangxiZheng/kekkai-ai/internal/engine"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/model"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/pattern"
)

// Pack は、日本の個人情報の検出器のルールパック。
type Pack struct{}

// Name はルールパックの名前。
func (Pack) Name() string { return "jp_pii" }

// Register は、検出器と既定の検出内容を登録簿に登録する。
// 既定のアクションは、公開文書の検出項目の表と同じ値にする。
func (Pack) Register(r *engine.Registry) {
	r.RegisterDetector(myNumber(), engine.DetectorMeta{
		DefaultAction: model.ActionBlock, Placeholder: "［マイナンバー］",
		Evidence: model.Evidence{"corroboration": "keyword"},
	})
	r.RegisterDetector(myNumberUnverified(), engine.DetectorMeta{
		DefaultAction: model.ActionReview, Placeholder: "［12桁の番号］",
		Evidence: model.Evidence{"corroboration": "none"},
	})
	r.RegisterDetector(creditCard(), engine.DetectorMeta{DefaultAction: model.ActionBlock, Placeholder: "［カード番号］"})
	r.RegisterDetector(bankAccount(), engine.DetectorMeta{DefaultAction: model.ActionReview, Placeholder: "［口座情報］"})
	r.RegisterDetector(phoneJP(), engine.DetectorMeta{DefaultAction: model.ActionLog, Placeholder: "［電話番号］"})
	r.RegisterDetector(postalCode(), engine.DetectorMeta{DefaultAction: model.ActionLog, Placeholder: "［郵便番号］"})
	r.SetDescription("pii.my_number", "マイナンバーと思われる情報が含まれています")
	r.SetDescription("pii.my_number_unverified",
		"マイナンバーの形式（検査用数字が合う12桁の数字）に一致する番号が含まれていますが、マイナンバーを示す語が近くにありません。受注番号など別の番号の可能性があります")
	r.SetDescription("pii.credit_card", "クレジットカード番号と思われる情報が含まれています")
	r.SetDescription("pii.bank_account", "口座情報と思われる内容が含まれています")
	r.SetDescription("pii.phone_jp", "電話番号と思われる情報が含まれています")
	r.SetDescription("pii.postal_code", "郵便番号と思われる情報が含まれています")
}

// detector は、数字の島を取り出して条件で選ぶ検出器の共通の形。
type detector struct {
	target string
	wide   bool
	match  func(isl pattern.Island, rs []rune) bool
}

func (d detector) Target() string { return d.target }

// Detect は、正規化済みテキストから検出した位置を返す。
func (d detector) Detect(normalized string) []pattern.Match {
	if normalized == "" {
		return nil
	}
	rs := []rune(normalized)
	var out []pattern.Match
	for _, isl := range pattern.Islands(rs, d.wide) {
		if d.match(isl, rs) {
			out = append(out, pattern.Match{Start: isl.Start, End: isl.End})
		}
	}
	return out
}

// マイナンバー。12桁で、検査用数字が一致し、同じ行の近くにマイナンバーを示す語があるもの。
// 小数とみなされる島は対象外。検査用数字だけでは、でたらめな12桁の1割が通るため、
// 語が近くにあるときだけ遮断する（根拠の判定は決定的。語と位置だけで決まる）。
func myNumber() pattern.Detector {
	return detector{target: "my_number", match: func(isl pattern.Island, rs []rune) bool {
		return !isl.LeadZeroDot && isl.Len() == 12 && myNumberCheck(isl.Digits) &&
			myNumberCorroborated(rs, isl.Start, isl.End)
	}}
}

// マイナンバーの形式に一致するが、マイナンバーを示す語が近くにないもの（受注番号など別の番号の可能性）。
// myNumber と同じ数字には一致しない（根拠の有無で排他）。既定は遮断ではなく承認待ち。
// ダミー値（全桁同一、ゼロ埋めの連番）も検出する。落とすとダミー表記で検出自体を回避されるため。
func myNumberUnverified() pattern.Detector {
	return detector{target: "my_number_unverified", match: func(isl pattern.Island, rs []rune) bool {
		return !isl.LeadZeroDot && isl.Len() == 12 && myNumberCheck(isl.Digits) &&
			!myNumberCorroborated(rs, isl.Start, isl.End)
	}}
}

// クレジットカード番号。桁数とカード番号の先頭が既知の組合せで、Luhn 法に合格するもの。
// 小数とみなされる島は対象外。
func creditCard() pattern.Detector {
	return detector{target: "credit_card", match: func(isl pattern.Island, _ []rune) bool {
		return !isl.LeadZeroDot && cardBrand(isl.Len(), isl.Digits) && luhn(isl.Digits)
	}}
}

// 電話番号。0で始まる10桁か11桁の島で、区切り文字があるか、電話キーワードが近くにあるもの。
// 除外キーワードが近くにある場合は検出しない。
// 国際形式（+81 90-1234-4567）は、国コードの 81 を 0 に置き換えた国内形式として扱う。
func phoneJP() pattern.Detector {
	return detector{target: "phone_jp", wide: true, match: func(isl pattern.Island, rs []rune) bool {
		d := isl.Digits
		if len(isl.Groups) > 1 && strings.HasPrefix(d, "81") && isl.Start > 0 && rs[isl.Start-1] == '+' {
			d = "0" + d[2:]
		}
		if len(d) != 10 && len(d) != 11 || d[0] != '0' {
			return false
		}
		phoneDist, hasPhone := pattern.Nearest(rs, isl.Start, 12, phoneKeywords)
		exclDist, hasExcl := pattern.Nearest(rs, isl.Start, 12, excludeKeywords)
		if hasExcl && !(hasPhone && phoneDist < exclDist) {
			return false
		}
		return isl.Separated || hasPhone
	}}
}

// 郵便番号。〒 の直後にある3桁と4桁（または7桁）、または郵便キーワードが近くにある7桁の島。
func postalCode() pattern.Detector {
	return detector{target: "postal_code", wide: true, match: func(isl pattern.Island, rs []rune) bool {
		g := isl.Groups
		if isl.Len() != 7 || !(len(g) == 2 && g[0] == 3 && g[1] == 4) && len(g) != 1 {
			return false
		}
		k := isl.Start - 1
		for k >= 0 && rs[k] == ' ' {
			k--
		}
		if k >= 0 && rs[k] == '〒' {
			return true
		}
		_, ok := pattern.Nearest(rs, isl.Start, 8, postalKeywords)
		return ok
	}}
}

// 口座情報。口座キーワードが近くにあり、銀行コード、支店コード、口座番号の並びか、
// ゆうちょ銀行の記号と番号の並び（5桁-8桁）か、「口座番号」の直後にある5〜8桁の数字のもの。
// 口座キーワードは、数字の直前20文字か直後20文字にあるものを数える（「1234567 三菱UFJ銀行」のように、
// 番号のあとに銀行名を書く形でも見つけるため）。
func bankAccount() pattern.Detector {
	return detector{target: "bank_account", wide: true, match: func(isl pattern.Island, rs []rune) bool {
		if _, ok := pattern.Nearest(rs, isl.Start, 20, bankKeywords); !ok && !afterHas(rs, isl.End, 20, bankKeywords) {
			return false
		}
		g := isl.Groups
		if len(g) == 3 && g[0] == 4 && g[1] == 3 && g[2] >= 1 && g[2] <= 8 {
			return true
		}
		// ゆうちょ銀行の「記号 12345 番号 12345678」。記号と番号のあいだに文字が入るため、2つの島になる。
		if isl.Len() == 5 && beforeHas(rs, isl.Start, 6, symbolKeywords) && afterHas(rs, isl.End, 4, symbolKeywords) {
			return true
		}
		if len(g) == 2 && g[0] == 5 && g[1] == 8 {
			return true
		}
		if n := isl.Len(); n >= 5 && n <= 8 {
			// 「口座番号 1234567」の形か、「1234567 楽天銀行」のように番号のすぐあとに銀行名が来る形。
			dist, ok := pattern.Nearest(rs, isl.Start, 12, accountKeywords)
			return ok && dist <= 8 || afterHas(rs, isl.End, 6, bankKeywords)
		}
		return false
	}}
}

// beforeHas は、位置 start の直前 n ルーンの中に keywords のいずれかがあるかどうか。
func beforeHas(rs []rune, start, n int, keywords []string) bool {
	win := pattern.Before(rs, start, n)
	for _, kw := range keywords {
		if strings.Contains(win, kw) {
			return true
		}
	}
	return false
}

// afterHas は、位置 end の直後 n ルーンの中に keywords のいずれかがあるかどうか。
func afterHas(rs []rune, end, n int, keywords []string) bool {
	win := pattern.After(rs, end, n)
	for _, kw := range keywords {
		if strings.Contains(win, kw) {
			return true
		}
	}
	return false
}

// corroborationWindow は、根拠となる語を探す範囲（検出した番号の前後のルーン数）。
// 先行実装（baneido/jp-pii-detector）は 40 を使う。30 は提案の試算に使った値。
// 窓幅の比較は results/2026-11-26-verification.md に記録する。
const corroborationWindow = 30

// myNumberCorroborated は、検出位置と同じ行の前後 corroborationWindow ルーン以内に、
// マイナンバーを示す語が、受注番号など別の番号を示す語よりも近くにあるかどうか。
// 語があっても真正性の証明ではない（書き手が語を足せる）。足す方向の悪用は threat-model.md の T4。
func myNumberCorroborated(rs []rune, start, end int) bool {
	lineStart, lineEnd := start, end
	for lineStart > 0 && rs[lineStart-1] != '\n' {
		lineStart--
	}
	for lineEnd < len(rs) && rs[lineEnd] != '\n' {
		lineEnd++
	}
	lo, hi := max(lineStart, start-corroborationWindow), min(lineEnd, end+corroborationWindow)
	before, after := strings.ToLower(string(rs[lo:start])), strings.ToLower(string(rs[end:hi]))

	// distBefore は、before の末尾（検出位置）から語までの距離。distAfter は、検出位置から語までの距離。
	runeIdx := func(s string, i int) int { return utf8.RuneCountInString(s[:i]) }
	distBefore := func(kw string) (int, bool) {
		i := strings.LastIndex(before, kw)
		if i < 0 {
			return 0, false
		}
		return len([]rune(before)) - runeIdx(before, i) - len([]rune(kw)), true
	}
	distAfter := func(kw string) (int, bool) {
		i := strings.Index(after, kw)
		if i < 0 {
			return 0, false
		}
		return runeIdx(after, i), true
	}
	nearest := func(kws []string) (int, bool) {
		best, found := 0, false
		for _, kw := range kws {
			if d, ok := distBefore(kw); ok && (!found || d < best) {
				best, found = d, true
			}
			if d, ok := distAfter(kw); ok && (!found || d < best) {
				best, found = d, true
			}
		}
		return best, found
	}
	d, ok := nearest(myNumberKeywords)
	if !ok {
		return false
	}
	if e, ok := nearest(otherNumberLabels); ok && e < d {
		return false
	}
	return true
}

// myNumberCheck は、マイナンバーの検査用数字（12桁目）を検証する。
// 算式は平成26年総務省令第85号第五条（2026-11-26 に e-Gov の法令本文で確認した）。
// 重みは、検査用数字の直前の桁から順に 2, 3, 4, 5, 6, 7, 2, 3, 4, 5, 6。
// 重み付きの和を11で割った余り r に対し、検査用数字は 11 − r。ただし r が 1 以下のときは 0。
// どの 11 桁にも検査用数字が 1 つあるため、でたらめな 12 桁の数字は 10% がこの検査を通る。
// 検査用数字は入力の誤りを確かめるためのもので、番号がマイナンバーであることを示すものではない。
// （余りが 0 のときを「検査用数字なし」と扱う実装にしていましたが、その場合、余りが 0 になる真正例を
// 約 9% 見逃します。results/2026-11-26-verification.md）
func myNumberCheck(digits string) bool {
	weights := [11]int{6, 5, 4, 3, 2, 7, 6, 5, 4, 3, 2}
	sum := 0
	for i, w := range weights {
		sum += int(digits[i]-'0') * w
	}
	r := sum % 11
	check := 11 - r
	if r <= 1 {
		check = 0
	}
	return check == int(digits[11]-'0')
}

// cardBrand は、桁数とカード番号の先頭が、既知の国際ブランドの組合せに一致するかどうか。
func cardBrand(n int, d string) bool {
	in := func(s, lo, hi string) bool { return s >= lo && s <= hi }
	switch n {
	case 16:
		return d[0] == '4' ||
			in(d[:2], "51", "55") ||
			in(d[:4], "2221", "2720") ||
			in(d[:4], "3528", "3589") ||
			d[:4] == "6011" || d[:2] == "65" || in(d[:3], "644", "649")
	case 15:
		return d[:2] == "34" || d[:2] == "37"
	case 14:
		return d[:2] == "36" || d[:2] == "38" || d[:2] == "39"
	}
	return false
}

// luhn は、Luhn 法で番号を検証する。
func luhn(digits string) bool {
	sum, double := 0, false
	for i := len(digits) - 1; i >= 0; i-- {
		d := int(digits[i] - '0')
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return sum%10 == 0
}

var (
	phoneKeywords   = []string{"電話", "電話番号", "TEL", "Tel", "tel", "FAX", "Fax", "fax", "携帯", "携帯電話", "連絡先", "ご連絡", "お電話", "ご電話"}
	excludeKeywords = []string{"注文番号", "追跡番号", "お問い合わせ番号", "伝票番号", "受注番号", "会員番号", "ID", "No.", "№"}
	postalKeywords  = []string{"郵便番号", "住所", "所在地"}
	bankKeywords    = []string{"銀行", "ゆうちょ", "口座", "口座番号", "振込", "振替", "支店", "普通預金", "当座預金"}
	accountKeywords = []string{"口座番号", "口座"}
	// symbolKeywords は、ゆうちょ銀行の口座を表す「記号」「番号」。
	symbolKeywords = []string{"記号", "番号"}
)

var (
	// myNumberKeywords は、マイナンバーを示す語（ASCII は小文字で比較する）。
	myNumberKeywords = []string{"マイナンバー", "個人番号", "共通番号", "mynumber", "my number", "my_number", "individual number"}
	// otherNumberLabels は、マイナンバー以外の番号を示す語。マイナンバーを示す語よりも近くにあれば、根拠なしとする。
	otherNumberLabels = []string{
		"注文番号", "受注番号", "追跡番号", "お問い合わせ番号", "問い合わせ番号", "問合せ番号", "伝票番号", "会員番号",
		"予約番号", "受付番号", "整理番号", "契約番号", "請求番号", "出荷番号", "発送番号", "返品番号", "管理番号",
		"tracking", "order id", "order no", "order number",
	}
)
