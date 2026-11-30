package httpx

import (
	"crypto/tls"
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/GuangxiZheng/kekkai-ai/internal/testutil"
)

const proxyUserURL = "http://user:secret@10.0.0.5:3128"

// 導入者が指定したプロキシのURLの検証。空ならプロキシなし。スキームは http か https だけ。
// 認証情報は含められるが、ログに出す形（ProxyAddress）からは除かれる。エラーメッセージにURLを出さない。
func TestParseProxy(t *testing.T) {
	if p, err := ParseProxy("  "); err != nil || p != nil {
		t.Errorf("空のときはプロキシなしになるはずです: %v %v", p, err)
	}
	for name, raw := range map[string]string{
		"http":        "http://proxy.example.com:3128",
		"https":       "https://proxy.example.com",
		"path":        "http://proxy.example.com:3128/",
		"single":      "http://proxy:3128",
		"loopback":    "http://127.0.0.1:3128",
		"ipv6 ula":    "http://[fd00::5]:3128",
		"credentials": proxyUserURL,
	} {
		p, err := ParseProxy(raw)
		if err != nil || p == nil {
			t.Errorf("%s: 受け入れられませんでした: %v", name, err)
		}
	}
	p, err := ParseProxy(proxyUserURL)
	if err != nil {
		t.Fatal(err)
	}
	if a := ProxyAddress(p); a != "http://10.0.0.5:3128" {
		t.Errorf("ログに出す形から認証情報が除かれていません: %s", a)
	}
	if ProxyAddress(nil) != "" {
		t.Errorf("プロキシなしのときは空文字列のはずです")
	}
	for name, raw := range map[string]string{
		"socks5":      "socks5://proxy.example.com:1080",
		"no host":     "http://",
		"no scheme":   "proxy.example.com:3128",
		"path":        "http://user:secret@proxy.example.com:3128/foo",
		"query":       "http://proxy.example.com:3128?x=1",
		"fragment":    "http://proxy.example.com:3128#x",
		"space":       "http://proxy.example.com:3128 x",
		"bad percent": "http://proxy.example.com:31%zz28",
	} {
		_, err := ParseProxy(raw)
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: 扱いが違います: %v", name, err)
		}
	}
}

// 導入者がプロキシを指定したときは、プロキシを経由して Slack に接続する。
// プロキシには CONNECT hooks.slack.com:443 だけが届く。プロキシから先は TLS で守られ、
// クライアントは Slack のホスト名の証明書を検証する（信頼していない認証局の証明書では接続できない）。
// プロキシを指定しないときは、汎用の環境変数 HTTPS_PROXY を設定してもプロキシを使わない。
func TestOutboundClientUsesConfiguredProxy(t *testing.T) {
	slack := testutil.NewSlackFake(t)
	proxyURL, err := url.Parse(slack.ProxyURL())
	if err != nil {
		t.Fatal(err)
	}
	const target = "https://" + slackHost + "/services/T0/B0/X"

	client := NewOutboundClient(5*time.Second, proxyURL)
	// テスト用の認証局だけを信頼する。
	client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: slack.Pool()}
	resp, err := client.Get(target)
	if err != nil {
		t.Fatalf("プロキシ経由で接続できません: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(slack.Requests()) != 1 ||
		strings.Join(slack.Connects(), ",") != slackHost+":443" || slack.OtherRequests() != 0 {
		t.Errorf("状況が違います: status=%d requests=%+v connects=%v others=%d", resp.StatusCode, slack.Requests(), slack.Connects(), slack.OtherRequests())
	}

	// テスト用の認証局を信頼していなければ、検証に失敗する（プロキシが別のサーバーにすり替えても気づく）。
	before := len(slack.Connects())
	system := NewOutboundClient(5*time.Second, proxyURL)
	if _, err := system.Get(target); err == nil {
		t.Errorf("信頼していない認証局の証明書で接続できてしまいました")
	}
	if len(slack.Requests()) != 1 || len(slack.Connects()) != before+1 {
		t.Errorf("検証に失敗した試行の扱いが違います: requests=%d connects=%v", len(slack.Requests()), slack.Connects())
	}

	// プロキシを指定しないときは、HTTPS_PROXY を設定してもプロキシを使わない。
	// 公開されていない宛先には、プロキシ経由でもなく、直接も接続しない。
	t.Setenv("HTTPS_PROXY", slack.ProxyURL())
	t.Setenv("https_proxy", slack.ProxyURL())
	before = len(slack.Connects())
	direct := NewOutboundClient(5*time.Second, nil)
	for _, raw := range []string{"http://" + slack.ProxyURL()[len("http://"):] + "/", "http://127.0.0.1:1/"} {
		if _, err := direct.Get(raw); err == nil {
			t.Errorf("%s に接続できてしまいました", raw)
		}
	}
	if len(slack.Connects()) != before || slack.OtherRequests() != 0 {
		t.Errorf("プロキシを指定していないのにプロキシに届いています: %v %d", slack.Connects(), slack.OtherRequests())
	}
}

// プロキシに認証情報を含むときは、CONNECT に Proxy-Authorization（Basic 認証）を付ける。
// 認証情報がなければ付けない。
func TestOutboundClientProxyAuth(t *testing.T) {
	slack := testutil.NewSlackFake(t)
	authenticated, err := url.Parse(slack.ProxyURL())
	if err != nil {
		t.Fatal(err)
	}
	// 固定のダミーの認証情報。どこにも使えない値。
	authenticated.User = url.UserPassword("proxy-user", "proxy-secret")
	// 順序を固定する（マップの走査は順序が決まらないため）。
	for _, c := range []struct {
		name  string
		proxy *url.URL
	}{{"認証なし", mustProxy(t, slack.ProxyURL())}, {"認証あり", authenticated}} {
		client := NewOutboundClient(5*time.Second, c.proxy)
		client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: slack.Pool()}
		resp, err := client.Get("https://" + slackHost + "/services/T0/B0/X")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		resp.Body.Close()
	}
	auth := slack.ProxyAuth()
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("proxy-user:proxy-secret"))
	if len(auth) != 2 || auth[0] != "" || auth[1] != want {
		t.Errorf("Proxy-Authorization が違います: %v", auth)
	}
}

// mustProxy は、URL をプロキシとして解析する（試験の準備）。
func mustProxy(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// プロキシの宛先の検査。リンクローカル（クラウドのメタデータサービスなど）、指定なしのアドレスには接続しない。
// プライベートと環回は認める（プロキシは内部ネットワークにあることが普通なため）。
func TestDialProxyRefusesLinkLocal(t *testing.T) {
	for _, addr := range []string{"169.254.169.254:80", "[fe80::1]:80", "0.0.0.0:3128", "[::]:3128", "224.0.0.1:3128"} {
		if c, err := dialProxy(t.Context(), "tcp", addr); err == nil {
			c.Close()
			t.Errorf("%s に接続できてしまいました", addr)
		}
	}
	if _, err := dialProxy(t.Context(), "tcp", "proxy.invalid:3128"); err == nil {
		t.Errorf("解決できないホスト名で接続できてしまいました")
	}
	// 環回のプロキシには接続できる。
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer backend.Close()
	_, port, _ := net.SplitHostPort(backend.Listener.Addr().String())
	c, err := dialProxy(t.Context(), "tcp", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		t.Fatalf("環回のプロキシに接続できません: %v", err)
	}
	c.Close()
}
