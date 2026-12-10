package httpx

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const testKey = "evaluator-key-0123456789abcdef0123456789abcdef"

// secondKey は「別のキー」を表すテスト用の値。ベアラートークンに見える形にすると
// シークレットスキャナに検知されるため、キーらしくない文字列にしている。
const secondKey = "second-key-for-tests-only"

type recorded struct {
	route  string
	status int
}

type stubMetrics struct {
	mu    sync.Mutex
	calls []recorded
}

func (s *stubMetrics) HTTPInc(route string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, recorded{route, status})
}

func (s *stubMetrics) all() []recorded {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]recorded(nil), s.calls...)
}

func newGate(rps float64) (*Gate, *stubMetrics, *syncBuffer) {
	buf := &syncBuffer{}
	m := &stubMetrics{}
	log := slog.New(slog.NewJSONHandler(buf, nil))
	return &Gate{
		Evaluator: NewKeyRing(NewKeySet([]string{testKey}), nil, 0),
		Approver:  NewKeyRing(NewKeySet([]string{"approver-key-0123456789abcdef0123456789abcdef"}), nil, 0),
		Limiter:   NewRateLimiter(rps), Log: log, Metrics: m,
	}, m, buf
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func ok(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) }

// Webhook URL の検証。https で、ホストが hooks.slack.com と完全一致で、認証情報・クエリ・フラグメントを含まないこと。
func TestValidateSlackWebhook(t *testing.T) {
	good := "https://hooks.slack.com/services/" + "T00000000/B00000000/XXXXXXXXXXXXXXXXXXXXXXXX"
	if err := ValidateSlackWebhook(good); err != nil {
		t.Errorf("正しい URL が拒まれました: %v", err)
	}
	for name, url := range map[string]string{
		"http":          "http://hooks.slack.com/services/T/B/X",
		"subdomain":     "https://a.hooks.slack.com/services/T/B/X",
		"lookalike":     "https://hooks.slack.com.evil.example/services/T/B/X",
		"suffix":        "https://evilhooks.slack.com/services/T/B/X",
		"userinfo":      "https://user:pass@hooks.slack.com/services/T/B/X",
		"query":         good + "?x=1",
		"fragment":      good + "#x",
		"no path":       "https://hooks.slack.com",
		"port":          "https://hooks.slack.com:8443/services/T/B/X",
		"ip":            "https://192.0.2.1/services/T/B/X",
		"not a url":     "hooks.slack.com/services/T/B/X",
		"empty":         "",
		"space inside":  "https://hooks.slack.com/services/T B/X",
		"loopback name": "https://localhost/services/T/B/X",
	} {
		if err := ValidateSlackWebhook(url); err == nil {
			t.Errorf("%s: 受け入れられています: %s", name, url)
		} else if !errors.Is(err, ErrUnsafeDestination) || url != "" && strings.Contains(err.Error(), url) {
			t.Errorf("%s: エラーの形が違います: %v", name, err)
		}
	}
}

// 公開されたアドレスかどうかの判定。
func TestIsPublic(t *testing.T) {
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111", "2001:4860:4860::8888", "::ffff:8.8.8.8"} {
		if !IsPublic(netip.MustParseAddr(s)) {
			t.Errorf("%s は公開されたアドレスのはずです", s)
		}
	}
	for _, s := range []string{
		"127.0.0.1", "::1", "0.0.0.0", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1",
		"192.0.0.1", "192.0.2.1", "198.18.0.1", "198.51.100.1", "203.0.113.1", "224.0.0.1", "240.0.0.1", "255.255.255.255",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "fe80::1", "fc00::1", "fd00::1", "ff02::1", "2001:db8::1", "2001:2::1", "64:ff9b::1.2.3.4",
		"100::1", "2002::1",
	} {
		if IsPublic(netip.MustParseAddr(s)) {
			t.Errorf("%s は拒むべきアドレスです", s)
		}
	}
}

// APIキーの照合。形式が違うもの、一致しないものはすべて同じ扱いで拒む。
func TestKeySet(t *testing.T) {
	keys := NewKeySet([]string{testKey, secondKey})
	if keys.Empty() || NewKeySet(nil).Empty() != true || NewKeySet([]string{""}).Empty() != true {
		t.Fatal("Empty の判定が違います")
	}
	for name, header := range map[string]string{
		"正しい":      "Bearer " + testKey,
		"小文字のスキーム": "bearer " + testKey,
		"別のキー":     "Bearer " + secondKey,
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", header)
		if fp, ok := keys.Authenticate(r); !ok || len(fp) != 8 {
			t.Errorf("%s: 認められませんでした: %q %v", name, header, fp)
		}
	}
	for name, header := range map[string]string{
		"なし":     "",
		"誤り":     "Bearer wrong",
		"別の方式":   "Basic " + testKey,
		"前置きなし":  testKey,
		"空のトークン": "Bearer ",
		"長すぎる":   "Bearer " + strings.Repeat("a", 600),
		"空白を含む":  "Bearer a b",
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", header)
		if _, ok := keys.Authenticate(r); ok {
			t.Errorf("%s: 認められています: %q", name, header)
		}
	}
}

// 前段の共通の確認。認証、レート制限、パニックの捕捉、メトリクス。
func TestGate(t *testing.T) {
	gate, m, logs := newGate(50)
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", ok)
	mux.HandleFunc("/panic", func(http.ResponseWriter, *http.Request) { panic("secret-panic-value") })
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(RequestID(r.Context())))
	})
	h := gate.Wrap(mux)
	do := func(method, path, key, body string, headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// キーがなければ 401。形式が違っても同じ応答。
	for _, key := range []string{"", "wrong"} {
		w := do(http.MethodGet, "/ok", key, "", nil)
		if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"code":"unauthorized"`) {
			t.Errorf("キー %q: %d %s", key, w.Code, w.Body.String())
		}
	}
	w := do(http.MethodGet, "/ok", testKey, "", nil)
	if w.Code != 200 || w.Body.String() != "ok" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("OK: %d %q %v", w.Code, w.Body.String(), w.Header())
	}
	if w.Header().Get("X-Request-ID") == "" {
		t.Error("X-Request-ID が付与されていません")
	}
	// 呼び出し元の X-Request-ID を採用する。不正な値は無視して生成する。
	w = do(http.MethodGet, "/echo", testKey, "", map[string]string{"X-Request-ID": "caller-id-1"})
	if w.Body.String() != "caller-id-1" || w.Header().Get("X-Request-ID") != "caller-id-1" {
		t.Errorf("X-Request-ID の採用: %q %q", w.Body.String(), w.Header().Get("X-Request-ID"))
	}
	w = do(http.MethodGet, "/echo", testKey, "", map[string]string{"X-Request-ID": "bad id\n"})
	if w.Body.String() == "bad id\n" || !strings.HasPrefix(w.Body.String(), "req-") {
		t.Errorf("不正な X-Request-ID の扱い: %q", w.Body.String())
	}
	// パニックは 500 に変える。値は応答にもログにも出さない。
	w = do(http.MethodGet, "/panic", testKey, "", nil)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), `"code":"internal_error"`) || strings.Contains(w.Body.String(), "secret-panic-value") {
		t.Errorf("パニック: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(logs.String(), "secret-panic-value") || !strings.Contains(logs.String(), "ハンドラーが異常終了しました") {
		t.Errorf("パニックのログが違います: %s", logs.String())
	}
	// ヘルスチェックは認証不要。それ以外の知らないパスは認証が必要。
	if w = do(http.MethodGet, "/healthz", "", "", nil); w.Code != 404 {
		t.Errorf("/healthz: %d", w.Code)
	}
	if w = do(http.MethodGet, "/nope", "", "", nil); w.Code != 401 {
		t.Errorf("/nope: %d", w.Code)
	}
	// メトリクスには、拒んだリクエストもルートとステータスつきで記録される。
	// このハンドラーのパターンはメソッドを含まないため、ハンドラーまで届いたものはパスだけがラベルになる。
	var got []string
	for _, c := range m.all() {
		got = append(got, c.route+"="+strconv.Itoa(c.status))
	}
	if want := "unmatched=401,unmatched=401,/ok=200,/echo=200,/echo=200,/panic=500,GET /healthz=404,unmatched=401"; strings.Join(got, ",") != want {
		t.Errorf("メトリクスの記録が違います: %v", got)
	}
}

// レート制限は、キーごとに、まとめて受け付ける数までなら直ちに受け付ける。その後は毎秒の上限まで補充する。
func TestRateLimiter(t *testing.T) {
	l := NewRateLimiter(5) // 毎秒5件、まとめて受け付けるのは10件
	now := time.Unix(1700000000, 0)
	for i := 0; i < 10; i++ {
		if !l.Allow("a", now) {
			t.Fatalf("%d 件目が拒まれました", i+1)
		}
	}
	if l.Allow("a", now) {
		t.Error("上限を超えて受け付けています")
	}
	if !l.Allow("b", now) {
		t.Error("別のキーまで制限されています")
	}
	if l.Allow("a", now.Add(199*time.Millisecond)) {
		t.Error("補充される前に受け付けています")
	}
	if !l.Allow("a", now.Add(200*time.Millisecond)) || l.Allow("a", now.Add(200*time.Millisecond)) {
		t.Error("補充の量が違います（0.2秒で1件）")
	}
	// 長い間隔が空くと、まとめて受け付ける数（10件）まで回復する。
	later := now.Add(time.Hour)
	for i := 0; i < 10; i++ {
		if !l.Allow("a", later) {
			t.Fatalf("回復後の %d 件目が拒まれました", i+1)
		}
	}
	if l.Allow("a", later) {
		t.Error("回復後も上限を超えて受け付けています")
	}
}

// ゲートを通したレート制限。上限を超えたら 429 と Retry-After を返す。
func TestGateRateLimit(t *testing.T) {
	gate, _, _ := newGate(5)
	h := gate.Wrap(http.HandlerFunc(ok))
	var last *httptest.ResponseRecorder
	for i := 0; i < 12; i++ {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", "Bearer "+testKey)
		last = httptest.NewRecorder()
		h.ServeHTTP(last, r)
	}
	if last.Code != http.StatusTooManyRequests || !strings.Contains(last.Body.String(), `"code":"rate_limited"`) || last.Header().Get("Retry-After") == "" {
		t.Errorf("レート制限: %d %s", last.Code, last.Body.String())
	}
	// ヘルスチェックは制限しない（このハンドラーはどのパスも 200 で返す）。
	r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Errorf("認証不要のパスが制限されています: %d", w.Code)
	}
}

// 本文の上限と Content-Type。
func TestReadBody(t *testing.T) {
	read := func(contentType string, size int) error {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.Repeat("a", size)))
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		w := httptest.NewRecorder()
		r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
		_, err := ReadBody(r)
		return err
	}
	if err := read("application/json", 10); err != nil {
		t.Errorf("小さい本文: %v", err)
	}
	if err := read("application/json; charset=utf-8", 10); err != nil {
		t.Errorf("charset 付き: %v", err)
	}
	if err := read("text/plain", 10); !errors.Is(err, ErrUnsupportedMedia) {
		t.Errorf("Content-Type の誤り: %v", err)
	}
	if err := read("", 10); !errors.Is(err, ErrUnsupportedMedia) {
		t.Errorf("Content-Type なし: %v", err)
	}
	if err := read("application/json", MaxBodyBytes+1); !errors.Is(err, ErrBodyTooLarge) {
		t.Errorf("上限超過: %v", err)
	}
}

// 外部への通信には、公開されていないアドレスを許さない。
func TestOutboundClientRefusesPrivateAddresses(t *testing.T) {
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.Write([]byte("x"))
	}))
	defer server.Close()
	client := NewOutboundClient(2*time.Second, nil)
	for _, url := range []string{server.URL, "http://127.0.0.1:1/", "http://[::1]:1/", "http://localhost:1/", "http://169.254.169.254/latest/meta-data/"} {
		req, _ := http.NewRequest(http.MethodGet, url, nil)
		if _, err := client.Do(req); err == nil {
			t.Errorf("%s に接続できてしまいました", url)
		}
	}
	if hits != 0 {
		t.Errorf("ローカルのサーバーに届いています: %d", hits)
	}
}
