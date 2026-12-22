package main

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestV2DiscussionTracksEditsWithoutRevivingOldReplies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		feed := v2Discussions()
		start := time.Now()
		discoveries, polls := 0, 0
		useTestTransport(t, func(r *http.Request) (int, string) {
			switch r.URL.String() {
			case "https://www.v2ex.com/api/topics/show.json?node_name=claude":
				discoveries++
				if discoveries > 1 {
					return 200, `[]`
				}
				return 200, fmt.Sprintf(`[
					{"id":4,"created":%d,"last_touched":%d,"title":"求一张 Claude Pro 周卡","url":"https://example.org/"},
					{"id":5,"created":%d,"title":"Claude account"},
					{"id":6,"created":%d,"title":"Claude Pro 周卡","deleted":1}]`,
					start.Add(-10*24*time.Hour).Unix(), start.Add(-time.Hour).Unix(), start.Unix(), start.Unix())
			case "https://www.v2ex.com/api/replies/show.json?topic_id=4":
				polls++
				rendered := "here"
				if polls > 1 {
					rendered = `<a href='https://claude.ai/referral/NS6KRleuZQ'>here</a>`
				}
				return 200, fmt.Sprintf(`[
					{"id":7,"topic_id":4,"created":%d,"last_modified":%d,"content":"claude.ai/referral/NS6KRleuZQ"},
					{"id":8,"topic_id":4,"created":%d,"content":"here","content_rendered":%q},
					{"id":9,"topic_id":4,"created":%d,"deleted":true},
					{"id":10,"topic_id":5,"created":%d}]`,
					start.Add(-staleAge).Unix(), time.Now().Unix(), start.Unix(), rendered, start.Unix(), start.Unix())
			default:
				t.Fatal("unexpected request outside the selected V2EX topic")
				return 500, ""
			}
		})
		for i := range 2 {
			var got []post
			err := feed.run(t.Context(), func(p post) { got = append(got, p) })
			if err != nil || len(got) != 1 || got[0].source != "V2EX" || got[0].url != "https://www.v2ex.com/t/4#r_8" || !got[0].at.Equal(start) {
				t.Fatalf("wrong post, permalink or creation time: count=%d, err=%v", len(got), err)
			}
			it := candidate(got[0], time.Now())
			if i == 0 && it != nil || i == 1 && (it == nil || len(it.codes) != 1) {
				t.Fatal("unexpected match before edit or missing link after edit")
			}
			time.Sleep(5 * time.Minute)
		}
		if polls != 2 || discoveries != 2 {
			t.Fatal("lost a thread after it left discovery")
		}
	})
}

func TestHackerNewsDiscussionBatchesStoriesAndCommentRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		old := now.Add(-48 * time.Hour).Format(time.RFC3339)
		fresh := now.Add(-time.Minute).Format(time.RFC3339)
		useTestTransport(t, func(r *http.Request) (int, string) {
			if r.URL.Host != "hn.algolia.com" || r.URL.Path != "/api/v1/search_by_date" {
				t.Fatal("unexpected request outside HN search")
			}
			q := r.URL.Query()
			switch q.Get("tags") {
			case "story":
				return 200, fmt.Sprintf(`{"hits":[
					{"objectID":"42","story_id":42,"created_at":%q,"title":"Ask HN: Anyone have a Claude guest pass?"},
					{"objectID":"44","story_id":44,"created_at":%q,"title":"Claude Code passes a test"}]}`, old, old)
			case "":
				return 200, fmt.Sprintf(`{"hits":[{"objectID":"109","story_id":99,"created_at":%q,"comment_text":"Looking for a Claude guest pass"}]}`, old)
			case "comment,(story_42,story_99)":
				if q.Has("query") || q.Get("numericFilters") != "created_at_i>"+strconv.FormatInt(now.Add(-staleAge).Unix(), 10) {
					t.Fatal("replies must use a rolling time window, not keywords")
				}
				return 200, fmt.Sprintf(`{"hits":[
					{"objectID":"110","story_id":99,"created_at":%q,"comment_text":"<a href='https://claude.ai/referral/NS6KRleuZQ'>enjoy</a>"},
					{"objectID":"111","story_id":42,"created_at":%q,"comment_text":"old"},
					{"objectID":"112","story_id":44,"created_at":%q,"comment_text":"unwatched"}]}`, fresh, old, fresh)
			default:
				t.Fatal("wrong thread selection")
				return 500, ""
			}
		})
		var got []post
		err := hnDiscussions().run(t.Context(), func(p post) { got = append(got, p) })
		if err != nil || len(got) != 1 || got[0].source != "Hacker News" || got[0].url != "https://news.ycombinator.com/item?id=110" {
			t.Fatalf("expected only the current comment, got %d, err=%v", len(got), err)
		}
		if it := candidate(got[0], now); it == nil || !slices.Equal(it.codes, []string{"NS6KRleuZQ"}) {
			t.Fatal("lost the bare href in a comment")
		}
	})
}

func TestDiscussionRetention(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var threads discussions
	for id := int64(1); id <= 5; id++ {
		threads.track(id, now.Unix()-id, now)
	}
	threads.track(3, now.Unix(), now)
	threads.track(4, now.Unix()+31, now)
	if len(threads) != 3 || threads[0].id != 1 || threads[1].id != 2 || threads[2].id != 3 {
		t.Fatal("only the three recently active, distinct threads should survive")
	}
	threads.expire(now.Add(discussionAge - time.Second))
	if len(threads) != 1 || threads[0].id != 3 {
		t.Fatal("a new reply should extend only its own thread's lifetime")
	}
}

func TestDiscussionHealth(t *testing.T) {
	for _, feed := range []source{v2Discussions(), hnDiscussions()} {
		t.Run(feed.name, func(t *testing.T) {
			if !strings.HasPrefix(feed.name, "V2EX ") && !strings.HasPrefix(feed.name, "Hacker News ") {
				t.Fatal("missing independent route name")
			}
			status := 200
			useTestTransport(t, func(*http.Request) (int, string) { return status, "null" })
			if err := feed.run(t.Context(), nil); err == nil {
				t.Fatal("null response reported as a successful scan")
			}
			status = 429
			if err := feed.run(t.Context(), nil); statusCode(err) != 429 || retryDelay(err) <= 0 {
				t.Fatal("rate limit did not reach the monitor")
			}
		})
	}
}
