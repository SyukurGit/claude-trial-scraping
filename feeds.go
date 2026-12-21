package main

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// Read links without visiting them. A display label may hide the real href.
func htmlContent(s string) (string, []string) {
	if !strings.ContainsAny(s, "<&") {
		return s, nil
	}
	z := html.NewTokenizer(strings.NewReader(s))
	var text strings.Builder
	var links []string
	var skip bool
	for {
		switch z.Next() {
		case html.ErrorToken:
			return strings.TrimSpace(text.String()), links
		case html.TextToken:
			if !skip {
				text.Write(z.Text())
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			tag, more := z.TagName()
			switch string(tag) {
			case "script", "style":
				skip = true
			case "br", "p", "div", "li":
				text.WriteByte(' ')
			case "a", "img":
				for more {
					var key, val []byte
					key, val, more = z.TagAttr()
					switch string(key) {
					case "href":
						links = append(links, string(val))
					case "alt":
						text.WriteByte(' ')
						text.Write(val)
					}
				}
			}
		case html.EndTagToken:
			skip = false
		}
	}
}

const alertSuffix = " (Google Alerts)"

type alertRoute struct {
	platform, variant, key string
}

func (r alertRoute) name() string { return r.platform + r.variant + alertSuffix }

var alertRoutes = [...]alertRoute{
	{"Threads", "", "RADAR_THREADS_RSS"},
	{"Threads", " link", "RADAR_THREADS_LINKS_RSS"},
	{"Threads", " bahasa", "RADAR_THREADS_OFFERS_RSS"},
	{"Facebook", "", "RADAR_FB_RSS"},
	{"Facebook", " grup", "RADAR_FB_GROUPS_RSS"},
	{"Facebook", " link grup", "RADAR_FB_LINKS_RSS"},
	{"Facebook", " grup fokus", "RADAR_FB_FOCUS_RSS"},
	{"X", "", "RADAR_X_RSS"},
	{"Reddit", "", "RADAR_REDDIT_RSS"},
	{"Komunitas bahasa", "", "RADAR_LANGUAGE_RSS"},
	{"Komunitas global", "", "RADAR_DISCOVERY_RSS"},
}

var (
	googleAlertURL = regexp.MustCompile(`^https://www\.google\.com/alerts/feeds/[0-9]+/[0-9]+$`)
	threadsPost    = regexp.MustCompile(`^/@[A-Za-z0-9._]+/post/[A-Za-z0-9_-]+(?:/|$)`)
	facebookPost   = regexp.MustCompile(`^/((?:groups/)?[A-Za-z0-9_][A-Za-z0-9_.-]*)/(posts|permalink|videos)/(?:[^/]+/)?([0-9]+|pfbid[A-Za-z0-9]+)/?$`)
	facebookGroup  = regexp.MustCompile(`^/groups/([A-Za-z0-9_][A-Za-z0-9_.-]*)/?$`)
	redditPost     = regexp.MustCompile(`^/r/[A-Za-z0-9_]+/comments/[A-Za-z0-9]+(?:/[\pL\pN_-]+(?:/(?:comment/)?[A-Za-z0-9]+)?)?/?$`)
	xStatus        = regexp.MustCompile(`^/(?:[A-Za-z0-9_]{1,15}|i/web)/status/([0-9]{1,19})/?$`)
)

// Google may wrap an indexed post and append a title slug. Never follow
// redirects or send tracking parameters and duplicate slug variants to chat.
func alertPermalink(platform, raw string) string {
	return socialPermalink(platform, indexedURL(raw))
}

func indexedURL(raw string) *url.URL {
	u := safeURL(raw)
	if u != nil && (u.Host == "www.google.com" || u.Host == "google.com") && u.Path == "/url" {
		q := u.Query()
		target := q.Get("url")
		if target == "" {
			target = q.Get("q")
		}
		u = safeURL(target)
	}
	return u
}

func socialPermalink(platform string, u *url.URL) string {
	if u == nil {
		return ""
	}
	switch u.Host {
	case "m.facebook.com", "web.facebook.com":
		u.Host = "www.facebook.com"
	case "reddit.com", "old.reddit.com":
		u.Host = "www.reddit.com"
	case "www.x.com", "twitter.com", "www.twitter.com", "mobile.twitter.com":
		u.Host = "x.com"
	}
	if !slices.Contains(postHosts[platform], u.Host) {
		return ""
	}
	switch platform {
	case "Threads":
		if path := threadsPost.FindString(u.Path); path != "" {
			return "https://www.threads.com" + strings.TrimSuffix(path, "/")
		}
	case "Facebook":
		if m := facebookPost.FindStringSubmatch(u.Path); m != nil {
			return "https://www.facebook.com/" + m[1] + "/" + m[2] + "/" + m[3] + "/"
		}
		if m := facebookGroup.FindStringSubmatch(u.Path); m != nil {
			ids := u.Query()["multi_permalinks"]
			if len(ids) == 1 && socialDigits.MatchString(ids[0]) {
				return "https://www.facebook.com/groups/" + m[1] + "/posts/" + ids[0] + "/"
			}
		}
		if u.Path == "/story.php" || u.Path == "/permalink.php" {
			q := u.Query()
			id, story := q.Get("id"), q.Get("story_fbid")
			if socialDigits.MatchString(id) && socialDigits.MatchString(story) {
				return "https://www.facebook.com/" + id + "/posts/" + story + "/"
			}
		}
	case "Reddit":
		if redditPost.MatchString(u.Path) {
			return "https://www.reddit.com" + strings.TrimSuffix(u.EscapedPath(), "/") + "/"
		}
	case "X":
		if m := xStatus.FindStringSubmatch(u.Path); m != nil {
			return "https://x.com/i/status/" + m[1]
		}
	}
	return ""
}

type feedSpec struct {
	base     *url.URL
	platform string // Dedicated Google Alerts feed, otherwise a regular forum.
}

type feedEntry struct {
	Title       string `xml:"title"`
	Description string `xml:"description"`
	Summary     string `xml:"summary"`
	Content     string `xml:"content"`
	Encoded     string `xml:"encoded"`
	Published   string `xml:"published"`
	Updated     string `xml:"updated"`
	PubDate     string `xml:"pubDate"`
	Comments    string `xml:"comments"`
	GUID        string `xml:"guid"`
	Links       []struct {
		Rel  string `xml:"rel,attr"`
		Href string `xml:"href,attr"`
		Text string `xml:",chardata"`
	} `xml:"link"`
}

func (e *feedEntry) post(feed feedSpec) post {
	p := post{source: "RSS", feedHost: feed.base.Hostname()}
	for _, raw := range []string{e.Published, e.PubDate, e.Updated} {
		if p.at = parseTime(strings.TrimSpace(raw)); !p.at.IsZero() {
			break
		}
	}
	text, links := htmlContent(strings.Join([]string{e.Title, e.Description, e.Summary, e.Content, e.Encoded}, " "))
	p.text, p.links = text, links
	if feed.platform != "" {
		p.source = feed.platform
		for _, link := range e.Links {
			if link.Rel == "" || link.Rel == "alternate" {
				raw := strings.TrimSpace(link.Href)
				if sameSource("Komunitas", feed.platform) {
					p.source, p.url = communityPost(raw)
				} else {
					p.url = alertPermalink(feed.platform, raw)
				}
				if p.url != "" {
					break
				}
			}
		}
		return p
	}
	// External story links can be pass candidates, but the original-post
	// button must always point back to the configured forum.
	add := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		u, err := feed.base.Parse(raw)
		if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
			return
		}
		if strings.EqualFold(u.Hostname(), p.feedHost) {
			if p.url == "" {
				p.url = u.String()
			}
		} else {
			p.links = append(p.links, u.String())
		}
	}
	for _, link := range e.Links {
		if link.Rel == "" || link.Rel == "alternate" {
			add(link.Href)
			add(link.Text)
		}
	}
	add(e.Comments)
	if strings.HasPrefix(e.GUID, "https://") {
		add(e.GUID)
	}
	return p
}

func parseFeed(r io.Reader, feed feedSpec, emit func(post)) error {
	d := xml.NewDecoder(r)
	var valid bool
	var entries, posts int
	for {
		tok, err := d.Token()
		if err == io.EOF && valid {
			// A forum feed whose every entry lacks a date or a link on its own host is broken, not quiet.
			if feed.platform == "" && entries > 0 && posts == 0 {
				return errors.New("entri RSS/Atom tanpa tanggal atau tautan forum")
			}
			return nil
		}
		if err != nil {
			return errors.New("respons RSS/Atom tidak sesuai")
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if !valid {
			if start.Name.Local != "feed" && start.Name.Local != "rss" {
				return errors.New("bukan RSS atau Atom")
			}
			valid = true
			continue
		}
		if start.Name.Local == "entry" || start.Name.Local == "item" {
			var entry feedEntry
			entries++
			if d.DecodeElement(&entry, &start) != nil {
				return errors.New("entri RSS/Atom rusak")
			}
			if p := entry.post(feed); p.url != "" && !p.at.IsZero() {
				posts++
				emit(p)
			}
		}
	}
}

// Google Alerts lists an entry only once its own timestamp is about half an
// hour old, so entry age alone never looks fresh. The first read after start
// is a baseline. An entry listed later is fresh from first sight while its
// own timestamp is younger than indexAge.
func arrivals(read func(context.Context, func(post)) error) func(context.Context, func(post)) error {
	type sighting struct{ at, arrived time.Time }
	var known map[string]sighting // Nil until the baseline read succeeds.
	return func(ctx context.Context, emit func(post)) error {
		var batch []post
		if err := read(ctx, func(p post) { batch = append(batch, p) }); err != nil {
			return err
		}
		now := time.Now()
		// Remember an entry that drops out until it is too old to alert, so
		// a later reappearance is not mistaken for a new one.
		next := make(map[string]sighting, len(known))
		for u, s := range known {
			if now.Sub(s.at) < indexAge {
				next[u] = s
			}
		}
		for i := range batch {
			p := &batch[i]
			s, ok := known[p.url]
			if !ok && known != nil && now.Sub(p.at) < indexAge {
				s.arrived = now
			}
			s.at = p.at
			p.arrived = s.arrived
			next[p.url] = s
		}
		known = next
		for _, p := range batch {
			emit(p)
		}
		return nil
	}
}

func feedSources() ([]source, error) {
	// The topic-specific Atom feed also covers posts pushed out of V2EX's
	// short latest-topics window between polls.
	urls := strings.Fields("https://www.v2ex.com/feed/claude.xml https://www.nodeloc.com/latest.rss " + env("RADAR_FEEDS"))
	platforms := make(map[string]alertRoute)
	for _, cfg := range alertRoutes {
		endpoint := env(cfg.key)
		if endpoint == "" {
			continue
		}
		if !googleAlertURL.MatchString(endpoint) || platforms[endpoint].platform != "" {
			return nil, errors.New(cfg.key + " harus berupa URL feed Google Alerts tersendiri")
		}
		platforms[endpoint] = cfg
		urls = append(urls, endpoint)
	}
	var feeds []source
	seen := make(map[string]bool)
	names := make(map[string]bool) // Status and statistics are keyed by name.
	for _, endpoint := range urls {
		if seen[endpoint] {
			continue
		}
		seen[endpoint] = true
		base, err := url.Parse(endpoint)
		if err != nil || base.Scheme != "https" || base.Hostname() == "" || base.User != nil || base.Port() != "" {
			return nil, errors.New("RADAR_FEEDS harus berisi URL HTTPS dipisah spasi")
		}
		route := platforms[endpoint]
		feed := feedSpec{base: base, platform: route.platform}
		name, interval := "RSS/Atom "+base.Hostname(), 3*time.Minute
		if base.Host == "www.nodeloc.com" {
			interval = time.Minute
		}
		run := func(ctx context.Context, emit func(post)) error {
			return fetch(ctx, http.MethodGet, endpoint, nil, nil, func(r io.Reader) error { return parseFeed(r, feed, emit) })
		}
		if feed.platform != "" {
			name, interval, run = route.name(), time.Minute, arrivals(run)
		} else {
			for n := 2; names[name]; n++ {
				name = "RSS/Atom " + base.Hostname() + " #" + strconv.Itoa(n)
			}
			names[name] = true
		}
		feeds = append(feeds, source{name: name, interval: interval, run: run})
	}
	return feeds, nil
}
