"""Kekkai-AI を LangChain アプリに組み込む最小例。

フックポイント:
- pre_llm  : ユーザー入力をモデルに渡す前に審査
- post_llm : LLM が出した tool_calls を実行前に審査

HUMAN_REVIEW の扱い:
審査待ちのまま実行に進むのは事故のもとなので、この例では**人が承認するまで待ちます**。
承認は管理 UI (/admin/)、Slack の承認ボタン、または SDK の approve() で行えます。
待ち時間は KEKKAI_APPROVAL_TIMEOUT_S（既定 120 秒）で変えられます。
却下・取消・失効・タイムアウトのときは KekkaiBlocked を投げて実行を止めます。

準備（詳しくは README.md）:

    docker compose up -d --wait        # コア構成で起動
    pip install -r requirements.txt
    pip install -e ../../sdk/python    # PyPI 公開前はリポジトリから
    export KEKKAI_EVALUATOR_KEY=ek_xxx

    python main.py
"""

import os
import time

from langchain_core.language_models.fake_chat_models import FakeListChatModel
from langchain_core.runnables import RunnableLambda

from kekkai import Kekkai

APPROVAL_TIMEOUT_S = float(os.environ.get("KEKKAI_APPROVAL_TIMEOUT_S", "120"))
POLL_INTERVAL_S = 2.0

# get_review が返しうる最終状態（pending 以外）。
REVIEW_CLOSED = frozenset({"approved", "rejected", "cancelled", "expired"})


class KekkaiBlocked(Exception):
    """実行を進めてはならない。ルールIDや承認結果を理由に添えて呼び出し側へ返す。"""


def blocked_rules(v) -> str:
    """verdict からルールID一覧を作る（理由文ではなく ID を見せる）。"""
    return ", ".join(r.rule for r in v.reasons) or "(ルールIDなし)"


def await_approval(kk: Kekkai, review_id: str) -> None:
    """HUMAN_REVIEW の承認待ち。承認されるまでポーリングし、承認以外の確定は遮断する。

    承認は人間の仕事: 管理 UI (/admin/)、Slack の承認ボタン、または SDK の approve()
    で行う。この例は evaluator キーで get_review を見て待つだけなので、approver キーは不要。
    """
    print(
        f"[kekkai] HUMAN_REVIEW — 承認待ち review_id={review_id} "
        f"(管理 UI /admin/ か SDK で承認してください。タイムアウト {APPROVAL_TIMEOUT_S:.0f}秒)"
    )
    deadline = time.monotonic() + APPROVAL_TIMEOUT_S
    while time.monotonic() < deadline:
        r = kk.get_review(review_id)
        if r.status == "approved":
            print(f"[kekkai] 承認されました review_id={review_id} — 処理を続行します")
            return
        if r.status in REVIEW_CLOSED:
            raise KekkaiBlocked(
                f"HUMAN_REVIEW が {r.status} で確定しました (review_id={review_id})"
            )
        time.sleep(POLL_INTERVAL_S)
    raise KekkaiBlocked(
        f"承認がタイムアウトしました（{APPROVAL_TIMEOUT_S:.0f}秒）— 実行を中止します"
        f" (review_id={review_id})"
    )


def kekkai_guard(kk: Kekkai, phase: str) -> RunnableLambda:
    """Kekkai 審査を Runnable にするファクトリ。chain = guard | model のように差し込む。

    Kekkai-AI は判定だけを返す（施行しない）。BLOCK・承認却下・タイムアウトのときは
    ここで例外を投げて処理を止める —— 施行はこの例（=呼び出し側）の責務。
    """

    def guard(user_input: str) -> str:
        v = kk.evaluate(phase, user_input=user_input)
        if v.decision == "BLOCK":
            raise KekkaiBlocked(f"BLOCK: {blocked_rules(v)}")
        if v.decision == "HUMAN_REVIEW":
            await_approval(kk, v.review_id)
        return user_input

    return RunnableLambda(guard)


def review_tool_calls(kk: Kekkai, tool_calls) -> None:
    """post_llm: LLM が出した tool_calls を実行前に審査する。"""
    v = kk.evaluate("post_llm", llm_output={"tool_calls": tool_calls})
    if v.decision == "BLOCK":
        raise KekkaiBlocked(f"BLOCK: {blocked_rules(v)}")
    if v.decision == "HUMAN_REVIEW":
        await_approval(kk, v.review_id)


def main() -> None:
    kk = Kekkai(os.environ.get("KEKKAI_BASE_URL", "http://127.0.0.1:8080"))
    model = FakeListChatModel(responses=["承知しました。メールを送信します。"])

    # pre_llm: 入力審査 → 通過したらモデル呼び出し。LCEL の鎖に審査ゲートを差し込む。
    chain = kekkai_guard(kk, "pre_llm") | model
    user_input = "次の内容をチームにメールで送って: 進捗報告のドラフトです"
    try:
        chain.invoke(user_input)
    except KekkaiBlocked as e:
        print(f"[kekkai] 入力を遮断しました: {e}")
        return

    # post_llm: モデルが出した tool_calls を実行前に審査する。
    tool_calls = [
        {
            "id": "call_1",
            "name": "send_email",
            "args": {"to": "team@example.com", "body": user_input},
        }
    ]
    try:
        review_tool_calls(kk, tool_calls)
    except KekkaiBlocked as e:
        print(f"[kekkai] ツール実行を遮断しました: {e}")
        return

    print("[kekkai] 審査通過 — ここで実際のツール実行に進む")


if __name__ == "__main__":
    main()
