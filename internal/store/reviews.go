package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// 承認レコードの状態。
const (
	StatusPending   = "pending"
	StatusApproved  = "approved"
	StatusRejected  = "rejected"
	StatusExpired   = "expired"
	StatusCancelled = "cancelled"
)

// MaxNotifyRetries は、通知の再送の回数の上限。初回の送信に失敗したあと、この回数まで再送する。
const MaxNotifyRetries = 5

// Review は、承認レコード。
type Review struct {
	ID            string
	EvaluationID  string
	PolicyVersion string
	Status        string
	RequestHash   string
	Phase         string
	ContextJSON   string // 検証済みの context だけ
	ReasonsJSON   string
	CreatedAt     time.Time
	ExpiresAt     time.Time
	DecidedAt     *time.Time
	DecidedBy     string
	DecidedKeyFP  string
	Comment       string
	SeverityHint  string
	EnrichedAt    *time.Time
}

// ReviewItem は、承認を必要とする項目1件。
type ReviewItem struct {
	Index        int
	Kind         string
	ToolCallID   string
	Tool         string
	Decision     string
	RulesJSON    string
	EvidenceJSON string
	Summary      string // マスク済みの要約
}

// InsertReview は、承認レコードとその項目を作成する。
// notifyAt が零値でなければ、通知の送信待ちを行を同じトランザクションで追加する。
// 送信は notifyAt 以降に始まる。監査イベント（review.created）も同じトランザクションで書く。
func (s *Store) InsertReview(ctx context.Context, r *Review, items []ReviewItem, notifyAt time.Time, ev AuditEvent) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := insertReview(ctx, tx, r, items, notifyAt); err != nil {
		return err
	}
	if err := insertAudit(ctx, tx, ev); err != nil {
		return err
	}
	return tx.Commit()
}

// insertReview は、トランザクションの中で承認レコードとその項目を作成する。
// notifyAt が零値でなければ、通知の送信待ちの行も追加する（送信は notifyAt 以降に始まる）。
func insertReview(ctx context.Context, tx *sql.Tx, r *Review, items []ReviewItem, notifyAt time.Time) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO reviews
		(review_id, evaluation_id, policy_version, status, request_hash, phase, context_json, requester_user_id, reasons_json, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.EvaluationID, r.PolicyVersion, StatusPending, r.RequestHash, r.Phase, nullString(&r.ContextJSON),
		requesterIDNull(r.ContextJSON), r.ReasonsJSON,
		formatTime(r.CreatedAt), formatTime(r.ExpiresAt)); err != nil {
		return wrapErr(err)
	}
	for _, it := range items {
		if _, err := tx.ExecContext(ctx, `INSERT INTO review_items
			(review_id, item_index, kind, tool_call_id, tool, decision, rules_json, evidence_json, summary)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.ID, it.Index, it.Kind, nullString(&it.ToolCallID), nullString(&it.Tool), it.Decision, it.RulesJSON, it.EvidenceJSON, it.Summary); err != nil {
			return wrapErr(err)
		}
	}
	if !notifyAt.IsZero() {
		if _, err := tx.ExecContext(ctx, `INSERT INTO notify_outbox (review_id, created_at, attempts, next_attempt_at) VALUES (?, ?, 0, ?)`,
			r.ID, formatTime(r.CreatedAt), formatTime(notifyAt)); err != nil {
			return err
		}
	}
	return nil
}

// requesterID は、検証済みの context（JSON）から依頼者ID（user_id）を取り出す。一覧の絞り込み用。
// 取り出せないときは空文字列（列は NULL になる）。
// requesterIDNull は、依頼者ID（なければ NULL）。
func requesterIDNull(contextJSON string) any {
	id := requesterID(contextJSON)
	if id == "" {
		return nil
	}
	return id
}

func requesterID(contextJSON string) string {
	if contextJSON == "" {
		return ""
	}
	var c struct {
		UserID string `json:"user_id"`
	}
	if json.Unmarshal([]byte(contextJSON), &c) != nil {
		return ""
	}
	return c.UserID
}

const reviewColumns = `review_id, evaluation_id, policy_version, status, request_hash, phase, coalesce(context_json, ''), reasons_json,
	created_at, expires_at, decided_at, coalesce(decided_by, ''), coalesce(decided_key_fp, ''), coalesce(comment, ''),
	coalesce(severity_hint, ''), enriched_at`

func scanReview(row interface{ Scan(...any) error }) (*Review, error) {
	var r Review
	var decidedAt, enrichedAt sql.NullString
	var createdAt, expiresAt string
	if err := row.Scan(&r.ID, &r.EvaluationID, &r.PolicyVersion, &r.Status, &r.RequestHash, &r.Phase, &r.ContextJSON, &r.ReasonsJSON,
		&createdAt, &expiresAt, &decidedAt, &r.DecidedBy, &r.DecidedKeyFP, &r.Comment, &r.SeverityHint, &enrichedAt); err != nil {
		return nil, wrapErr(err)
	}
	var err error
	if r.CreatedAt, err = parseTime(createdAt); err != nil {
		return nil, err
	}
	if r.ExpiresAt, err = parseTime(expiresAt); err != nil {
		return nil, err
	}
	r.DecidedAt, r.EnrichedAt = nullTime(decidedAt), nullTime(enrichedAt)
	return &r, nil
}

// GetReview は、承認レコードと項目を返す。
func (s *Store) GetReview(ctx context.Context, id string) (*Review, []ReviewItem, error) {
	r, err := scanReview(s.db.QueryRowContext(ctx, `SELECT `+reviewColumns+` FROM reviews WHERE review_id = ?`, id))
	if err != nil {
		return nil, nil, err
	}
	items, err := s.GetReviewItems(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	return r, items, nil
}

// GetReviewItems は、承認レコードの項目を、位置の順で返す。
func (s *Store) GetReviewItems(ctx context.Context, id string) ([]ReviewItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT item_index, kind, coalesce(tool_call_id, ''), coalesce(tool, ''), decision, rules_json, evidence_json, summary
		FROM review_items WHERE review_id = ? ORDER BY item_index, kind`, id)
	if err != nil {
		return nil, wrapErr(err)
	}
	defer rows.Close()
	var items []ReviewItem
	for rows.Next() {
		var it ReviewItem
		if err := rows.Scan(&it.Index, &it.Kind, &it.ToolCallID, &it.Tool, &it.Decision, &it.RulesJSON, &it.EvidenceJSON, &it.Summary); err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// DecideReview は、承認待ちの承認レコードを approved または rejected にする。
// 遷移は「status が pending のものだけ」を条件にした1文で行う。先に成立した1件だけが有効になる。
//
// 戻り値の changed は、この呼び出しで状態が変わったかどうか。変わらなかった場合は、
// 現在の状態を status に返す（呼び出し元が 200 か 409 を決める）。
func (s *Store) DecideReview(ctx context.Context, id, status, by, keyFP, comment string, now time.Time, ev AuditEvent) (current string, changed bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE reviews SET status = ?, decided_at = ?, decided_by = ?, decided_key_fp = ?, comment = ?
		WHERE review_id = ? AND status = ?`, status, formatTime(now), by, keyFP, comment, id, StatusPending)
	if err != nil {
		return "", false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", false, err
	}
	if n == 0 {
		// 接続は1本だけなので、トランザクションを開いている間は s.db を使わない（待ち続けることになる）。
		if err := tx.QueryRowContext(ctx, `SELECT status FROM reviews WHERE review_id = ?`, id).Scan(&current); err != nil {
			return "", false, wrapErr(err)
		}
		return current, false, nil
	}
	ev.ReviewID = id
	ev.At = now
	if err := insertAudit(ctx, tx, ev); err != nil {
		return "", false, err
	}
	return status, true, tx.Commit()
}

// ExpirePending は、有効期限を過ぎた承認待ちのレコード1件を expired にする。
// 承認と却下のハンドラーから呼ぶ。掃除の待ち時間の間に承認されないようにするため。
// 状態が変わったときは true を返す。
func (s *Store) ExpirePending(ctx context.Context, id string, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	changed, err := expireOne(ctx, tx, id, now)
	if err != nil {
		return false, err
	}
	if !changed {
		return false, nil
	}
	return true, tx.Commit()
}

func expireOne(ctx context.Context, tx *sql.Tx, id string, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE reviews SET status = ? WHERE review_id = ? AND status = ? AND expires_at < ?`,
		StatusExpired, id, StatusPending, formatTime(now))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	if err := insertAudit(ctx, tx, AuditEvent{Type: "review.expired", ReviewID: id, At: now,
		Payload: `{"review_id":` + jsonString(id) + `}`}); err != nil {
		return false, err
	}
	return true, nil
}

// ExpireReviews は、有効期限を過ぎた承認待ちのレコードをまとめて expired にする。
// 期限切れにした承認IDを返す。
func (s *Store) ExpireReviews(ctx context.Context, now time.Time) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT review_id FROM reviews WHERE status = ? AND expires_at < ? ORDER BY review_id`, StatusPending, formatTime(now))
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for _, id := range ids {
		if _, err := expireOne(ctx, tx, id, now); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ids, nil
}

// jsonString は、文字列をJSONの文字列にする（承認IDなど、短い固定形式の値だけに使う）。
func jsonString(s string) string {
	b, _ := CanonicalJSON(s)
	return b
}

// EnrichEntry は、応答のあとの詳細解析で承認レコードに追記する検出結果1件。
type EnrichEntry struct {
	Kind      string          // 項目の種類（review_items のキー）
	ItemIndex int             // 項目の位置（review_items のキー）
	RuleID    string          // ルールID
	Decision  string          // HUMAN_REVIEW または BLOCK
	Evidence  json.RawMessage // ルールIDを含む evidence の要素（原文を含まない）
	Reason    json.RawMessage // {rule, reason} の形の理由
}

// EnrichReview は、応答のあとの詳細解析の結果を承認レコードに追記する。
// 該当する項目の matched_rules と evidence に加え、承認レコードの理由文に加える。
// BLOCK に相当する結果が1つでもあれば、severity_hint を "block" にする。
// 承認レコードの状態（承認待ち）は変えない。監査イベントを渡すと、同じトランザクションで書く。
// 承認レコードがすでに承認・却下・期限切れ、または削除済みのときは、何もしないで nil を返す。
func (s *Store) EnrichReview(ctx context.Context, reviewID string, entries []EnrichEntry, at time.Time, ev *AuditEvent) error {
	if len(entries) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var status, reasonsJSON string
	err = tx.QueryRowContext(ctx, `SELECT status, reasons_json FROM reviews WHERE review_id = ?`, reviewID).Scan(&status, &reasonsJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if status != StatusPending {
		return nil
	}
	var reasons []reasonEntry
	if err := json.Unmarshal([]byte(reasonsJSON), &reasons); err != nil {
		return err
	}
	severity := ""
	applied := 0
	for _, e := range entries {
		var rulesJSON, evidenceJSON, decision string
		err := tx.QueryRowContext(ctx, `SELECT rules_json, evidence_json, decision FROM review_items
			WHERE review_id = ? AND kind = ? AND item_index = ?`, reviewID, e.Kind, e.ItemIndex).Scan(&rulesJSON, &evidenceJSON, &decision)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		var rules []string
		if err := json.Unmarshal([]byte(rulesJSON), &rules); err != nil {
			return err
		}
		var evidence []json.RawMessage
		if err := json.Unmarshal([]byte(evidenceJSON), &evidence); err != nil {
			return err
		}
		if !containsString(rules, e.RuleID) {
			rules = append(rules, e.RuleID)
		}
		evidence = append(evidence, e.Evidence)
		// BLOCK に相当する結果は、項目の判定を BLOCK にし、承認レコードに severity_hint を付ける。
		if e.Decision == "BLOCK" {
			decision, severity = "BLOCK", "block"
		}
		newRules, err := json.Marshal(rules)
		if err != nil {
			return err
		}
		newEvidence, err := json.Marshal(evidence)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE review_items SET rules_json = ?, evidence_json = ?, decision = ?
			WHERE review_id = ? AND kind = ? AND item_index = ?`,
			string(newRules), string(newEvidence), decision, reviewID, e.Kind, e.ItemIndex); err != nil {
			return err
		}
		if !hasReason(reasons, e.RuleID) {
			var r reasonEntry
			if err := json.Unmarshal(e.Reason, &r); err != nil {
				return err
			}
			reasons = append(reasons, r)
		}
		applied++
	}
	if applied == 0 {
		return nil
	}
	newReasons, err := json.Marshal(reasons)
	if err != nil {
		return err
	}
	// severity_hint は一度付けたら外さない（厳しい方を残す）。
	if _, err := tx.ExecContext(ctx, `UPDATE reviews SET reasons_json = ?, enriched_at = ?,
		severity_hint = CASE WHEN ? = 'block' THEN 'block' ELSE severity_hint END
		WHERE review_id = ?`, string(newReasons), formatTime(at), severity, reviewID); err != nil {
		return err
	}
	if ev != nil {
		if err := insertAudit(ctx, tx, *ev); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// reasonEntry は、承認レコードの理由文の要素（reasons_json の形）。
// API の reasons と同じ形にする（呼び出し側が保存する model.Reason の JSON と一致させること）。
type reasonEntry struct {
	Rule   string `json:"rule"`
	Reason string `json:"reason"`
}

func hasReason(reasons []reasonEntry, ruleID string) bool {
	for _, r := range reasons {
		if r.Rule == ruleID {
			return true
		}
	}
	return false
}

func containsString(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// CountPending は、承認待ちの件数を返す。
func (s *Store) CountPending(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM reviews WHERE status = ?`, StatusPending).Scan(&n)
	return n, err
}

// DeleteReviewsBefore は、終状態になってから指定期日を過ぎた承認レコードを、項目と通知の記録とともに削除する。
// 承認待ちのレコードは削除しない。
func (s *Store) DeleteReviewsBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	cond := fmt.Sprintf(`FROM reviews WHERE status IN ('%s', '%s', '%s', '%s') AND coalesce(decided_at, expires_at) < ?`,
		StatusApproved, StatusRejected, StatusExpired, StatusCancelled)
	cutoffText := formatTime(cutoff)
	for _, table := range []string{"review_items", "notify_outbox"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE review_id IN (SELECT review_id `+cond+`)`, cutoffText); err != nil {
			return 0, err
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE `+cond, cutoffText)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// ReviewFilter は、承認レコードの一覧の絞り込み。零値の項目は絞り込みに使わない。
// Status は pending などの状態（空は絞り込みなし）。Tool は review_items の tool と完全一致。
type ReviewFilter struct {
	Status    string
	Requester string
	Tool      string
	Severity  string
	// CreatedAfter と CreatedBefore は、作成時刻の範囲（両端を含む）。零値なら絞り込みに使わない。
	CreatedAfter  time.Time
	CreatedBefore time.Time
	// IDPrefix は、承認IDの前方一致。空なら絞り込みに使わない。
	IDPrefix string
	// SkipItems は、一覧を軽くするモード（項目を読まず、応答に items を入れない）。
	SkipItems bool
	Limit     int
	Offset    int
}

// ListReviews は、絞り込み条件に一致する承認レコードを、新しいものから limit 件返す。
// total は、limit と offset を無視したときの一致件数（ページングのために返す）。
func (s *Store) ListReviews(ctx context.Context, f ReviewFilter) ([]*Review, int, error) {
	conds, args := []string{}, []any{}
	if f.Status != "" {
		conds = append(conds, "r.status = ?")
		args = append(args, f.Status)
	}
	if f.Requester != "" {
		conds = append(conds, "r.requester_user_id = ?")
		args = append(args, f.Requester)
	}
	if f.Severity != "" {
		conds = append(conds, "r.severity_hint = ?")
		args = append(args, f.Severity)
	}
	if f.Tool != "" {
		conds = append(conds, "EXISTS (SELECT 1 FROM review_items ri WHERE ri.review_id = r.review_id AND ri.tool = ?)")
		args = append(args, f.Tool)
	}
	if !f.CreatedAfter.IsZero() {
		conds = append(conds, "r.created_at >= ?")
		args = append(args, formatTime(f.CreatedAfter))
	}
	if !f.CreatedBefore.IsZero() {
		conds = append(conds, "r.created_at <= ?")
		args = append(args, formatTime(f.CreatedBefore))
	}
	if f.IDPrefix != "" {
		conds = append(conds, "substr(r.review_id, 1, ?) = ?")
		args = append(args, len(f.IDPrefix), f.IDPrefix)
	}
	cond := ""
	if len(conds) > 0 {
		cond = " WHERE " + strings.Join(conds, " AND ")
	}
	// 同じ秒に作られた承認レコードは、作られた順（rowid の降順）で並べる。
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM reviews r`+cond, args...).Scan(&total); err != nil {
		return nil, 0, wrapErr(err)
	}
	rows, err := s.db.QueryContext(ctx, reviewColumnsPrefix+` FROM reviews r`+cond+
		` ORDER BY r.created_at DESC, r.rowid DESC LIMIT ? OFFSET ?`,
		append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, wrapErr(err)
	}
	defer rows.Close()
	var out []*Review
	for rows.Next() {
		r, err := scanReview(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// reviewColumnsPrefix は、一覧で reviews テーブルに別名 r を付けたときの SELECT 列。
const reviewColumnsPrefix = `SELECT r.review_id, r.evaluation_id, r.policy_version, r.status, r.request_hash, r.phase,
	coalesce(r.context_json, ''), r.reasons_json, r.created_at, r.expires_at, r.decided_at,
	coalesce(r.decided_by, ''), coalesce(r.decided_key_fp, ''), coalesce(r.comment, ''),
	coalesce(r.severity_hint, ''), r.enriched_at`

// Due は、送信すべき通知と、対象の承認レコードの現在の状態。
type Due struct {
	Notification
	ReviewStatus string
}

// Notification は、通知の送信待ちの行1件。
type Notification struct {
	ID            int64
	ReviewID      string
	Attempts      int
	CreatedAt     time.Time
	NextAttemptAt time.Time
}

// DueNotifications は、送信すべき通知を古い順に返す。
// 送信済みのものと、再送の上限に達したものは含めない。
func (s *Store) DueNotifications(ctx context.Context, now time.Time, limit int) ([]Due, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT o.id, o.review_id, o.attempts, o.created_at, o.next_attempt_at, r.status
		FROM notify_outbox o JOIN reviews r ON r.review_id = o.review_id
		WHERE o.sent_at IS NULL AND o.attempts <= ? AND o.next_attempt_at <= ?
		ORDER BY o.id LIMIT ?`, MaxNotifyRetries, formatTime(now), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Due
	for rows.Next() {
		var d Due
		var createdAt, nextAt string
		if err := rows.Scan(&d.ID, &d.ReviewID, &d.Attempts, &createdAt, &nextAt, &d.ReviewStatus); err != nil {
			return nil, err
		}
		if d.CreatedAt, err = parseTime(createdAt); err != nil {
			return nil, err
		}
		if d.NextAttemptAt, err = parseTime(nextAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// NextNotificationAt は、まだ送っていない通知のうち、最も早い送信時刻を返す。
// 送信待ちがないときは false を返す。承認待ちでなくなった承認レコードのものは除く。
func (s *Store) NextNotificationAt(ctx context.Context) (time.Time, bool, error) {
	var next sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT MIN(o.next_attempt_at) FROM notify_outbox o JOIN reviews r ON r.review_id = o.review_id
		WHERE o.sent_at IS NULL AND o.attempts <= ? AND r.status = ?`, MaxNotifyRetries, StatusPending).Scan(&next)
	if err != nil {
		return time.Time{}, false, err
	}
	if !next.Valid {
		return time.Time{}, false, nil
	}
	at, err := parseTime(next.String)
	if err != nil {
		return time.Time{}, false, err
	}
	return at, true, nil
}

func notificationIDs(due []Due) []int64 {
	ids := make([]int64, 0, len(due))
	for _, d := range due {
		ids = append(ids, d.ID)
	}
	return ids
}

// NotificationsSent は、通知を送信済みにする。監査イベントを渡すと、同じトランザクションで書く。
func (s *Store) NotificationsSent(ctx context.Context, due []Due, at time.Time, ev *AuditEvent) error {
	if len(due) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE notify_outbox SET sent_at = ?, last_error = NULL WHERE id IN (`+placeholders(len(due))+`)`,
		append([]any{formatTime(at)}, idArgs(due)...)...); err != nil {
		return err
	}
	if ev != nil {
		if err := insertAudit(ctx, tx, *ev); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// NotificationsRetry は、送信に失敗した通知の再送の時刻を記録する。
func (s *Store) NotificationsRetry(ctx context.Context, due []Due, next time.Time, lastError string) error {
	if len(due) == 0 {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE notify_outbox SET attempts = attempts + 1, next_attempt_at = ?, last_error = ? WHERE id IN (`+placeholders(len(due))+`)`,
		append([]any{formatTime(next), lastError}, idArgs(due)...)...)
	return err
}

// NotificationsAbandoned は、再送の上限に達した通知を、送信しないまま確定させる。
// 監査イベント（notify.failed）を渡すと、同じトランザクションで書く。
func (s *Store) NotificationsAbandoned(ctx context.Context, due []Due, at time.Time, lastError string, ev *AuditEvent) error {
	if len(due) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE notify_outbox SET attempts = ?, sent_at = ?, last_error = ? WHERE id IN (`+placeholders(len(due))+`)`,
		append([]any{MaxNotifyRetries + 1, formatTime(at), lastError}, idArgs(due)...)...); err != nil {
		return err
	}
	if ev != nil {
		if err := insertAudit(ctx, tx, *ev); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func idArgs(due []Due) []any {
	args := make([]any, 0, len(due))
	for _, d := range due {
		args = append(args, d.ID)
	}
	return args
}

func placeholders(n int) string {
	s := make([]byte, 0, n*2)
	for i := 0; i < n; i++ {
		if i > 0 {
			s = append(s, ',')
		}
		s = append(s, '?')
	}
	return string(s)
}
