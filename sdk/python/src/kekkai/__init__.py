"""Kekkai-AI Python SDK。

pip install kekkai-ai で入る薄い同期クライアント。
判定を施行せず、判定だけを返すサーバー（Kekkai-AI）との
通信を標準ライブラリだけで行う。
"""

from .client import Kekkai
from .exceptions import ApiError, AuthError, KekkaiError, RateLimitError, TransportError
from .models import DECISIONS, Reason, Review, ReviewItem, Verdict

__version__ = "0.1.0"

__all__ = [
    "Kekkai",
    "KekkaiError",
    "TransportError",
    "AuthError",
    "RateLimitError",
    "ApiError",
    "Verdict",
    "ReviewItem",
    "Reason",
    "Review",
    "DECISIONS",
]
