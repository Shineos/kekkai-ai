// Package audit は、監査イベントを非同期で監査ログに書く。
// 保存（ハッシュチェーンを含む）は store が担う。このパッケージは、
// キューを介した書き込みと、再試行を提供する。
package audit

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Shineos/kekkai-ai/internal/store"
)

// イベントの種類。
const (
	EvaluateCompleted = "evaluate.completed"
	ReviewCreated     = "review.created"
	ReviewEnriched    = "review.enriched"
	ReviewDecided     = "review.decided"
	ReviewExpired     = "review.expired"
	ReviewCancelled   = "review.cancelled"
	NotifySent        = "notify.sent"
	NotifyFailed      = "notify.failed"
	PolicyLoaded      = "policy.loaded"
	LLMUnavailable    = "llm.unavailable"
	KeyIssued         = "key.issued"
	KeyRevoked        = "key.revoked"
	// SSOLogin は、OIDC でのサインインに成功したとき（認可コードを ID トークンに交換できたとき）。
	SSOLogin = "sso.login"
)

// SSOLoginPayload は、sso.login の内容。ID トークンの subject と表示名、割り当てたロール。
// トークンそのものは記録しない。
type SSOLoginPayload struct {
	Issuer string `json:"issuer"`
	Sub    string `json:"sub"`
	Name   string `json:"name"`
	Role   string `json:"role"`
}

const (
	// queueSize は、書き込み待ちのキューの長さ。これを超えたら、呼び出し元で同期して書く（背圧）。
	queueSize = 10000
	// maxAttempts は、書き込みの試行回数の上限。
	maxAttempts = 3
)

// Event は、監査イベント1件。
// Payload は、あらかじめ定義した構造体だけを渡すこと。リクエストや args をそのまま文字列化して入れない。
type Event struct {
	Type         string
	EvaluationID string
	ReviewID     string
	Payload      any
}

// Executor は、審査時に渡された実行者の情報（context）。監査イベントに記録するもの。
type Executor struct {
	UserID    string   `json:"user_id,omitempty"`
	TenantID  string   `json:"tenant_id,omitempty"`
	SessionID string   `json:"session_id,omitempty"`
	Roles     []string `json:"roles,omitempty"`
}

// EvaluationItem は、evaluate.completed に記録する項目ごとの結果。審査対象の原文は含めない。
type EvaluationItem struct {
	Index         int      `json:"index"`
	Kind          string   `json:"kind"`
	Tool          string   `json:"tool,omitempty"`
	Decision      string   `json:"decision"`
	MatchedRules  []string `json:"matched_rules"`
	ObservedCount int      `json:"observed_count"`
}

// EvaluationCompleted は、evaluate.completed の内容。
type EvaluationCompleted struct {
	EvaluationID  string             `json:"evaluation_id"`
	Phase         string             `json:"phase"`
	Decision      string             `json:"decision"`
	Degraded      bool               `json:"degraded"`
	PolicyVersion string             `json:"policy_version"`
	RequestID     string             `json:"request_id,omitempty"`
	ReviewID      string             `json:"review_id,omitempty"`
	LatencyMS     float64            `json:"latency_ms"`
	StageMS       map[string]float64 `json:"stage_ms"`
	Items         []EvaluationItem   `json:"items"`
	Context       Executor           `json:"context"`
}

// Writer は、監査イベントを保存するもの（*store.Store が満たす）。
type Writer interface {
	AppendAudit(ctx context.Context, ev store.AuditEvent) error
}

// Record は、イベントを保存用の形に変換する。
// 承認レコードの作成や状態の変化のように、ほかの書き込みと同じトランザクションで書くときに使う。
func Record(ev Event) (store.AuditEvent, error) {
	payload, err := store.CanonicalJSON(ev.Payload)
	if err != nil {
		return store.AuditEvent{}, err
	}
	return store.AuditEvent{
		Type:         ev.Type,
		EvaluationID: ev.EvaluationID,
		ReviewID:     ev.ReviewID,
		Payload:      payload,
		At:           time.Now(),
	}, nil
}

// Logger は、監査イベントをキュー経由で1本のワーカーから書く。
// 応答の経路（審査の完了など）から呼ぶ。キューが満杯のときは、呼び出し元で同期して書く。
type Logger struct {
	w      Writer
	log    *slog.Logger
	onFail func()
	ch     chan store.AuditEvent
	stop   chan struct{} // Close が Run に停止を伝える。New で生成するので、Run/Close の呼び出し順序に依存しない。
	done   chan struct{}
	once   sync.Once
	sealed atomic.Bool // 停止処理が始まって、キューに受け付けなくなったか
}

// New は、監査ログの書き込み口を作る。onFail は、再試行しても書き込めなかったときに呼ぶ。
func New(w Writer, log *slog.Logger, onFail func()) *Logger {
	return &Logger{w: w, log: log, onFail: onFail, ch: make(chan store.AuditEvent, queueSize), stop: make(chan struct{}), done: make(chan struct{})}
}

// Run は、書き込みワーカーを起動する。ctx がキャンセルされたか Close されたら、
// キューに残った分を書いてから戻る。
func (l *Logger) Run(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer close(l.done)
	for {
		select {
		case ev := <-l.ch:
			l.write(ctx, ev)
		case <-l.stop:
			l.drain()
			return
		case <-ctx.Done():
			l.drain()
			return
		}
	}
}

// drain は、キューに残ったイベントをその場で書き切る。
func (l *Logger) drain() {
	for {
		select {
		case ev := <-l.ch:
			l.write(context.Background(), ev)
		default:
			return
		}
	}
}

// Emit は、イベントをキューに入れる。処理の経路を待たせない。
// Payload を正規化できないとき、キューが満杯のとき、停止処理が始まっているときは、その場で書く。
func (l *Logger) Emit(ev Event) {
	rec, err := Record(ev)
	if err != nil {
		l.failed(errors.New("payload を正規化できません"), ev.Type)
		return
	}
	if l.sealed.Load() {
		l.write(context.Background(), rec)
		return
	}
	select {
	case l.ch <- rec:
	default:
		l.write(context.Background(), rec)
	}
}

// Close は、キューの受け付けをやめ、ワーカーが終わるまで待つ。Run の前でも安全に呼べる
// （停止要求だけを記録し、Run がまだなら done の代わりに ctx の期限で戻る）。
// あとで届くイベントは、その場で書く。
func (l *Logger) Close(ctx context.Context) error {
	l.sealed.Store(true)
	l.once.Do(func() { close(l.stop) })
	select {
	case <-l.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// write は、再試行しながら1件を書く。だめならあきらめて、ログと onFail に知らせる。
// 書き込みは停止処理中も完了させたいので、呼び出し元のコンテキストの取消は受けない。
func (l *Logger) write(_ context.Context, ev store.AuditEvent) {
	var err error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		err = l.append(ev)
		if err == nil {
			return
		}
		if attempt < maxAttempts {
			time.Sleep(time.Duration(attempt) * 20 * time.Millisecond)
		}
	}
	l.failed(err, ev.Type)
}

func (l *Logger) append(ev store.AuditEvent) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return l.w.AppendAudit(ctx, ev)
}

// failed は、書き込めなかったことを記録する。イベントの内容はログに出さない。
func (l *Logger) failed(err error, eventType string) {
	l.log.Error("監査ログに書き込めませんでした", "event_type", eventType, "error", err.Error())
	if l.onFail != nil {
		l.onFail()
	}
}
