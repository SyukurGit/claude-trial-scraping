package main

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
)

const searchURL = "https://api.bsky.app/xrpc/app.bsky.feed.searchPosts?sort=latest&limit=100&q="

var (
	profileDID = regexp.MustCompile(`^did:[a-z0-9]+:[a-zA-Z0-9._:%-]+$`)
	recordKey  = regexp.MustCompile(`^[a-zA-Z0-9._:~-]{1,512}$`)
)

type bskyMedia struct {
	External struct{ URI string }
	Images   []struct{ Alt string }
	Alt      string
	Media    *bskyMedia
}

type bskyRecord struct {
	Text, CreatedAt string
	Embed           *bskyMedia
	Facets          []struct{ Features []struct{ URI string } }
}

func blueskyPost(did, key string, at time.Time, record *bskyRecord) post {
	if at.IsZero() {
		at = parseTime(record.CreatedAt)
	}
	p := post{source: "Bluesky", at: at, text: record.Text}
	if media := record.Embed; media != nil {
		if media.Media != nil {
			media = media.Media
		}
		if uri := media.External.URI; uri != "" {
			p.links = append(p.links, uri)
		}
		if media.Alt != "" {
			p.text += " " + media.Alt
		}
		for _, image := range media.Images {
			if image.Alt != "" {
				p.text += " " + image.Alt
			}
		}
	}
	for _, facet := range record.Facets {
		for _, feature := range facet.Features {
			if feature.URI != "" {
				p.links = append(p.links, feature.URI)
			}
		}
	}
	if profileDID.MatchString(did) && recordKey.MatchString(key) && key != "." && key != ".." {
		p.url = "https://bsky.app/profile/" + did + "/post/" + key
	}
	return p
}

// AppView rejects a since filter on domain searches. candidate checks the
// post's original createdAt locally, not the time it appeared in the index.
func blueskySearch(name, query string) source {
	return source{name: name, interval: time.Minute, run: func(ctx context.Context, emit func(post)) error {
		var result struct {
			Posts []struct {
				URI    string
				Record *bskyRecord
			}
		}
		if err := getJSON(ctx, searchURL+query, &result); err != nil {
			return err
		}
		if result.Posts == nil {
			return errors.New("indeks Bluesky tidak sesuai")
		}
		for _, hit := range result.Posts {
			uri, ok := strings.CutPrefix(hit.URI, "at://")
			if !ok || hit.Record == nil {
				continue
			}
			if did, key, ok := strings.Cut(uri, "/app.bsky.feed.post/"); ok {
				emit(blueskyPost(did, key, time.Time{}, hit.Record))
			}
		}
		return nil
	}}
}
