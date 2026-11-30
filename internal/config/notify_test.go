package config

import (
	"strings"
	"testing"
	"time"
)

// 通知に時刻を書くときのタイムゾーン（review.notify.timezone）。既定は日本時間。
// タイムゾーンのデータベースをバイナリに埋め込んでいるため、実行イメージに tzdata がなくても読める。
// 誤った名前は起動前にエラーにする。
func TestNotifyTimezone(t *testing.T) {
	base := valid + "review:\n  notify:\n    timezone: "
	for _, c := range []struct{ name, want string }{
		{"UTC", "UTC"},
		{"America/New_York", "America/New_York"},
		{"Europe/London", "Europe/London"},
		{"Asia/Kolkata", "Asia/Kolkata"},
		{"Etc/GMT+9", "Etc/GMT+9"},
	} {
		pol, warnings, err := load(t, base+c.name+"\n", registry(false), noEnv)
		if err != nil || len(warnings) != 0 {
			t.Fatalf("%s: %v %v", c.name, err, warnings)
		}
		loc := pol.Notify.Template.Timezone
		if loc == nil || loc.String() != c.want {
			t.Errorf("%s: タイムゾーンが違います: %v", c.name, loc)
			continue
		}
		// 冬と夏で協定世界時からの差が変わる地域では、夏時間も計算できる。
		winter := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC).In(loc)
		summer := time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC).In(loc)
		_, w := winter.Zone()
		_, s := summer.Zone()
		switch c.want {
		case "America/New_York":
			if w != -5*3600 || s != -4*3600 {
				t.Errorf("%s: 冬 %d 秒、夏 %d 秒", c.want, w, s)
			}
		case "Europe/London":
			if w != 0 || s != 3600 {
				t.Errorf("%s: 冬 %d 秒、夏 %d 秒", c.want, w, s)
			}
		case "Asia/Kolkata":
			if w != 5*3600+1800 || s != 5*3600+1800 {
				t.Errorf("%s: 冬 %d 秒、夏 %d 秒", c.want, w, s)
			}
		}
	}
	// 指定がなければ日本時間。
	pol, _, err := load(t, valid, registry(false), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if loc := pol.Notify.Template.Timezone; loc == nil || loc.String() != "Asia/Tokyo" {
		t.Errorf("既定のタイムゾーンが違います: %v", loc)
	}
	// 誤った名前。
	for name := range map[string]bool{"Mars/Olympus": true, "9": true, `"日本"`: true, "Etc/Bad_Zone": true} {
		wantError(t, base+name+"\n", registry(false), "review.notify.timezone")
	}
}

// 提供元の名前とリンク（review.notify.brand、brand_url）。既定は Shineos Inc. とそのサイト。
// リンクは Slack のメッセージの中で張られるもので、Kekkai-AI 自身はリクエストを送らないため、
// 検証は書式だけ（https、ホストあり、空白や縦線・山括弧なし）。
func TestNotifyBrand(t *testing.T) {
	slack := valid + "review:\n  notify:\n    provider: slack\n    webhook_url: \"${SLACK_WEBHOOK_URL}\"\n"
	env := func(string) string { return testWebhook }
	pol, _, err := load(t, slack+`    brand: "Acme LLC"
    brand_url: "https://acme.example.com/about"
`, registry(false), env)
	if err != nil {
		t.Fatal(err)
	}
	if pol.Notify.Template.Brand != "Acme LLC" || pol.Notify.Template.BrandURL != "https://acme.example.com/about" {
		t.Errorf("提供元の設定が違います: %+v", pol.Notify.Template)
	}
	// 未指定のときは零値のまま（文面の組み立て側 hitl が既定値を当てる）。
	pol, _, err = load(t, slack, registry(false), env)
	if err != nil {
		t.Fatal(err)
	}
	if pol.Notify.Template.Brand != "" || pol.Notify.Template.BrandURL != "" {
		t.Errorf("未指定のときに値が入っています: %+v", pol.Notify.Template)
	}
	for _, c := range []struct{ name, raw string }{
		{"http", "http://acme.example.com"},
		{"no host", "https://"},
		{"縦線", "https://acme.example.com/a|b"},
		{"山括弧", "https://acme.example.com/<x>"},
		{"空白", "https://acme.example.com/a b"},
		{"not a url", "acme.example.com"},
		{"too long", "https://acme.example.com/" + strings.Repeat("a", 500)},
	} {
		wantError(t, slack+"    brand_url: \""+c.raw+"\"\n", registry(false), "review.notify.brand_url")
	}
}

// 照会に使う Kekkai-AI のベースURL（review.notify.api_url）。内部ネットワークの http も許す。
func TestNotifyAPIURL(t *testing.T) {
	slack := valid + "review:\n  notify:\n    provider: slack\n    webhook_url: \"${SLACK_WEBHOOK_URL}\"\n"
	env := func(string) string { return testWebhook }
	for name, raw := range map[string]string{
		"https":   "https://kekkai.example.com",
		"http 内部": "http://kekkai.internal:8080",
		"パスつき":    "https://example.com/kekkai/",
	} {
		pol, _, err := load(t, slack+"    api_url: \""+raw+"\"\n", registry(false), env)
		if err != nil {
			t.Errorf("%s: 受け入れられませんでした: %v", name, err)
		} else if got := pol.Notify.Template.APIURL; got != strings.TrimRight(raw, "/") {
			t.Errorf("%s: 値が違います: %q", name, got)
		}
	}
	for _, c := range []struct{ name, raw string }{
		{"ftp", "ftp://kekkai.example.com"},
		{"no host", "http://"},
		{"縦線", "http://kekkai.internal:8080/a|b"},
		{"空白", "http://kekkai.internal:8080/a b"},
	} {
		wantError(t, slack+"    api_url: \""+c.raw+"\"\n", registry(false), "review.notify.api_url")
	}
}
