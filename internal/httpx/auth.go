package httpx

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// maxTokenLength は、ベアラートークンとして受け付ける長さの上限。これを超えるものは直ちに拒む。
const maxTokenLength = 512

// KeySet は、APIキーの集合。メモリ上では SHA-256 のハッシュとしてだけ保持する。
type KeySet struct {
	hashes [][]byte
}

// NewKeySet は、キーの集合をハッシュ化して作る。空のキーは無視する。
func NewKeySet(keys []string) *KeySet {
	k := &KeySet{}
	for _, key := range keys {
		if key == "" {
			continue
		}
		sum := sha256.Sum256([]byte(key))
		k.hashes = append(k.hashes, sum[:])
	}
	return k
}

// Empty は、キーが1つも設定されていないかどうか。
func (k *KeySet) Empty() bool { return k == nil || len(k.hashes) == 0 }

// ValidateOutboundURL は、外部に送るリクエストの URL（コールバックの送信先など）の書式を確かめる。
// https スキーム、ホストあり、userinfo なし、空白を含まないこと。接続の段階では、
// 公開されたアドレス以外（環回・プライベート・リンクローカルなど）を拒む（NewOutboundClient）。
func ValidateOutboundURL(raw string) error {
	if strings.ContainsAny(raw, " \t\r\n") {
		return errors.New("URLに空白を含めることはできません")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("URLを解析できません")
	}
	switch {
	case u.Scheme != "https":
		return errors.New("URLは https で始めてください")
	case u.Hostname() == "":
		return errors.New("URLにホストがありません")
	case u.User != nil:
		return errors.New("URLに認証情報を含めることはできません")
	case len(raw) > 500:
		return errors.New("URLが長すぎます（500文字以内）")
	}
	return nil
}

// Fingerprints は、キーごとの指紋（SHA-256 の先頭8桁）を、設定した順で返す。
// 承認用キーにラベル（KEKKAI_APPROVER_LABELS）を対応させるときに使う。
func (k *KeySet) Fingerprints() []string {
	if k == nil {
		return nil
	}
	out := make([]string, 0, len(k.hashes))
	for _, h := range k.hashes {
		out = append(out, hex.EncodeToString(h[:4]))
	}
	return out
}

// bearerToken は、Authorization ヘッダーからベアラートークンを取り出す。
// 形式が違う、長すぎる、空白や制御文字を含むものは受け付けない。
func bearerToken(r *http.Request) (string, bool) {
	return bearerTokenLimit(r, maxTokenLength)
}

// bearerTokenLimit は、長さの上限を指定してベアラートークンを取り出す。
// API キーは短い上限（maxTokenLength）で、SSO の ID トークン（JWT）は 8 KiB まで受け付ける。
func bearerTokenLimit(r *http.Request, limit int) (string, bool) {
	h := r.Header.Get("Authorization")
	scheme, token, found := strings.Cut(h, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimRight(token, " \t")
	if token == "" || len(token) > limit || strings.ContainsFunc(token, func(c rune) bool { return c <= 0x20 || c == 0x7f }) {
		return "", false
	}
	return token, true
}

// Authenticate は、リクエストのベアラートークンがこの集合のキーと一致するかを調べる。
// 一致したときは、キーの指紋（SHA-256 の先頭8桁）を返す。しなかったときは、理由を区別しない。
// 比較は定時間で行い、どのキーに一致したかも処理時間から分からないようにする。
func (k *KeySet) Authenticate(r *http.Request) (string, bool) {
	if k.Empty() {
		return "", false
	}
	token, ok := bearerToken(r)
	if !ok {
		return "", false
	}
	sum := sha256.Sum256([]byte(token))
	matched := 0
	for _, h := range k.hashes {
		matched |= subtle.ConstantTimeCompare(sum[:], h)
	}
	if matched != 1 {
		return "", false
	}
	return hex.EncodeToString(sum[:4]), true
}
