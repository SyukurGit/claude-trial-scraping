package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const discussionAge = 7 * 24 * time.Hour

// A request (or even an exhausted offer) is a good place to look for replies.
// Only the reply itself goes through the alert filters, never its parent's text.
var discussionTerms = regexp.MustCompile(`(?i)\b(?:guest[ -]?pass(?:es)?|claude (?:pro )?pass(?:es)?|claude(?:\.ai| pro| code)?[ /-]+referrals?|referral (?:for )?claude)\b` +
	`|\bclaude\b[^.!?;]{0,36}\b(?:invites?|free week|free trial|(?:7|seven)[ -]day trial)\b` +
	`|邀请码|邀请链接|周卡|[七7]\s*天(?:免费|试用|体验)|体验[码卡]|體驗卡|免费试用|一周免费|免费[一1七7][周天]`)

func passDiscussion(p post) bool {
	return discussionTerms.MatchString(p.text) || slices.ContainsFunc(p.links, func(link string) bool { return referral(link) != "" })
}

type discussion struct {
	id      int64
	active  int64
	checked int64
}

// One monitor goroutine owns each list. Keep only IDs and timestamps, even
// when a thread scrolls out of discovery. Never use activity as a post date.
type discussions []discussion

func (d *discussions) expire(now time.Time) {
	cutoff := now.Add(-discussionAge).Unix()
	*d = slices.DeleteFunc(*d, func(t discussion) bool { return t.active <= cutoff })
}

func (d *discussions) track(id, active int64, now time.Time) {
	if id <= 0 || id > maxSafeInteger || active <= 0 || active <= now.Add(-discussionAge).Unix() || active > now.Unix()+30 {
		return
	}
	for i := range *d {
		if t := &(*d)[i]; t.id == id {
			t.active = max(t.active, active)
			return
		}
	}
	*d = append(*d, discussion{id: id, active: active})
	if len(*d) > 3 {
		oldest := slices.MinFunc(*d, func(a, b discussion) int { return cmp.Compare(a.active, b.active) })
		i := slices.Index(*d, oldest)
		*d = slices.Delete(*d, i, i+1)
	}
}

func emitRecent(p post, now time.Time, emit func(post)) {
	if age := now.Sub(p.at); age >= -30*time.Second && age < staleAge {
		emit(p)
	}
}

type v2Entry struct {
	ID       int64           `json:"id"`
	Topic    int64           `json:"topic_id"`
	Created  int64           `json:"created"`
	Touched  int64           `json:"last_touched"`
	Deleted  json.RawMessage `json:"deleted"`
	Title    string          `json:"title"`
	Content  string          `json:"content"`
	Rendered string          `json:"content_rendered"`
}

func (e *v2Entry) post(topic int64) (post, bool) {
	if e.ID <= 0 || e.ID > maxSafeInteger || e.Created <= 0 || e.Topic != topic {
		return post{}, false
	}
	switch string(e.Deleted) {
	case "", "null", "0", "false":
	default:
		return post{}, false
	}
	const base = "https://www.v2ex.com/t/"
	id := strconv.FormatInt(e.ID, 10)
	url := base + id
	if topic != 0 {
		url = base + strconv.FormatInt(topic, 10) + "#r_" + id
	}
	text, links := htmlContent(e.Rendered)
	if e.Content != "" {
		text = e.Content
	}
	if topic == 0 {
		text = e.Title + " " + text
	}
	return post{source: "V2EX", url: url, at: time.Unix(e.Created, 0), text: text, links: links}, true
}

func v2ex(ctx context.Context, emit func(post)) error {
	var topics []v2Entry
	if err := getJSON(ctx, "https://www.v2ex.com/api/topics/latest.json", &topics); err != nil {
		return err
	}
	for i := range topics {
		if p, ok := topics[i].post(0); ok {
			emit(p)
		}
	}
	return nil
}

func v2Discussions() source {
	var threads discussions
	var discover time.Time
	// One API call per minute, plus at most 12 extra discoveries/hour when
	// following threads. Together with latest.json (40/h) this stays below 120/h.
	return source{name: "V2EX (komentar)", interval: time.Minute, run: func(ctx context.Context, emit func(post)) error {
		now := time.Now()
		threads.expire(now)
		if len(threads) == 0 || !now.Before(discover) {
			var topics []v2Entry
			if err := getJSON(ctx, "https://www.v2ex.com/api/topics/show.json?node_name=claude", &topics); err != nil {
				return err
			}
			if topics == nil {
				return errors.New("daftar topik V2EX tidak sesuai")
			}
			for i := range topics {
				e := &topics[i]
				if p, ok := e.post(0); ok && passDiscussion(p) {
					threads.track(e.ID, max(e.Created, e.Touched), now)
					emitRecent(p, now, emit)
				}
			}
			if len(threads) == 0 || now.Before(discover) {
				return nil
			}
			discover = now.Add(5 * time.Minute)
		}
		// Revisit even with unchanged reply counts: a recent reply can be edited.
		next := &threads[0]
		for i := range threads {
			if threads[i].checked < next.checked {
				next = &threads[i]
			}
		}
		next.checked = now.Unix()
		var replies []v2Entry
		endpoint := "https://www.v2ex.com/api/replies/show.json?topic_id=" + strconv.FormatInt(next.id, 10)
		if err := getJSON(ctx, endpoint, &replies); err != nil {
			return err
		}
		if replies == nil {
			return errors.New("daftar komentar V2EX tidak sesuai")
		}
		// Replies are oldest first. getJSON also caps the full response at 4 MiB.
		for i := len(replies) - 1; i >= max(0, len(replies)-100); i-- {
			if p, ok := replies[i].post(next.id); ok {
				threads.track(next.id, replies[i].Created, now)
				emitRecent(p, now, emit)
			}
		}
		return nil
	}}
}

type hnHit struct {
	ObjectID    string `json:"objectID"`
	CreatedAt   string `json:"created_at"`
	Title       string `json:"title"`
	StoryText   string `json:"story_text"`
	CommentText string `json:"comment_text"`
	URL         string `json:"url"`
}

func hackerNewsPost(hit hnHit) (post, bool) {
	at := parseTime(hit.CreatedAt)
	if !socialDigits.MatchString(hit.ObjectID) || at.IsZero() {
		return post{}, false
	}
	text, links := htmlContent(hit.Title + " " + hit.StoryText + " " + hit.CommentText)
	if hit.URL != "" {
		links = append(links, hit.URL)
	}
	return post{source: "Hacker News", url: "https://news.ycombinator.com/item?id=" + hit.ObjectID, at: at, text: text, links: links}, true
}

func hackerNews(ctx context.Context, emit func(post)) error {
	since := strconv.FormatInt(time.Now().Add(-staleAge).Unix(), 10)
	queries := []string{"query=%22claude.ai%2Freferral%22&hitsPerPage=20", "query=claude&numericFilters=created_at_i%3E" + since + "&hitsPerPage=100"}
	seen := make(map[string]bool)
	for _, query := range queries {
		endpoint := "https://hn.algolia.com/api/v1/search_by_date?" + query + "&attributesToHighlight=none&attributesToRetrieve=objectID,created_at,title,story_text,comment_text,url"
		var result struct {
			Hits []hnHit `json:"hits"`
		}
		if err := getJSON(ctx, endpoint, &result); err != nil {
			return err
		}
		if result.Hits == nil {
			return errors.New("hasil pencarian Hacker News tidak sesuai")
		}
		for _, hit := range result.Hits {
			if seen[hit.ObjectID] {
				continue
			}
			if p, ok := hackerNewsPost(hit); ok {
				seen[hit.ObjectID] = true
				emit(p)
			}
		}
	}
	return nil
}

func hnDiscussions() source {
	var threads discussions
	return source{name: "Hacker News (komentar)", interval: 2 * time.Minute, run: func(ctx context.Context, emit func(post)) error {
		now := time.Now()
		threads.expire(now)
		seen := make(map[string]bool)
		const base = "https://hn.algolia.com/api/v1/search_by_date?attributesToHighlight=none&attributesToRetrieve=objectID,story_id,created_at,title,story_text,comment_text,url&numericFilters=created_at_i%3E"
		search := func(query string, window time.Duration, replies bool) error {
			var result struct {
				Hits []struct {
					hnHit
					StoryID int64 `json:"story_id"`
				} `json:"hits"`
			}
			endpoint := base + strconv.FormatInt(now.Add(-window).Unix(), 10) + "&" + query
			if err := getJSON(ctx, endpoint, &result); err != nil {
				return err
			}
			if result.Hits == nil {
				return errors.New("hasil pencarian Hacker News tidak sesuai")
			}
			for i := range result.Hits {
				h := &result.Hits[i]
				if h.StoryID <= 0 || h.StoryID > maxSafeInteger || seen[h.ObjectID] {
					continue
				}
				if replies && (h.CommentText == "" || !slices.ContainsFunc(threads, func(t discussion) bool { return t.id == h.StoryID })) {
					continue
				}
				p, ok := hackerNewsPost(h.hnHit)
				if !ok || !replies && !passDiscussion(p) {
					continue
				}
				seen[h.ObjectID] = true
				threads.track(h.StoryID, p.at.Unix(), now)
				emitRecent(p, now, emit)
			}
			return nil
		}
		// A pass request in a comment can bring an older story back into scope.
		for _, query := range []string{
			"tags=story&query=claude&hitsPerPage=50",
			"query=claude%20guest%20pass&hitsPerPage=20",
			"query=claude%20%22referral%22&hitsPerPage=20",
		} {
			if err := search(query, discussionAge, false); err != nil {
				return err
			}
		}
		if len(threads) == 0 {
			return nil
		}
		// Batch story tags as an OR. No keyword filter: a reply can just be an href.
		tags := make([]string, len(threads))
		for i, t := range threads {
			tags[i] = "story_" + strconv.FormatInt(t.id, 10)
		}
		return search("tags=comment,("+strings.Join(tags, ",")+")&hitsPerPage=100", staleAge, true)
	}}
}
