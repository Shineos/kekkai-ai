// Kekkai-AI のエラー。呼び出し側は instanceof で種類を判別する。
// wire のエラー形式は {"error": {"code": "...", "message": "..."}}（docs/api.md）。

/** すべての SDK エラーの基底。 */
export class KekkaiError extends Error {
  /** サーバーの error.code（例: unauthorized、rate_limited）。 */
  code?: string;
  /** HTTP のステータスコード（接続できなかったときは undefined）。 */
  status?: number;

  constructor(message: string, opts: { code?: string; status?: number } = {}) {
    super(message);
    this.name = new.target.name;
    this.code = opts.code;
    this.status = opts.status;
  }
}

/** サーバーに到達できない（接続拒否・タイムアウト・DNS 失敗）。 */
export class TransportError extends KekkaiError {}

/** API キーが正しくない・権限が足りない（401/403）。 */
export class AuthError extends KekkaiError {}

/** レート制限（429）。 */
export class RateLimitError extends KekkaiError {}

/** その他の 4xx/5xx。 */
export class ApiError extends KekkaiError {}
