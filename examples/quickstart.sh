#!/usr/bin/env bash
# Kekkai-AI の 3 分デモ。Docker・curl・openssl だけで動く。
#
# 使い方:
#   ./examples/quickstart.sh                 # ghcr.io/shineos/kekkai-ai:v0.3.0
#   PORT=8081 ./examples/quickstart.sh       # 8080 が使用中のとき
#   IMAGE=kekkai-ai:local ./examples/quickstart.sh
#   KEEP=1 ./examples/quickstart.sh          # 確認用にコンテナを残す
#
# 表示する判定:
#   1. 社内宛てのメール   -> ALLOW
#   2. 社外宛てのメール   -> HUMAN_REVIEW（承認 API で承認するところまで）
#   3. マイナンバーの入力 -> BLOCK
set -euo pipefail

PORT="${PORT:-8080}"
VERSION="${VERSION:-v0.3.0}"
IMAGE="${IMAGE:-ghcr.io/shineos/kekkai-ai:${VERSION}}"
BASE="http://127.0.0.1:${PORT}"
NAME="kekkai-quickstart"

for tool in docker curl openssl; do
  command -v "$tool" > /dev/null 2>&1 || {
    echo "必要なコマンドがありません: $tool" >&2
    exit 1
  }
done

if docker ps -a --format '{{.Names}}' | grep -qx "$NAME"; then
  echo "前回の $NAME を削除します"
  docker rm -f "$NAME" > /dev/null
fi

# キーは必ずコンテナの外で作る（イメージに openssl は入っていない）。
evaluator=$(openssl rand -hex 32)
approver=$(openssl rand -hex 32)

echo "1/5 起動します: $IMAGE"
if ! docker run -d --rm --name "$NAME" \
  -p "127.0.0.1:${PORT}:8080" \
  -e KEKKAI_EVALUATOR_KEYS="$evaluator" \
  -e KEKKAI_APPROVER_KEYS="$approver" \
  "$IMAGE" > /dev/null; then
  echo "起動できませんでした。ポート ${PORT} が使用中の場合は PORT=8081 を指定してください。" >&2
  exit 1
fi

cleanup() {
  if [ "${KEEP:-0}" = "1" ]; then
    echo "KEEP=1 のため $NAME を残します（停止は docker rm -f $NAME）"
  else
    docker rm -f "$NAME" > /dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

fail() {
  echo "失敗: $1" >&2
  docker logs "$NAME" >&2 || true
  exit 1
}

echo "2/5 起動を待ちます: $BASE/readyz"
for attempt in $(seq 1 60); do
  if curl -fsS --max-time 1 "$BASE/readyz" > /dev/null 2>&1; then
    break
  fi
  [ "$attempt" -lt 60 ] || fail "起動を確認できませんでした"
  sleep 1
done

evaluate() {
  curl -fsS -X POST "$BASE/v1/evaluate" \
    -H "Authorization: Bearer $evaluator" \
    -H "Content-Type: application/json" \
    -d "$1"
}

decision_of() {
  printf '%s' "$1" | grep -o '"decision":"[A-Z_]*"' | head -n 1 | cut -d'"' -f4
}

check() {
  local label="$1" want="$2" response="$3" got
  got=$(decision_of "$response")
  if [ "$got" != "$want" ]; then
    printf '  %s: 期待 %s / 実際 %s\n' "$label" "$want" "$got" >&2
    fail "$label の判定が期待と違います"
  fi
  printf '  %s: %s\n' "$label" "$got"
}

echo "3/5 社内宛てのメール（ALLOW の想定）"
check "社内宛て" ALLOW "$(evaluate '{
  "phase": "post_llm",
  "user_input": "社内の総務に連絡して",
  "llm_output": {
    "tool_calls": [
      {"name": "send_email", "args": {"to": "demo@example.co.jp", "subject": "社内テスト"}}
    ]
  }
}')"

echo "4/5 社外宛てのメール（HUMAN_REVIEW の想定。承認 API で承認します）"
external=$(evaluate '{
  "phase": "post_llm",
  "user_input": "社外の取引先に送って",
  "llm_output": {
    "tool_calls": [
      {"name": "send_email", "args": {"to": "demo@external.example", "subject": "社外テスト"}}
    ]
  }
}')
check "社外宛て" HUMAN_REVIEW "$external"

review_id=$(printf '%s' "$external" | grep -o '"review_id":"[^"]*"' | head -n 1 | cut -d'"' -f4)
[ -n "$review_id" ] || fail "review_id を取得できませんでした"

status=$(curl -fsS -X POST "$BASE/v1/reviews/$review_id/approve" \
  -H "Authorization: Bearer $approver" \
  -H "Content-Type: application/json" \
  -d '{"approver": "quickstart"}' |
  grep -o '"status":"[a-z_]*"' | head -n 1 | cut -d'"' -f4)
printf '  承認: review_id=%s status=%s\n' "$review_id" "${status:-unknown}"
[ "${status:-}" = "approved" ] || fail "承認できませんでした（status=${status:-none}）"

echo "5/5 マイナンバーの入力（BLOCK の想定）"
check "マイナンバー" BLOCK "$(evaluate '{
  "phase": "pre_llm",
  "user_input": "マイナンバーは 123456789018 です。登録しておいて"
}')"

echo
echo "完了: ALLOW / HUMAN_REVIEW（承認済み）/ BLOCK の 3 判定を確認しました。"
echo "管理画面: $BASE/admin/ （承認用キーでサインイン）"
