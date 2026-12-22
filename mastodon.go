package main

import (
	"context"
	"regexp"
	"strings"
)

var mastodonAccount = regexp.MustCompile(`^[\w.-]+(?:@[\w.-]+)?$`)

type mastodonStatus struct {
	ID         string `json:"id"`
	CreatedAt  string `json:"created_at"`
	Visibility string `json:"visibility"`
	Account    struct {
		Acct string `json:"acct"`
	} `json:"account"`
	Content string `json:"content"`
	Spoiler string `json:"spoiler_text"`
	Media   []struct {
		Description string `json:"description"`
	} `json:"media_attachments"`
	Card struct {
		URL string `json:"url"`
	} `json:"card"`
	Reblog *mastodonStatus `json:"reblog"`
}

func mastodonPost(status *mastodonStatus) (post, bool) {
	for status.Reblog != nil {
		status = status.Reblog
	}
	acct := status.Account.Acct
	at := parseTime(status.CreatedAt)
	if status.Visibility != "public" || !socialDigits.MatchString(status.ID) || !mastodonAccount.MatchString(acct) || at.IsZero() {
		return post{}, false
	}
	content, links := htmlContent(status.Content)
	if status.Card.URL != "" {
		links = append(links, status.Card.URL)
	}
	var text strings.Builder
	text.WriteString(status.Spoiler)
	text.WriteByte(' ')
	text.WriteString(content)
	for _, media := range status.Media {
		text.WriteByte(' ')
		text.WriteString(media.Description)
	}
	// Federated originals can have arbitrary hosts; always open their local view.
	return post{source: "Mastodon", url: "https://mastodon.social/@" + acct + "/" + status.ID, at: at, text: text.String(), links: links}, true
}

func mastodon(ctx context.Context, emit func(post)) error {
	var statuses []mastodonStatus
	const timeline = "https://mastodon.social/api/v1/timelines/tag/claude?limit=40&any[]=claudeai&any[]=claudepro&any[]=claudecode"
	if err := getJSON(ctx, timeline, &statuses); err != nil {
		return err
	}
	for i := range statuses {
		if p, ok := mastodonPost(&statuses[i]); ok {
			emit(p)
		}
	}
	return nil
}
