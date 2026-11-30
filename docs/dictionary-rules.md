# 辞書ルール（rules.dictionary）

キーワード（部分一致）と正規表現で文章を検査する、**決定的な検査**です。判定モデルの追加学習や確信度の調整に頼らず、ポリシーに語を書き足すだけで BLOCK・ALLOW・承認待ち（HUMAN_REVIEW）を増やせます。意味判定（アドオンの推論）を使わないため、判定は常に同じになり、該当時のレイテンシもサブミリ秒です。

設定の置き場所は `guard_policy.yaml` の `rules.dictionary` です。書式の正式な仕様は [ポリシー設定](policy-configuration.md) の第13節、追加や変更の手順は同じ文書の「ルールの追加手順」にあります。この文書は導入者向けの要約と運用の勘所です。

## 基本の形

```yaml
rules:
  dictionary:
    # tool_calls や pii と同じく、ブロックを書いたら有効（enabled: false で無効化）。
    rules:
      - id: confidential_word        # ルールID。検出結果では dictionary.<id> になる
        terms: ["極秘", "機密情報"]   # 部分一致。大文字小文字を無視する（NFKC 正規化して比較）
        patterns: ["社外秘[0-9]{3}"]  # 正規表現（Go の regexp = RE2。線形時間で解析時間が爆発しない）
        action: review                # allow / log / review / block
        reason: "機密指定の語が含まれています。"   # 該当したときの検出内容（理由文）
        phase: [pre_llm, post_llm]    # 省略時は両方
        scope: [user_input]           # 省略時は phase に応じて user_input か llm_output.text
```

- **terms と patterns はどちらか一方でもよく、両方書いてもよい**（どちらかが一致したら該当）。
- terms は最大200語、patterns は最大50件、ルールは最大64件。語は200文字以内、正規表現は500文字以内。
- 正規表現は大文字小文字を**区別**します（無視したいときは `(?i)` を付けてください）。terms は区別しません。
- 対象は文章だけです（`user_input` と `llm_output.text`）。ツール呼び出しの引数（`tool_call.args`）は①構造検査と②パターン検出の対象です。

## アクションの選び方

| アクション | 動作 | 用途 |
| --- | --- | --- |
| `log` | 判定を変えずに記録だけ（`observed` に載る） | 追加直後の観察。benign の文章が承認待ちに溜まらない |
| `review` | 承認待ちにする | 人の確認が必要な語 |
| `block` | 遮断する | 誤一致の業務影響が小さいと確認できた語 |
| `allow` | ルールを無効にする | 一時的に使わないとき |

ルールの追加や昇格は、[ポリシー設定](policy-configuration.md) の「ルールの追加手順」にある3段階（`log` で観察 → `review` → `block`）に従ってください。実害を確認できたものだけ厳しくすることで、承認待ちの増加を防ぎます。

## 検出結果の扱い

該当した語（または正規表現）は、レスポンスの `items[].evidence` に載ります。

```json
{"field": "user_input", "rule": "dictionary.confidential_word", "term": "極秘"}
```

- `term` には一致した語（ポリシーに書かれたもの）、`patterns` に一致したときは `pattern` に正規表現の源文が入ります。**審査対象の原文は記録しません。**
- `action: log` のときは `evidence` ではなく `observed` に記録され、判定は変わりません。
- 理由文は、ポリシーの `reason` にアクションに応じた文を繋いだものが `reasons` に載ります。

## 意味判定との併用と限界

辞書ルールは「書いた語・型に一致するか」だけを見るため、言い換えられた表現は拾えません。曖昧な表現の判定は③意味判定（[ポリシー設定](policy-configuration.md) 第7節）の担当で、両者は併用できます。役割の目安:

- **辞書ルール**: 社内で語を列挙できるもの（プロジェクト名、製品コード、禁句、社外秘のファイル命名規則など）。確実に、即時に、モデルに依存せず止めたいもの。
- **意味判定**: 語で書きにくい意図や文脈の判定（脱獄の指示、補償の約束など）。判定モデルの精度の目安は [デプロイと運用](deployment.md) の「判定モデルの選び方」を参照してください。

辞書の語は社内の実データで増やしていき、判定の精度が確かめられているものだけを `block` にしてください。

## 変更の手順

1. `guard_policy.yaml` の `rules.dictionary` にルールを追記（または変更）する。
2. Kekkai-AI を再起動する（Compose では `docker compose restart kekkai`。`up -d` はポリシーファイルの再読込をしません）。
3. `policy_version` が変わったことを管理画面または監査ログで確認する。
