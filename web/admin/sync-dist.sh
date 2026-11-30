#!/bin/sh
# ビルド成果物（web/admin/dist）を、go:embed で同梱する internal/admin/static に反映する。
# 使い方: cd web/admin && npm install && npm run build && sh sync-dist.sh
# Go の go:embed は親ディレクトリを参照できないため、dist の中身を static に置く。
set -e
cd "$(dirname "$0")"
# リポジトリのルート（web/admin の2つ上）。相対パスの書き間違いで別の場所を作らないように、
# 絶対パスにしてから確かめる。
ROOT=$(cd ../.. && pwd)
TARGET="$ROOT/internal/admin/static"

if [ ! -f dist/index.html ]; then
	echo "dist/index.html がありません。先に npm run build を実行してください" >&2
	exit 1
fi
# React のビルド成果物か確かめる（vite は assets/ にハッシュ付きのファイルを出す）。
if [ ! -d dist/assets ]; then
	echo "dist/assets がありません。npm run build の成果物が正しいか確認してください" >&2
	exit 1
fi

rm -rf "$TARGET"
mkdir -p "$TARGET"
cp -R dist/. "$TARGET/"
echo "反映しました: $TARGET"
ls -R "$TARGET" | head -10
