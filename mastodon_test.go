package main

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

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
