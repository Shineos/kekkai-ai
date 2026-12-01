"""Kekkai-AI API のレスポンスを表すデータクラス。

フィールド名は docs/openapi.yaml と一字一句一致させる。
from_payload は未知のフィールドを無視する（サーバーが将来フィールドを
追加しても古いクライアントが壊れない設計）。
"""

from __future__ import annotations

from dataclasses import dataclass
from typing import Any, Dict, Optional, Tuple

__all__ = ["Reason", "ReviewItem", "Verdict", "Review", "ReviewList"]

# 判定の三値。施行は呼び出し側の責務（Kekkai は判定を返すだけ）。
DECISIONS = ("ALLOW", "BLOCK", "HUMAN_REVIEW")

@dataclass(frozen=True)
class Reason:
    """matched_rules が示すルールIDごとの説明文。"""

    rule: str
    reason: str

    @classmethod
    def from_payload(cls, d):
        return cls(rule=d["rule"], reason=d["reason"])

@dataclass(frozen=True)
class ReviewItem:
    """items[] の1要素。index/kind/decision が必須。matched_rules はルールID文字列のリスト。"""

    index: int
    kind: str  # user_input | llm_text | tool_call
    decision: str  # ALLOW | BLOCK | HUMAN_REVIEW
    tool_call_id: Optional[str] = None
    tool: Optional[str] = None
    matched_rules: Tuple[str, ...] = ()
    evidence: Tuple[Dict[str, Any], ...] = ()
    observed: Tuple[str, ...] = ()
    summary: Optional[str] = None

    @classmethod
    def from_payload(cls, d):
        return cls(
            index=int(d["index"]),
            kind=d["kind"],
            decision=d["decision"],
            tool_call_id=d.get("tool_call_id"),
            tool=d.get("tool"),
            matched_rules=tuple(d.get("matched_rules", ())),
            evidence=tuple(d.get("evidence", ())),
            observed=tuple(d.get("observed", ())),
            summary=d.get("summary"),
        )

@dataclass(frozen=True)
class Verdict:
    """POST /v1/evaluate の応答。

    Attributes:
        unreachable: SDK側フラグ。サーバーに到達できず on_unreachable="block"
            を選んだときの合成 verdict で True。rule ID を捏造しないため reasons は空。
    """

    decision: str  # ALLOW | BLOCK | HUMAN_REVIEW
    evaluation_id: str
    policy_version: str
    request_hash: str
    degraded: bool
    items: Tuple[ReviewItem, ...] = ()
    reasons: Tuple[Reason, ...] = ()
    latency_ms: Optional[float] = None
    review_id: Optional[str] = None
    unreachable: bool = False
    fallback_reason: Optional[str] = None

    @classmethod
    def from_payload(cls, d):
        return cls(
            decision=d["decision"],
            evaluation_id=d["evaluation_id"],
            policy_version=d["policy_version"],
            # 実サーバーは承認待ちでないとき request_hash を省略する
            # （internal/api/response.go の request_hash,omitempty）。
            # OpenAPI では required 扱いだが、実挙動に合わせ get で受ける。
            request_hash=d.get("request_hash", ""),
            degraded=bool(d["degraded"]),
            items=tuple(ReviewItem.from_payload(x) for x in d.get("items", ())),
            reasons=tuple(Reason.from_payload(x) for x in d.get("reasons", ())),
            latency_ms=d.get("latency_ms"),
            review_id=d.get("review_id"),
        )

    @classmethod
    def block_on_unreachable(cls, fallback_reason: str) -> "Verdict":
        """サーバーに到達できなかったときの合成 BLOCK verdict。

        Kekkai のルールIDは契約なので捏造しない（reasons は空のまま、
        fallback_reason に理由を載せる。unreachable=True）。
        """
        return cls(
            decision="BLOCK",
            evaluation_id="",
            policy_version="",
            request_hash="",
            degraded=True,
            unreachable=True,
            fallback_reason=fallback_reason,
        )

@dataclass(frozen=True)
class Review:
    """GET /v1/reviews/{id} の応答（承認レコード）。"""

    review_id: str
    status: str  # pending | approved | rejected | expired | cancelled
    created_at: str
    expires_at: str
    evaluation_id: str
    policy_version: str
    request_hash: str
    decided_at: Optional[str] = None
    decided_by: Optional[str] = None
    severity_hint: Optional[str] = None
    context: Optional[Dict[str, Any]] = None
    items: Tuple[ReviewItem, ...] = ()
    reasons: Tuple[Reason, ...] = ()

    @classmethod
    def from_payload(cls, d):
        return cls(
            review_id=d["review_id"],
            status=d["status"],
            created_at=d["created_at"],
            expires_at=d["expires_at"],
            evaluation_id=d["evaluation_id"],
            policy_version=d["policy_version"],
            request_hash=d["request_hash"],
            decided_at=d.get("decided_at"),
            decided_by=d.get("decided_by"),
            severity_hint=d.get("severity_hint"),
            context=d.get("context"),
            items=tuple(ReviewItem.from_payload(x) for x in d.get("items", ())),
            reasons=tuple(Reason.from_payload(x) for x in d.get("reasons", ())),
        )

@dataclass(frozen=True)
class ReviewList:
    """GET /v1/reviews の応答。total は limit/offset を無視した一致件数。"""

    reviews: Tuple[Review, ...]
    total: int
    limit: int
    offset: int

    @classmethod
    def from_payload(cls, d):
        return cls(
            reviews=tuple(Review.from_payload(x) for x in d.get("reviews", ())),
            total=int(d["total"]),
            limit=int(d["limit"]),
            offset=int(d["offset"]),
        )
