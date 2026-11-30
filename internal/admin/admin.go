// Package admin は、Kekkai-AI の軽量Web管理画面を配信する。
//
// 画面そのもの（HTML/CSS/JS）は認証なしで配信する（ログイン画面を表示するため）。データは
// すべて既存の API（/v1/*）が APIキーで守る。画面は同一オリジンの API を Authorization ヘッダー
// つきで呼ぶため、CSRF クラスの攻撃は成立しない。APIキーはブラウザの sessionStorage に置き、
// タブを閉じれば消える。
//
// デザインは、Shineos の社内デザインテンプレート（モノクロ基調）に従う:
// primary は黒、彩色はステータスのみ、ヘッダー 64px / サイドバー 240px / フッター 48px、
// フッター右に © 2026 Shineos Inc.（新規タブ）。
package admin

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed static
var static embed.FS

// Handler は、/admin/ 配下の静的ファイルを配るハンドラー。パスの接頭辞 /admin は外して渡すこと。
func Handler() http.Handler {
	sub, err := fs.Sub(static, "static")
	if err != nil {
		panic(err) // embed の失敗はプログラムの誤り
	}
	fileServer := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 管理画面は単一バイナリで配布するため、静的な内容はキャッシュしない（更新が即反映されるように）。
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'")
		if strings.HasSuffix(r.URL.Path, "/") {
			// index.html を直接返す（FileServer はディレクトリ一覧を出すため）。
			raw, err := fs.ReadFile(sub, "index.html")
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(raw)
			return
		}
		fileServer.ServeHTTP(w, r)
	})
}
