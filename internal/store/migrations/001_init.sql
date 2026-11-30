-- 初期スキーマ。巻き戻しは提供しない。
-- 時刻は RFC 3339（UTC、秒単位）の TEXT で持つ。同じ形式なので、文字列として大小を比較できる。

CREATE TABLE evaluations (
  evaluation_id  TEXT PRIMARY KEY,
  request_id     TEXT UNIQUE,             -- 冪等性のキー（NULL を許容）
  request_hash   TEXT NOT NULL,
  policy_version TEXT NOT NULL,
  phase          TEXT NOT NULL,
  decision       TEXT NOT NULL,
  degraded       INTEGER NOT NULL DEFAULT 0,
  context_json   TEXT,
  items_json     TEXT NOT NULL,           -- 原文を含まない
  reasons_json   TEXT NOT NULL,
  review_id      TEXT,
  response_json  TEXT,                    -- request_id があるときだけ保存
  created_at     TEXT NOT NULL,
  latency_ms     REAL NOT NULL
);
CREATE INDEX evaluations_created ON evaluations (created_at);

CREATE TABLE reviews (
  review_id      TEXT PRIMARY KEY,        -- "rev_" + 32桁の16進数
  evaluation_id  TEXT NOT NULL,
  policy_version TEXT NOT NULL,
  status         TEXT NOT NULL,           -- pending | approved | rejected | expired
  request_hash   TEXT NOT NULL,           -- リクエスト本文の SHA-256
  phase          TEXT NOT NULL,
  context_json   TEXT,                    -- 検証済みの context だけ
  reasons_json   TEXT NOT NULL,
  created_at     TEXT NOT NULL,           -- RFC 3339（UTC）
  expires_at     TEXT NOT NULL,
  decided_at     TEXT,
  decided_by     TEXT,                    -- 申告された承認者名
  decided_key_fp TEXT,                    -- 承認に使われたキーの指紋
  comment        TEXT,
  severity_hint  TEXT,                    -- 詳細解析で BLOCK 相当が検出されたとき "block"
  enriched_at    TEXT
);
CREATE INDEX reviews_status_created ON reviews (status, created_at);

CREATE TABLE review_items (
  review_id     TEXT NOT NULL REFERENCES reviews(review_id),
  item_index    INTEGER NOT NULL,
  kind          TEXT NOT NULL,
  tool_call_id  TEXT,
  tool          TEXT,
  decision      TEXT NOT NULL,
  rules_json    TEXT NOT NULL,            -- matched_rules
  evidence_json TEXT NOT NULL,            -- 原文を含まない
  summary       TEXT NOT NULL,            -- マスク済みの要約
  PRIMARY KEY (review_id, kind, item_index)
);

CREATE TABLE audit_events (
  seq           INTEGER PRIMARY KEY AUTOINCREMENT,
  occurred_at   TEXT NOT NULL,
  event_type    TEXT NOT NULL,
  evaluation_id TEXT,
  review_id     TEXT,
  payload       TEXT NOT NULL,            -- キーを並べ替えた正規化JSON
  prev_hash     TEXT NOT NULL,
  hash          TEXT NOT NULL             -- sha256(prev_hash + "\n" + payload)
);
CREATE INDEX audit_events_occurred ON audit_events (occurred_at);

CREATE TABLE notify_outbox (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  review_id       TEXT NOT NULL REFERENCES reviews(review_id),
  created_at      TEXT NOT NULL,
  attempts        INTEGER NOT NULL DEFAULT 0,
  next_attempt_at TEXT NOT NULL,
  sent_at         TEXT,
  last_error      TEXT
);
CREATE INDEX notify_outbox_pending ON notify_outbox (sent_at, next_attempt_at);
