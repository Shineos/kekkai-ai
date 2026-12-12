// Package envtest は、OpenTelemetry の SDK が「プロセスで一度だけ」読む環境変数に関わる試験を置く。
// 中身は試験だけ。
//
// net/http はプロキシの環境変数（HTTP_PROXY など）を、crypto/x509 は SSL_CERT_FILE を、
// SDK の既定のリソースは OTEL_RESOURCE_ATTRIBUTES を、それぞれプロセスで最初に使うときに一度だけ読む。
// ほかの試験と同じバイナリで動かすと、先に動いた試験がこれらを読んでしまい、環境変数を差し替えられない。
// そのため、このディレクトリだけ別のテストバイナリにする。
package envtest
