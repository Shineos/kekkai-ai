// Package httpx は、HTTPサーバーとクライアントの共通の安全な設定を提供する。
// 外部へのHTTP通信（Slack通知）に、宛先の検証と接続先の制限を課すために使う。
package httpx

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// ErrUnsafeDestination は、外部への通信先として許可されていないURL・アドレス。
var ErrUnsafeDestination = errors.New("httpx: 通信先が許可されていません")

// slackHost は、SlackのIncoming Webhookのホスト。完全一致だけを許す。
const slackHost = "hooks.slack.com"

// ValidateSlackWebhook は、SlackのIncoming WebhookのURLが、送信してよい形かどうかを検証する。
// https であること、ホストが hooks.slack.com と完全一致すること、認証情報・クエリ・フラグメントを含まないこと。
// 空白文字を含む URL は設定の誤りとして拒む。エラーメッセージにURLそのものを出さない（URLには秘密が含まれる）。
func ValidateSlackWebhook(raw string) error {
	if strings.ContainsAny(raw, " \t\r\n") {
		return fmt.Errorf("%w: Webhook URL に空白文字を含めることはできません", ErrUnsafeDestination)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: Webhook URL を解析できません", ErrUnsafeDestination)
	}
	switch {
	case u.Scheme != "https":
		return fmt.Errorf("%w: Webhook URL は https である必要があります", ErrUnsafeDestination)
	case !strings.EqualFold(u.Hostname(), slackHost) || u.Port() != "" && u.Port() != "443":
		return fmt.Errorf("%w: Webhook URL のホストが %s ではありません", ErrUnsafeDestination, slackHost)
	case u.User != nil:
		return fmt.Errorf("%w: Webhook URL に認証情報を含めることはできません", ErrUnsafeDestination)
	case u.RawQuery != "" || u.Fragment != "" || u.ForceQuery:
		return fmt.Errorf("%w: Webhook URL にクエリやフラグメントを含めることはできません", ErrUnsafeDestination)
	case u.Path == "" || u.Path == "/":
		return fmt.Errorf("%w: Webhook URL にパスがありません", ErrUnsafeDestination)
	}
	return nil
}

// NewOutboundClient は、外部のサービスにリクエストを送るためのクライアントを作る。
// リダイレクトを追わない。リクエスト先のURLは、呼び出し元が検証したものを使う
// （Slack通知では ValidateSlackWebhook）。
//
// proxy が nil のときは直接接続する。接続先は、解決した結果が公開されたアドレスであるものに限る
// （localhost、環回、プライベート、リンクローカル、予約済みのアドレスには接続しない）。
// proxy が nil でなければ、そのプロキシを経由して接続する。プロキシは導入者が専用の環境変数で
// 指定したもの（ParseProxy を参照）に限る。
// どちらのときも、汎用のプロキシの設定は読み込まない（環境変数 HTTPS_PROXY、HTTP_PROXY などは無視する）。
// 気づかずに通知が意図しない中継器を経由しないためである。
func NewOutboundClient(timeout time.Duration, proxy *url.URL) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: newOutboundTransport(proxy),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func newOutboundTransport(proxy *url.URL) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.IdleConnTimeout = 30 * time.Second
	if proxy == nil {
		t.Proxy = nil
		t.DialContext = dialPublic
		return t
	}
	t.Proxy = http.ProxyURL(proxy)
	t.DialContext = dialProxy
	return t
}

// ParseProxy は、導入者が環境変数で指定したプロキシのURLを検証する。空文字列なら nil（プロキシなし）を返す。
//
// プロキシは、外部への接続がプロキシ経由に限られる環境で Slack通知を送るために使う。
// 使えるのは http と https のスキームで、パス・クエリ・断片を含まないもの。認証情報は含められる
// （環境変数からだけ読み、ログには出さないこと）。エラーメッセージにURLそのものを出さない。
func ParseProxy(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || strings.ContainsAny(raw, " \t\r\n") {
		return nil, errors.New("httpx: プロキシのURLを解析できません")
	}
	switch {
	case u.Scheme != "http" && u.Scheme != "https":
		return nil, errors.New("httpx: プロキシのURLのスキームは http か https を指定してください")
	case u.Hostname() == "":
		return nil, errors.New("httpx: プロキシのURLにホストがありません")
	case u.Path != "" && u.Path != "/":
		return nil, errors.New("httpx: プロキシのURLにパスを含めないでください")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return nil, errors.New("httpx: プロキシのURLにクエリやフラグメントを含めないでください")
	}
	return u, nil
}

// ProxyAddress は、プロキシのURLをログに出せる形（スキーム、ホスト、ポートだけ）にする。
// 認証情報は出さない。proxy が nil なら空文字列。
func ProxyAddress(proxy *url.URL) string {
	if proxy == nil {
		return ""
	}
	return proxy.Scheme + "://" + proxy.Host
}

// dialProxy は、導入者が指定したプロキシに接続する。プロキシは内部ネットワークにあることが普通のため、
// プライベートと環回のアドレスへの接続は認める。
// リンクローカル（クラウドのメタデータサービスがある範囲を含む）、指定なし（0.0.0.0、::）、マルチキャストには接続しない。
// 解決したアドレスに直接接続することで、確認と接続の間で名前の解決結果がすり替わることを防ぐ。
func dialProxy(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, errors.New("httpx: プロキシのアドレスの形式が不正です")
	}
	var ip netip.Addr
	if parsed, err := netip.ParseAddr(host); err == nil {
		ip = parsed
	} else {
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil || len(ips) == 0 {
			return nil, errors.New("httpx: プロキシのホスト名を解決できません")
		}
		ip = ips[0]
	}
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsMulticast() {
		return nil, errors.New("httpx: プロキシのアドレスに接続できません（リンクローカル、指定なし、マルチキャストには接続しません）")
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	return d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
}

// dialPublic は、接続先（ホスト名またはIPアドレス）を解決し、公開されたアドレスのときだけ接続する。
// 解決したアドレスに直接接続することで、確認と接続の間で名前の解決結果がすり替わることを防ぐ。
func dialPublic(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("%w: アドレスの形式が不正です", ErrUnsafeDestination)
	}
	var ip netip.Addr
	if parsed, err := netip.ParseAddr(host); err == nil {
		ip = parsed
	} else {
		if strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") || !strings.Contains(host, ".") {
			return nil, fmt.Errorf("%w: ホスト名を解決できません", ErrUnsafeDestination)
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil || len(ips) == 0 {
			return nil, fmt.Errorf("%w: ホスト名を解決できません", ErrUnsafeDestination)
		}
		ip = ips[0]
	}
	if !IsPublic(ip) {
		return nil, fmt.Errorf("%w: 接続先が公開されていないアドレスです", ErrUnsafeDestination)
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	return d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
}

var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // このネットワーク
	netip.MustParsePrefix("100.64.0.0/10"),   // 共有アドレス空間（CGNAT）
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF のプロトコル割当
	netip.MustParsePrefix("192.0.2.0/24"),    // 文書用（TEST-NET-1）
	netip.MustParsePrefix("198.18.0.0/15"),   // ベンチマーク用
	netip.MustParsePrefix("198.51.100.0/24"), // 文書用（TEST-NET-2）
	netip.MustParsePrefix("203.0.113.0/24"),  // 文書用（TEST-NET-3）
	netip.MustParsePrefix("240.0.0.0/4"),     // 予約済み
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64（ well-known prefix）
	netip.MustParsePrefix("64:ff9b:1::/48"),  // NAT64（ローカル使用）
	netip.MustParsePrefix("100::/64"),        // 破棄専用
	netip.MustParsePrefix("2001:2::/48"),     // ベンチマーク用
	netip.MustParsePrefix("2001:db8::/32"),   // 文書用
	netip.MustParsePrefix("2002::/16"),       // 6to4
	netip.MustParsePrefix("3fff::/20"),       // 文書用
}

// IsPublic は、アドレスが外部のサービスに使われる公開されたアドレスかどうか。
// 環回、プライベート、リンクローカル、マルチキャスト、予約済みの範囲は false。
func IsPublic(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() {
		return false
	}
	for _, p := range reserved {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}
