package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"
)

// The logged-out search page embeds its first result page as JSON: about
// 20-30 posts mixing top and recent results. A caption may shorten a link;
// text fragments and the link preview keep the full target.
type threadsWebPost struct {
	Code    string `json:"code"`
	TakenAt int64  `json:"taken_at"`
	User    struct {
		Username string `json:"username"`
	} `json:"user"`
	Caption struct {
		Text string `json:"text"`
	} `json:"caption"`
	AltText string `json:"accessibility_caption"`
	Info    struct {
		Preview struct {
			URL string `json:"url"`
		} `json:"link_preview_attachment"`
		Fragments struct {
			List []struct {
				Link struct {
					URI string `json:"uri"`
				} `json:"link_fragment"`
			} `json:"fragments"`
		} `json:"text_fragments"`
		Share struct {
			Quoted   *threadsWebPost `json:"quoted_post"`
			Reposted *threadsWebPost `json:"reposted_post"`
		} `json:"share_info"`
	} `json:"text_post_app_info"`
}

func threadsWeb() func(context.Context, func(post)) error {
	// Fresh offers surfaced most often for the first query.
	queries := [...]string{"claude guest pass", "claude referral", "claude guest pass", "claude invite"}
	var polls int
	return func(ctx context.Context, emit func(post)) error {
		q := queries[polls%len(queries)]
		polls++
		// Without browser navigation headers Meta serves an empty shell.
		headers := http.Header{
			"User-Agent":                {browserAgent},
			"Accept":                    {"text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"},
			"Accept-Language":           {"en-US,en;q=0.9"},
			"Sec-Fetch-Dest":            {"document"},
			"Sec-Fetch-Mode":            {"navigate"},
			"Sec-Fetch-Site":            {"none"},
			"Sec-Fetch-User":            {"?1"},
			"Upgrade-Insecure-Requests": {"1"},
		}
		endpoint := "https://www.threads.com/search?" + url.Values{"q": {q}, "serp_type": {"default"}}.Encode()
		return fetch(ctx, http.MethodGet, endpoint, headers, nil, func(r io.Reader) error {
			page, err := io.ReadAll(r)
			if err != nil {
				return err
			}
			return threadsSearchPage(page, emit)
		})
	}
}

// A page without searchResults is the shell served to unrecognized clients,
// not an empty search, so it must count as a failed scan.
func threadsSearchPage(page []byte, emit func(post)) error {
	const key = `"searchResults":`
	i := bytes.Index(page, []byte(key+"{"))
	if i < 0 {
		return errors.New("halaman pencarian Threads tanpa data")
	}
	var results struct {
		Edges []struct {
			Node struct {
				Thread struct {
					Items []struct {
						Post threadsWebPost `json:"post"`
					} `json:"thread_items"`
				} `json:"thread"`
			} `json:"node"`
		} `json:"edges"`
	}
	if json.NewDecoder(bytes.NewReader(page[i+len(key):])).Decode(&results) != nil {
		return errors.New("hasil pencarian Threads tidak sesuai")
	}
	seen := make(map[string]bool)
	var publish func(*threadsWebPost)
	publish = func(p *threadsWebPost) {
		for _, shared := range [...]*threadsWebPost{p.Info.Share.Quoted, p.Info.Share.Reposted} {
			if shared != nil {
				publish(shared)
			}
		}
		path := "/@" + p.User.Username + "/post/" + p.Code
		if threadsPost.FindString(path) != path || p.TakenAt <= 0 || seen[path] {
			return
		}
		seen[path] = true
		var links []string
		for _, fragment := range p.Info.Fragments.List {
			if fragment.Link.URI != "" {
				links = append(links, fragment.Link.URI)
			}
		}
		if p.Info.Preview.URL != "" {
			links = append(links, p.Info.Preview.URL)
		}
		emit(post{source: "Threads", url: "https://www.threads.com" + path, at: time.Unix(p.TakenAt, 0), text: p.Caption.Text + " " + p.AltText, links: links})
	}
	for _, edge := range results.Edges {
		for j := range edge.Node.Thread.Items {
			publish(&edge.Node.Thread.Items[j].Post)
		}
	}
	return nil
}
