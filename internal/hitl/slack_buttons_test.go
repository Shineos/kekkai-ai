package hitl

import (
	"testing"

	"github.com/GuangxiZheng/kekkai-ai/internal/engine/model"
)

// 承認ボタン。Signing Secret を設定したとき（buttons が真のとき）だけ、
// 承認レコードごとに「承認」「却下」のボタンを載せる。押下の識別子と承認IDは、
// ボタンの押下（/v1/slack/interactions）で確定に使う。
func TestSlackMessageButtons(t *testing.T) {
	v := testView("rev_btn")
	m := buildSlackMessage([]*View{v}, 0, model.NotifyTemplate{}, "", true)
	var actions []slackBlock
	for _, b := range m.Attachments[0].Blocks {
		if b.Type == "actions" {
			actions = append(actions, b)
		}
	}
	if len(actions) != 1 {
		t.Fatalf("actions ブロックの数が違います: %d", len(actions))
	}
	if len(actions[0].Elements) != 2 {
		t.Fatalf("ボタンの数が違います: %d", len(actions[0].Elements))
	}
	approve, ok := actions[0].Elements[0].(slackButton)
	if !ok {
		t.Fatalf("1つ目の要素がボタンではありません: %+v", actions[0].Elements[0])
	}
	reject, ok := actions[0].Elements[1].(slackButton)
	if !ok {
		t.Fatalf("2つ目の要素がボタンではありません: %+v", actions[0].Elements[1])
	}
	if approve.ActionID != buttonApprove || approve.Value != "rev_btn" || approve.Style != "primary" ||
		approve.Text.Type != "plain_text" || approve.Text.Text != "承認" {
		t.Errorf("承認ボタンが違います: %+v", approve)
	}
	if reject.ActionID != buttonReject || reject.Value != "rev_btn" || reject.Style != "danger" ||
		reject.Text.Text != "却下" {
		t.Errorf("却下ボタンが違います: %+v", reject)
	}

	// ボタンを載せない設定では、actions ブロックは載らない。
	m2 := buildSlackMessage([]*View{v}, 0, model.NotifyTemplate{}, "", false)
	for _, b := range m2.Attachments[0].Blocks {
		if b.Type == "actions" {
			t.Errorf("ボタンの設定がないのに actions ブロックがあります: %+v", b)
		}
	}

	// ボタンを載せるときは、ブロック数の上限（50）に収まる件数までに抑える。
	// 見出し＋（承認レコード5件 × 承認ID・項目・本文・ボタン・区切り線）＋注意書き＋提供元 ＜ 50。
	var views []*View
	for _, id := range []string{"rev_1", "rev_2", "rev_3", "rev_4", "rev_5", "rev_6"} {
		views = append(views, testView(id))
	}
	// testView は1通あたりの上限の外で使うため、ここでは buildSlackMessage に直接渡す。
	m3 := buildSlackMessage(views, 0, model.NotifyTemplate{}, "", true)
	if n := len(m3.Attachments[0].Blocks); n >= 50 {
		t.Errorf("ブロック数が Slack の上限を超えています: %d", n)
	}
	if n := countActions(m3); n != 6 {
		t.Errorf("actions ブロックの数が違います: %d", n)
	}
}

func countActions(m slackMessage) int {
	n := 0
	for _, b := range m.Attachments[0].Blocks {
		if b.Type == "actions" {
			n++
		}
	}
	return n
}
