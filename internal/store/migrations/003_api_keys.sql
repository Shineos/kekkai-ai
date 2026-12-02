-- 発行したAPIキー（設計: docs/internal/plans/2026-12-02-key-issuance.md §3）。
-- 平文は保存しない（SHA-256 のハッシュだけを持つ）。admin キーはここに入れない
-- （admin は環境変数固定のブートストラップ鍵。DB発行キーから admin を作らないことで、権限昇格の経路を作らない）。

CREATE TABLE api_keys (
  key_id     TEXT PRIMARY KEY,     -- "key_" + 32桁の16進数
  kind       TEXT NOT NULL,        -- evaluator | approver
  label      TEXT NOT NULL,
  key_hash   TEXT NOT NULL UNIQUE, -- SHA-256 の16進数（64桁）。平文は保存しない
  key_prefix TEXT NOT NULL,        -- 平文の先頭8桁（一覧表示用）
  created_by TEXT NOT NULL,        -- 発行した管理者キーの指紋（SHA-256 先頭8桁）
  created_at TEXT NOT NULL,        -- RFC 3339（UTC）
  revoked_at TEXT                  -- 失効で設定
);
CREATE INDEX api_keys_kind ON api_keys (kind, revoked_at);
