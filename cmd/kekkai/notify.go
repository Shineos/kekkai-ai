package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/GuangxiZheng/kekkai-ai/internal/config"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine"
	"github.com/GuangxiZheng/kekkai-ai/internal/engine/semantic"
	"github.com/GuangxiZheng/kekkai-ai/internal/hitl"
	"github.com/GuangxiZheng/kekkai-ai/internal/httpx"
	"github.com/GuangxiZheng/kekkai-ai/internal/rules/jp_pii"
	"github.com/GuangxiZheng/kekkai-ai/internal/rules/tools"
)

// notifySampleNotice は、見本の通知の先頭に載せる文。実際の承認待ちではないことを、受け取った人に伝える。
const notifySampleNotice = "これは `kekkai notify preview` / `kekkai notify test` が作った見本です。実際の承認待ちではありません。"

// notifyTimeout は、見本の送信に待てる時間。
const notifyTimeout = 15 * time.Second

// slackSender は、Slackの Webhook に JSON を送る関数。テストでは模擬に置き換える。
// proxy は、導入者が環境変数 KEKKAI_SLACK_PROXY_URL で指定したプロキシ。nil なら直接接続する。
type slackSender func(ctx context.Context, webhook string, proxy *url.URL, body []byte) (int, error)

// notifyCommand は、Slack通知の文面の確認を実行する。
//
//	kekkai notify preview [--policy <パス>]  見本の通知の JSON を標準出力に出す。送信はしない
//	kekkai notify test   [--policy <パス>]   見本の通知を、ポリシーの Webhook に1通送る
//
// どちらもポリシーを読み込むので、文面（review.notify）の誤りはここで分かる。
// kind は "preview" か "test"。
func notifyCommand(kind string, args []string, getenv func(string) string, stdout io.Writer) int {
	return runNotify(kind, args, getenv, stdout, os.Stderr, hitl.SendSlack)
}

func runNotify(kind string, args []string, getenv func(string) string, stdout, stderr io.Writer, send slackSender) int {
	defaultPolicy := strings.TrimSpace(getenv(config.EnvPolicyPath))
	if defaultPolicy == "" {
		defaultPolicy = config.DefaultPolicyPath
	}
	fs := flag.NewFlagSet("kekkai notify "+kind, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	policyPath := fs.String("policy", defaultPolicy, "ポリシーファイルのパス")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		fmt.Fprintf(stderr, "使い方: kekkai notify %s [--policy <パス>]\n", kind)
		return 2
	}
	pol, warnings, err := config.LoadPolicy(*policyPath, previewRegistry(), getenv)
	if err != nil {
		fmt.Fprintf(stderr, "ポリシーを読めません: %v\n", err)
		return 1
	}
	for _, w := range warnings {
		fmt.Fprintln(stderr, "警告: "+w)
	}
	// Slackアプリの Signing Secret（KEKKAI_SLACK_SIGNING_KEY）を設定しているときは、見本にも承認ボタンを載せる。
	// 実際にボタンを押せるようにするには、Slackアプリ側に Request URL も登録する必要がある。
	buttons := strings.TrimSpace(getenv(config.EnvSlackSigningKey)) != ""
	body, err := hitl.SamplePayload(pol.Notify.Template, notifySampleNotice, time.Now(), buttons)
	if err != nil {
		fmt.Fprintf(stderr, "通知の文面を作れません: %v\n", err)
		return 1
	}

	if kind == "preview" {
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, body, "", "  "); err != nil {
			fmt.Fprintf(stderr, "通知の文面を作れません: %v\n", err)
			return 1
		}
		pretty.WriteByte('\n')
		stdout.Write(pretty.Bytes())
		if buttons {
			fmt.Fprintln(stderr, "承認ボタンを載せています。押下を受け付けるには、Slackアプリに Request URL を登録してください。")
		}
		fmt.Fprintln(stderr, "Slack の Block Kit Builder（Message payload モード）に貼り付けると、見た目を確認できます。")
		fmt.Fprintln(stderr, "実際に送って確かめるときは: kekkai notify test")
		return 0
	}

	if pol.Notify.Provider != "slack" || pol.Notify.WebhookURL == "" {
		fmt.Fprintln(stderr, "Slack通知の設定がないため、送信しませんでした。")
		fmt.Fprintln(stderr, "review.notify.provider を slack にし、webhook_url が参照する環境変数に Webhook URL を設定してください。")
		return 1
	}
	proxy, err := httpx.ParseProxy(getenv(config.EnvSlackProxyURL))
	if err != nil {
		// 値そのものは認証情報を含みうるため、種類だけを出す。
		fmt.Fprintf(stderr, "%s が不正です: %v\n", config.EnvSlackProxyURL, err)
		return 1
	}
	if proxy != nil {
		fmt.Fprintf(stderr, "プロキシを経由して送ります: %s\n", httpx.ProxyAddress(proxy))
	}
	ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
	defer cancel()
	status, err := send(ctx, pol.Notify.WebhookURL, proxy, body)
	if err != nil {
		// エラーの本文には Webhook URL が含まれることがあるため、種類だけを出す。
		reason := hitl.NotifyReason(status, err)
		fmt.Fprintf(stderr, "Slackに送れませんでした（種類: %s）。\n", reason)
		if hint := hitl.NotifyHint(reason); hint != "" {
			fmt.Fprintln(stderr, hint)
		}
		return 1
	}
	fmt.Fprintf(stdout, "Slackに見本の通知を1通送りました（HTTP %d）。チャンネルを確認してください。\n", status)
	return 0
}

// previewRegistry は、通知の文面の確認のためだけの登録簿。
// 内蔵のルールパックに加えて、何もしない判定アダプタを登録する。ポリシーが意味ルールを使っていても、
// 推論サーバーなしで読み込めるようにするため（このコマンドは意味判定を行わない）。
func previewRegistry() *engine.Registry {
	reg := engine.NewRegistry()
	reg.Add(jp_pii.Pack{})
	reg.Add(tools.Pack{})
	for _, role := range []string{semantic.RoleRuleJudge, semantic.RoleInputGuard} {
		reg.RegisterJudge(noopJudge{role: role})
	}
	return reg
}

// noopJudge は、意味判定を行わない判定アダプタ。呼ばれたらエラーにする。
type noopJudge struct{ role string }

func (j noopJudge) Role() string { return j.role }

func (noopJudge) Judge(context.Context, semantic.Input) (semantic.Output, error) {
	return semantic.Output{}, errors.New("このコマンドは意味判定を行いません")
}
