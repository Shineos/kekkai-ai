// Package store は、SQLite への保存を担う。SQL はこのパッケージに閉じ込める。
//
// 審査の結果（evaluations）、承認レコード（reviews、review_items）、監査ログ（audit_events）、
// 通知の送信待ち（notify_outbox）を扱う。監査ログはハッシュチェーンでつなぎ、
// 承認レコードの作成や状態の変化は、対応する監査イベントと同じトランザクションで書く。
package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // 純粋な Go 実装の SQLite ドライバ（CGO 不要）
)

var (
	// ErrNotFound は、指定したレコードが存在しない。
	ErrNotFound = errors.New("store: レコードがありません")
	// ErrConflict は、一意でなければならない値がすでに存在する。
	ErrConflict = errors.New("store: 同じ値がすでに存在します")
)

// genesis は、監査ログのハッシュチェーンの起点。
const genesis = "kekkai-audit-genesis-v1"

// timeLayout は、時刻を保存する形式（RFC 3339、UTC、秒単位）。
const timeLayout = time.RFC3339

var genesisHash = func() string {
	sum := sha256.Sum256([]byte(genesis))
	return hex.EncodeToString(sum[:])
}()

//go:embed migrations/*.sql
var migrationFS embed.FS

// Store は、SQLite のデータベースへの接続。
type Store struct {
	db *sql.DB
}

// Open は、データベースを開き、マイグレーションを適用する。
// 接続は1本に限る（書き込みの競合を構造的になくすため）。
func Open(path string) (*Store, error) { return open(path, false) }

// OpenReadOnly は、書き込みをしない用途（監査ログの検証など）のためにデータベースを開く。
// マイグレーションは適用しない。マイグレーションが未適用のデータベースは開けない。
func OpenReadOnly(path string) (*Store, error) { return open(path, true) }

func open(path string, readOnly bool) (*Store, error) {
	if strings.ContainsAny(path, "?#") {
		return nil, errors.New("store: データベースのパスに ? や # を含めることはできません")
	}
	dsn := path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_txlock=immediate"
	if readOnly {
		dsn = "file:" + filepath.ToSlash(path) + "?mode=ro&_pragma=busy_timeout(5000)"
	} else if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("store: データディレクトリを作成できません: %w", err)
		}
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: データベースを開けません: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	s := &Store{db: db}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if readOnly {
		var applied sql.NullInt64
		if err := s.db.QueryRowContext(ctx, `SELECT max(version) FROM schema_migrations`).Scan(&applied); err != nil {
			db.Close()
			return nil, fmt.Errorf("store: データベースを読み取れません（マイグレーションが未適用の可能性があります）: %w", err)
		}
		return s, nil
	}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close は、データベースを閉じる。
func (s *Store) Close() error { return s.db.Close() }

// Ping は、データベースに読み書きできることを確認する。
func (s *Store) Ping(ctx context.Context) error {
	var one int
	if err := s.db.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		return err
	}
	return nil
}

type migration struct {
	version int
	name    string
	script  string
}

func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".sql") {
			continue
		}
		v, err := strconv.Atoi(name[:3])
		if err != nil || len(name) < 4 || name[3] != '_' {
			return nil, fmt.Errorf("store: マイグレーション %s のファイル名は 001_name.sql の形式にしてください", name)
		}
		script, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: v, name: name, script: string(script)})
	}
	if len(out) == 0 {
		return nil, errors.New("store: マイグレーションがありません")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	for i := 1; i < len(out); i++ {
		if out[i].version == out[i-1].version {
			return nil, fmt.Errorf("store: マイグレーションのバージョン %d が重複しています", out[i].version)
		}
	}
	return out, nil
}

// migrate は、未適用のマイグレーションを1つのトランザクションで適用する。
// 適用済みのバージョンがこのプログラムより新しい場合は、起動を中止する（古いプログラムで書き換えないため）。
// 巻き戻しは提供しない。
func (s *Store) migrate(ctx context.Context) error {
	migs, err := loadMigrations()
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		return fmt.Errorf("store: マイグレーション管理テーブルを作成できません: %w", err)
	}
	var applied sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT max(version) FROM schema_migrations`).Scan(&applied); err != nil {
		return fmt.Errorf("store: 適用済みのマイグレーションを確認できません: %w", err)
	}
	latest := migs[len(migs)-1].version
	if applied.Valid && int(applied.Int64) > latest {
		return fmt.Errorf("store: データベースのスキーマはバージョン %d ですが、このプログラムが対応するのはバージョン %d までです。新しいバージョンのプログラムで起動してください", applied.Int64, latest)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, m := range migs {
		if applied.Valid && m.version <= int(applied.Int64) {
			continue
		}
		if _, err := tx.ExecContext(ctx, m.script); err != nil {
			return fmt.Errorf("store: マイグレーション %s を適用できません: %w", m.name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, m.version, formatTime(time.Now())); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func formatTime(t time.Time) string { return t.UTC().Truncate(time.Second).Format(timeLayout) }

func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(timeLayout, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("store: 保存された時刻を解析できません: %w", err)
	}
	return t.UTC(), nil
}

func nullTime(ns sql.NullString) *time.Time {
	if !ns.Valid {
		return nil
	}
	t, err := parseTime(ns.String)
	if err != nil {
		return nil
	}
	return &t
}

func nullString(s *string) any {
	if s == nil || *s == "" {
		return nil
	}
	return *s
}

// wrapErr は、SQLite のエラーを、呼び出し元が判定できる形に分類する。
func wrapErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return fmt.Errorf("%w: %v", ErrConflict, err)
	}
	return err
}

// CanonicalJSON は、値を、キーを並べ替えた正規化JSONにする。監査ログの payload に使う。
// 呼び出し元は、定義済みの構造体（原文を含まないもの）だけを渡すこと。
func CanonicalJSON(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var generic any
	if err := dec.Decode(&generic); err != nil {
		return "", err
	}
	out, err := json.Marshal(generic)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// chainHash は、監査ログのハッシュチェーンの1リンクを計算する: sha256(prev_hash + "\n" + payload)。
func chainHash(prev, payload string) string {
	h := sha256.New()
	h.Write([]byte(prev))
	h.Write([]byte("\n"))
	h.Write([]byte(payload))
	return hex.EncodeToString(h.Sum(nil))
}

// AuditEvent は、監査ログに書くイベント1件。
type AuditEvent struct {
	Type         string
	EvaluationID string
	ReviewID     string
	Payload      string // CanonicalJSON で作った正規化JSON
	At           time.Time
}

// AuditRecord は、保存された監査ログの1件。
type AuditRecord struct {
	Seq          int64
	OccurredAt   time.Time
	Type         string
	EvaluationID string
	ReviewID     string
	Payload      string
	PrevHash     string
	Hash         string
}

// AppendAudit は、監査イベントをチェーンの末尾に追加する。
func (s *Store) AppendAudit(ctx context.Context, ev AuditEvent) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := insertAudit(ctx, tx, ev); err != nil {
		return err
	}
	return tx.Commit()
}

// insertAudit は、トランザクションの中で監査イベントをチェーンの末尾に追加する。
// 前のレコードの hash を同じトランザクション内で読んで計算する。
func insertAudit(ctx context.Context, tx *sql.Tx, ev AuditEvent) error {
	var prev string
	err := tx.QueryRowContext(ctx, `SELECT hash FROM audit_events ORDER BY seq DESC LIMIT 1`).Scan(&prev)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		prev = genesisHash
	case err != nil:
		return err
	}
	at := ev.At
	if at.IsZero() {
		at = time.Now()
	}
	payload := ev.Payload
	if payload == "" {
		payload = "{}"
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_events (occurred_at, event_type, evaluation_id, review_id, payload, prev_hash, hash)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		formatTime(at), ev.Type, nullString(&ev.EvaluationID), nullString(&ev.ReviewID), payload, prev, chainHash(prev, payload))
	return err
}

// AuditCount は、監査イベントの総件数を返す（管理画面のページング表示用）。
func (s *Store) AuditCount(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events`).Scan(&n)
	return n, err
}

// AuditLastSeq は、監査ログの最後の seq を返す（記録がなければ 0）。
// 保持期間を過ぎた記録は削除されるため、件数（AuditCount）とは一致しない。
// 監査イベントの外部への書き出しが、開始位置（起動より前の記録は書き出さない）を決めるのに使う。
func (s *Store) AuditLastSeq(ctx context.Context) (int64, error) {
	var seq sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT max(seq) FROM audit_events`).Scan(&seq); err != nil {
		return 0, err
	}
	return seq.Int64, nil
}

// CountEvaluationsByDecision は、保存している審査の記録を判定ごとに数える
// （管理画面のダッシュボード用。記録は evaluationRetention のあいだ保持される）。
func (s *Store) CountEvaluationsByDecision(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT decision, count(*) FROM evaluations GROUP BY decision`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var decision string
		var n int
		if err := rows.Scan(&decision, &n); err != nil {
			return nil, err
		}
		out[decision] = n
	}
	return out, rows.Err()
}

// EvaluationLatencyMSAt は、処理時間（ミリ秒）の昇順で rank 番目（0 起点）の値を返す。
// 分位点の概算（管理画面のダッシュボード用）。rank が件数を超えるときは 0 を返す。
func (s *Store) EvaluationLatencyMSAt(ctx context.Context, rank int64) (float64, error) {
	var v float64
	err := s.db.QueryRowContext(ctx,
		`SELECT latency_ms FROM evaluations ORDER BY latency_ms LIMIT 1 OFFSET ?`, rank).Scan(&v)
	if err != nil {
		return 0, err
	}
	return v, nil
}

// CountReviewsByStatus は、承認レコードを状態ごとに数える（管理画面のダッシュボード用）。
func (s *Store) CountReviewsByStatus(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT status, count(*) FROM reviews GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return nil, err
		}
		out[status] = n
	}
	return out, rows.Err()
}

// AuditRecords は、seq が after より大きい監査レコードを順に返す。
func (s *Store) AuditRecords(ctx context.Context, after int64, limit int) ([]AuditRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, occurred_at, event_type, coalesce(evaluation_id, ''), coalesce(review_id, ''), payload, prev_hash, hash
		FROM audit_events WHERE seq > ? ORDER BY seq LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditRecord
	for rows.Next() {
		var r AuditRecord
		var at string
		if err := rows.Scan(&r.Seq, &at, &r.Type, &r.EvaluationID, &r.ReviewID, &r.Payload, &r.PrevHash, &r.Hash); err != nil {
			return nil, err
		}
		if r.OccurredAt, err = parseTime(at); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// VerifyAuditChain は、監査ログのハッシュチェーンを検証する。
// 確認した件数と、最初に整合しないレコードの seq（整合しないものがなければ 0）を返す。
//
// 各レコードの hash が計算式どおりであることと、直前のレコードの hash と prev_hash がつながっていることを確認する。
// 最初のレコード（seq が 1）は、起点（genesis）につながっていることを確認する。
// 保持期間を過ぎた古いレコードが削除されて先頭が欠けている場合は、残った範囲だけで確認する。
func (s *Store) VerifyAuditChain(ctx context.Context) (checked int64, brokenSeq int64, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, payload, prev_hash, hash FROM audit_events ORDER BY seq`)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	prev := ""
	for rows.Next() {
		var seq int64
		var payload, prevHash, hash string
		if err := rows.Scan(&seq, &payload, &prevHash, &hash); err != nil {
			return 0, 0, err
		}
		linked := prevHash == genesisHash
		if seq > 1 {
			linked = prev == "" || prevHash == prev
		}
		if !linked || hash != chainHash(prevHash, payload) {
			return checked, seq, nil
		}
		prev = hash
		checked++
	}
	return checked, 0, rows.Err()
}

// DeleteAuditBefore は、保持期間を過ぎた監査レコードを削除する。
func (s *Store) DeleteAuditBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM audit_events WHERE occurred_at < ?`, formatTime(cutoff))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Evaluation は、審査の結果の記録。
type Evaluation struct {
	ID            string
	RequestID     string // 冪等性のキー。空なら冪等性の記録はない
	RequestHash   string
	PolicyVersion string
	Phase         string
	Decision      string
	Degraded      bool
	ContextJSON   string
	ItemsJSON     string // 原文を含まない
	ReasonsJSON   string
	ReviewID      string
	ResponseJSON  string // request_id があるときだけ保存
	CreatedAt     time.Time
	LatencyMS     float64
}

// InsertEvaluation は、審査の結果を保存する。監査イベントを渡すと、同じトランザクションで書く。
// 同じ request_id の記録がすでにあるときは ErrConflict。
func (s *Store) InsertEvaluation(ctx context.Context, e *Evaluation, ev *AuditEvent) error {
	return s.CommitEvaluation(ctx, e, nil, nil, time.Time{}, nil, ev)
}

// CommitEvaluation は、request_id つきの審査の結果を確定させる。
// 承認レコードを作るときは review と items を渡す。notifyAt が零値でなければ通知の送信待ちも作る
// （送信は notifyAt 以降に始まる）。審査の記録、承認レコード、通知の送信待ち、
// 監査イベント（review.created、evaluate.completed）を同じトランザクションで書く。
// 全部が書かれるか、何も書かれないかのいずれになる（承認レコードだけが残る状態を作らない）。
// 同じ request_id の記録がすでにあるときは ErrConflict。
func (s *Store) CommitEvaluation(ctx context.Context, e *Evaluation, review *Review, items []ReviewItem, notifyAt time.Time, reviewEvent, evaluateEvent *AuditEvent) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var requestID, response any
	if e.RequestID != "" {
		requestID, response = e.RequestID, e.ResponseJSON
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO evaluations
		(evaluation_id, request_id, request_hash, policy_version, phase, decision, degraded, context_json, items_json, reasons_json, review_id, response_json, created_at, latency_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ID, requestID, e.RequestHash, e.PolicyVersion, e.Phase, e.Decision, e.Degraded, nullString(&e.ContextJSON),
		e.ItemsJSON, e.ReasonsJSON, nullString(&e.ReviewID), response, formatTime(e.CreatedAt), e.LatencyMS)
	if err != nil {
		return wrapErr(err)
	}
	if review != nil {
		if err := insertReview(ctx, tx, review, items, notifyAt); err != nil {
			return err
		}
		if reviewEvent != nil {
			if err := insertAudit(ctx, tx, *reviewEvent); err != nil {
				return err
			}
		}
	}
	if evaluateEvent != nil {
		if err := insertAudit(ctx, tx, *evaluateEvent); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// InsertEvaluations は、request_id のない審査の記録をまとめて保存する（応答のあとに非同期で書く）。
// 保存できなくても審査の結果には影響しない。監査に必要な情報は監査ログが持つ。
func (s *Store) InsertEvaluations(ctx context.Context, list []*Evaluation) error {
	if len(list) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, e := range list {
		if _, err := tx.ExecContext(ctx, `INSERT INTO evaluations
			(evaluation_id, request_id, request_hash, policy_version, phase, decision, degraded, context_json, items_json, reasons_json, review_id, response_json, created_at, latency_ms)
			VALUES (?, NULL, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?)`,
			e.ID, e.RequestHash, e.PolicyVersion, e.Phase, e.Decision, e.Degraded, nullString(&e.ContextJSON),
			e.ItemsJSON, e.ReasonsJSON, nullString(&e.ReviewID), formatTime(e.CreatedAt), e.LatencyMS); err != nil {
			return wrapErr(err)
		}
	}
	return tx.Commit()
}

// CountEvaluations は、保存されている審査の記録の件数を返す。
func (s *Store) CountEvaluations(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM evaluations`).Scan(&n)
	return n, err
}

// ListEvaluations は、審査の記録を新しい順（evaluation_id の降順）に読む。
// decision が空でなければその判定だけを返す。after は前ページの最後の evaluation_id
// （そのIDより古い記録だけを読む。最初のページでは空文字列）。
// hasMore は、このページのあとにまだ古い記録があるかどうか（limit より1件多く読んで判定する）。
// 記録に審査対象の原文は含まれない（items はマスク済みの要約）。
func (s *Store) ListEvaluations(ctx context.Context, decision, after string, limit int) ([]Evaluation, bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT evaluation_id, coalesce(request_id, ''), request_hash, policy_version, phase, decision, degraded,
		coalesce(items_json, ''), coalesce(reasons_json, ''), coalesce(review_id, ''), created_at, latency_ms
		FROM evaluations
		WHERE (? = '' OR decision = ?) AND (? = '' OR evaluation_id < ?)
		ORDER BY evaluation_id DESC LIMIT ?`, decision, decision, after, after, limit+1)
	if err != nil {
		return nil, false, wrapErr(err)
	}
	defer rows.Close()
	var out []Evaluation
	for rows.Next() {
		var e Evaluation
		var at string
		var deg int
		if err := rows.Scan(&e.ID, &e.RequestID, &e.RequestHash, &e.PolicyVersion, &e.Phase, &e.Decision, &deg,
			&e.ItemsJSON, &e.ReasonsJSON, &e.ReviewID, &at, &e.LatencyMS); err != nil {
			return nil, false, wrapErr(err)
		}
		e.Degraded = deg == 1
		if e.CreatedAt, err = parseTime(at); err != nil {
			return nil, false, wrapErr(err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, false, wrapErr(err)
	}
	hasMore := len(out) > limit
	if hasMore {
		out = out[:limit]
	}
	return out, hasMore, nil
}

// CountEvaluationsFiltered は、decision（空なら全体）の審査の記録の件数を返す。
// 判定一覧のページング表示の「全N件」用。
func (s *Store) CountEvaluationsFiltered(ctx context.Context, decision string) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM evaluations WHERE (? = '' OR decision = ?)`, decision, decision).Scan(&n)
	return n, wrapErr(err)
}

// EvaluationByRequestID は、request_id に対応する審査の記録を返す。
func (s *Store) EvaluationByRequestID(ctx context.Context, requestID string) (*Evaluation, error) {
	var e Evaluation
	var degraded int
	var contextJSON, reviewID, response sql.NullString
	var createdAt string
	err := s.db.QueryRowContext(ctx, `SELECT evaluation_id, request_id, request_hash, policy_version, phase, decision, degraded, context_json, items_json, reasons_json, review_id, response_json, created_at, latency_ms
		FROM evaluations WHERE request_id = ?`, requestID).Scan(
		&e.ID, &e.RequestID, &e.RequestHash, &e.PolicyVersion, &e.Phase, &e.Decision, &degraded, &contextJSON, &e.ItemsJSON, &e.ReasonsJSON, &reviewID, &response, &createdAt, &e.LatencyMS)
	if err != nil {
		return nil, wrapErr(err)
	}
	e.Degraded = degraded != 0
	e.ContextJSON, e.ReviewID, e.ResponseJSON = contextJSON.String, reviewID.String, response.String
	if e.CreatedAt, err = parseTime(createdAt); err != nil {
		return nil, err
	}
	return &e, nil
}

// DeleteEvaluationsBefore は、冪等性の記録の保持期間を過ぎたものを削除する。
func (s *Store) DeleteEvaluationsBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM evaluations WHERE created_at < ?`, formatTime(cutoff))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
