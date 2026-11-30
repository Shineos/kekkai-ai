// Package testutil は、試験で使う部品を提供する。本番のバイナリにはリンクされない（試験からだけ使うこと）。
package testutil

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// SlackHost は、Slack の Incoming Webhook のホスト。
const SlackHost = "hooks.slack.com"

// SlackRequest は、模擬の Slack が受け取ったリクエスト1件。
type SlackRequest struct {
	Method string
	Path   string
	Body   string
}

// SlackFake は、Slack の Incoming Webhook の模擬。
// ローカルの TLS サーバー（Slack のホスト名の証明書を持つ）と、そこへ中継する CONNECT プロキシからなる。
// Kekkai-AI は Webhook のホストを hooks.slack.com に固定しているため、ローカルで受け取るには
// プロキシ経由にして（ProxyURL）、クライアントに模擬の認証局を信頼させる（CAFile または Pool）。
type SlackFake struct {
	backend  *httptest.Server
	proxy    *httptest.Server
	pool     *x509.CertPool
	proxyURL string
	caFile   string

	mu       sync.Mutex
	requests []SlackRequest
	connects []string // プロキシが受け取った CONNECT の宛先
	auth     []string // プロキシが受け取った CONNECT の Proxy-Authorization ヘッダー（なければ空文字列）
	others   int      // プロキシが受け取った、CONNECT 以外のリクエストの件数
	status   int
	body     string
}

// NewSlackFake は、模擬の Slack を起動する。試験が終わると止める。
// 鍵と証明書は実行のたびに生成する（ファイルにもソースにも固定の鍵を書かない）。
func NewSlackFake(t testing.TB) *SlackFake {
	t.Helper()
	f := &SlackFake{status: http.StatusOK, body: "ok"}
	pool, cert, caPEM, err := newCA()
	if err != nil {
		t.Fatal(err)
	}
	f.pool = pool
	f.backend = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	f.backend.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	// 証明書の検証に失敗する試行ではハンドシェイクのエラーがログに出るため、捨てる。
	f.backend.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.backend.StartTLS()
	f.proxy = httptest.NewServer(http.HandlerFunc(f.relay))
	f.proxyURL = f.proxy.URL
	f.caFile = filepath.Join(t.TempDir(), "slack-fake-ca.pem")
	if err := os.WriteFile(f.caFile, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		f.proxy.Close()
		f.backend.Close()
	})
	return f
}

// ProxyURL は、模擬のプロキシのURL（KEKKAI_SLACK_PROXY_URL に渡す）。
func (f *SlackFake) ProxyURL() string { return f.proxyURL }

// CAFile は、模擬の認証局の証明書（PEM）のファイル。プロセスの SSL_CERT_FILE に渡すと、
// そのプロセスの TLS クライアントがこの認証局を信頼する。
func (f *SlackFake) CAFile() string { return f.caFile }

// Pool は、模擬の認証局だけを含む証明書のプール（tls.Config の RootCAs に渡す）。
func (f *SlackFake) Pool() *x509.CertPool { return f.pool }

// Respond は、次からの応答を設定する。
func (f *SlackFake) Respond(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.body = status, body
}

// Requests は、模擬の Slack が受け取ったリクエスト。
func (f *SlackFake) Requests() []SlackRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]SlackRequest(nil), f.requests...)
}

// Connects は、模擬のプロキシが受け取った CONNECT の宛先。
func (f *SlackFake) Connects() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.connects...)
}

// ProxyAuth は、模擬のプロキシが受け取った CONNECT の Proxy-Authorization ヘッダーの値（CONNECT の数だけ。なければ空文字列）。
func (f *SlackFake) ProxyAuth() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.auth...)
}

// OtherRequests は、模擬のプロキシが受け取った、CONNECT 以外のリクエストの件数。
func (f *SlackFake) OtherRequests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.others
}

// serve は、Slack の応答代わり。
func (f *SlackFake) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.requests = append(f.requests, SlackRequest{Method: r.Method, Path: r.URL.Path, Body: string(raw)})
	status, body := f.status, f.body
	f.mu.Unlock()
	w.WriteHeader(status)
	io.WriteString(w, body)
}

// relay は、CONNECT だけを受けて、接続先に関係なく模擬の Slack にそのまま中継する。
func (f *SlackFake) relay(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		f.mu.Lock()
		f.others++
		f.mu.Unlock()
		http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
		return
	}
	f.mu.Lock()
	f.connects = append(f.connects, r.Host)
	f.auth = append(f.auth, r.Header.Get("Proxy-Authorization"))
	f.mu.Unlock()
	upstream, err := net.Dial("tcp", f.backend.Listener.Addr().String())
	if err != nil {
		http.Error(w, "upstream", http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		upstream.Close()
		http.Error(w, "hijack", http.StatusInternalServerError)
		return
	}
	client, _, err := hj.Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	fmt.Fprint(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
	go func() {
		io.Copy(upstream, client)
		upstream.Close()
	}()
	io.Copy(client, upstream)
	client.Close()
}

// newCA は、テスト用の認証局と、Slack のホスト名で署名したサーバー証明書、認証局の証明書（PEM）を作る。
func newCA() (*x509.CertPool, tls.Certificate, []byte, error) {
	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, tls.Certificate{}, nil, err
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kekkai test ca"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, tls.Certificate{}, nil, err
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, tls.Certificate{}, nil, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, tls.Certificate{}, nil, err
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: SlackHost}, DNSNames: []string{SlackHost},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		return nil, tls.Certificate{}, nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return pool, tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), nil
}
