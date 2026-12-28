package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestNoteOpensEachFreshArticleOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		entry := func(link string, age time.Duration) string {
			return fmt.Sprintf(`<item><title>Claude日記</title><description>&lt;p&gt;続きをみる&lt;/p&gt;</description><pubDate>%s</pubDate><link>%s</link><guid>%[2]s</guid></item>`, start.Add(-age).Format(time.RFC1123Z), link)
		}
		feed := `<rss version="2.0"><channel><title>#Claude</title><link>https://note.com/hashtag/Claude</link>` +
			entry("https://note.com/gone/n/n0a", time.Minute) +
			entry("https://note.com/writer/n/n1b", 12*time.Minute) +
			entry("https://note.com/plain/n/n2c", 13*time.Minute) +
			entry("https://note.com/late/n/n3d", noteAlertAge) +
			entry("https://note.com/api/v3/notes/n4e", time.Minute) + `</channel></rss>`
		// The price belongs to the article, not to the offer, and the offer's own caveats are no request.
		article := `<html><div data-name="body" id="note-body" class="x"><p>月額$30のツールの話</p><p>本文</p><p>本文</p>` +
			`<h2>おまけ</h2><p>7日間無料の招待枠が3人分あります。合わなかったら期間中に解約してください。</p><p><a href="https://claude.ai/referral/NS6KRleuZQ" rel="nofollow">https://claude.ai/refer…</a></p><p>配布終了していたらごめんなさい。</p></div></article>` +
			`<aside><a href="https://claude.ai/referral/aB0-cD_e1Q">他の記事</a></aside></html>`
		var opened []string
		useTestTransport(t, func(req *http.Request) (int, string) {
			if req.URL.Path == "/hashtag/claude/rss" {
				return 200, feed
			}
			opened = append(opened, req.URL.String())
			switch {
			case strings.HasPrefix(req.URL.Path, "/gone/"):
				return 404, ""
			case strings.HasPrefix(req.URL.Path, "/writer/"):
				return 200, article
			}
			return 200, `<div id="note-body"><p>Claudeの感想</p></div></article>`
		})
		var posts []post
		run := noteSource().run
		for range 2 {
			if err := run(t.Context(), func(p post) { posts = append(posts, p) }); err != nil {
				t.Fatal(err)
			}
		}
		if want := []string{"https://note.com/gone/n/n0a", "https://note.com/writer/n/n1b", "https://note.com/plain/n/n2c"}; !slices.Equal(opened, want) {
			t.Fatalf("opened %v, want %v", opened, want)
		}
		if len(posts) != 2 {
			t.Fatalf("a withdrawn article hid the others: %+v", posts)
		}
		if it := candidate(posts[0], time.Now()); it == nil || it.url != opened[1] || !slices.Equal(it.codes, []string{"NS6KRleuZQ"}) {
			t.Fatalf("lost the pass or read beyond the offer: %+v", posts[0])
		}
		if candidate(posts[1], time.Now()) != nil {
			t.Fatal("alerted on an article without a pass")
		}
	})
}
