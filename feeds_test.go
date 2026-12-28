package main

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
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

func TestGoogleAlertEntry(t *testing.T) {
	const endpoint = "https://www.google.com/alerts/feeds/123/456"
	const original = "https://www.facebook.com/groups/community/posts/123/"
	const at = "2026-10-01T10:00:00Z"
	t.Setenv("RADAR_FB_RSS", endpoint)
	t.Setenv("RADAR_FEEDS", "")
	feeds, err := feedSources()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(feeds, func(s source) bool { return s.name == "Facebook"+alertSuffix })
	if i < 0 {
		t.Fatal("missing Facebook source")
	}
	useTestTransport(t, func(req *http.Request) (int, string) {
		if req.URL.String() != endpoint {
			t.Fatal("unexpected request outside the feed")
		}
		return 200, `<feed xmlns="http://www.w3.org/2005/Atom"><entry>
			<title type="html">Sharing a &lt;b&gt;Claude&lt;/b&gt; guest pass</title>
			<link rel="self" href="` + endpoint + `"/>
			<link rel="alternate" href="https://www.google.com/url?rct=j&amp;url=` + url.QueryEscape(original+"?ref=share") + `&amp;ct=ga"/>
			<published>` + at + `</published><updated>2026-10-01T11:00:00Z</updated>
			<content type="html">claude.ai/&lt;b&gt;referral&lt;/b&gt;/NS6KRleuZQ</content>
		</entry></feed>`
	})
	var posts []post
	if err := feeds[i].run(t.Context(), func(p post) { posts = append(posts, p) }); err != nil || len(posts) != 1 {
		t.Fatalf("posts = %+v, error = %v", posts, err)
	}
	it := candidate(posts[0], parseTime(at).Add(time.Minute))
	if it == nil || it.url != original || !slices.Equal(it.codes, []string{"NS6KRleuZQ"}) {
		t.Fatalf("lost referral or kept a Google redirect: %+v", it)
	}
	if candidate(posts[0], parseTime(at).Add(time.Hour)) != nil {
		t.Fatal("an updated entry looked new")
	}
	t.Setenv("RADAR_FB_LINKS_RSS", endpoint)
	if _, err := feedSources(); err == nil {
		t.Fatal("same private feed accepted under two routes")
	}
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
	t.Setenv("RADAR_FEEDS", "")
	t.Setenv("RADAR_DISCOVERY_RSS", "")
	const target = "https://m.facebook.com/groups/1745892855948687/?multi_permalinks=123&ref=share"
	const expected = "https://www.facebook.com/groups/1745892855948687/posts/123/"
	for i, key := range []string{"RADAR_FB_RSS", "RADAR_FB_LINKS_RSS"} {
		t.Setenv(key, fmt.Sprint(prefix, i+10))
	}
	feeds, err := feedSources()
	if err != nil || len(feeds) != 2 {
		t.Fatalf("want only the two configured feeds: %d, %v", len(feeds), err)
	}
	useTestTransport(t, func(*http.Request) (int, string) {
		return 200, `<feed><entry><title>Claude Pro. I may get $10 in usage credit. claude.ai/referral/NS6KRleuZQ</title><link href="https://www.google.com/url?url=` + url.QueryEscape(target) + `"/><published>2026-10-01T10:00:00Z</published></entry></feed>`
	})
	seen := map[string]bool{}
	for _, feed := range feeds {
		err := feed.run(t.Context(), func(p post) {
			if it := candidate(p, p.at); it == nil || len(it.codes) != 1 || p.source != "Facebook" || p.url != expected {
				t.Fatalf("wrong platform, link or code: %s %+v", feed.name, p)
			}
			seen[feed.name] = true
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 2 || alertPermalink("Facebook", strings.Replace(target, "123", "123,456", 1)) != "" {
		t.Fatalf("merged feeds or accepted ambiguous group post: %v", seen)
	}
	tg := &telegram{board: newStatusBoard(feeds)}
	if panel := tg.mediaText(feeds, "Google Alerts"); !strings.Contains(panel, "Facebook"+alertSuffix) || !strings.Contains(panel, "Facebook link grup"+alertSuffix) {
		t.Fatal(panel)
	}
}
