package ids

import (
	"bytes"
	"sort"
	"strings"
	"testing"
)

func isHex(s string) bool {
	for _, c := range []byte(s) {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return len(s) > 0
}

// 承認ID は "rev_" + 16進数32桁。推測できない乱数で、重複しない。
func TestReviewID(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		id, err := ReviewID()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(id, "rev_") || len(id) != len("rev_")+32 || !isHex(strings.TrimPrefix(id, "rev_")) {
			t.Fatalf("形式が違います: %q", id)
		}
		if seen[id] {
			t.Fatalf("重複しています: %q", id)
		}
		seen[id] = true
	}
}

// 審査ID は "evl_" + UUIDv7（16進数32桁）。時刻の順に並ぶ。
func TestEvaluationID(t *testing.T) {
	const n = 2000
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		id, err := EvaluationID()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(id, "evl_") || len(id) != len("evl_")+32 || !isHex(strings.TrimPrefix(id, "evl_")) {
			t.Fatalf("形式が違います: %q", id)
		}
		// UUIDv7 であること（6番目のバイトの上位4ビットが 0111、8番目のバイトの上位2ビットが 10）。
		hexPart := strings.TrimPrefix(id, "evl_")
		if hexPart[12] != '7' || !strings.ContainsRune("89ab", rune(hexPart[16])) {
			t.Fatalf("UUIDv7 の形式ではありません: %q", id)
		}
		ids = append(ids, id)
	}
	sorted := append([]string(nil), ids...)
	sort.Strings(sorted)
	for i := range ids {
		if ids[i] != sorted[i] {
			t.Fatalf("first mismatch at %d: gen=%s sorted=%s prevGen=%s", i, ids[i], sorted[i], ids[i-1])
		}
	}
	unique := map[string]bool{}
	for _, id := range ids {
		if unique[id] {
			t.Fatalf("重複しています: %q", id)
		}
		unique[id] = true
	}
}

func TestHashes(t *testing.T) {
	if got := RequestHash([]byte("abc")); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Errorf("SHA-256 の値が違います: %s", got)
	}
	if got := RequestHash([]byte(`{"a":1}`)); got == RequestHash([]byte(`{"a": 1}`)) {
		t.Error("空白が違う本文が同じハッシュになっています")
	}
	const key = "evaluator-key-0123456789abcdef0123456789abcdef"
	fp := KeyFingerprint(key)
	if len(fp) != 8 || !isHex(fp) || strings.Contains(fp, "evaluator") {
		t.Errorf("指紋の形式が違います: %q", fp)
	}
	if KeyFingerprint("other-key-0123456789abcdef0123456789abcdef") == fp {
		t.Error("別のキーが同じ指紋になっています")
	}
	if len(KeyHash(key)) != 32 || bytes.Equal(KeyHash(key), KeyHash(key+"x")) {
		t.Error("照合用のハッシュが違います")
	}
}
