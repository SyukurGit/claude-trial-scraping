package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestSocialXAndHackerNewsReferral(t *testing.T) {
	now := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	const link = "https://claude.ai/referral/aB0-cD_e12"
	var result xResult
	if err := json.Unmarshal([]byte(`{"id":"2251799813685248001","createdAt":"2026-10-01T10:00:00Z","text":"https://t.co/abc","entities":{"urls":["https://claude.ai/referral/aB0-cD_e12?s=android"]}}`), &result); err != nil {
		t.Fatal(err)
	}
	x, ok := xPost(&result)
	if !ok || x.url != "https://x.com/i/status/2251799813685248001" {
		t.Fatalf("X post: %+v", x)
	}
	hn, ok := hackerNewsPost(hnHit{
		ObjectID: "123", CreatedAt: "2026-10-01T10:00:00Z",
		CommentText: `<a href="` + strings.ReplaceAll(link, "/", "&#x2F;") + `">here</a>`,
	})
	if !ok || hn.url != "https://news.ycombinator.com/item?id=123" {
		t.Fatalf("HN post: %+v", hn)
	}
	a, b := candidate(x, now), candidate(hn, now)
	if a == nil || b == nil || !slices.Equal(a.codes, []string{"aB0-cD_e12"}) || !slices.Equal(a.keys, b.keys) {
		t.Fatalf("expected one shared referral, X: %+v, HN: %+v", a, b)
	}
}

func TestSocialXRepost(t *testing.T) {
	now := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	original := xResult{ID: "123", CreatedAt: "2026-10-01T10:00:00Z", Text: "https://claude.ai/referral/NS6KRleuZQ"}
	p, ok := xPost(&original)
	if !ok || candidate(p, now) == nil {
		t.Fatalf("missed the original: %+v", p)
	}
	repost, ok := xPost(&xResult{ID: "456", CreatedAt: "2026-10-01T11:00:00Z", RetweetedPost: &original})
	if !ok || repost.url != p.url || !repost.at.Equal(now) || candidate(repost, now.Add(time.Hour)) != nil {
		t.Fatalf("repost refreshed original: %+v", repost)
	}
	for _, id := range []string{"123/extra", "", "12345678901234567890"} {
		original.ID = id
		if _, ok := xPost(&original); ok {
			t.Errorf("accepted invalid X ID %q", id)
		}
	}
}

func TestSocialFreeWeirLimit(t *testing.T) {
	now := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	var free weirUsage
	if err := json.Unmarshal([]byte(`{"tier":"free","spendingPaused":false,"balance":6,"available":6,"freeGrant":{"remaining":6,"resetsAt":"2026-10-01T11:00:00Z"}}`), &free); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		after time.Duration
		want  int
	}{
		{0, 1},
		{20*time.Minute - time.Nanosecond, 1},
		{20 * time.Minute, 3},
		{50 * time.Minute, 5},
		{time.Hour, 0},
	} {
		if got, _ := freeWeirLimit(free, now.Add(tc.after)); got != tc.want {
			t.Errorf("after %s: got %d, want %d", tc.after, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*weirUsage)
	}{
		{"paid tier", func(u *weirUsage) { u.Tier = "t1" }},
		{"paid credits", func(u *weirUsage) { u.Balance = 5006 }},
		{"insufficient credits", func(u *weirUsage) { u.Available = 1 }},
		{"missing grant", func(u *weirUsage) { u.FreeGrant.Remaining = 0 }},
		{"unknown reset", func(u *weirUsage) { u.FreeGrant.ResetsAt = "" }},
		{"paused", func(u *weirUsage) { paused := true; u.SpendingPaused = &paused }},
		{"unknown status", func(u *weirUsage) { u.SpendingPaused = nil }},
		{"unsafe integer", func(u *weirUsage) { u.Available = 1 << 53 }},
		{"invalid referral balance", func(u *weirUsage) { u.ReferralCredits.Remaining = -1; u.Balance = 5 }},
	} {
		u := free
		tc.change(&u)
		if got, _ := freeWeirLimit(u, now); got != 0 {
			t.Errorf("%s: expected no search, got limit %d", tc.name, got)
		}
	}
	free.ReferralCredits.Remaining = 5000
	free.Balance, free.Available = 5006, 5006
	if got, _ := freeWeirLimit(free, now); got != 1 {
		t.Errorf("referral credits must not raise free grant limit, got %d", got)
	}
}

func TestXMassPostingWindow(t *testing.T) {
	now := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	makePost := func(author, id string) xResult {
		p := xResult{ID: id, Text: "https://claude.ai/referral/NS6KRleuZQ", CreatedAt: now.Format(time.RFC3339)}
		p.Author.ID = author
		return p
	}
	h := make(xHistory)
	var got []string
	emit := func(p post) { got = append(got, p.url) }
	h.publish([]xResult{makePost("a", "1"), makePost("a", "2"), makePost("a", "3")}, now, emit)
	if len(got) != 3 {
		t.Fatal("muted an ordinary offer")
	}
	got = nil
	h.publish([]xResult{makePost("a", "3"), makePost("a", "4"), makePost("b", "5")}, now, emit)
	if !slices.Equal(got, []string{"https://x.com/i/status/5"}) {
		t.Fatalf("expected only the unrelated author: %v", got)
	}
	now = now.Add(24 * time.Hour)
	got = nil
	h.publish([]xResult{makePost("a", "6")}, now, emit)
	if !slices.Equal(got, []string{"https://x.com/i/status/6"}) {
		t.Fatalf("mute did not expire: %v", got)
	}
}

func TestYahooRealtimeSearch(t *testing.T) {
	const found = `{"id":"2134509235656614167","createdAt":1790000000,"userId":"1981","displayText":"\tSTART\tclaude\tEND\t pro の\tSTART\t1週間\tEND\t無料コード使う人いたら\tSTART\tどうぞ\tEND\t https://t.co/H6Dth8aVtG",` +
		`"urls":[{"displayUrl":"claude.ai/referral/NS6KRleuZQ…","expandedUrl":"https://claude.ai/referral/NS6KRleuZQ?s=ios","url":"https://t.co/H6Dth8aVtG"}]}`
	pages := []string{
		`{"timeline":{"head":{"totalResultsAvailable":2},"entry":[` + found + `,{"id":"not-an-id","createdAt":1790000000,"displayText":"claude"}],"mediaTweet":[]}}`,
		`{"timeline":{"head":{"totalResultsAvailable":0},"entry":[],"mediaTweet":[]}}`,
		`{"error":"maintenance"}`,
	}
	useTestTransport(t, func(req *http.Request) (int, string) {
		q := req.URL.Query()
		if req.URL.Host != "search.yahoo.co.jp" || req.URL.Path != "/realtime/api/v1/pagination" || q.Get("p") != yahooQuery || q.Get("results") != "10" || req.Header.Get("User-Agent") != browserAgent {
			t.Fatalf("not the realtime search API: %s", req.URL)
		}
		page := pages[0]
		pages = pages[1:]
		return 200, page
	})
	run := yahooRealtime()
	var got []post
	if err := run(t.Context(), func(p post) { got = append(got, p) }); err != nil || len(got) != 1 {
		t.Fatalf("want only the valid post: %+v, %v", got, err)
	}
	p := got[0]
	if it := candidate(p, p.at); p.source != "X" || p.url != "https://x.com/i/status/2134509235656614167" || strings.Contains(p.text, "\t") || it == nil || !slices.Equal(it.codes, []string{"NS6KRleuZQ"}) {
		t.Fatalf("lost the X post link, clean text or t.co target: %+v", p)
	}
	if err := run(t.Context(), func(post) { t.Fatal("empty search returned a post") }); err != nil {
		t.Fatalf("empty search counted as failure: %v", err)
	}
	if err := run(t.Context(), nil); err == nil {
		t.Fatal("response without a timeline counted as a successful scan")
	}
}

func TestXQuoteDoesNotRefreshOriginal(t *testing.T) {
	var batch []xResult
	if err := json.Unmarshal([]byte(`[{"id":"12","createdAt":"2026-10-01T09:30:00Z","text":"look at this","quotedPost":{"id":"10","createdAt":"2026-10-01T09:29:00Z","entities":{"urls":["https://claude.ai/referral/NS6KRleuZQ"]}}},{"id":"13","createdAt":"2026-10-01T09:30:00Z","quotedPost":{"id":"11","createdAt":"2026-10-01T09:00:00Z","text":"https://claude.ai/referral/012345678Q"}}]`), &batch); err != nil {
		t.Fatal(err)
	}
	now := parseTime(batch[0].CreatedAt)
	var got []string
	xHistory{}.publish(append(batch, *batch[0].QuotedPost), now, func(p post) {
		if it := candidate(p, now); it != nil {
			got = append(got, it.url, it.at.Format(time.RFC3339))
		}
	})
	if !slices.Equal(got, []string{"https://x.com/i/status/10", "2026-10-01T09:29:00Z"}) {
		t.Fatalf("lost identity, refreshed or duplicated quote: %v", got)
	}
}

func TestWeirDoesNotSearchPaidAccount(t *testing.T) {
	useTestTransport(t, func(r *http.Request) (int, string) {
		if r.URL.Path != "/v1/usage" {
			t.Fatal("attempt to spend a paid balance")
		}
		return 200, `{"data":{"tier":"t1","spendingPaused":false,"available":50,"balance":50,"freeGrant":{"remaining":50,"resetsAt":"2099-01-01T00:00:00Z"}}}`
	})
	if err := weirSource("test").run(t.Context(), nil); err == nil {
		t.Fatal("X did not signal unavailable free access")
	}
}

// At busy hours X's window opens for free accounts for a few seconds only.
// Weir mostly does not know when, or names a time past the next reopening.
func TestWeirHitsReopeningWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Hour)
		defer cancel()
		usage := fmt.Sprintf(`{"data":{"tier":"free","spendingPaused":false,"available":4500,"balance":4500,"freeGrant":{"remaining":4500,"resetsAt":%q}}}`,
			time.Now().UTC().Add(10*24*time.Hour).Format(time.RFC3339))
		const window = weirWindow + 2*time.Second // Reopenings drift.
		opened := time.Now().Add(-7 * time.Minute)
		served := make(map[time.Duration]bool)
		searches := 0
		useTestTransport(t, func(r *http.Request) (int, string) {
			if r.URL.Path == "/v1/usage" {
				return 200, usage
			}
			searches++
			switch at := time.Since(opened); {
			case at%window < 15*time.Second:
				served[at/window] = true
				return 200, `{"data":[]}`
			case at%window < time.Minute:
				return 429, `{"error":{"details":{"reason":"free_capacity"}},"parameters":{"retry_after":890}}`
			}
			return 429, `{"error":{"details":{"reason":"source_capacity"}}}`
		})
		feed := weirSource("test")
		monitor(ctx, feed, &telegram{logOnly: true, board: newStatusBoard([]source{feed})}, nil)
		// The first reopening shows the rhythm; every later one must be hit.
		for n := time.Duration(2); n <= 12; n++ {
			if !served[n] {
				t.Errorf("missed window %d", n)
			}
		}
		if searches > 80 {
			t.Errorf("%d searches in three hours", searches)
		}
	})
}

func TestWeirSearchesOnlyTheLastMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		usage := fmt.Sprintf(`{"data":{"tier":"free","spendingPaused":false,"available":4500,"balance":4500,"freeGrant":{"remaining":4500,"resetsAt":%q}}}`,
			time.Now().UTC().Add(10*24*time.Hour).Format(time.RFC3339))
		searches := 0
		useTestTransport(t, func(r *http.Request) (int, string) {
			if r.URL.Path == "/v1/usage" {
				return 200, usage
			}
			var search struct {
				Query string
				Since time.Time
			}
			if err := json.NewDecoder(r.Body).Decode(&search); err != nil || search.Query != xQuery || time.Since(search.Since) != weirXAge {
				t.Errorf("unexpected search: %+v, %v", search, err)
			}
			searches++
			return 200, `{"data":[]}`
		})
		feed := weirSource("test")
		if err := feed.run(t.Context(), func(post) {}); err != nil || searches != 1 {
			t.Fatalf("%d searches, %v", searches, err)
		}
		// 4,500 credits over ten days pay for one empty search every 3.2 minutes.
		if delay := feed.pollDelay(); delay < 3*time.Minute || delay > 4*time.Minute {
			t.Fatalf("credits would run out or go unused: every %v", delay)
		}
	})
}
