package envtest

import (
	"context"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Shineos/kekkai-ai/internal/otelx"
)

// resourceEnv は、OTEL_RESOURCE_ATTRIBUTES で載せる属性。プロセスで一度だけ読まれるため、試験全体で同じ値にする。
const resourceEnv = "deployment.environment=envtest"

// signalPaths は、スパン・メトリクス・ログを1回ずつ書き出したときに収集器が受け取る経路（並び替えた形）。
var signalPaths = []string{"/v1/logs", "/v1/metrics", "/v1/traces"}

var (
	// proxy は模擬のプロキシ。環境変数に指定するアドレスはプロセスで一度だけ読まれるため、試験全体で1つを使う。
	proxy     *httptest.Server
	proxySeen = &recorder{}
	// tlsCollector は https の模擬の収集器。SSL_CERT_FILE で信頼させる証明書もプロセスで一度だけ読まれるため、
	// 試験全体で1つを使う。
	tlsCollector *httptest.Server
	tlsSeen      = &recorder{}
	// certFile は tlsCollector の証明書を PEM で置いたファイル（SSL_CERT_FILE に指定する）。
	certFile string
)

func TestMain(m *testing.M) {
	proxy = httptest.NewServer(proxySeen)
	tlsCollector = httptest.NewTLSServer(tlsSeen)
	if f, err := os.CreateTemp("", "envtest-*.crt"); err == nil {
		certFile = f.Name()
		_ = f.Close()
		certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsCollector.Certificate().Raw})
		_ = os.WriteFile(certFile, certPEM, 0o600)
	}
	code := m.Run()
	proxy.Close()
	tlsCollector.Close()
	if certFile != "" {
		os.Remove(certFile)
	}
	os.Exit(code)
}

// recorder は、届いた要求を記録するだけのサーバー。模擬の収集器として、模擬のプロキシとして使う。
type recorder struct {
	mu     sync.Mutex
	paths  []string
	bodies map[string][]byte // 経路 → その経路の最初の要求の本文
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paths = append(r.paths, req.URL.Path)
	if r.bodies == nil {
		r.bodies = map[string][]byte{}
	}
	if _, seen := r.bodies[req.URL.Path]; !seen {
		r.bodies[req.URL.Path] = body
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
}

// count は、これまでに受けた要求の件数を返す。
func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.paths)
}

// sortedPaths は、受けた要求の経路を並び替えて返す。
func (r *recorder) sortedPaths() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	paths := slices.Clone(r.paths)
	slices.Sort(paths)
	return paths
}

// body は、経路の最初の要求の本文を返す。
func (r *recorder) body(path string) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bodies[path]
}

// setOnceEnv は、プロセスで一度だけ読まれる環境変数を設定する。otelx を組み立てる前に呼ぶ。
// 先に動いた試験が別の値で読み込むと、後の試験では差し替えられないため、プロキシ・リソース属性・
// SSL_CERT_FILE の値はすべての試験で同じにする（試験全体で1つの模擬を使う）。
// 模擬のプロキシには何も届かないことを確かめるため、HTTP_PROXY と HTTPS_PROXY は常に模擬のプロキシを指す。
func setOnceEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy"} {
		t.Setenv(key, proxy.URL)
	}
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		t.Setenv(key, "")
	}
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", resourceEnv)
	t.Setenv("SSL_CERT_FILE", certFile)
}

// newCollector は、この試験専用の模擬の収集器を立てる。
func newCollector(t *testing.T) (*httptest.Server, *recorder) {
	t.Helper()
	seen := &recorder{}
	srv := httptest.NewServer(seen)
	t.Cleanup(srv.Close)
	return srv, seen
}

// newCollectorOnHostIP は、環回以外のアドレスで待つ模擬の収集器を立てる。
// net/http は localhost と環回アドレスへの要求はプロキシを経由させない（http.ProxyFromEnvironment の扱い）。
// プロキシの環境変数が効くかどうかを確かめるには、収集器を環回以外のアドレスにする必要がある
// （実際の導入でも、収集器はコンテナの外や別のホストに置くのが普通）。
func newCollectorOnHostIP(t *testing.T) (*httptest.Server, *recorder) {
	t.Helper()
	ip := hostIPv4()
	if ip == "" {
		t.Skip("環回以外の IPv4 のアドレスがない環境では確かめられない")
	}
	l, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Skipf("環回以外のアドレスで待てません: %v", err)
	}
	seen := &recorder{}
	srv := httptest.NewUnstartedServer(seen)
	srv.Listener.Close() // newLocalListener が作った環回の待受は使わない
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, seen
}

// hostIPv4 は、このホストの環回以外の IPv4 アドレスを1つ返す（なければ空文字列）。
func hostIPv4() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, addr := range addrs {
		ipnet, ok := addr.(*net.IPNet)
		if !ok {
			continue
		}
		ip := ipnet.IP.To4()
		if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		return ip.String()
	}
	return ""
}

// exportAll は、スパンとメトリクス、ログレコードを1件ずつ endpoint に書き出す。
func exportAll(t *testing.T, endpoint string) {
	t.Helper()
	tel, err := otelx.New(otelx.Options{Endpoint: endpoint, MetricsInterval: time.Hour})
	if err != nil {
		t.Fatalf("書き出しを組み立てられません: %v", err)
	}
	_, span := tel.Tracer().Start(context.Background(), "envtest")
	span.End()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := tel.Shutdown(ctx); err != nil {
		t.Errorf("スパンとメトリクスを書き出せません: %v", err)
	}

	logs, err := otelx.NewLogExporter(otelx.Options{Endpoint: endpoint})
	if err != nil {
		t.Fatalf("ログの書き出し先を作れません: %v", err)
	}
	var r log.Record
	r.SetTimestamp(time.Now())
	r.SetEventName("envtest")
	r.SetBody(attribute.StringValue("envtest"))
	logs.Logger().Emit(ctx, r)
	if err := logs.Flush(ctx); err != nil {
		t.Errorf("ログを書き出せません: %v", err)
	}
	if err := logs.Shutdown(ctx); err != nil {
		t.Errorf("ログの書き出し先を片付けられません: %v", err)
	}
}

// assertDirect は、収集器が3種の信号を受け取り、模擬のプロキシには何も届いていないことを確かめる。
func assertDirect(t *testing.T, seen *recorder, proxyBefore int) {
	t.Helper()
	if got := seen.sortedPaths(); !slices.Equal(got, signalPaths) {
		t.Errorf("収集器が受け取った経路が違います:\n実際: %v\n期待: %v", got, signalPaths)
	}
	if got := proxySeen.count() - proxyBefore; got != 0 {
		t.Errorf("模擬のプロキシに %d 件届きました。汎用のプロキシの環境変数を読んでいます", got)
	}
}

// OTLP の書き出し（スパン・メトリクス・監査イベントのログ）は、汎用のプロキシの環境変数を読まない。
// HTTP_PROXY と HTTPS_PROXY に模擬のプロキシを指定していても、収集器に直接届く。
// Slack 通知と同じ規約（導入者が明示的に指定したときだけプロキシを使う。気づかずに意図しない中継器を
// 経由しない）。書き出しには実行者のIDを載せた監査イベントが含まれうる。
// 収集器は環回以外のアドレスに置く（環回への要求は、プロキシの環境変数があっても net/http がプロキシに回さないため）。
func TestExportIgnoresGenericProxy(t *testing.T) {
	setOnceEnv(t)
	srv, seen := newCollectorOnHostIP(t)

	before := proxySeen.count()
	exportAll(t, srv.URL)

	assertDirect(t, seen, before)
}

// OTEL_RESOURCE_ATTRIBUTES で指定した属性は、Kekkai-AI が固定する service.name を除いてリソースに載る。
func TestResourceAttributesFromEnv(t *testing.T) {
	setOnceEnv(t)
	srv, seen := newCollector(t)

	exportAll(t, srv.URL)

	var req coltracepb.ExportTraceServiceRequest
	if err := proto.Unmarshal(seen.body("/v1/traces"), &req); err != nil {
		t.Fatalf("スパンの本文を読めません: %v", err)
	}
	attrs := map[string]string{}
	for _, rs := range req.GetResourceSpans() {
		for _, kv := range rs.GetResource().GetAttributes() {
			attrs[kv.GetKey()] = kv.GetValue().GetStringValue()
		}
	}
	if attrs["deployment.environment"] != "envtest" {
		t.Errorf("OTEL_RESOURCE_ATTRIBUTES の属性がリソースに載っていません: %v", attrs)
	}
	if attrs["service.name"] != "kekkai" {
		t.Errorf("service.name が kekkai になっていません: %q", attrs["service.name"])
	}
}

// SSL_CERT_FILE で信頼させた証明書の収集器には、検証を省かずに書き出せる。
// 内部の認証局で署名された収集器で KEKKAI_OTLP_TLS_SKIP_VERIFY に頼らないための経路。
func TestPrivateCAViaSSLCertFile(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("SSL_CERT_FILE は Linux でだけ使える")
	}
	setOnceEnv(t)

	before := proxySeen.count()
	exportAll(t, tlsCollector.URL)

	assertDirect(t, tlsSeen, before)
}
