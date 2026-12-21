package handler

import (
	"net/url"
	"testing"
)

func TestNormalizeLiveRoomInputBilibiliUID(t *testing.T) {
	cases := []struct{ in, want string }{
		// Explicit UID/mid input resolves via the space URL, not as a room ID.
		{"UID:3707008769329772", "https://space.bilibili.com/3707008769329772"},
		{"uid：3707008769329772", "https://space.bilibili.com/3707008769329772"},
		{"mid:12345", "https://space.bilibili.com/12345"},
		// Bare numbers far longer than any room ID are UIDs.
		{"3707008769329772", "https://space.bilibili.com/3707008769329772"},
		// Ordinary room IDs stay room IDs.
		{"1743123889", "https://live.bilibili.com/1743123889"},
		{"6", "https://live.bilibili.com/6"},
		// Space and live URLs pass through unchanged.
		{"https://space.bilibili.com/3707008769329772", "https://space.bilibili.com/3707008769329772"},
		{"https://live.bilibili.com/1840119321", "https://live.bilibili.com/1840119321"},
	}
	for _, c := range cases {
		if got := normalizeLiveRoomInput("bilibili", c.in); got != c.want {
			t.Errorf("normalizeLiveRoomInput(bilibili, %q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestExtractLiveRoomID(t *testing.T) {
	cases := []struct {
		platform string
		rawURL   string
		want     string
	}{
		{"youtube", "https://www.youtube.com/@LofiGirl/live", "@LofiGirl"},
		{"youtube", "https://www.youtube.com/@xiaodongcun/live", "@xiaodongcun"},
		{"youtube", "https://www.youtube.com/channel/UCSJ4gkVC6NrvII8umztf0Ow/live", "UCSJ4gkVC6NrvII8umztf0Ow"},
		{"youtube", "https://www.youtube.com/watch?v=jfKfPfyJRdk", "jfKfPfyJRdk"},
		{"youtube", "https://www.youtube.com/live/jfKfPfyJRdk", "jfKfPfyJRdk"},
		{"bilibili", "https://space.bilibili.com/3707008769329772/dynamic", "3707008769329772"},
		{"bilibili", "https://live.bilibili.com/1775719573", "1775719573"},
		{"kuaishou", "https://live.kuaishou.com/u/ai5201314yangyang", "ai5201314yangyang"},
		{"twitch", "https://www.twitch.tv/tumblurr", "tumblurr"},
		{"douyin", "https://live.douyin.com/840754169581", "840754169581"},
		{"yy", "https://www.yy.com/54880976/54880976", "54880976"},
		{"douyu", "https://www.douyu.com/63136", "63136"},
		{"netease_cc", "https://cc.163.com/249133/", "249133"},
		{"longzhu", "https://www.longzhu.com/live/3552", "3552"},
		{"soop", "https://play.sooplive.co.kr/affifaonline", "affifaonline"},
		{"pandatv", "https://www.pandalive.co.kr/live/play/heaveninc", "heaveninc"},
		{"inke", "https://mlive.inke.cn/app/hot/live?uid=727594872&id=12345", "727594872"},
		{"huajiao", "https://www.huajiao.com/l/219823730", "219823730"},
		{"v6cn", "https://v.6.cn/670374", "670374"},
		{"jiuxiu", "https://www.9xiu.com/598598", "598598"},
	}
	for _, c := range cases {
		u, err := url.Parse(c.rawURL)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", c.rawURL, err)
		}
		if got := extractLiveRoomID(c.platform, u); got != c.want {
			t.Errorf("extractLiveRoomID(%q, %q) = %q, want %q", c.platform, c.rawURL, got, c.want)
		}
	}
}
