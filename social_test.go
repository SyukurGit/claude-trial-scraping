package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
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
	original := xResult{ID: "123", CreatedAt: "2026-10-01T10:00:00Z", Text: "I have 3 guest passes for Claude Pro https://t.co/abc"}
	p, ok := xPost(&original)
	if it := candidate(p, now); !ok || it == nil || len(it.codes) != 0 {
		t.Fatalf("t.co alone should give a text-only offer, got %+v", it)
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
		if got, _ := freeWeirLimit(free, now.Add(tc.after), 1, false); got != tc.want {
			t.Errorf("after %s: got %d, want %d", tc.after, got, tc.want)
		}
	}
	if got, pace := freeWeirLimit(free, now, 1, true); got != 1 || pace != 30*time.Minute {
		t.Fatalf("X must leave four credits for Reddit: %d, %s", got, pace)
	}
	if got, pace := freeWeirLimit(free, now, 3, true); got != 1 || pace != 15*time.Minute {
		t.Fatalf("Reddit must leave two credits for X: %d, %s", got, pace)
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
		if got, _ := freeWeirLimit(u, now, 1, false); got != 0 {
			t.Errorf("%s: expected no search, got limit %d", tc.name, got)
		}
	}
	free.ReferralCredits.Remaining = 5000
	free.Balance, free.Available = 5006, 5006
	if got, _ := freeWeirLimit(free, now, 1, false); got != 1 {
		t.Errorf("referral credits must not raise free grant limit, got %d", got)
	}
}

func TestSocialMastodonBoost(t *testing.T) {
	now := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	var status mastodonStatus
	if err := json.Unmarshal([]byte(`{
		"id":"123", "created_at":"2026-10-01T10:00:00Z", "visibility":"public",
		"account":{"acct":"alice@example.org"},
		"content":"<p><a href=\"https://claude.ai/referral/aB0-cD_e12?s=ios&amp;e=web\"><span>claude.ai/referral/aB0…</span></a></p>"
	}`), &status); err != nil {
		t.Fatal(err)
	}
	p, ok := mastodonPost(&status)
	if !ok || p.url != "https://mastodon.social/@alice@example.org/123" {
		t.Fatalf("Mastodon post: %+v", p)
	}
	it := candidate(p, now)
	plain := candidate(post{source: "Threads", url: "https://www.threads.com/@test/post/xyz", at: now, text: "https://claude.ai/referral/aB0-cD_e12"}, now)
	if it == nil || plain == nil || !slices.Equal(it.keys, plain.keys) {
		t.Fatalf("expected original href, got %+v", it)
	}
	boost, ok := mastodonPost(&mastodonStatus{CreatedAt: "2026-10-01T10:30:01Z", Reblog: &status})
	if !ok || !boost.at.Equal(now) || candidate(boost, now.Add(1801*time.Second)) != nil {
		t.Fatalf("boost refreshed original: %+v", boost)
	}
	status.Visibility = "private"
	if _, ok := mastodonPost(&status); ok {
		t.Fatal("accepted private post")
	}
	status.Visibility = "public"
	status.Account.Acct = "alice@example.org/fake"
	if _, ok := mastodonPost(&status); ok {
		t.Fatal("accepted malformed account")
	}
}

func TestSocialSourcesConfiguration(t *testing.T) {
	for _, key := range []string{"RADAR_WEIR_KEY", "RADAR_WEIR_REDDIT_KEY", "RADAR_THREADS_TOKEN", "RADAR_FB_PAGES", "RADAR_FB_TOKEN", "RADAR_REDDIT_ID", "RADAR_REDDIT_SECRET", "RADAR_REDDIT_USER"} {
		t.Setenv(key, "")
	}
	if _, err := socialSources(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RADAR_FB_TOKEN", "token")
	for _, pages := range []string{"", "12,", "12,not-a-page"} {
		t.Setenv("RADAR_FB_PAGES", pages)
		if _, err := socialSources(); err == nil {
			t.Errorf("accepted invalid pages %q", pages)
		}
	}
	t.Setenv("RADAR_FB_PAGES", "12, 34,12")
	t.Setenv("RADAR_REDDIT_ID", "id")
	t.Setenv("RADAR_REDDIT_SECRET", "secret")
	if _, err := socialSources(); err == nil {
		t.Fatal("accepted incomplete Reddit configuration")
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
