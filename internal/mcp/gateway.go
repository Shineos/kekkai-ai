package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Config は、ゲートウェイの設定（cmd/kekkai の mcp-gateway サブコマンドから組み立てる）。
type Config struct {
	BaseURL            string        // 審査 API の URL（http/https）
	EvaluatorKey       string        // 審査用キー
	ReviewTimeout      time.Duration // HUMAN_REVIEW の保留時間（既定 30 秒）
	EvaluateTimeout    time.Duration // 審査 API 1 回のタイムアウト（既定 5 秒）
	MaxMessageBytes    int           // 1 メッセージ（行）的上限（既定 256KiB）
	MaxConcurrentHolds int           // 同時保留の上限（既定 32）
	Command            []string      // 対象 MCP サーバーのコマンドと引数
	Env                []string      // 子プロセスに渡す環境変数（nil なら全継承）
	Metrics            *Metrics
	Log                *slog.Logger // 省略時は stderr へのテキストハンドラ
}

const (
	defaultReviewTimeout   = 30 * time.Second
	defaultEvaluateTimeout = 5 * time.Second
	defaultMaxMessageBytes = 256 * 1024
	defaultMaxHolds        = 32
	holdPollInterval       = time.Second
	childTermGrace         = 5 * time.Second
)

// Run は、ゲートウェイを実行する。in は MCP クライアントの stdin、out はクライアントへの stdout。
// 対象 MCP サーバーは cfg.Command を子プロセスとして起動する。
// 戻るのは、クライアントの stdin が閉じたとき、ctx がキャンセルされたとき、または起動失敗のとき。
func Run(ctx context.Context, cfg Config, in io.Reader, out io.Writer) error {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	kk, err := NewKekkai(cfg.BaseURL, cfg.EvaluatorKey, cfg.EvaluateTimeout)
	if err != nil {
		return err
	}
	if len(cfg.Command) == 0 {
		return errors.New("mcp: 対象 MCP サーバーのコマンドがありません（-- の後に指定してください）")
	}
	if cfg.ReviewTimeout <= 0 {
		cfg.ReviewTimeout = defaultReviewTimeout
	}
	if cfg.MaxMessageBytes <= 0 {
		cfg.MaxMessageBytes = defaultMaxMessageBytes
	}
	if cfg.MaxConcurrentHolds <= 0 {
		cfg.MaxConcurrentHolds = defaultMaxHolds
	}

	child, err := startChild(cfg.Command, cfg.Env)
	if err != nil {
		return fmt.Errorf("mcp: 対象 MCP サーバーを起動できません: %w", err)
	}

	g := &gateway{
		cfg:           cfg,
		kk:            kk,
		child:         child,
		awaitingChild: map[string]struct{}{},
		childRequests: map[string]struct{}{},
		holds:         map[string]*hold{},
		holdsSem:      make(chan struct{}, cfg.MaxConcurrentHolds),
		out:           out,
	}

	// 子プロセスの stdout（プロトコル）と stderr（ログ）を拾う。
	go g.pumpChildOut()
	go g.pumpChildErr()

	// クライアントの stdin を読み、終わったら後始末する。
	lr := newLineReader(in, cfg.MaxMessageBytes)
	for {
		line, err := lr.next()
		if err != nil {
			if errors.Is(err, ErrTooLarge) {
				// 超過行は読み捨て済み。id が分からないため id: null のエラーで応答し、
				// 接続は続ける（設計 §10.5）。
				g.writeClient(errorResponse([]byte("null"), "message exceeds the size limit"))
				g.cfg.Log.Warn("メッセージ上限を超えたため拒否しました")
				continue
			}
			break
		}
		if ctx.Err() != nil {
			break
		}
		g.handleClientLine(ctx, line)
	}
	g.shutdown()
	return nil
}

// gateway は、クライアント・子プロセス・審査 API の間の経路を束ねる。
type gateway struct {
	cfg           Config
	kk            *Kekkai
	child         *childProc
	mu            sync.Mutex
	awaitingChild map[string]struct{} // 転送済みクライアント要求（子の応答をクライアントへ返す）
	childRequests map[string]struct{} // 子が発行した子→クライアント要求（クライアントの応答を子へ返す）
	holds         map[string]*hold    // 審査中・承認待ちの tools/call（キーはクライアント id）
	holdsSem      chan struct{}
	out           io.Writer
	outMu         sync.Mutex
}

// hold は、HUMAN_REVIEW で保留中の tools/call。
type hold struct {
	clientID    json.RawMessage
	reviewID    string
	requestHash string
	started     time.Time
}

// toolCall は、tools/call の params のうちゲートウェイが使う部分。
type toolCall struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// --- クライアント側の行の処理 ---

func (g *gateway) handleClientLine(ctx context.Context, raw []byte) {
	msg, err := readMessage(newLineReader(bytes.NewReader(raw), g.cfg.MaxMessageBytes))
	if err != nil {
		if errors.Is(err, ErrTooLarge) {
			// 超過行は読み捨て済み。id が分からないため id: null のエラーで応答する（仕様上許される）。
			g.writeClient(errorResponse([]byte("null"), "message exceeds the size limit"))
			g.cfg.Log.Warn("メッセージ上限を超えたため拒否しました")
			return
		}
		g.cfg.Log.Warn("解析できないメッセージを破棄しました", "error", err.Error())
		return
	}
	if msg.IsResponse() {
		// クライアントの応答は、子が発行した子→クライアント要求への応答として子へ返す。
		if g.takeChildRequest(msg.ID) {
			g.sendToChild(raw)
		}
		return
	}
	if msg.Method == "" {
		return // method も result/error もないメッセージは破棄する
	}
	if !msg.HasID() {
		if msg.Method == "notifications/cancelled" {
			g.handleCancelled(ctx, msg.Params)
			return
		}
		g.sendToChild(raw)
		return
	}
	// 要求（id あり）。子が発行した要求への応答なら子へ返す。
	if g.takeChildRequest(msg.ID) {
		g.sendToChild(raw)
		return
	}
	if msg.Method == "tools/call" {
		g.cfg.Metrics.CallsInc("held")
		go g.reviewCall(ctx, msg, raw)
		return
	}
	// それ以外の要求は無条件で通過し、子の応答をクライアントへ返す。
	g.trackAwaiting(msg.ID)
	g.sendToChild(raw)
}

// handleCancelled は、保留中の tools/call へのキャンセルだけを特別扱いする。
// それ以外の cancelled は素通しする（吸い上げると子プロセスの実作業のキャンセルが壊れるため）。
func (g *gateway) handleCancelled(ctx context.Context, params json.RawMessage) {
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if err := json.Unmarshal(params, &p); err != nil || len(p.RequestID) == 0 {
		g.sendToChild(rawCancelled(params))
		return
	}
	key := idKey(p.RequestID)
	g.mu.Lock()
	h, ok := g.holds[key]
	if ok {
		delete(g.holds, key)
	}
	g.mu.Unlock()
	if !ok {
		g.sendToChild(rawCancelled(params)) // 保留外は素通し
		return
	}
	g.cfg.Metrics.CallsInc("cancelled")
	g.cfg.Metrics.HoldObserve(time.Since(h.started).Seconds())
	go func() {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := g.kk.CancelReview(cctx, h.reviewID); err != nil {
			g.cfg.Log.Warn("キャンセルされた呼び出しの審査レコードを取り消せませんでした", "error", err.Error())
		}
	}()
}

func rawCancelled(params json.RawMessage) []byte {
	return append([]byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":`), append(params, []byte("}")...)...)
}

// --- 審査（tools/call）---

func (g *gateway) reviewCall(ctx context.Context, msg *Message, raw []byte) {
	select {
	case g.holdsSem <- struct{}{}:
	default:
		g.cfg.Metrics.CallsInc("error")
		g.blockText(msg.ID, "too many concurrent calls are held for review; try again later")
		return
	}
	defer func() { <-g.holdsSem }()

	var call toolCall
	if err := json.Unmarshal(msg.Params, &call); err != nil || call.Name == "" {
		g.cfg.Metrics.CallsInc("error")
		g.blockText(msg.ID, "malformed tools/call parameters")
		return
	}
	args := call.Arguments
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}

	v, err := g.kk.Evaluate(ctx, idKey(msg.ID), call.Name, args)
	if err != nil {
		g.cfg.Log.Warn("審査 API に届かないため fail-closed で拒否しました", "error", err.Error())
		g.cfg.Metrics.CallsInc("unreachable")
		g.blockText(msg.ID, "Kekkai-AI is unavailable; the call was blocked (fail-closed)")
		return
	}
	switch v.Decision {
	case "ALLOW":
		g.cfg.Metrics.CallsInc("allowed")
		g.forwardToolCall(msg.ID, raw)
	case "BLOCK":
		g.cfg.Metrics.CallsInc("blocked")
		g.blockResult(msg.ID, v.Rules)
	case "HUMAN_REVIEW":
		g.holdAndAwait(ctx, msg, raw, v)
	default:
		g.cfg.Log.Warn("未知の判定のため fail-closed で拒否しました", "decision", v.Decision)
		g.cfg.Metrics.CallsInc("error")
		g.blockText(msg.ID, "unknown verdict from Kekkai-AI; the call was blocked (fail-closed)")
	}
}

// holdAndAwait は、HUMAN_REVIEW の呼び出しを保留し、承認をポーリングで待つ。
// 承認されたら元の要求を転送し、却下・取消・失効・タイムアウトなら fail-closed で拒否する。
// 保留を放棄する全経路で審査レコードの cancel を呼ぶ（決して実行されないリクエストへの
// 承認が監査に残るのを防ぐ）。
func (g *gateway) holdAndAwait(ctx context.Context, msg *Message, raw []byte, v *Verdict) {
	key := idKey(msg.ID)
	h := &hold{clientID: msg.ID, reviewID: v.ReviewID, requestHash: v.RequestHash, started: time.Now()}
	g.mu.Lock()
	g.holds[key] = h
	g.mu.Unlock()

	deadline := time.Now().Add(g.cfg.ReviewTimeout)
	for {
		if ctx.Err() != nil {
			g.abandonHold(key, h)
			return
		}
		if time.Now().After(deadline) {
			g.cfg.Metrics.CallsInc("hold_timeout")
			g.cfg.Metrics.HoldObserve(time.Since(h.started).Seconds())
			g.dropHold(key)
			cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := g.kk.CancelReview(cctx, v.ReviewID); err != nil {
				g.cfg.Log.Warn("タイムアウトした呼び出しの審査レコードを取り消せませんでした", "error", err.Error())
			}
			cancel()
			g.failClosedText(msg.ID, "human review timed out; the call was blocked (fail-closed)")
			return
		}
		r, err := g.kk.GetReview(ctx, v.ReviewID)
		if err != nil {
			g.cfg.Log.Warn("承認レコードを照会できませんでした（再試行します）", "error", err.Error())
		} else {
			switch r.Status {
			case "approved":
				// 承認レコードが保持した元リクエストと一致することを確認してから転送する
				// （api.md §7.6 の実装要件。防御の多重化）。
				if r.RequestHash != "" && h.requestHash != "" && r.RequestHash != h.requestHash {
					g.cfg.Log.Warn("承認レコードの request_hash が保持した値と一致しません", "review_id", v.ReviewID)
					g.cfg.Metrics.HoldObserve(time.Since(h.started).Seconds())
					g.cfg.Metrics.CallsInc("error")
					g.dropHold(key)
					g.failClosedText(msg.ID, "approved review does not match the held request; the call was blocked (fail-closed)")
					return
				}
				g.cfg.Metrics.HoldObserve(time.Since(h.started).Seconds())
				g.cfg.Metrics.CallsInc("allowed")
				g.dropHold(key)
				g.forwardToolCall(msg.ID, raw)
				return
			case "rejected", "cancelled", "expired":
				g.cfg.Metrics.HoldObserve(time.Since(h.started).Seconds())
				g.cfg.Metrics.CallsInc("blocked")
				g.dropHold(key)
				g.failClosedText(msg.ID, "the human review was "+r.Status+"; the call was blocked")
				return
			}
		}
		select {
		case <-ctx.Done():
			g.abandonHold(key, h)
			return
		case <-time.After(holdPollInterval):
		}
	}
}

// abandonHold は、結果を返さずに保留を放棄する（終了時など）。審査レコードの cancel を試みる。
func (g *gateway) abandonHold(key string, h *hold) {
	g.dropHold(key)
	g.cfg.Metrics.HoldObserve(time.Since(h.started).Seconds())
	cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := g.kk.CancelReview(cctx, h.reviewID); err != nil {
		g.cfg.Log.Warn("放棄した呼び出しの審査レコードを取り消せませんでした", "error", err.Error())
	}
}

func (g *gateway) dropHold(key string) {
	g.mu.Lock()
	delete(g.holds, key)
	g.mu.Unlock()
}

// --- 転送と応答 ---

// forwardToolCall は、承認済み（または ALLOW）の tools/call を子プロセスへ転送する。
// 応答は子の stdout ポンプが id で照合してクライアントへ返す。
func (g *gateway) forwardToolCall(id json.RawMessage, raw []byte) {
	g.trackAwaiting(id)
	g.sendToChild(raw)
}

func (g *gateway) trackAwaiting(id json.RawMessage) {
	g.mu.Lock()
	g.awaitingChild[idKey(id)] = struct{}{}
	g.mu.Unlock()
}

// takeChildRequest は、id が子が発行した子→クライアント要求のものなら取り除いて真を返す。
func (g *gateway) takeChildRequest(id json.RawMessage) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := idKey(id)
	if _, ok := g.childRequests[key]; ok {
		delete(g.childRequests, key)
		return true
	}
	return false
}

// sendToChild は、生の行を子プロセスの stdin に書く。
func (g *gateway) sendToChild(raw []byte) {
	if err := g.child.write(raw); err != nil {
		g.cfg.Log.Warn("子プロセスへ書き込めませんでした", "error", err.Error())
	}
}

// writeClient は、生の行をクライアントの stdout に書く。
func (g *gateway) writeClient(raw []byte) {
	g.outMu.Lock()
	defer g.outMu.Unlock()
	if err := writeRaw(g.out, raw); err != nil {
		g.cfg.Log.Warn("クライアントへ書き込めませんでした", "error", err.Error())
	}
}

// failClosedText は、理由文つきの fail-closed のツール結果を返す（ルールIDは捏造しない）。
func (g *gateway) failClosedText(id json.RawMessage, text string) {
	g.blockText(id, text)
}

// blockResult は、BLOCK のツール結果を返す。rules が空のときは詳細を載せない。
func (g *gateway) blockResult(id json.RawMessage, rules []string) {
	var text string
	if len(rules) > 0 {
		text = "Blocked by Kekkai-AI: " + strings.Join(rules, ", ")
	} else {
		text = "Blocked by Kekkai-AI (no rule details available)"
	}
	g.blockText(id, text)
}

func (g *gateway) blockText(id json.RawMessage, text string) {
	raw, err := json.Marshal(Message{
		JSONRPC: "2.0",
		ID:      id,
		Result: mustMarshal(map[string]any{
			"content":        []map[string]string{{"type": "text", "text": text}},
			"isError":        true,
			"kekkai_blocked": true,
		}),
	})
	if err != nil {
		return
	}
	g.writeClient(raw)
}

// --- 子プロセス側の行の処理 ---

func (g *gateway) handleChildLine(raw []byte) {
	msg, err := readMessage(newLineReader(bytes.NewReader(raw), g.cfg.MaxMessageBytes))
	if err != nil {
		if errors.Is(err, ErrTooLarge) {
			g.cfg.Log.Warn("子プロセスからのメッセージが上限を超えたため破棄しました")
			return
		}
		g.cfg.Log.Warn("子プロセスのメッセージを破棄しました", "error", err.Error())
		return
	}
	if msg.IsResponse() {
		g.mu.Lock()
		key := idKey(msg.ID)
		_, ok := g.awaitingChild[key]
		if ok {
			delete(g.awaitingChild, key)
		}
		g.mu.Unlock()
		if ok {
			g.writeClient(raw)
		} else {
			g.cfg.Log.Warn("対応する要求のない子プロセスの応答を破棄しました")
		}
		return
	}
	if msg.Method != "" && msg.HasID() {
		// 子→クライアント要求（sampling など）。応答が子へ返るよう id を記憶してから通す。
		g.mu.Lock()
		g.childRequests[idKey(msg.ID)] = struct{}{}
		g.mu.Unlock()
		g.writeClient(raw)
		return
	}
	g.writeClient(raw) // 子からの通知は素通し
}

// --- 後始末 ---

func (g *gateway) shutdown() {
	g.mu.Lock()
	holds := make([]*hold, 0, len(g.holds))
	for key, h := range g.holds {
		holds = append(holds, h)
		delete(g.holds, key)
	}
	g.mu.Unlock()
	for _, h := range holds {
		g.abandonHold(idKey(h.clientID), h)
	}
	g.child.stop()
}

// --- 子プロセス ---
//
// 対象 MCP サーバーのコマンドは、ゲートウェイを起動したローカルの導入者だけが指定できる
// （MCP クライアントのメッセージ・審査対象のデータ・環境変数からは決して構成されない）。
// シェルを介さず、コマンドと引数は配列のまま渡す（連結や展開は行わない）。
// 実行前に LookPath で解決し、存在しなければ起動に失敗したことが明確になる。

type childProc struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    io.ReadCloser
	stderr    io.ReadCloser
	writeMu   sync.Mutex
	closeOnce sync.Once
}

func startChild(command []string, env []string) (*childProc, error) {
	if len(command) == 0 {
		return nil, errors.New("mcp: 対象コマンドが空です")
	}
	bin, err := exec.LookPath(command[0])
	if err != nil {
		return nil, fmt.Errorf("mcp: 対象コマンドが見つかりません: %w", err)
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd := &exec.Cmd{
		Path:   bin,
		Args:   append([]string{command[0]}, command[1:]...),
		Env:    env,
		Stdin:  stdinR,
		Stdout: stdoutW,
		Stderr: stderrW,
	}
	if err := cmd.Start(); err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		_ = stderrR.Close()
		_ = stderrW.Close()
		return nil, err
	}
	// 子が持つ側（読み込み側の stdin と、書き込み側の stdout/stderr）は親で閉じる。
	_ = stdinR.Close()
	_ = stdoutW.Close()
	_ = stderrW.Close()
	return &childProc{cmd: cmd, stdin: stdinW, stdout: stdoutR, stderr: stderrR}, nil
}

func (c *childProc) write(raw []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	raw = append(raw, '\n')
	_, err := c.stdin.Write(raw)
	return err
}

// stop は、子プロセスを停止する。割り込み → childTermGrace → 強制終了。
func (c *childProc) stop() {
	c.closeOnce.Do(func() {
		_ = c.stdin.Close()
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Signal(os.Interrupt)
			done := make(chan struct{})
			go func() { _, _ = c.cmd.Process.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(childTermGrace):
				_ = c.cmd.Process.Kill()
			}
		}
	})
}

// pumpChildOut は、子プロセスの stdout を読んで経路振り分けする。
func (g *gateway) pumpChildOut() {
	lr := newLineReader(g.child.stdout, g.cfg.MaxMessageBytes)
	for {
		line, err := lr.next()
		if err != nil {
			return
		}
		g.handleChildLine(line)
	}
}

// pumpChildErr は、子プロセスの stderr をプレフィックス付きでゲートウェイの stderr へ流す。
// MCP サーバーの stderr には引数の内容が出ることがあるため、構造化ログとは混ぜない。
func (g *gateway) pumpChildErr() {
	sc := bufio.NewScanner(g.child.stderr)
	sc.Buffer(make([]byte, 16*1024), 64*1024)
	for sc.Scan() {
		fmt.Fprintln(os.Stderr, "[mcp-server] "+sc.Text())
	}
}

// --- 小さなヘルパー ---

func mustMarshal(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("{}")
	}
	return raw
}

func errorResponse(id json.RawMessage, text string) []byte {
	raw, err := json.Marshal(Message{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &RPCError{Code: -32603, Message: text},
	})
	if err != nil {
		return []byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32603,"message":"internal error"}}`)
	}
	return raw
}
