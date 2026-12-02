// Package mcp は、MCP（Model Context Protocol）サーバーと MCP クライアントの間に立ち、
// tools/call を Kekkai-AI で審査してから通すゲートウェイを提供する。
//
// 設計の詳細は docs/internal/plans/2026-12-01-mcp-integration.md（内部資料）を参照。
// v1 は stdio トランスポートのみ。判定だけを返し、送信を止めるかは呼び出し側、という
// Kekkai-AI の原則に従い、ゲートウェイは「審査してから通す/止める」だけを行う。
package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Message は、行区切り JSON-RPC 2.0 の1メッセージ。
// id は RawMessage のまま保持する（数値 1 と文字列 "1" は JSON-RPC では別の id）。
type Message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError は、JSON-RPC 2.0 の error オブジェクト。
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("jsonrpc %d: %s", e.Code, e.Message) }

// ErrTooLarge は、1メッセージの上限を超えたときのエラー。
var ErrTooLarge = errors.New("mcp: メッセージが大きすぎます")

// HasID は、メッセージが id を持つかどうか（要求と応答で真。通知は偽）。
func (m *Message) HasID() bool { return len(m.ID) > 0 && !bytes.Equal(m.ID, []byte("null")) }

// IsResponse は、メッセージが応答（id あり・method なし）かどうか。
func (m *Message) IsResponse() bool { return m.HasID() && m.Method == "" }

// idKey は、id をマップのキーに正規化する。RawMessage の文字列そのものが
// 型を保持する（`1` と `"1"` は異なるキーになる）。
func idKey(raw json.RawMessage) string { return string(raw) }

// lineReader は、行区切りメッセージを上限付きで読む。
type lineReader struct {
	sc *bufio.Scanner
}

func newLineReader(r io.Reader, maxBytes int) *lineReader {
	if maxBytes < 1 {
		maxBytes = 1
	}
	sc := bufio.NewScanner(r)
	// Scanner の max はバッファ拡張時の上限にすぎないため、初期バッファ自体を上限に
	// 縮める（大きい行は必ずバッファ満杯 → ErrTooLong になる）。
	sc.Buffer(make([]byte, maxBytes+1), maxBytes+1)
	return &lineReader{sc: sc}
}

// next は、次の空行でない行を返す。終端は io.EOF。上限超過は ErrTooLarge
// （超過行は読み捨てられるため、呼び出し元は接続を続けられる）。
func (lr *lineReader) next() ([]byte, error) {
	for lr.sc.Scan() {
		line := bytes.TrimSpace(lr.sc.Bytes())
		if len(line) == 0 {
			continue
		}
		return line, nil
	}
	if err := lr.sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return nil, ErrTooLarge
		}
		return nil, err
	}
	return nil, io.EOF
}

// readMessage は、r から次の1メッセージを読む。r が終端に達したら io.EOF を返す。
// 1行が maxBytes を超えたら ErrTooLarge を返す（超過行は読み捨て済みのため、
// 呼び出し元は id: null のエラーで応答して接続を続けられる）。
func readMessage(r *lineReader) (*Message, error) {
	line, err := r.next()
	if err != nil {
		return nil, err
	}
	var msg Message
	if err := json.Unmarshal(line, &msg); err != nil {
		return nil, fmt.Errorf("mcp: メッセージを解析できません: %w", err)
	}
	if msg.JSONRPC == "" {
		msg.JSONRPC = "2.0"
	}
	return &msg, nil
}

// writeRaw は、すでに JSON になっているメッセージを w に1行で書く。
func writeRaw(w io.Writer, raw []byte) error {
	if _, err := w.Write(raw); err != nil {
		return err
	}
	_, err := w.Write([]byte{'\n'})
	return err
}
