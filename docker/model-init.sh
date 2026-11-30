#!/bin/sh
# 意味判定アドオンの初期化。Compose の model-init コンテナで一度だけ実行する。
#
#  1. 推論サーバーと本体で共有するAPIキーを、共有ボリュームに用意する（なければ生成する）
#  2. 判定モデルを models/ に用意する（なければダウンロードする）
#  3. 各モデルの SHA-256 を検証する（一致しなければ削除してダウンロードし直し、それでも一致しなければ異常終了する）
#
# このスクリプトは llama.cpp の公式イメージ（sh、curl、sha256sum を含む）で動かす。
set -eu

models="${KEKKAI_MODELS_DIR:-/models}"
run_dir="${KEKKAI_RUN_DIR:-/run/kekkai}"

# 推論サーバーのAPIキー。初回に生成し、以降はボリュームに残ったものを使う。
# （本体は初めて推論サーバーに接続するときに読むため、起動のたびに値が変わると一致しなくなる）
mkdir -p "$run_dir"
if [ ! -s "$run_dir/llm_api_key" ]; then
	(head -c 32 /dev/urandom | sha256sum | cut -d' ' -f1) > "$run_dir/llm_api_key.tmp"
	chmod 444 "$run_dir/llm_api_key.tmp"
	mv "$run_dir/llm_api_key.tmp" "$run_dir/llm_api_key"
	echo "model-init: 推論サーバーのAPIキーを生成しました"
fi

# fetch <ファイル名> <取得元> <SHA-256>
# ファイルがなければダウンロードしてから、SHA-256 を検証する。
# すでにあったファイルが一致しなければ（別のモデルに取り替えたときなど）、削除してダウンロードし直す。
# ダウンロードしたものまで一致しなければ、設定の誤りとして終了する（繰り返さない）。
fetch() {
	name="$1"
	url="$2"
	want="$3"
	path="$models/$name"
	if [ -z "$want" ]; then
		echo "model-init: $name の SHA-256 が設定されていません" >&2
		exit 1
	fi
	attempt=0
	while :; do
		if [ ! -f "$path" ]; then
			if [ -z "$url" ]; then
				echo "model-init: $name がなく、取得元も設定されていません" >&2
				exit 1
			fi
			echo "model-init: $name をダウンロードします"
			mkdir -p "$models"
			curl -fsSL --retry 3 --connect-timeout 20 --max-time 3600 -o "$path.part" "$url" || {
				rm -f "$path.part"
				exit 1
			}
			mv "$path.part" "$path"
		fi
		if [ "$(sha256sum "$path" | cut -d' ' -f1)" = "$want" ]; then
			chmod 644 "$path"
			echo "model-init: $name を確認しました"
			return
		fi
		echo "model-init: $name の SHA-256 が一致しません。ファイルを削除します" >&2
		rm -f "$path"
		attempt=$((attempt + 1))
		if [ "$attempt" -ge 2 ]; then
			echo "model-init: ダウンロードし直した $name の SHA-256 も一致しません。KEKKAI_MODEL_SHA256（取得元と対応する値）を確認してください" >&2
			exit 1
		fi
	done
}

fetch "${KEKKAI_MODEL_FILE:-qwen2.5-1.5b-instruct-q4_k_m.gguf}" "${KEKKAI_MODEL_URL:-}" "${KEKKAI_MODEL_SHA256:-}"

# 入力の安全性の判定モデルは任意。公式には GGUF が公開されていないため、
# 利用者が変換して用意したファイルの取得元と SHA-256 を指定する。
# 片方だけが設定されている場合は設定の誤りとして異常終了する。
if [ -n "${KEKKAI_GUARD_MODEL_URL:-}" ] || [ -n "${KEKKAI_GUARD_MODEL_SHA256:-}" ]; then
	fetch "${KEKKAI_GUARD_MODEL_FILE:-qwen3guard-gen-0.6b.gguf}" "${KEKKAI_GUARD_MODEL_URL:-}" "${KEKKAI_GUARD_MODEL_SHA256:-}"
fi

echo "model-init: 完了しました"
