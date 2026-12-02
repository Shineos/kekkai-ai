package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"time"
)

// キー種別。DB発行キーは evaluator と approver のみ。admin は環境変数固定
// （ブートストラップ鍵。DB発行キーから admin を作らない = 権限昇格の経路を作らない）。
const (
	KindEvaluator = "evaluator"
	KindApprover  = "approver"
)

// APIKey は、発行したAPIキーの1件。平文はどこにも保存しない（SHA-256 のハッシュだけを持つ）。
type APIKey struct {
	KeyID     string
	Kind      string
	Label     string
	KeyHash   string // SHA-256 の16進数（64桁）
	KeyPrefix string // 平文の先頭8桁（一覧表示用。平文そのものではない）
	CreatedBy string // 発行した管理者キーの指紋（SHA-256 先頭8桁）
	CreatedAt time.Time
	RevokedAt *time.Time // 失効していなければ nil
}

// CreateAPIKey は、APIキーを1件保存する。監査イベント（key.issued）を渡すと、
// 承認レコードと同じく、キーの行と監査イベントを同じトランザクションで書く
// （AppendAudit と同じ経路（insertAudit）でハッシュチェーンにつなぐ）。
// 同じハッシュのキーがすでにあるときは ErrConflict。
func (s *Store) CreateAPIKey(ctx context.Context, k *APIKey, ev *AuditEvent) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var revoked any
	if k.RevokedAt != nil {
		revoked = formatTime(*k.RevokedAt)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO api_keys
		(key_id, kind, label, key_hash, key_prefix, created_by, created_at, revoked_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		k.KeyID, k.Kind, k.Label, k.KeyHash, k.KeyPrefix, k.CreatedBy, formatTime(k.CreatedAt), revoked); err != nil {
		return wrapErr(err)
	}
	if ev != nil {
		if err := insertAudit(ctx, tx, *ev); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const apiKeyColumns = `key_id, kind, label, key_hash, key_prefix, created_by, created_at, revoked_at`

// scanAPIKey は、1行を APIKey に読み込む。revoked_at は NULL を許す。
func scanAPIKey(scan func(dest ...any) error) (*APIKey, error) {
	var k APIKey
	var createdAt, revokedAt sql.NullString
	if err := scan(&k.KeyID, &k.Kind, &k.Label, &k.KeyHash, &k.KeyPrefix, &k.CreatedBy, &createdAt, &revokedAt); err != nil {
		return nil, wrapErr(err)
	}
	t, err := parseTime(createdAt.String)
	if err != nil {
		return nil, err
	}
	k.CreatedAt = t
	if revokedAt.Valid {
		rt, err := parseTime(revokedAt.String)
		if err != nil {
			return nil, err
		}
		k.RevokedAt = &rt
	}
	return &k, nil
}

// APIKeyByID は、キーIDで1件を読む。なければ ErrNotFound。
func (s *Store) APIKeyByID(ctx context.Context, keyID string) (*APIKey, error) {
	return scanAPIKey(func(dest ...any) error {
		return s.db.QueryRowContext(ctx,
			`SELECT `+apiKeyColumns+` FROM api_keys WHERE key_id = ?`, keyID).Scan(dest...)
	})
}

// ListAPIKeys は、発行したAPIキーを新しい順（作成時刻の降順）にすべて返す。
// 失効済みのキーも含める（一覧で状態を表示するため）。平文はどこにもない。
func (s *Store) ListAPIKeys(ctx context.Context) ([]APIKey, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+apiKeyColumns+` FROM api_keys ORDER BY created_at DESC, key_id DESC`)
	if err != nil {
		return nil, wrapErr(err)
	}
	defer rows.Close()
	var out []APIKey
	for rows.Next() {
		k, err := scanAPIKey(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, *k)
	}
	return out, rows.Err()
}

// RevokeAPIKey は、キーを失効させる（失効は即時）。
// 監査イベント（key.revoked）を渡すと、更新と同じトランザクションで書く。
// すでに失効済みのときは、何も変えずに現在の記録を返す（changed は false。監査イベントも書かない）。
// キーがなければ ErrNotFound。
func (s *Store) RevokeAPIKey(ctx context.Context, keyID string, at time.Time, ev *AuditEvent) (k *APIKey, changed bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	k, err = scanAPIKey(func(dest ...any) error {
		return tx.QueryRowContext(ctx,
			`SELECT `+apiKeyColumns+` FROM api_keys WHERE key_id = ?`, keyID).Scan(dest...)
	})
	if err != nil {
		return nil, false, err
	}
	if k.RevokedAt != nil {
		return k, false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE api_keys SET revoked_at = ? WHERE key_id = ?`, formatTime(at), keyID); err != nil {
		return nil, false, wrapErr(err)
	}
	if ev != nil {
		if err := insertAudit(ctx, tx, *ev); err != nil {
			return nil, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	revokedAt := at
	k.RevokedAt = &revokedAt
	return k, true, nil
}

// ActiveAPIKeyHashes は、失効していないキーのうち kind の種別のもののハッシュ（SHA-256 の生バイト）を返す。
// 認証（httpx.KeyRing）が DB発行キーを確かめるのに使う。結果は呼び出し元でキャッシュされるため、
// 発行・失効のあとは呼び出し元がキャッシュを無効化すること。
func (s *Store) ActiveAPIKeyHashes(ctx context.Context, kind string) ([][]byte, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT key_hash FROM api_keys WHERE kind = ? AND revoked_at IS NULL`, kind)
	if err != nil {
		return nil, wrapErr(err)
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, wrapErr(err)
		}
		raw, err := hex.DecodeString(h)
		if err != nil {
			return nil, fmt.Errorf("store: 保存されたキーのハッシュが16進数ではありません: %w", err)
		}
		out = append(out, raw)
	}
	return out, rows.Err()
}
