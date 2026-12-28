package main

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

const noteName = "note.com (RSS)"

var noteArticle = regexp.MustCompile(`^https://note\.com/[A-Za-z0-9_]+/n/n[0-9a-f]+$`)

// note.com's robots.txt closes its search and API but leaves tag feeds and
// articles open. A feed entry ends before most links, so each new article is
// opened once: about one a minute, and roughly half of the pass articles carry
// this tag. The feed itself can be 10 minutes old.
func noteSource() source {
	feed := feedSpec{base: &url.URL{Scheme: "https", Host: "note.com"}}
	opened := make(map[string]time.Time)
	return source{name: noteName, interval: 5 * time.Minute, run: func(ctx context.Context, emit func(post)) error {
		var listed []post
		err := fetch(ctx, http.MethodGet, "https://note.com/hashtag/claude/rss", nil, nil, func(r io.Reader) error {
			return parseFeed(r, feed, func(p post) { listed = append(listed, p) })
		})
		if err != nil {
			return err
		}
		now := time.Now()
		expired := func(at time.Time) bool { return now.Sub(at) >= noteAlertAge }
		maps.DeleteFunc(opened, func(_ string, at time.Time) bool { return expired(at) })
		for _, p := range listed {
			if _, ok := opened[p.url]; ok || expired(p.at) || !noteArticle.MatchString(p.url) {
				continue
			}
			opened[p.url] = p.at
			if !wait(ctx, time.Second/2) {
				return ctx.Err()
			}
			var page []byte
			err := fetch(ctx, http.MethodGet, p.url, nil, nil, func(r io.Reader) (err error) {
				page, err = io.ReadAll(r)
				return err
			})
			if code := statusCode(err); code == http.StatusNotFound || code == http.StatusGone {
				continue // Withdrawn since the feed was built.
			}
			if err != nil {
				return err
			}
			p.source = "note.com"
			if offer := noteOffer(string(page)); offer != "" {
				p.text, p.links = htmlContent(offer)
			}
			emit(p)
		}
		return nil
	}}
}

// noteOffer returns the paragraphs around an article's first pass link. The
// rest is about something else, and its prices or requests would trip the filters.
func noteOffer(page string) string {
	_, body, _ := strings.Cut(page, `id="note-body"`)
	_, body, _ = strings.Cut(body, ">")
	body, _, _ = strings.Cut(body, "</article>")
	blocks := strings.SplitAfter(body, "</p>")
	i := slices.IndexFunc(blocks, func(s string) bool { return strings.Contains(s, "claude.ai/referral/") })
	if i < 0 {
		return ""
	}
	return strings.Join(blocks[max(0, i-2):min(len(blocks), i+2)], "")
}
