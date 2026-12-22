package main

import (
	"net/http"
	"slices"
	"testing"
)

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
