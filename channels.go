package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/html"
)

var channelName = regexp.MustCompile(`^[a-z][a-z0-9_]{3,31}$`)

func channelSources() ([]source, error) {
	var feeds []source
	seen := make(map[string]bool)
	for _, raw := range strings.Fields(env("RADAR_TG_CHANNELS")) {
		name := strings.ToLower(strings.TrimPrefix(raw, "@"))
		if !channelName.MatchString(name) {
			return nil, errors.New("RADAR_TG_CHANNELS: pisahkan username kanal publik dengan spasi")
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		feeds = append(feeds, source{name: "Telegram @" + name, interval: time.Minute, run: func(ctx context.Context, emit func(post)) error {
			return fetch(ctx, http.MethodGet, "https://t.me/s/"+name, nil, nil, func(r io.Reader) error {
				return parseChannel(r, name, emit)
			})
		}})
	}
	return feeds, nil
}

// Include the post's own forum card, never a bio, reply or unrelated ad.
func parseChannel(r io.Reader, name string, emit func(post)) error {
	z := html.NewTokenizer(r)
	var p post
	var card bool
	var depth, bodyDepth, count int
	var body strings.Builder
	for {
		kind := z.Next()
		if kind == html.ErrorToken {
			if z.Err() != io.EOF || count == 0 || depth != 0 {
				return errors.New("pratinjau kanal Telegram kosong atau tidak lengkap")
			}
			return nil
		}
		if bodyDepth != 0 {
			body.Write(z.Raw())
		}
		if kind != html.StartTagToken && kind != html.EndTagToken {
			continue
		}
		tag, more := z.TagName()
		if string(tag) == "a" && depth > 0 && bodyDepth == 0 {
			card = false
			if kind == html.StartTagToken {
				var href, classes string
				for more {
					k, v, next := z.TagAttr()
					more = next
					switch string(k) {
					case "href":
						href = string(v)
					case "class":
						classes = string(v)
					}
				}
				if strings.Contains(" "+classes+" ", " tgme_widget_message_link_preview ") {
					card = forumPost(href) != ""
				}
			}
			continue
		}
		if kind == html.EndTagToken {
			if depth == 0 || string(tag) != "div" {
				continue
			}
			if depth == bodyDepth {
				bodyDepth = 0
			}
			depth--
			if depth == 0 {
				if !p.at.IsZero() {
					p.text, p.links = htmlContent(body.String())
					emit(p)
					count++
				}
				p = post{}
				card = false
				body.Reset()
			}
			continue
		}
		if string(tag) != "div" && string(tag) != "time" {
			continue
		}
		var path, classes, datetime string
		for more {
			var key, val []byte
			key, val, more = z.TagAttr()
			switch string(key) {
			case "data-post":
				path = string(val)
			case "class":
				classes = string(val)
			case "datetime":
				datetime = string(val)
			}
		}
		if string(tag) == "time" {
			if depth > 0 && bodyDepth == 0 && datetime != "" {
				p.at = parseTime(datetime)
			}
			continue
		}
		if depth == 0 {
			channel, id, ok := strings.Cut(path, "/")
			if !ok || !strings.EqualFold(channel, name) || !socialDigits.MatchString(id) {
				continue
			}
			p.source, p.url = "Telegram", "https://t.me/"+name+"/"+id
		}
		depth++
		classes = " " + classes + " "
		// A reply quotes the parent message with the same class; it is not this post.
		if bodyDepth == 0 && (strings.Contains(classes, " tgme_widget_message_text ") && !strings.Contains(classes, " js-message_reply_text ") ||
			card && (strings.Contains(classes, " link_preview_title ") || strings.Contains(classes, " link_preview_description "))) {
			bodyDepth = depth
			body.WriteByte(' ')
		}
	}
}
