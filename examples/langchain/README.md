# LangChain 統合例

Kekkai-AI の審査を LangChain の鎖（LCEL）に差し込む最小例です。
モデルはオフラインで動く `FakeListChatModel` を使うため、LLM の API キーは不要です。

## 準備

```bash
docker compose up -d --wait        # コア構成で Kekkai-AI を起動（モデルDLなし）
python3 -m venv .venv && source .venv/bin/activate
pip install -r requirements.txt
pip install -e ../../sdk/python    # kekkai-ai は PyPI 公開前のためリポジトリから入れる
export KEKKAI_EVALUATOR_KEY=ek_xxx
python main.py
```

## 動かすと何が起きるか

1. **pre_llm**: ユーザー入力の審査を LCEL の鎖の先頭に差し込みます（`kekkai_guard(kk, "pre_llm") | model`）。
2. **post_llm**: LLM が出した `tool_calls`（デモでは `send_email`）を実行前に審査します。
3. 判定はポリシー設定次第で ALLOW / BLOCK / HUMAN_REVIEW のいずれかになります。
   - BLOCK → `KekkaiBlocked` 例外で処理を止め、ルールIDを表示します。
   - HUMAN_REVIEW → `review_id` を表示し、**人が承認するまで待ちます**（既定 120 秒、
     `KEKKAI_APPROVAL_TIMEOUT_S` で変更）。承認は管理 UI `/admin/`、Slack の承認ボタン、
     または SDK の `approve()` で行えます。承認されれば処理を続行し、却下・取消・失効・
     タイムアウトは `KekkaiBlocked` で実行を止めます。

デモ中に別のターミナルから承認する例（SDK の場合）:

```python
from kekkai import Kekkai
Kekkai("http://localhost:8080", approver_key="ak_xxx").approve(
    "<review_id>", approver="taro", comment="ok"
)
```

curl の場合:

```bash
curl -s -X POST http://localhost:8080/v1/reviews/<review_id>/approve \
  -H "Authorization: Bearer $KEKKAI_APPROVER_KEY" \
  -H "Content-Type: application/json" \
  -d '{"approver": "taro"}'
```

## 注意

- Kekkai-AI は判定を返すだけです。実際に送信を止めるのはこの例の例外処理（=呼び出し側の責務）です。
- 入力をマイナンバー等に変えると、ポリシーの該当ルールの action に応じた挙動が見られます。
