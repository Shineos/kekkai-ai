package hitl

import (
	"testing"
	"time"

	"github.com/GuangxiZheng/kekkai-ai/internal/engine/model"
)

// 通知に時刻を書くときのタイムゾーンはポリシーで変えられる。指定がなければ日本時間。
// 略称のないタイムゾーンでは、協定世界時からの差を書く。
func TestSlackMessageTimezone(t *testing.T) {
	v := testView("rev_tz")
	for _, c := range []struct{ zone, want string }{
		{"", "2026-11-26 21:00 JST"},
		{"UTC", "2026-11-26 12:00 UTC"},
		{"America/New_York", "2026-11-26 07:00 EST"},
		{"Asia/Kolkata", "2026-11-26 17:30 IST"},
		{"Etc/GMT+9", "2026-11-26 03:00 -09:00"},
	} {
		tmpl := model.NotifyTemplate{}
		if c.zone != "" {
			loc, err := time.LoadLocation(c.zone)
			if err != nil {
				t.Fatal(err)
			}
			tmpl.Timezone = loc
		}
		m := buildSlackMessage([]*View{v}, 0, tmpl, "", false)
		field := m.Attachments[0].Blocks[2].Fields[3].Text
		if field != "*期限*\n"+c.want {
			t.Errorf("%q: 期限の表示が違います: %q（期待 %q）", c.zone, field, c.want)
		}
	}
	// 時刻がないときは「—」。
	if got := timeText(time.Time{}, time.UTC); got != "—" {
		t.Errorf("時刻がないときの表示が違います: %q", got)
	}
	if loc := locationOf(model.NotifyTemplate{}); loc.String() != "JST" {
		t.Errorf("既定のタイムゾーンが違います: %v", loc)
	}
}
