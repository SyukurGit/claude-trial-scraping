package main

import (
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestForumEntries(t *testing.T) {
	base, _ := url.Parse("https://forum.example/latest.xml")
	const original = "https://forum.example/t/123"
	const code = "NS6KRleuZQ"
	for _, raw := range []string{
		`<rss><channel><item><comments>` + original + `</comments><link>https://claude.ai/referral/` + code + `</link><pubDate>Thu, 01 Oct 2026 10:00:00 +0000</pubDate></item></channel></rss>`,
		`<rss><channel><item><comments>` + original + `</comments><link>https://claude.ai/referral/` + code + `</link><pubDate>1 Oct 2026 10:00:00 +0000</pubDate></item></channel></rss>`,
		`<feed xmlns="http://www.w3.org/2005/Atom"><entry><link rel="self" href="/feed"/><link rel="alternate" href="/t/123"/><published>2026-10-01T10:00:00Z</published><updated>2026-10-02T10:00:00Z</updated><content type="html"><![CDATA[<a href="https://claude.ai/referral/` + code + `">here</a>]]></content></entry></feed>`,
	} {
		var got []post
		err := parseFeed(strings.NewReader(raw), feedSpec{base: base}, func(p post) { got = append(got, p) })
		if err != nil || len(got) != 1 {
			t.Fatalf("entries = %v, err = %v", got, err)
		}
		it := candidate(got[0], parseTime("2026-10-01T10:00:00Z"))
		if it == nil || it.url != original || !slices.Equal(it.codes, []string{code}) {
			t.Fatalf("lost forum link or replaced publishing time: %+v", it)
		}
	}
	foreign := `<rss><channel><item><link>https://forum.example.evil.test/post</link><title>Free week of Claude Pro</title><pubDate>Thu, 01 Oct 2026 10:00:00 +0000</pubDate></item></channel></rss>`
	if err := parseFeed(strings.NewReader(foreign), feedSpec{base: base}, func(post) { t.Fatal("foreign host became the original post") }); err == nil {
		t.Fatal("a feed without one usable entry looked healthy")
	}
}

func TestThreadsGoogleAlert(t *testing.T) {
	const endpoint = "https://www.google.com/alerts/feeds/123/456"
	const original = "https://www.threads.com/@some.one/post/Ab_cd-12"
	const at = "2026-10-01T10:00:00Z"
	t.Setenv("RADAR_THREADS_RSS", endpoint)
	t.Setenv("RADAR_FEEDS", "")
	feeds, err := feedSources()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(feeds, func(s source) bool { return s.name == "Threads"+alertSuffix })
	if i < 0 {
		t.Fatal("missing Threads source")
	}
	useTestTransport(t, func(req *http.Request) (int, string) {
		if req.URL.String() != endpoint {
			t.Fatal("unexpected request outside the feed")
		}
		return 200, `<feed xmlns="http://www.w3.org/2005/Atom"><entry>
			<title type="html">Sharing a &lt;b&gt;Claude&lt;/b&gt; guest pass</title>
			<link rel="self" href="` + endpoint + `"/>
			<link rel="alternate" href="https://www.google.com/url?rct=j&amp;url=` + url.QueryEscape(original+"/free-week?utm_source=search") + `&amp;ct=ga"/>
			<published>` + at + `</published><updated>2026-10-01T11:00:00Z</updated>
			<content type="html">claude.ai/&lt;b&gt;referral&lt;/b&gt;/NS6KRleuZQ</content>
		</entry></feed>`
	})
	var posts []post
	if err := feeds[i].run(t.Context(), func(p post) { posts = append(posts, p) }); err != nil || len(posts) != 1 {
		t.Fatalf("posts = %+v, error = %v", posts, err)
	}
	now := parseTime(at).Add(time.Minute)
	it := candidate(posts[0], now)
	if it == nil || it.url != original || !slices.Equal(it.codes, []string{"NS6KRleuZQ"}) {
		t.Fatalf("lost referral or sent a Google redirect: %+v", it)
	}
	it.route = feeds[i].name
	msg := notification(*it, now)
	if !strings.Contains(msg.Text, "Google Alerts") || !strings.Contains(msg.Text, "60 dtk") || msg.Reply.Rows[1][0].URL != original {
		t.Fatalf("wrong time source or destination: %+v", msg)
	}
	if candidate(posts[0], now.Add(staleAge)) != nil {
		t.Fatal("an updated entry revived an old alert")
	}
}

func TestGoogleAlertFreshFromFirstSight(t *testing.T) {
	const endpoint = "https://www.google.com/alerts/feeds/123/789"
	t.Setenv("RADAR_FEEDS", "")
	t.Setenv("RADAR_THREADS_RSS", "")
	t.Setenv("RADAR_X_RSS", endpoint)
	feeds, err := feedSources()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(feeds, func(s source) bool { return s.name == "X"+alertSuffix })
	if i < 0 {
		t.Fatal("missing X source")
	}
	synctest.Test(t, func(t *testing.T) {
		var entries string
		list := func(id string, age time.Duration) {
			entries += `<entry><title>https://claude.ai/referral/NS6KRleu` + id + `Q</title><link href="https://x.com/a/status/` + id + `"/><published>` + time.Now().Add(-age).Format(time.RFC3339) + `</published></entry>`
		}
		useTestTransport(t, func(r *http.Request) (int, string) {
			if r.URL.Host == "api.telegram.org" {
				return 200, `{"ok":true,"result":{"chat":{"type":"private","id":23},"message_id":1}}`
			}
			return 200, `<feed xmlns="http://www.w3.org/2005/Atom">` + entries + `</feed>`
		})
		read := func() map[string]*item {
			got := make(map[string]*item)
			if err := feeds[i].run(t.Context(), func(p post) { got[strings.TrimPrefix(p.url, "https://x.com/i/status/")] = candidate(p, time.Now()) }); err != nil {
				t.Fatal(err)
			}
			return got
		}
		list("1", 40*time.Minute)
		if got := read(); len(got) != 1 || got["1"] != nil {
			t.Fatalf("entry listed before start alerted: %v", got)
		}
		list("2", 45*time.Minute) // Listed late, as Google Alerts does.
		list("3", indexAge)       // Too old even on first sight.
		got := read()
		if len(got) != 3 || got["1"] != nil || got["2"] == nil || got["3"] != nil {
			t.Fatalf("wrong first-sight freshness: %v", got)
		}
		it := got["2"]
		it.route = feeds[i].name
		tg := &telegram{endpoint: "https://api.telegram.org/bot42:test/", chat: 23, path: filepath.Join(t.TempDir(), "42.json"), seen: make(map[string]int64)}
		if err := drainAlert(t, tg, *it); err != nil || len(tg.seen) != 1 {
			t.Fatalf("late entry was not delivered: %v", err)
		}
		time.Sleep(staleAge - time.Second)
		if read()["2"] == nil {
			t.Fatal("late entry expired inside its first-sight window")
		}
		time.Sleep(time.Second)
		if read()["2"] != nil {
			t.Fatal("late entry stayed fresh past its first-sight window")
		}
	})
}

func TestThreadsAlertDestinations(t *testing.T) {
	const path = "/@user/post/ABC123"
	if alertPermalink("Threads", "https://threads.com"+path+"?x=1") != "https://www.threads.com"+path {
		t.Fatal("direct post link rejected")
	}
	for _, raw := range []string{
		"https://www.google.com/url?url=https://threads.com.evil.test" + path,
		"https://www.google.com/url?q=https://threads.com@evil.test" + path,
		"https://www.google.com/url?url=https://www.google.com/url?q=https://threads.com" + path,
		"https://threads.com/search?q=Claude", "https://www.google.com/alerts/feeds/123/456",
		"http://threads.com" + path, "https://threads.com:8080" + path,
	} {
		if got := alertPermalink("Threads", raw); got != "" {
			t.Errorf("%s became a post button: %s", raw, got)
		}
	}
}

func TestSocialGoogleAlertsIndependentOfWeir(t *testing.T) {
	t.Setenv("RADAR_FEEDS", "")
	t.Setenv("RADAR_THREADS_RSS", "")
	const prefix = "https://www.google.com/alerts/feeds/123/"
	cases := []struct{ key, id, name, target, want string }{
		{"RADAR_FB_RSS", "1", "Facebook", "https://www.facebook.com/groups/community/posts/123/?ref=share", "https://www.facebook.com/groups/community/posts/123/"},
		{"RADAR_X_RSS", "2", "X", "https://x.com/user/status/123?s=20", "https://x.com/i/status/123"},
		{"RADAR_REDDIT_RSS", "3", "Reddit", "https://www.reddit.com/r/claude/comments/abc/guest_pass/?utm_source=test", "https://www.reddit.com/r/claude/comments/abc/guest_pass/"},
	}
	for _, tc := range cases {
		t.Setenv(tc.key, prefix+tc.id)
	}
	feeds, err := feedSources()
	if err != nil {
		t.Fatal(err)
	}
	useTestTransport(t, func(req *http.Request) (int, string) {
		for _, tc := range cases {
			if req.URL.String() == prefix+tc.id {
				return 200, `<feed xmlns="http://www.w3.org/2005/Atom"><entry>
					<title type="html">https://&lt;b&gt;claude.ai/referral&lt;/b&gt;/NS6KRleuZQ</title>
					<link href="https://www.google.com/url?rct=j&amp;url=` + url.QueryEscape(tc.target) + `&amp;ct=ga"/>
					<published>2026-10-01T10:00:00Z</published></entry></feed>`
			}
		}
		t.Fatal("unexpected request outside the configured Google feeds")
		return 500, ""
	})
	seen := make(map[string]int64)
	now := parseTime("2026-10-01T10:04:00Z")
	for _, tc := range cases {
		i := slices.IndexFunc(feeds, func(s source) bool { return s.name == tc.name+alertSuffix })
		if i < 0 {
			t.Fatalf("missing %s fallback", tc.name)
		}
		var it *item
		err := feeds[i].run(t.Context(), func(p post) { it = candidate(p, now) })
		if err != nil || it.url != tc.want || it.source != tc.name || !slices.Equal(it.codes, []string{"NS6KRleuZQ"}) {
			t.Fatalf("%s: lost referral or wrong post: %+v, %v", tc.name, it, err)
		}
		it.route = feeds[i].name
		if msg := notification(*it, now); !strings.Contains(msg.Text, "Google Alerts") || msg.Silent {
			t.Fatalf("misleading alert: %+v", msg)
		}
		if len(seen) != 0 && unseen(*it, seen) != nil {
			t.Fatal("same code delivered again from another platform")
		}
		seen[it.keys[0]] = now.UnixMilli()
	}
	t.Setenv("RADAR_X_RSS", prefix+"1")
	if _, err := feedSources(); err == nil {
		t.Fatal("same private feed accepted under two platforms")
	}
}

func TestSocialGoogleAlertDestinations(t *testing.T) {
	for _, tc := range []struct{ platform, raw, expected string }{
		{"Facebook", "https://www.facebook.com/user/posts/free-week/123/", "https://www.facebook.com/user/posts/123/"},
		{"Facebook", "https://m.facebook.com/story.php?story_fbid=123&id=11", "https://www.facebook.com/11/posts/123/"},
		{"Facebook", "https://www.facebook.com/l.php?u=https://evil.test", ""},
		{"Facebook", "https://www.facebook.com.evil.test/user/posts/123/", ""},
		{"Facebook", "https://www.facebook.com/fb-answers/claude-ai-referral-program-details/", ""},
		{"Reddit", "https://old.reddit.com/r/Claude/comments/abc/weekly/comment/def/", "https://www.reddit.com/r/Claude/comments/abc/weekly/comment/def/"},
		{"Reddit", "https://www.reddit.com/login?next=/r/Claude/comments/123/", ""},
		{"Reddit", "https://x.com/user/status/123", ""},
		{"X", "https://x.com/intent/tweet?url=https://evil.test", ""},
		{"X", "https://x.com/user/status/123/extra", ""},
		{"X", "https://www.google.com/url?q=https://x.com@evil.test/user/status/123", ""},
	} {
		if got := alertPermalink(tc.platform, tc.raw); got != tc.expected {
			t.Errorf("%s: post %q, want %q", tc.raw, got, tc.expected)
		}
	}
}

func TestSocialMetaSeparateFeeds(t *testing.T) {
	const prefix = "https://www.google.com/alerts/feeds/12/"
	for _, key := range []string{"RADAR_FB_RSS", "RADAR_THREADS_RSS", "RADAR_FEEDS", "RADAR_X_RSS", "RADAR_REDDIT_RSS", "RADAR_DISCOVERY_RSS"} {
		t.Setenv(key, "")
	}
	const target = "https://m.facebook.com/groups/1745892855948687/?multi_permalinks=123&ref=share"
	const expected = "https://www.facebook.com/groups/1745892855948687/posts/123/"
	for i, key := range []string{"RADAR_FB_GROUPS_RSS", "RADAR_FB_LINKS_RSS", "RADAR_FB_FOCUS_RSS", "RADAR_THREADS_LINKS_RSS"} {
		t.Setenv(key, fmt.Sprint(prefix, i+10))
	}
	feeds, err := feedSources()
	if err != nil {
		t.Fatal(err)
	}
	useTestTransport(t, func(req *http.Request) (int, string) {
		postURL := target
		if req.URL.String() >= prefix+"13" {
			postURL = "https://threads.com/@user/post/xyz"
		}
		return 200, `<feed><entry><title>Claude Pro. I may get $10 in usage credit. claude.ai/referral/NS6KRleuZQ</title><link href="https://www.google.com/url?url=` + url.QueryEscape(postURL) + `"/><published>2026-10-01T10:00:00Z</published></entry></feed>`
	})
	board := newStatusBoard(feeds)
	seen := map[string]bool{}
	for _, feed := range feeds {
		if !strings.HasSuffix(feed.name, alertSuffix) || !(strings.HasPrefix(feed.name, "Facebook ") || strings.HasPrefix(feed.name, "Threads ")) {
			continue
		}
		err := feed.run(t.Context(), func(p post) {
			it := candidate(p, p.at)
			if it == nil || len(it.codes) != 1 || p.source == "Facebook" && p.url != expected || !strings.HasPrefix(feed.name, p.source+" ") {
				t.Fatalf("wrong platform, link or code: %s %+v", feed.name, p)
			}
			seen[feed.name] = true
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 4 || alertPermalink("Facebook", strings.Replace(target, "123", "123,456", 1)) != "" {
		t.Fatalf("merged feeds or accepted ambiguous group post: %v", seen)
	}
	tg := &telegram{board: board}
	if panel := tg.mediaText(feeds, "Google Alerts"); !strings.Contains(panel, "Facebook grup"+alertSuffix) || !strings.Contains(panel, "Threads link"+alertSuffix) {
		t.Fatal(panel)
	}
}
