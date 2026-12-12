// Kekkai-AI API の応答の型。フィールド名は docs/openapi.yaml と一致させる。
// サーバーが将来フィールドを追加しても壊れないよう、未知のフィールドは無視する。

export type Decision = "ALLOW" | "BLOCK" | "HUMAN_REVIEW";

/** matched_rules が示すルールIDごとの説明文。 */
export interface Reason {
  rule: string;
  reason: string;
}

/** items[] の1要素。index・kind・decision が必須。 */
export interface ReviewItem {
  index: number;
  /** user_input | llm_text | tool_call */
  kind: string;
  decision: string;
  tool_call_id?: string;
  tool?: string;
  matched_rules: string[];
  evidence: Record<string, unknown>[];
  observed: string[];
  summary?: string;
}

/** POST /v1/evaluate の応答。 */
export interface Verdict {
  decision: Decision;
  evaluation_id: string;
  policy_version: string;
  request_hash: string;
  degraded: boolean;
  items: ReviewItem[];
  reasons: Reason[];
  latency_ms?: number;
  review_id?: string;
  /** SDK 側のフラグ。到達できず onUnreachable="block" を選んだときの合成 verdict で true。 */
  unreachable?: boolean;
  fallback_reason?: string;
}

/** GET /v1/reviews/{id} の応答（承認レコード）。 */
export interface Review {
  review_id: string;
  /** pending | approved | rejected | expired | cancelled */
  status: string;
  created_at: string;
  expires_at: string;
  evaluation_id: string;
  policy_version: string;
  request_hash: string;
  decided_at?: string | null;
  decided_by?: string | null;
  severity_hint?: string | null;
  context?: Record<string, unknown> | null;
  items: ReviewItem[];
  reasons: Reason[];
}

/** GET /v1/reviews の応答。total は limit/offset を無視した一致件数。 */
export interface ReviewList {
  reviews: Review[];
  total: number;
  limit: number;
  offset: number;
}

// ---- 内部のパース（unknown な JSON を、既定値つきで型に落とす） ----

type Raw = Record<string, any>; // eslint-disable-line @typescript-eslint/no-explicit-any

function parseItem(raw: Raw): ReviewItem {
  return {
    index: Number(raw.index),
    kind: String(raw.kind),
    decision: String(raw.decision),
    tool_call_id: raw.tool_call_id,
    tool: raw.tool,
    matched_rules: Array.isArray(raw.matched_rules) ? raw.matched_rules.map(String) : [],
    evidence: Array.isArray(raw.evidence) ? raw.evidence : [],
    observed: Array.isArray(raw.observed) ? raw.observed.map(String) : [],
    summary: raw.summary,
  };
}

function parseReason(raw: Raw): Reason {
  return { rule: String(raw.rule), reason: String(raw.reason) };
}

export function parseVerdict(raw: Raw): Verdict {
  return {
    decision: raw.decision,
    evaluation_id: String(raw.evaluation_id),
    policy_version: String(raw.policy_version),
    request_hash: typeof raw.request_hash === "string" ? raw.request_hash : "",
    degraded: Boolean(raw.degraded),
    items: Array.isArray(raw.items) ? raw.items.map(parseItem) : [],
    reasons: Array.isArray(raw.reasons) ? raw.reasons.map(parseReason) : [],
    latency_ms: raw.latency_ms,
    review_id: raw.review_id,
  };
}

export function parseReview(raw: Raw): Review {
  return {
    review_id: String(raw.review_id),
    status: String(raw.status),
    created_at: String(raw.created_at),
    expires_at: String(raw.expires_at),
    evaluation_id: String(raw.evaluation_id),
    policy_version: String(raw.policy_version),
    request_hash: String(raw.request_hash),
    decided_at: raw.decided_at ?? null,
    decided_by: raw.decided_by ?? null,
    severity_hint: raw.severity_hint ?? null,
    context: raw.context ?? null,
    items: Array.isArray(raw.items) ? raw.items.map(parseItem) : [],
    reasons: Array.isArray(raw.reasons) ? raw.reasons.map(parseReason) : [],
  };
}

export function parseReviewList(raw: Raw): ReviewList {
  return {
    reviews: Array.isArray(raw.reviews) ? raw.reviews.map(parseReview) : [],
    total: Number(raw.total),
    limit: Number(raw.limit),
    offset: Number(raw.offset),
  };
}

/** サーバーに到達できなかったときの合成 BLOCK verdict。ルールIDは捏造しない（reasons は空）。 */
export function blockOnUnreachable(fallbackReason: string): Verdict {
  return {
    decision: "BLOCK",
    evaluation_id: "",
    policy_version: "",
    request_hash: "",
    degraded: true,
    items: [],
    reasons: [],
    unreachable: true,
    fallback_reason: fallbackReason,
  };
}
