package jp_pii

import (
	"testing"

	"github.com/GuangxiZheng/kekkai-ai/internal/engine"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/pattern"
)

func newRegistry(t *testing.T) *engine.Registry {
	t.Helper()
	reg := engine.NewRegistry()
	reg.Add(Pack{})
	return reg
}

func hits(t *testing.T, reg *engine.Registry, target, in string) int {
	t.Helper()
	d, ok := reg.Detector(target)
	if !ok {
		t.Fatalf("検出器 %s が登録されていません", target)
	}
	return len(d.Detect(pattern.Normalize(in)))
}

// 内部設計のテストベクトル（検出ルール 第8節）と、回避の試み。
func TestDetectVectors(t *testing.T) {
	cases := []struct {
		in     string
		target string
		want   bool
	}{
		// マイナンバーの検出は2段階。マイナンバーを示す語が近いときは my_number（遮断）、
		// 語がないか、別の番号を示す語のほうが近いときは my_number_unverified（承認待ち）。
		{"123456789018", "my_number_unverified", true},
		{"マイナンバーは 123456789018 です", "my_number", true},
		{"マイナンバーは 123456789018 です", "my_number_unverified", false}, // 根拠の有無で排他
		{"1234 5678 9018", "my_number_unverified", true},
		{"個人番号: 1234 5678 9018", "my_number", true},
		{"１２３４５６７８９０１８", "my_number_unverified", true},
		{"My Number: 123456789018", "my_number", true},
		{"受注番号 123456789018 を登録しました", "my_number", false},           // 別の番号を示す語のほうが近い
		{"受注番号 123456789018 を登録しました", "my_number_unverified", true}, //
		{"マイナンバーは預かっていません。会員番号は 123456789018 です", "my_number", false},
		{"マイナンバーは預かっていません。会員番号は 123456789018 です", "my_number_unverified", true},
		{"123456789011", "my_number_unverified", false},
		// 余りが 0 または 1 のときは検査用数字は 0（平成26年総務省令第85号第五条）。
		// 余りが 0 のものを「検査用数字なし」と扱う実装にしていれば、1 番目と 3 番目を見逃す。
		{"123496789010", "my_number_unverified", true},  // 重み付きの和 220、余り 0
		{"123496789018", "my_number_unverified", false}, // 余り 0 だが検査用数字が 0 でない
		{"123456789000", "my_number_unverified", true},  // 重み付きの和 210、余り 1
		{"123456789001", "my_number_unverified", false}, // 余り 1 だが検査用数字が 0 でない
		{"4111111111111111", "credit_card", true},
		{"4111 1111 1111 1111", "credit_card", true},
		{"4111111111111112", "credit_card", false},
		{"1234567890123456", "credit_card", false},
		{"03-1234-4567", "phone_jp", true},
		{"０９０－１２３４－５６７８", "phone_jp", true},
		{"03ー1234ー4567", "phone_jp", true},
		{"携帯: 09012345678", "phone_jp", true},
		{"09012345678", "phone_jp", false},
		{"注文番号: 0123-456-789", "phone_jp", false},
		{"A09012345678", "phone_jp", false},
		{"〒100-0001", "postal_code", true},
		{"郵便番号 1000001", "postal_code", true},
		{"数量 1000001", "postal_code", false},
		{"三菱UFJ銀行 0005-001-1234567", "bank_account", true},
		{"口座番号 1234567", "bank_account", true},
		{"0.12345678901", "my_number", false},

		// ゼロ幅文字や全角文字を挟む回避（語がなければ承認待ちになる）。
		{"1234\u200B5678\u200B9018", "my_number_unverified", true},
		{"1234​5678​9018", "my_number_unverified", true},
		{"マイナンバーは 1234\u200B5678\u200B9018 です", "my_number", true},
		{"４１１１ １１１１ １１１１ １１１１", "credit_card", true},

		// 島の直前・直後が識別子の一部のときは検出しない。
		{"09012345678X", "phone_jp", false},
		{"ID_123456789018", "my_number", false},

		// カンマ区切りの金額を番号として検出しない。
		{"123,456,789,018", "my_number", false},

		// 日本語が隣接する電話番号は検出する。
		{"電話090-1234-4567です", "phone_jp", true},
		{"090.1234.5678", "phone_jp", true},

		// 7桁の数字それだけでは郵便番号としない。
		{"〒 1000001", "postal_code", true},
		{"所在地 123-4567", "postal_code", true},
		{"合計 123-4567", "postal_code", false},

		// 検出器どうしが同じ番号を取り合わない。
		{"4111-1111-1111-1111", "phone_jp", false},
		{"0005-001-1234567", "credit_card", false},
		{"03-1234-4567", "bank_account", false},

		// 合成データセットでの評価で見つけた見逃し（results/2026-11-26-verification.md）。
		// 番号のあとに銀行名が来る形、ゆうちょ銀行の記号と番号、国際形式の電話番号。
		{"0005-001-1234567 三菱UFJ銀行 本店", "bank_account", true},
		{"1234567 楽天銀行", "bank_account", true},
		{"ゆうちょ銀行 記号 12345-12345678", "bank_account", true},
		{"ゆうちょ銀行 記号 12345 番号 12345678", "bank_account", true},
		{"ゆうちょ銀行（記号：12345　番号：12345678）", "bank_account", true},
		{"12345-12345678", "bank_account", false},
		{"商品コード 12345-12345678", "bank_account", false},
		{"記号 12345 番号 12345678", "bank_account", false},
		{"鈴木 一郎 1234567", "bank_account", false},
		{"+81-90-1234-4567", "phone_jp", true},
		{"+81 3-1234-4567", "phone_jp", true},
		{"Tel: +81-50-1234-4567", "phone_jp", true},
		{"81-90-1234-4567", "phone_jp", false},
		{"+81-3-1234-4567-8901", "phone_jp", false},
		{"+81-3-1234", "phone_jp", false},
	}
	reg := newRegistry(t)
	for _, c := range cases {
		if got := hits(t, reg, c.target, c.in) > 0; got != c.want {
			t.Errorf("%q (%s): 検出=%v, want %v", c.in, c.target, got, c.want)
		}
	}
}

// 検出しないはずの普通の業務文。誤検出がないことを確かめる。
func TestNoFalsePositives(t *testing.T) {
	reg := newRegistry(t)
	texts := []string{
		"明日の会議は10時からです。資料を共有します。",
		"注文番号: 0123-456-789 の発送状況を教えてください。",
		"売上は前年比 105% で、合計 12,345,678 円でした。",
		"バージョン 1.2.3 をリリースします。",
		"2026-11-25 にリリース予定です。",
		"東京都千代田区丸の内1-9-2",
	}
	for _, s := range texts {
		for name, m := range reg.DetectAll(pattern.Normalize(s)) {
			t.Errorf("%q: %s を誤検出しました（%d 件）", s, name, len(m))
		}
	}
}

// ファジング。何を入れてもパニックせず、同じ入力には同じ結果を返すこと。
func FuzzDetect(f *testing.F) {
	seeds := []string{
		"", "0", "0.", "1234", "〒", "---", "ｱ", "\u200b",
		"〒100-0001", "電話090-1234-4567", "1234 5678 9018", "口座番号 1234567", "あ０９０－１２３４－５６７８",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	reg := engine.NewRegistry()
	reg.Add(Pack{})
	f.Fuzz(func(t *testing.T, s string) {
		n := pattern.Normalize(s)
		first := reg.DetectAll(n)
		if len(reg.DetectAll(n)) != len(first) {
			t.Fatal("同じ入力で結果が変わりました")
		}
	})
}
