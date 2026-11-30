-- 承認レコードに、依頼者（context.user_id）の列を追加する。
-- 一覧 API（GET /v1/reviews）で依頼者による絞り込みに使う。
-- 既存の行は NULL のまま（一覧の requester 絞り込みでは一致しない。 retroactively は埋めない）。
ALTER TABLE reviews ADD COLUMN requester_user_id TEXT;
