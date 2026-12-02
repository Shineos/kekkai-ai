package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Shineos/kekkai-ai/internal/mcp"
)

// mcpGatewayCommand は、`kekkai mcp-gateway` サブコマンド:
// MCP クライアントと対象 MCP サーバーの間に立ち、tools/call を Kekkai-AI で審査してから通す。
//
// 使い方:
//
//	kekkai mcp-gateway [--kekkai-url URL] [--review-timeout-ms 30000] ... -- <対象サーバーのコマンド...>
//
// 審査用キーは KEKKAI_EVALUATOR_KEY 環境変数を推奨（argv は ps で見えるため）。
func mcpGatewayCommand(args []string) int {
	fs := flag.NewFlagSet("kekkai mcp-gateway", flag.ContinueOnError)
	kekkaiURL := fs.String("kekkai-url", "http://127.0.0.1:8080", "審査 API の URL")
	evaluatorKey := fs.String("kekkai-evaluator-key", "", "審査用キー（未指定なら KEKKAI_EVALUATOR_KEY 環境変数）")
	reviewTimeoutMS := fs.Int("review-timeout-ms", 30000, "HUMAN_REVIEW の保留時間（ミリ秒）")
	evaluateTimeoutMS := fs.Int("evaluate-timeout-ms", 5000, "審査 API 1 回のタイムアウト（ミリ秒）")
	maxMessageBytes := fs.Int("max-message-bytes", 256*1024, "1 メッセージ（行）の上限（バイト）")
	maxConcurrentHolds := fs.Int("max-concurrent-holds", 32, "同時保留の上限")
	metricsListen := fs.String("metrics-listen", "", "メトリクスの待受アドレス（省略時無効。127.0.0.1 のみ許可）")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	command := fs.Args()
	if len(command) == 0 {
		fmt.Fprintln(os.Stderr, "使い方: kekkai mcp-gateway [フラグ...] -- <対象 MCP サーバーのコマンドと引数...>")
		return 2
	}
	key := strings.TrimSpace(*evaluatorKey)
	if key == "" {
		key = strings.TrimSpace(os.Getenv("KEKKAI_EVALUATOR_KEY"))
	}
	if key == "" {
		fmt.Fprintln(os.Stderr, "mcp: 審査用キーがありません。KEKKAI_EVALUATOR_KEY を設定してください")
		return 2
	}

	evaluateTimeout := time.Duration(*evaluateTimeoutMS) * time.Millisecond
	cfg := mcp.Config{
		BaseURL:            *kekkaiURL,
		EvaluatorKey:       key,
		ReviewTimeout:      time.Duration(*reviewTimeoutMS) * time.Millisecond,
		EvaluateTimeout:    evaluateTimeout,
		MaxMessageBytes:    *maxMessageBytes,
		MaxConcurrentHolds: *maxConcurrentHolds,
		Command:            command,
		Metrics:            mcp.NewMetrics(),
	}
	if err := startMetrics(*metricsListen, cfg.Metrics); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := mcp.Run(ctx, cfg, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// startMetrics は、--metrics-listen が指定されたときだけ /metrics を公開する。
// 待受は localhost に限る（メトリクスに認証はないため）。
func startMetrics(addr string, m *mcp.Metrics) error {
	if strings.TrimSpace(addr) == "" {
		return nil
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("mcp: --metrics-listen が不正です: %w", err)
	}
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return errors.New("mcp: --metrics-listen は localhost に限ります")
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("mcp: メトリクスを待ち受けられません: %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", m.Handler())
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
	}
	go func() { _ = srv.Serve(ln) }()
	return nil
}
