"""Kekkai-AI Python SDK の例外。

すべて KekkaiError を継承する。エラー本文は
{"error": {"code": ..., "message": ...}} 形式を想定している。
"""

from __future__ import annotations

from typing import Optional

__all__ = [
    "KekkaiError",
    "TransportError",
    "AuthError",
    "RateLimitError",
    "ApiError",
]


class KekkaiError(Exception):
    """このSDKが送出する例外の基底クラス。

    Attributes:
        code: サーバーが返したエラーコード（トランスポート層の失敗では None）。
        status: HTTP ステータスコード（トランスポート層の失敗では None）。
    """

    def __init__(self, message: str, *, code: Optional[str] = None, status: Optional[int] = None):
        super().__init__(message)
        self.code = code
        self.status = status


class TransportError(KekkaiError):
    """Kekkai サーバーに到達できなかった（接続拒否・タイムアウト・DNS失敗など）。"""


class AuthError(KekkaiError):
    """APIキーが正しくない・権限が足りない（HTTP 401/403）。"""


class RateLimitError(KekkaiError):
    """レート制限に達した（HTTP 429）。"""


class ApiError(KekkaiError):
    """サーバーが 4xx/5xx を返した（上記以外）。

    Attributes:
        status: HTTP ステータスコード。
        code: サーバーのエラーコード（例: invalid_request）。
    """
