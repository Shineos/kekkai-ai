"""Kekkai-AI の薄い同期クライアント（標準ライブラリのみ）。

設計指針:
- 依存ゼロ。urllib だけで動く（インストール障壁を最小にする）。
- wire 名とメソッド引数名・フィールド名を一字一句一致させる（OpenAPI が契約）。
- 判定を施行しない。BLOCK でも送信を止めるのは呼び出し側。
"""

from __future__ import annotations

import json
import os
import urllib.error
import urllib.parse
import urllib.request
from typing import Any, Dict, List, Optional, Union

from .exceptions import ApiError, AuthError, RateLimitError, TransportError
from .models import Review, ReviewList, Verdict

__all__ = ["Kekkai"]

# 判定タイムアウト（KEKKAI_LLM_TIMEOUT_MS）より十分に長くする。
DEFAULT_TIMEOUT_S = 10.0
USER_AGENT = "kekkai-python/0.1.0"


class Kekkai:
    """Kekkai-AI サーバーへの同期クライアント。

    Keys: evaluator key は evaluate/get/cancel に、approver key は list/approve/reject に使う。
    キーが未指定のときは環境変数 KEKKAI_EVALUATOR_KEY / KEKKAI_APPROVER_KEY にフォールバックする。
    """

    def __init__(
        self,
        base_url: str,
        evaluator_key: Optional[str] = None,
        approver_key: Optional[str] = None,
        timeout_s: float = DEFAULT_TIMEOUT_S,
    ):
        self.base_url = base_url.rstrip("/")
        # 引数 > 環境変数。
        self.evaluator_key = evaluator_key or os.environ.get("KEKKAI_EVALUATOR_KEY")
        self.approver_key = approver_key or os.environ.get("KEKKAI_APPROVER_KEY")
        self.timeout_s = timeout_s

    def evaluate(
        self,
        phase: str,
        user_input: str = "",
        llm_output: Optional[Dict[str, Any]] = None,
        tool_calls: Optional[List[Dict[str, Any]]] = None,
        context: Optional[Dict[str, Any]] = None,
        request_id: Optional[str] = None,
        on_unreachable: str = "raise",
    ) -> Verdict:
        """審査を依頼し、判定（Verdict）を返す。施行はしない。

        Args:
            phase: "pre_llm"（LLM 呼び出し前）または "post_llm"（LLM 応答・ツール実行前）。
            user_input: ユーザー入力文。
            llm_output: {"text": ..., "tool_calls": [...]} 形式。phase="post_llm" で使う。
            tool_calls: 便宜用。llm_output を渡さず tool_calls だけ渡すと
                {"tool_calls": [...]} に組み立てる。
            context: {"channel": ..., "user": ...} 等の任意の文脈（マスク対象外）。
            request_id: 同じ内容の再送の同定用。省略時はサーバー側でハッシュから生成。
            on_unreachable: サーバーに到達できなかったときの動作。
                "raise"（既定: TransportError）または "block"
                （合成の BLOCK verdict を返す。degraded=True、rule ID は捏造しない）。
        """
        body: Dict[str, Any] = {"phase": phase}
        if user_input:
            body["user_input"] = user_input
        if llm_output is not None:
            body["llm_output"] = llm_output
        elif tool_calls is not None:
            body["llm_output"] = {"tool_calls": tool_calls}
        if context is not None:
            body["context"] = context
        if request_id is not None:
            body["request_id"] = request_id

        try:
            payload = self._request("POST", "/v1/evaluate", body, key=self.evaluator_key)
        except TransportError:
            if on_unreachable == "block":
                return Verdict.block_on_unreachable(
                    "kekkai server unreachable; on_unreachable='block'"
                )
            raise
        return Verdict.from_payload(payload)

    def _request(
        self,
        method: str,
        path: str,
        body: Optional[Dict[str, Any]] = None,
        key: Optional[str] = None,
        params: Optional[Dict[str, str]] = None,
    ) -> Optional[Dict[str, Any]]:
        """1リクエストを送る。2xx のとき JSON をデコードして返す。

        HTTPError → AuthError(401/403) / RateLimitError(429) / ApiError(その他)。
        接続系の失敗（接続拒否・タイムアウト・DNS）→ TransportError。
        """
        url = self.base_url + path
        if params:
            url += "?" + urllib.parse.urlencode(params)
        data = None
        headers = {"Accept": "application/json", "User-Agent": USER_AGENT}
        if body is not None:
            data = json.dumps(body, ensure_ascii=False).encode("utf-8")
            headers["Content-Type"] = "application/json; charset=utf-8"
        if key:
            headers["Authorization"] = f"Bearer {key}"

        req = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with urllib.request.urlopen(req, timeout=self.timeout_s) as resp:
                raw = resp.read()
        except urllib.error.HTTPError as e:
            # HTTPError は URLError のサブクラスなので先に捕まえる。
            code, message = _parse_error_body(e)
            if e.code in (401, 403):
                raise AuthError(message, code=code, status=e.code) from None
            if e.code == 429:
                raise RateLimitError(message, code=code, status=e.code) from None
            raise ApiError(message, code=code, status=e.code) from None
        except (urllib.error.URLError, TimeoutError, OSError) as e:
            raise TransportError(f"kekkai server unreachable: {e}") from None
        if not raw:
            return None
        return json.loads(raw.decode("utf-8"))

    def get_review(self, review_id: str) -> Review:
        """承認レコードを1件取得する（evaluator key または approver key）。"""
        payload = self._request("GET", f"/v1/reviews/{review_id}", key=self.evaluator_key)
        return Review.from_payload(payload)

    def list_reviews(self, **filters) -> ReviewList:
        """承認待ちの一覧を取得する（approver key が必要）。

        フィルタ: status / requester / tool / severity / created_after /
        created_before / id_prefix / include_items / limit / offset
        """
        return ReviewList.from_payload(self._request("GET", "/v1/reviews", key=self.approver_key, params=filters))

    def approve(self, review_id: str, approver: str, comment: Optional[str] = None) -> Review:
        """承認する（approver key が必要）。approver は承認者名（監査に残る）。"""
        body = {"approver": approver}
        if comment:
            body["comment"] = comment
        payload = self._request("POST", f"/v1/reviews/{review_id}/approve", body, key=self.approver_key)
        return Review.from_payload(payload)

    def reject(self, review_id: str, approver: str, comment: Optional[str] = None) -> Review:
        """却下する（approver key が必要）。"""
        body = {"approver": approver}
        if comment:
            body["comment"] = comment
        payload = self._request("POST", f"/v1/reviews/{review_id}/reject", body, key=self.approver_key)
        return Review.from_payload(payload)

    def cancel(self, review_id: str) -> None:
        """自分が作った承認待ちを取り消す（evaluator key）。"""
        self._request("POST", f"/v1/reviews/{review_id}/cancel", key=self.evaluator_key)


def _parse_error_body(e: urllib.error.HTTPError) -> tuple:
    """{"error": {"code": ..., "message": ...}} を取り出す。壊れていても文字列化して返す。"""
    try:
        payload = json.loads(e.read().decode("utf-8"))
        err = payload.get("error", {})
        return err.get("code"), err.get("message") or str(e)
    except Exception:
        return None, str(e)
