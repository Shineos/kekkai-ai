// Kekkai-AI の薄いクライアント。依存ゼロ（Node 18+ の fetch だけを使う）。
//
// 設計指針（Python SDK と同じ）:
// - wire 名とメソッド引数名・フィールド名を一致させる（OpenAPI が契約）。
// - 判定を施行しない。BLOCK でも送信を止めるのは呼び出し側。

import { ApiError, AuthError, KekkaiError, RateLimitError, TransportError } from "./errors.js";
import {
  blockOnUnreachable,
  parseReview,
  parseReviewList,
  parseVerdict,
  type Review,
  type ReviewList,
  type Verdict,
} from "./models.js";

/** 判定タイムアウト（KEKKAI_LLM_TIMEOUT_MS）より十分に長くする。 */
export const DEFAULT_TIMEOUT_MS = 10_000;
const USER_AGENT = "kekkai-node/0.1.0";

export interface KekkaiOptions {
  /** 審査用キー（evaluate・get・cancel）。省略時は環境変数 KEKKAI_EVALUATOR_KEY。 */
  evaluatorKey?: string;
  /** 承認用キー（list・approve・reject）。省略時は環境変数 KEKKAI_APPROVER_KEY。 */
  approverKey?: string;
  /** 1リクエストの待ち時間（ミリ秒）。既定 10000。 */
  timeoutMs?: number;
}

export interface EvaluateOptions {
  userInput?: string;
  /** {"text": ..., "tool_calls": [...]} 形式。phase="post_llm" で使う。 */
  llmOutput?: Record<string, unknown>;
  /** 便宜用。llmOutput を渡さず toolCalls だけ渡すと {"tool_calls": [...]} に組み立てる。 */
  toolCalls?: unknown[];
  context?: Record<string, unknown>;
  requestId?: string;
  /** サーバーに到達できなかったときの動作。"raise"（既定）または "block"。 */
  onUnreachable?: "raise" | "block";
}

/** listReviews の絞り込み。値が undefined の項目は送らない。 */
export type ReviewFilters = Record<string, string | number | boolean | undefined>;

export class Kekkai {
  readonly baseUrl: string;
  private readonly evaluatorKey?: string;
  private readonly approverKey?: string;
  private readonly timeoutMs: number;
  private readonly fetchImpl: typeof fetch;

  constructor(baseUrl: string, options: KekkaiOptions = {}, fetchImpl: typeof fetch = fetch) {
    this.baseUrl = baseUrl.replace(/\/+$/, "");
    // 引数 > 環境変数。
    this.evaluatorKey = options.evaluatorKey ?? process.env.KEKKAI_EVALUATOR_KEY;
    this.approverKey = options.approverKey ?? process.env.KEKKAI_APPROVER_KEY;
    this.timeoutMs = options.timeoutMs ?? DEFAULT_TIMEOUT_MS;
    this.fetchImpl = fetchImpl;
  }

  /** 審査を依頼し、判定を返す。施行はしない。 */
  async evaluate(phase: string, options: EvaluateOptions = {}): Promise<Verdict> {
    const body: Record<string, unknown> = { phase };
    if (options.userInput) body.user_input = options.userInput;
    if (options.llmOutput !== undefined) body.llm_output = options.llmOutput;
    else if (options.toolCalls !== undefined) body.llm_output = { tool_calls: options.toolCalls };
    if (options.context !== undefined) body.context = options.context;
    if (options.requestId !== undefined) body.request_id = options.requestId;

    try {
      const raw = await this.request("POST", "/v1/evaluate", { body, key: this.evaluatorKey });
      return parseVerdict(raw as Record<string, any>); // eslint-disable-line @typescript-eslint/no-explicit-any
    } catch (e) {
      if (e instanceof TransportError && options.onUnreachable === "block") {
        return blockOnUnreachable("kekkai server unreachable; onUnreachable='block'");
      }
      throw e;
    }
  }

  /** 承認レコードを1件取得する（審査用キーまたは承認用キー）。 */
  async getReview(reviewId: string): Promise<Review> {
    const raw = await this.request("GET", `/v1/reviews/${encodeURIComponent(reviewId)}`, {
      key: this.evaluatorKey,
    });
    return parseReview(raw as Record<string, any>); // eslint-disable-line @typescript-eslint/no-explicit-any
  }

  /** 承認レコードの一覧を取得する（承認用キーが必要）。 */
  async listReviews(filters: ReviewFilters = {}): Promise<ReviewList> {
    const raw = await this.request("GET", "/v1/reviews", { key: this.approverKey, params: filters });
    return parseReviewList(raw as Record<string, any>); // eslint-disable-line @typescript-eslint/no-explicit-any
  }

  /** 承認する（承認用キーが必要）。approver は承認者名（監査に残る）。 */
  async approve(reviewId: string, approver: string, comment?: string): Promise<Review> {
    return this.decide(reviewId, "approve", approver, comment);
  }

  /** 却下する（承認用キーが必要）。 */
  async reject(reviewId: string, approver: string, comment?: string): Promise<Review> {
    return this.decide(reviewId, "reject", approver, comment);
  }

  /** 自分が作った承認待ちを取り消す（審査用キー）。 */
  async cancel(reviewId: string): Promise<void> {
    await this.request("POST", `/v1/reviews/${encodeURIComponent(reviewId)}/cancel`, {
      key: this.evaluatorKey,
    });
  }

  private async decide(
    reviewId: string,
    action: "approve" | "reject",
    approver: string,
    comment?: string,
  ): Promise<Review> {
    const body: Record<string, unknown> = { approver };
    if (comment) body.comment = comment;
    const raw = await this.request("POST", `/v1/reviews/${encodeURIComponent(reviewId)}/${action}`, {
      body,
      key: this.approverKey,
    });
    return parseReview(raw as Record<string, any>); // eslint-disable-line @typescript-eslint/no-explicit-any
  }

  /** 1リクエストを送る。2xx のとき JSON を返す（本文なしは null）。 */
  private async request(
    method: string,
    path: string,
    opts: { body?: Record<string, unknown>; key?: string; params?: ReviewFilters } = {},
  ): Promise<unknown> {
    let url = this.baseUrl + path;
    if (opts.params) {
      const search = new URLSearchParams();
      for (const [k, v] of Object.entries(opts.params)) {
        if (v !== undefined) search.set(k, String(v));
      }
      const qs = search.toString();
      if (qs) url += `?${qs}`;
    }
    const headers: Record<string, string> = { Accept: "application/json", "User-Agent": USER_AGENT };
    let body: string | undefined;
    if (opts.body !== undefined) {
      body = JSON.stringify(opts.body);
      headers["Content-Type"] = "application/json; charset=utf-8";
    }
    if (opts.key) headers.Authorization = `Bearer ${opts.key}`;

    let resp: Response;
    try {
      resp = await this.fetchImpl(url, {
        method,
        headers,
        body,
        signal: AbortSignal.timeout(this.timeoutMs),
      });
    } catch (e) {
      // 接続拒否・DNS 失敗・タイムアウト（AbortError）。
      throw new TransportError(`kekkai server unreachable: ${e instanceof Error ? e.message : String(e)}`);
    }
    const text = await resp.text();
    if (!resp.ok) {
      const { code, message } = parseErrorBody(text, resp.status);
      const init = { code, status: resp.status };
      if (resp.status === 401 || resp.status === 403) throw new AuthError(message, init);
      if (resp.status === 429) throw new RateLimitError(message, init);
      throw new ApiError(message, init);
    }
    if (!text) return null;
    return JSON.parse(text);
  }
}

/** {"error": {"code": ..., "message": ...}} を取り出す。壊れていても文字列化して返す。 */
function parseErrorBody(text: string, status: number): { code?: string; message: string } {
  try {
    const payload = JSON.parse(text) as { error?: { code?: string; message?: string } };
    const err = payload.error ?? {};
    return { code: err.code, message: err.message ?? `HTTP ${status}` };
  } catch {
    return { message: text || `HTTP ${status}` };
  }
}

export { ApiError, AuthError, KekkaiError, RateLimitError, TransportError } from "./errors.js";
export type { Decision, Reason, Review, ReviewItem, ReviewList, Verdict } from "./models.js";
