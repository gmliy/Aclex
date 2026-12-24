package handler

import "testing"

func TestDirectFirstReferer(t *testing.T) {
	for _, platform := range []string{"douyin", "kuaishou", "pipixia", " DouYin "} {
		if referer, ok := directFirstReferer(platform); !ok || referer != "" {
			t.Errorf("%s: got (%q,%v), want (\"\",true)", platform, referer, ok)
		}
	}
	if referer, ok := directFirstReferer("weibo"); !ok || referer != "https://weibo.com/" {
		t.Errorf("weibo: got (%q,%v)", referer, ok)
	}
	// Bilibili/YouTube direct URLs are video-only or low-res; unverified
	// platforms stay on the proxy path.
	for _, platform := range []string{"bilibili", "youtube", "xiaohongshu", "twitter", "instagram", "tiktok", ""} {
		if _, ok := directFirstReferer(platform); ok {
			t.Errorf("%s: must not be direct-first", platform)
		}
	}
}

func TestIsDirectFirstURL(t *testing.T) {
	good := []string{
		"https://v3-dy-o.zjcdn.com/video.mp4?sign=abc",
		"http://example.com/a.jpg",
	}
	for _, u := range good {
		if !isDirectFirstURL(u) {
			t.Errorf("%q should be direct-first usable", u)
		}
	}
	bad := []string{
		"",
		"ftp://example.com/a.mp4",
		"https://example.com/live.m3u8",
		"https://example.com/live.M3U8?token=1",
		"/relative/path.mp4",
	}
	for _, u := range bad {
		if isDirectFirstURL(u) {
			t.Errorf("%q must not be direct-first usable", u)
		}
	}
}
