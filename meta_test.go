package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestThreadsFederatedOriginal(t *testing.T) {
	const link = "https://www.threads.net/@user.name/post/ABC/?track=1"
	const body = `{"id":"32","account":{"acct":"user.name@threads.net"},"url":"` + link + `","visibility":"public","created_at":"2026-10-01T10:00:00Z","card":{"url":"https://claude.ai/referral/NS6KRleuZQ"}}`
	useTestTransport(t, func(req *http.Request) (int, string) {
		if req.URL.Host != "mastodon.social" || req.URL.Query().Get("remote") != "true" {
			t.Fatal("requested something other than the remote timeline")
		}
		return 200, `[{"created_at":"2026-10-01T10:29:00Z","reblog":` + body + `},` +
			strings.Replace(body, "@threads.net", "@threads.net.evil.test", 1) + "," +
			strings.Replace(body, "@user.name/", "@somebody/", 1) + "," +
			strings.Replace(body, "public", "private", 1) + `]`
	})
	var posts []post
	err := threadsFederated(t.Context(), func(p post) { posts = append(posts, p) })
	if err != nil || len(posts) != 1 {
		t.Fatalf("wrong federated posts: %v %v", posts, err)
	}
	p := posts[0]
	it := candidate(p, p.at)
	if p.source != "Threads" || p.url != "https://www.threads.com/@user.name/post/ABC" || it == nil || !slices.Equal(it.codes, []string{"NS6KRleuZQ"}) || candidate(p, parseTime("2026-10-01T10:30:00Z")) != nil {
		t.Fatalf("lost original, attachment or age: %+v", p)
	}
}

func TestThreadsSearchPublicEvidenceAndPacing(t *testing.T) {
	var queries []string
	const other = `{"permalink":"https://www.threads.com/@another/post/abc","timestamp":"2026-10-01T10:00:00Z"}`
	useTestTransport(t, func(req *http.Request) (int, string) {
		if req.URL.Path == "/v1.0/me" {
			return 200, `{"username":"Tester"}`
		}
		q := req.URL.Query()
		if q.Get("search_type") != "RECENT" || q.Get("limit") != "100" || q.Get("since") == "" {
			t.Fatal("search did not restrict the result window")
		}
		queries = append(queries, q.Get("q"))
		if len(queries) == 1 {
			return 200, `{"data":[` + strings.Replace(other, "@another", "@tester", 1) + `]}`
		}
		return 200, `{"data":[` + other + `]}`
	})
	t.Setenv("RADAR_THREADS_TOKEN", "test")
	for _, key := range []string{"RADAR_FB_TOKEN", "RADAR_FB_PAGES", "RADAR_REDDIT_ID", "RADAR_REDDIT_SECRET", "RADAR_REDDIT_USER"} {
		t.Setenv(key, "")
	}
	feeds, err := socialSources()
	i := slices.IndexFunc(feeds, func(f source) bool { return f.name == "Threads" })
	if err != nil || i < 0 {
		t.Fatal("no keyword search")
	}
	feed := feeds[i]
	var posts int
	for j := range 13 {
		if err := feed.run(t.Context(), func(p post) { posts++ }); err != nil {
			t.Fatal(err)
		}
		if j == 0 && posts != 0 {
			t.Fatal("tester's own post counted as public search")
		}
	}
	if posts != 14 || len(queries) != 15 || !slices.Contains(queries, "claude.ai/referral") || !slices.Contains(queries, "guest pass") || (24*time.Hour/feed.interval)*7/6 > 2200 {
		t.Fatalf("over budget or missing search variants: %v, %d posts", queries, posts)
	}
}

func TestThreadsWebSearch(t *testing.T) {
	const quoted = `{"code":"QT1","taken_at":1790000000,"user":{"username":"other"},"caption":{"text":"Claude Pro guest pass"},` +
		`"text_post_app_info":{"link_preview_attachment":{"url":"https://l.threads.com/?u=https%3A%2F%2Fclaude.ai%2Freferral%2FaB0-cD_e12&e=AT0"}}}`
	const results = `{"inform_module":null,"edges":[{"node":{"thread":{"thread_items":[{"post":{"code":"ABC","taken_at":1790000100,` +
		`"user":{"username":"user.name"},"caption":{"text":"Claude guest pass claude.ai/refer…"},"accessibility_caption":null,"text_post_app_info":{` +
		`"link_preview_attachment":null,"text_fragments":{"fragments":[{"fragment_type":"link","link_fragment":{"uri":"https://claude.ai/referral/NS6KRleuZQ"}}]},` +
		`"share_info":{"quoted_post":` + quoted + `,"reposted_post":null}}}}]}}},` +
		`{"node":{"thread":{"thread_items":[{"post":{"code":"DEF","taken_at":1790000200,"user":{"username":"bad/user"},"caption":null}}]}}}]}`
	pages := [...]string{
		`<script type="application/json">{"require":[["ScheduledServerJS","handle",null,[{"__bbox":{"result":{"data":{"searchResults":` + results + `}}}}]]]}</script>`,
		`<script type="application/json">{"searchResults":{"inform_module":null,"edges":[]}}</script>`,
		`<script type="application/json">{"require":[]}</script>`,
	}
	var queries []string
	useTestTransport(t, func(req *http.Request) (int, string) {
		if req.URL.Host != "www.threads.com" || req.URL.Path != "/search" || req.Header.Get("Sec-Fetch-Mode") != "navigate" {
			t.Fatal("not a browser navigation to the search page")
		}
		queries = append(queries, req.URL.Query().Get("q"))
		return 200, pages[len(queries)-1]
	})
	run := threadsWeb()
	posts := map[string]post{}
	if err := run(t.Context(), func(p post) { posts[p.url] = p }); err != nil || len(posts) != 2 {
		t.Fatalf("wrong posts: %v %v", posts, err)
	}
	for link, code := range map[string]string{"https://www.threads.com/@user.name/post/ABC": "NS6KRleuZQ", "https://www.threads.com/@other/post/QT1": "aB0-cD_e12"} {
		p := posts[link]
		if it := candidate(p, p.at); it == nil || !slices.Equal(it.codes, []string{code}) {
			t.Fatalf("lost full link from fragment, preview or quoted post: %s %+v", link, p)
		}
	}
	if err := run(t.Context(), func(post) { t.Fatal("empty search returned a post") }); err != nil {
		t.Fatalf("empty search counted as failure: %v", err)
	}
	if err := run(t.Context(), nil); err == nil {
		t.Fatal("empty shell counted as a successful scan")
	}
	if !slices.Equal(queries, []string{"claude guest pass", "claude referral", "claude guest pass"}) {
		t.Fatalf("wrong query rotation: %v", queries)
	}
}

func TestSocialMetaSeparateFeeds(t *testing.T) {
	const prefix = "https://www.google.com/alerts/feeds/12/"
	for _, key := range []string{"RADAR_FB_RSS", "RADAR_THREADS_RSS", "RADAR_FEEDS", "RADAR_X_RSS", "RADAR_REDDIT_RSS", "RADAR_LANGUAGE_RSS", "RADAR_DISCOVERY_RSS"} {
		t.Setenv(key, "")
	}
	const target = "https://m.facebook.com/groups/1745892855948687/?multi_permalinks=123&ref=share"
	const expected = "https://www.facebook.com/groups/1745892855948687/posts/123/"
	for i, key := range []string{"RADAR_FB_GROUPS_RSS", "RADAR_FB_LINKS_RSS", "RADAR_FB_FOCUS_RSS", "RADAR_THREADS_LINKS_RSS", "RADAR_THREADS_OFFERS_RSS"} {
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
			if it == nil || len(it.codes) != 1 || p.source == "Facebook" && p.url != expected || !sameSource(p.source, feed.name) {
				t.Fatalf("wrong platform, link or code: %s %+v", feed.name, p)
			}
			seen[feed.name] = true
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 5 || alertPermalink("Facebook", strings.Replace(target, "123", "123,456", 1)) != "" {
		t.Fatalf("merged feeds or accepted ambiguous group post: %v", seen)
	}
	tg := &telegram{board: board}
	if panel := tg.mediaText(feeds, "Facebook"); !strings.Contains(panel, "Google Alerts") || strings.Contains(panel, "Graph API mengambil") {
		t.Fatal(panel)
	}
}

func TestCommunityRankingByDistinctLinks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ranking.json")
		perf, err := loadPerformance(path)
		if err != nil {
			t.Fatal(err)
		}
		add := func(group, text string) {
			entry := post{source: "Facebook", url: "https://www.facebook.com/groups/" + group + "/posts/123/", at: time.Now(), text: text}
			it, reason := classify(entry, time.Now())
			perf.discover(entry, time.Now(), it, reason)
		}
		const one = "claude.ai/referral/NS6KRleuZQ"
		add("first", one)
		time.Sleep(time.Hour)
		add("first", "claude.ai/referral/012345678Q")
		time.Sleep(time.Hour)
		add("second", one)
		add("second", one)
		add("second", "jual claude.ai/referral/012345678Q")
		add("second", "claude.ai/referral/12345678")
		if err := perf.save(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil || strings.Contains(string(data), "NS6KRleuZQ") {
			t.Fatal("stored plaintext referral")
		}
		perf, err = loadPerformance(path)
		if err != nil {
			t.Fatal(err)
		}
		report := perf.communities()
		if !strings.Contains(report, "2 link") || !strings.Contains(report, "1 link") || strings.Index(report, "grup first") >= strings.Index(report, "grup second") {
			t.Fatal(report)
		}
		time.Sleep(performanceWindow - 2*time.Hour)
		if report := perf.communities(); strings.Contains(report, "2 link") || !strings.Contains(report, "grup first") {
			t.Fatal("old links survived a newer post: " + report)
		}
	})
}

func TestStatusDistinguishesRecentFromRepeated(t *testing.T) {
	b := newStatusBoard([]source{{name: "Facebook" + alertSuffix}})
	name := b.order[0]
	b.set(name, "ok", checkInfo{})
	b.scan(name, postHash("old"), b.started.Add(-time.Hour), false)
	if b.view().sources[0].Fresh != 0 {
		t.Fatal("old indexed result counted as new")
	}
	b.scan(name, postHash("new"), b.started, false)
	b.scan(name, postHash("new"), b.started, true)
	v := b.view().sources[0]
	raw, err := json.Marshal(v)
	if err != nil || v.Scanned != 3 || v.Matched != 1 || v.Fresh != 1 || !v.Newest.Equal(b.started) || !strings.Contains(string(raw), `"fresh_unique_estimate":1`) {
		t.Fatalf("repeat poll counted as fresh or missing status: %s", raw)
	}
}
