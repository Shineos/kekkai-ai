// Package api は、HTTP のハンドラー（審査、承認、ヘルスチェック）を担う。
package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/Shineos/kekkai-ai/internal/engine/model"
)

// リクエストの上限（内部設計の検証の表）。
const (
	maxJSONDepth = 16
	maxToolCalls = 100
	maxRequestID = 64
	maxIDString  = 256
	maxRoleCount = 20
	maxRoleLen   = 64
	maxToolName  = 128
	maxApprover  = 128
	maxComment   = 1000
)

// fieldError は、リクエストの検証で見つけた誤り。フィールドのパスと、日本語の説明を持つ。
// 説明にはフィールド名までを出す。リクエストの値は出さない。
type fieldError struct {
	path    string
	message string
}

func (e *fieldError) Error() string { return e.message }

func invalid(path, message string) *fieldError { return &fieldError{path: path, message: message} }

// evaluateRequest は、POST /v1/evaluate のリクエスト。
// 未知のフィールドは無視する（後方互換のため）。省略と空の値を区別するため、ポインタで受ける。
type evaluateRequest struct {
	Phase     string          `json:"phase"`
	UserInput *string         `json:"user_input"`
	LLMOutput *llmOutput      `json:"llm_output"`
	RequestID string          `json:"request_id"`
	Context   *requestContext `json:"context"`
}

type llmOutput struct {
	Text      *string    `json:"text"`
	ToolCalls []toolCall `json:"tool_calls"`
}

type toolCall struct {
	ID   *string         `json:"id"`
	Name *string         `json:"name"`
	Args json.RawMessage `json:"args"`
}

type requestContext struct {
	UserID    *string  `json:"user_id"`
	TenantID  *string  `json:"tenant_id"`
	SessionID *string  `json:"session_id"`
	Roles     []string `json:"roles"`
}

// executorJSON は、保存してよい実行者の情報（検証を終えたものだけ）。
type executorJSON struct {
	UserID    string   `json:"user_id,omitempty"`
	TenantID  string   `json:"tenant_id,omitempty"`
	SessionID string   `json:"session_id,omitempty"`
	Roles     []string `json:"roles,omitempty"`
}

// decodeBody は、JSON の本文を検査してデコードする。
// ネストの深さを確認してから、末尾に余分なデータがないかを見ながらデコードする。
func decodeBody(body []byte, v any) *fieldError {
	dec := json.NewDecoder(bytes.NewReader(body))
	depth := 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return invalid("", "リクエスト本文を JSON として解析できません。")
		}
		if d, ok := tok.(json.Delim); ok {
			if d == '{' || d == '[' {
				depth++
				if depth > maxJSONDepth {
					return invalid("", "JSON の入れ子は16階層以内にしてください。")
				}
			} else {
				depth--
			}
		}
	}
	dec = json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) && typeErr.Field != "" {
			// Field には、JSON のフィールド名によるパスが入る（値ではない）。
			return invalid(typeErr.Field, typeErr.Field+" の値の型が違います。")
		}
		return invalid("", "リクエスト本文を JSON として解析できません。")
	}
	if dec.More() {
		return invalid("", "リクエスト本文に余分なデータがあります。")
	}
	return nil
}

// validate は、審査リクエストを検証して、判定エンジンへの入力と、保存してよい実行者の情報にする。
func (req *evaluateRequest) validate() (model.Request, string, *fieldError) {
	var out model.Request
	switch req.Phase {
	case model.PhasePreLLM:
		if req.UserInput == nil || *req.UserInput == "" {
			return out, "", invalid("user_input", "pre_llm では user_input が必須です。")
		}
		if req.LLMOutput != nil {
			return out, "", invalid("llm_output", "pre_llm では llm_output を指定できません。")
		}
	case model.PhasePostLLM:
		if req.LLMOutput == nil {
			return out, "", invalid("llm_output", "post_llm では llm_output が必須です。")
		}
	default:
		return out, "", invalid("phase", "phase は pre_llm か post_llm を指定してください。")
	}
	out.Phase = req.Phase
	if req.RequestID != "" && !validText(req.RequestID, maxRequestID, false) {
		return out, "", invalid("request_id", "request_id は64文字以内にしてください。")
	}
	if req.UserInput != nil {
		out.UserInput = *req.UserInput
	}
	if req.LLMOutput != nil {
		if req.LLMOutput.Text != nil {
			out.LLMText = *req.LLMOutput.Text
		}
		if len(req.LLMOutput.ToolCalls) > maxToolCalls {
			return out, "", invalid("llm_output.tool_calls", "llm_output.tool_calls は100件以内にしてください。")
		}
		out.ToolCalls = make([]model.ToolCall, 0, len(req.LLMOutput.ToolCalls))
		for i, tc := range req.LLMOutput.ToolCalls {
			path := fmt.Sprintf("llm_output.tool_calls[%d]", i)
			call := model.ToolCall{}
			if tc.ID != nil {
				if !validText(*tc.ID, maxIDString, false) {
					return out, "", invalid(path+".id", path+".id は256文字以内にしてください。")
				}
				call.ID = *tc.ID
			}
			if tc.Name == nil || *tc.Name == "" {
				return out, "", invalid(path+".name", path+".name が必須です。")
			}
			if !validText(*tc.Name, maxToolName, false) {
				return out, "", invalid(path+".name", path+".name は128文字以内にしてください。")
			}
			args, ok := decodeArgs(tc.Args)
			if !ok {
				return out, "", invalid(path+".args", path+".args は JSON オブジェクトである必要があります。")
			}
			call.Name, call.Args = *tc.Name, args
			out.ToolCalls = append(out.ToolCalls, call)
		}
	}
	executor := executorJSON{}
	if req.Context != nil {
		for _, f := range []struct {
			name string
			in   *string
			out  *string
		}{
			{"user_id", req.Context.UserID, &executor.UserID},
			{"tenant_id", req.Context.TenantID, &executor.TenantID},
			{"session_id", req.Context.SessionID, &executor.SessionID},
		} {
			if f.in == nil {
				continue
			}
			if !validText(*f.in, maxIDString, false) {
				return out, "", invalid("context."+f.name, fmt.Sprintf("context.%s は256文字以内にしてください。", f.name))
			}
			*f.out = *f.in
		}
		if len(req.Context.Roles) > maxRoleCount {
			return out, "", invalid("context.roles", "context.roles は20件以内にしてください。")
		}
		for i, role := range req.Context.Roles {
			if !validText(role, maxRoleLen, true) {
				path := fmt.Sprintf("context.roles[%d]", i)
				return out, "", invalid(path, path+" は64文字以内の文字列にしてください。")
			}
		}
		executor.Roles = req.Context.Roles
		out.Context = model.Context{UserID: executor.UserID, TenantID: executor.TenantID, SessionID: executor.SessionID, Roles: executor.Roles}
	}
	raw, _ := json.Marshal(executor)
	return out, string(raw), nil
}

// decodeArgs は、ツール呼び出しの引数を、数値を json.Number として保持するオブジェクトにデコードする。
// オブジェクトでないもの（null、配列、文字列）は受け付けない。
func decodeArgs(raw json.RawMessage) (map[string]any, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var args map[string]any
	if err := dec.Decode(&args); err != nil || args == nil {
		return nil, false
	}
	return args, true
}

// validText は、ID として使える文字列かどうか（長さの上限内、制御文字を含まない）。
func validText(s string, max int, nonEmpty bool) bool {
	if utf8.RuneCountInString(s) > max || (nonEmpty && strings.TrimSpace(s) == "") {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// decideRequest は、承認と却下のリクエスト。
type decideRequest struct {
	Approver *string `json:"approver"`
	Comment  *string `json:"comment"`
}

// validate は、承認と却下の本文を確かめる。requireApprover が false のとき（SSO でサインインしているとき）は、
// approver を省略できる（実行者はトークンから取る。本文の approver は採用しない）。
func (req *decideRequest) validate(requireApprover bool) (approver, comment string, ferr *fieldError) {
	if req.Approver != nil {
		approver = strings.TrimSpace(*req.Approver)
	}
	if approver == "" && requireApprover {
		return "", "", invalid("approver", "approver は必須です。")
	}
	if approver != "" && !validText(approver, maxApprover, true) {
		return "", "", invalid("approver", "approver は128文字以内で、制御文字を含まない文字列にしてください。")
	}
	if req.Comment != nil {
		comment = *req.Comment
		if utf8.RuneCountInString(comment) > maxComment || strings.ContainsFunc(comment, func(r rune) bool {
			return (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f
		}) {
			return "", "", invalid("comment", "comment は1000文字以内にしてください。")
		}
	}
	return approver, comment, nil
}
