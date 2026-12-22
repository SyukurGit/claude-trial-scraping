package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	xQuery         = `(url:claude.ai/referral OR "claude.ai/referral" OR (Claude ("guest pass" OR "guest passes" OR "free week" OR "7 hari") ("I have" OR sharing OR FCFS OR bagi))) -filter:retweets`
	redditQuery    = `url:claude.ai/referral OR "claude.ai/referral" OR (Claude AND ("guest pass" OR "guest passes" OR "free week" OR "7 hari gratis"))`
	weirInterval   = 20 * time.Minute
	weirXAge       = time.Minute // Passes on X are claimed before a later alert helps.
	weirUsageURL   = "https://api.weirapp.io/v1/usage"
	maxSafeInteger = 1<<53 - 1

	// Logged-out pages expect a browser. Yahoo indexes the t.co target, so url:
	// finds Japanese posts linking a pass whatever their wording.
	browserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36"
	yahooQuery   = "url:claude.ai/referral"
)

var (
	errWeirUsage    = errors.New("cek kuota Weir")
	socialDigits    = regexp.MustCompile(`^[0-9]+$`)
	mastodonAccount = regexp.MustCompile(`^[\w.-]+(?:@[\w.-]+)?$`)
	yahooHighlight  = strings.NewReplacer("\tSTART\t", "", "\tEND\t", "")
)

func socialSources() ([]source, error) {
	feeds := []source{
		{name: "Mastodon", interval: time.Minute, run: mastodon},
		{name: "Threads (Fediverse)", interval: time.Minute, run: threadsFederated},
		// Meta answered 429 after about 1,400 searches in 12 hours at 30s.
		{name: "Threads (web)", interval: 2 * time.Minute, run: threadsWeb()},
		{name: "X (Yahoo JP)", interval: 15 * time.Second, run: yahooRealtime()},
		{name: "V2EX", interval: 90 * time.Second, run: v2ex},
		{name: "Hacker News", interval: 45 * time.Second, run: hackerNews},
	}
	xKey, redditKey := env("RADAR_WEIR_KEY"), env("RADAR_WEIR_REDDIT_KEY")
	shared := xKey != "" && redditKey != ""
	if xKey != "" {
		feeds = append(feeds, weirSource("X", xKey, 1, shared, weirX()))
	}
	if redditKey != "" {
		feeds = append(feeds, weirSource("Reddit", redditKey, 3, shared, weirReddit))
	}
	if token := env("RADAR_THREADS_TOKEN"); token != "" {
		feeds = append(feeds, source{name: "Threads", interval: 50 * time.Second, run: threads(token)})
	}
	pages, token := env("RADAR_FB_PAGES"), env("RADAR_FB_TOKEN")
	if pages != "" || token != "" {
		seen := make(map[string]bool)
		for raw := range strings.SplitSeq(pages, ",") {
			page := strings.TrimSpace(raw)
			if token == "" || !socialDigits.MatchString(page) {
				return nil, errors.New("Facebook membutuhkan RADAR_FB_TOKEN dan RADAR_FB_PAGES berisi ID numerik dipisah koma")
			}
			if !seen[page] {
				seen[page] = true
				feeds = append(feeds, source{name: "Facebook " + page, interval: time.Minute, run: facebook(page, token)})
			}
		}
	}
	if key, groups := env("RADAR_BOX_KEY"), env("RADAR_FB_BOX_GROUPS"); key != "" || groups != "" {
		feed, err := boxFacebookSource(key, groups)
		if err != nil {
			return nil, err
		}
		feeds = append(feeds, feed)
	}
	id, secret, user := env("RADAR_REDDIT_ID"), env("RADAR_REDDIT_SECRET"), env("RADAR_REDDIT_USER")
	if id != "" || secret != "" || user != "" {
		if id == "" || secret == "" || user == "" {
			return nil, errors.New("Reddit membutuhkan RADAR_REDDIT_ID, RADAR_REDDIT_SECRET dan RADAR_REDDIT_USER")
		}
		feeds = append(feeds, source{name: "Reddit", interval: 15 * time.Second, run: reddit(id, secret, user)})
	}
	return feeds, nil
}

type weirUsage struct {
	Tier           string `json:"tier"`
	SpendingPaused *bool  `json:"spendingPaused"`
	Available      int64  `json:"available"`
	Balance        int64  `json:"balance"`
	FreeGrant      struct {
		Remaining int64  `json:"remaining"`
		ResetsAt  string `json:"resetsAt"`
	} `json:"freeGrant"`
	ReferralCredits struct {
		Remaining int64 `json:"remaining"`
	} `json:"referralCredits"`
}

// Both keys draw from the same workspace. Return the affordable page size
// and the time one credit must cover for this source until the monthly reset.
func freeWeirLimit(usage weirUsage, now time.Time, price int64, shared bool) (int, time.Duration) {
	// Paid packs may be debited first. Require an explicit active free tier and account for every credit.
	grant, referral := usage.FreeGrant, usage.ReferralCredits.Remaining
	if usage.Tier != "free" || usage.SpendingPaused == nil || *usage.SpendingPaused ||
		grant.Remaining < 2 || grant.Remaining > maxSafeInteger || usage.Available < 2 || usage.Available > maxSafeInteger ||
		referral < 0 || referral > maxSafeInteger-grant.Remaining || usage.Balance != grant.Remaining+referral {
		return 0, 0
	}
	untilReset := parseTime(grant.ResetsAt).Sub(now)
	if untilReset <= 0 {
		return 0, 0
	}
	left := min(grant.Remaining, usage.Available)
	if shared {
		// Reserve the next X (2) and Reddit (4) searches before splitting
		// the surplus. Even simultaneous usage reads cannot double-spend it.
		if left >= 6 {
			left = 1 + price + (left-6)/2
		} else if price == 3 {
			return 0, 0
		}
	}
	if left < 1+price {
		return 0, 0
	}
	futurePolls := int64((untilReset - 1) / weirInterval)
	limit := min(5, max(1, (left-(1+price)*futurePolls-1)/price))
	return int(limit), untilReset / time.Duration(left)
}

type xResult struct {
	ID        string `json:"id"`
	CreatedAt string `json:"createdAt"`
	Text      string `json:"text"`
	Author    struct {
		ID string `json:"id"`
	} `json:"author"`
	Entities struct {
		URLs []string `json:"urls"`
	} `json:"entities"`
	RetweetedPost *xResult `json:"retweetedPost"`
	QuotedPost    *xResult `json:"quotedPost"`
}

func validXID(id string) bool {
	return len(id) <= 19 && socialDigits.MatchString(id)
}

func xPost(result *xResult) (post, bool) {
	for result.RetweetedPost != nil {
		result = result.RetweetedPost
	}
	at := parseTime(result.CreatedAt)
	if !validXID(result.ID) || at.IsZero() {
		return post{}, false
	}
	return post{source: "X", url: "https://x.com/i/status/" + result.ID, at: at, text: result.Text, links: result.Entities.URLs}, true
}

// A few spare passes are normal. Suppress accounts posting more than three
// separate referral posts per day, without counting repeat search hits.
type xHistory map[string]map[string]time.Time

func (h xHistory) publish(results []xResult, now time.Time, emit func(post)) {
	for id, posts := range h {
		for address, at := range posts {
			if now.Sub(at) >= 24*time.Hour {
				delete(posts, address)
			}
		}
		if len(posts) == 0 {
			delete(h, id)
		}
	}
	type entry struct {
		author string
		p      post
	}
	batch := make([]entry, 0, len(results))
	add := func(result *xResult) {
		for result.RetweetedPost != nil {
			result = result.RetweetedPost
		}
		p, ok := xPost(result)
		if !ok {
			return
		}
		// A quote can itself be one of the (at most five) search hits.
		if slices.ContainsFunc(batch, func(e entry) bool { return e.p.url == p.url }) {
			return
		}
		id := result.Author.ID
		batch = append(batch, entry{id, p})
		if id != "" {
			if it := candidate(p, now); it != nil && len(it.codes) > 0 {
				if h[id] == nil {
					h[id] = make(map[string]time.Time)
				}
				h[id][p.url] = p.at
			}
		}
	}
	for i := range results {
		result := &results[i]
		for result.RetweetedPost != nil {
			result = result.RetweetedPost
		}
		add(result)
		// Keep the author's own timestamp, link and spam history, not the quoting post's.
		if quote := result.QuotedPost; quote != nil && quote.ID != result.ID {
			add(quote)
		}
	}
	for _, row := range batch {
		if len(h[row.author]) <= 3 {
			emit(row.p)
		}
	}
}

type weirSearch func(context.Context, http.Header, time.Time, int, func(post)) (int, error)

func weirSource(name, key string, price int64, shared bool, search weirSearch) source {
	headers := http.Header{"Authorization": {"Bearer " + key}}
	// The monitor owns the rolling cost. Telegram reads only the published delay.
	average := 1.0
	var delay atomic.Int64
	delay.Store(int64(weirInterval))
	feed := source{name: name + " (Weir Free)", interval: weirInterval}
	feed.pollDelay = func() time.Duration { return time.Duration(delay.Load()) }
	feed.run = func(ctx context.Context, emit func(post)) error {
		var usage struct {
			Data weirUsage `json:"data"`
		}
		if err := request(ctx, http.MethodGet, weirUsageURL, headers, nil, &usage); err != nil {
			return fmt.Errorf("%w: %w", errWeirUsage, err)
		}
		now := time.Now().UTC()
		limit, perCredit := freeWeirLimit(usage.Data, now, price, shared)
		if limit == 0 {
			return errors.New("pencarian dilewati: perlu akun Weir Free aktif dengan kuota gratis yang cukup")
		}
		count, err := search(ctx, headers, now, limit, emit)
		if err != nil {
			return err
		}
		// A successful search costs one credit plus every returned result,
		// even duplicates and posts later discarded by the referral filter.
		average += (float64(1+int64(count)*price) - average) / 8
		next := time.Duration(float64(perCredit) * average)
		next = (next + time.Minute - 1) / time.Minute * time.Minute
		delay.Store(int64(max(10*time.Minute, next)))
		return nil
	}
	return feed
}

func weirX() weirSearch {
	history := make(xHistory)
	params := struct {
		Query   string `json:"query"`
		Sort    string `json:"sort"`
		Limit   int    `json:"limit"`
		SinceID string `json:"sinceId,omitempty"`
		Since   string `json:"since"`
	}{Query: xQuery, Sort: "latest"}
	return func(ctx context.Context, headers http.Header, now time.Time, limit int, emit func(post)) (int, error) {
		params.Limit = limit
		params.Since = now.Add(-staleAge).Format(time.RFC3339Nano)
		var results struct {
			Data []xResult `json:"data"`
		}
		if err := postJSON(ctx, "https://api.weirapp.io/v1/x/search", headers, &params, &results); err != nil {
			return 0, err
		}
		if results.Data == nil {
			return 0, errors.New("hasil pencarian X tidak sesuai")
		}
		history.publish(results.Data, now, emit)
		if len(results.Data) > 0 && validXID(results.Data[0].ID) {
			params.SinceID = results.Data[0].ID
		}
		return len(results.Data), nil
	}
}

func weirReddit(ctx context.Context, headers http.Header, _ time.Time, limit int, emit func(post)) (int, error) {
	params := struct {
		Query string `json:"query"`
		Sort  string `json:"sort"`
		Time  string `json:"time"`
		Limit int    `json:"limit"`
	}{redditQuery, "new", "hour", limit}
	var results struct {
		Data []struct {
			Permalink string `json:"permalink"`
			CreatedAt string `json:"createdAt"`
			Title     string `json:"title"`
			SelfText  string `json:"selftext"`
			Link      string `json:"urlOverriddenByDest"`
			Crosspost string `json:"crosspostParent"`
			Removed   string `json:"removedByCategory"`
		} `json:"data"`
	}
	if err := postJSON(ctx, "https://api.weirapp.io/v1/reddit/search", headers, &params, &results); err != nil {
		return 0, err
	}
	if results.Data == nil {
		return 0, errors.New("hasil pencarian Reddit tidak sesuai")
	}
	for i := range results.Data {
		entry := &results.Data[i]
		if !strings.HasPrefix(entry.Permalink, "/r/") || entry.Crosspost != "" || entry.Removed != "" {
			continue
		}
		at := parseTime(entry.CreatedAt)
		if at.IsZero() {
			continue
		}
		p := post{source: "Reddit", url: "https://www.reddit.com" + entry.Permalink, at: at, text: entry.Title + " " + entry.SelfText}
		if entry.Link != "" {
			p.links = []string{entry.Link}
		}
		emit(p)
	}
	return len(results.Data), nil
}

type yahooEntry struct {
	ID        string `json:"id"`
	CreatedAt int64  `json:"createdAt"`
	UserID    string `json:"userId"`
	Text      string `json:"displayText"`
	URLs      []struct {
		Expanded string `json:"expandedUrl"`
	} `json:"urls"`
}

// yahooRealtime reads Yahoo! JAPAN realtime search, which lists Japanese posts
// on X about 8 seconds after posting without login. Its page polls this JSON
// API; the HTML is 25 times larger and hides the newest post in a "best" slot.
func yahooRealtime() func(context.Context, func(post)) error {
	history := make(xHistory)
	endpoint := "https://search.yahoo.co.jp/realtime/api/v1/pagination?" + url.Values{"p": {yahooQuery}, "rkf": {"3"}, "b": {"0"}, "results": {"10"}}.Encode()
	headers := http.Header{"User-Agent": {browserAgent}, "Accept": {"application/json"}}
	return func(ctx context.Context, emit func(post)) error {
		var page struct {
			Timeline *struct {
				Entry []yahooEntry `json:"entry"`
			} `json:"timeline"`
		}
		if err := request(ctx, http.MethodGet, endpoint, headers, nil, &page); err != nil {
			return err
		}
		if page.Timeline == nil {
			return errors.New("hasil pencarian Yahoo tidak sesuai")
		}
		// Weir's shape: both X routes share x.com/i/status URLs, so alerts
		// dedupe, and the same mass-posting filter applies.
		results := make([]xResult, len(page.Timeline.Entry))
		for i := range page.Timeline.Entry {
			entry, result := &page.Timeline.Entry[i], &results[i]
			result.ID, result.Text, result.Author.ID = entry.ID, yahooHighlight.Replace(entry.Text), entry.UserID
			if entry.CreatedAt > 0 {
				result.CreatedAt = time.Unix(entry.CreatedAt, 0).UTC().Format(time.RFC3339)
			}
			for _, link := range entry.URLs {
				if link.Expanded != "" {
					result.Entities.URLs = append(result.Entities.URLs, link.Expanded)
				}
			}
		}
		history.publish(results, time.Now(), emit)
		return nil
	}
}

type mastodonStatus struct {
	ID         string `json:"id"`
	URL        string `json:"url"`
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
	// A remote status only counts as Threads when the account and canonical
	// permalink agree. A mention or a link shared by someone else isn't enough.
	if user, host, ok := strings.Cut(acct, "@"); ok && (host == "threads.net" || host == "threads.com") {
		if link := socialPermalink("Threads", safeURL(status.URL)); link != "" {
			author, _, _ := strings.Cut(strings.TrimPrefix(link, "https://www.threads.com/@"), "/")
			if strings.EqualFold(author, user) {
				return post{source: "Threads", url: link, at: at, text: text.String(), links: links}, true
			}
		}
	}
	// Federated originals can have arbitrary hosts; always open their local view.
	return post{source: "Mastodon", url: "https://mastodon.social/@" + acct + "/" + status.ID, at: at, text: text.String(), links: links}, true
}

func mastodon(ctx context.Context, emit func(post)) error {
	return mastodonTimeline(ctx, "claude?limit=40&any[]=claudeai&any[]=claudepro&any[]=claudecode", emit)
}

func threadsFederated(ctx context.Context, emit func(post)) error {
	// Complement the four existing Claude tags without polling them twice.
	return mastodonTimeline(ctx, "anthropic?remote=true&limit=40&any[]=guestpass&any[]=aithreads&any[]=claudemax", func(p post) {
		if p.source == "Threads" {
			emit(p)
		}
	})
}

func mastodonTimeline(ctx context.Context, tags string, emit func(post)) error {
	var statuses []mastodonStatus
	if err := getJSON(ctx, "https://mastodon.social/api/v1/timelines/tag/"+tags, &statuses); err != nil {
		return err
	}
	for i := range statuses {
		if p, ok := mastodonPost(&statuses[i]); ok {
			emit(p)
		}
	}
	return nil
}

func v2ex(ctx context.Context, emit func(post)) error {
	var topics []struct {
		ID      int64           `json:"id"`
		Created int64           `json:"created"`
		Deleted json.RawMessage `json:"deleted"`
		Title   string          `json:"title"`
		Content string          `json:"content"`
	}
	if err := getJSON(ctx, "https://www.v2ex.com/api/topics/latest.json", &topics); err != nil {
		return err
	}
	for _, topic := range topics {
		switch string(topic.Deleted) {
		case "", "null", "0", "false":
		default:
			continue
		}
		if topic.ID <= 0 || topic.ID > maxSafeInteger || topic.Created <= 0 {
			continue
		}
		emit(post{source: "V2EX", url: "https://www.v2ex.com/t/" + strconv.FormatInt(topic.ID, 10), at: time.Unix(topic.Created, 0), text: topic.Title + " " + topic.Content})
	}
	return nil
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

func threads(token string) func(context.Context, func(post)) error {
	const api = "https://graph.threads.com/v1.0/"
	var me struct{ Username string }
	query := url.Values{
		"search_type": {"RECENT"}, "limit": {"100"}, "access_token": {token},
		"fields": {"id,text,timestamp,permalink,link_attachment_url,alt_text"},
	}
	alternates := [...]string{"claude.ai/referral", "guest pass"}
	var publicPolls int
	search := func(ctx context.Context, q string, emit func(post)) (bool, error) {
		query.Set("q", q)
		query.Set("since", strconv.FormatInt(time.Now().Add(-staleAge).Unix(), 10))
		var result struct {
			Data []struct {
				Permalink string `json:"permalink"`
				Timestamp string `json:"timestamp"`
				Text      string `json:"text"`
				AltText   string `json:"alt_text"`
				Link      string `json:"link_attachment_url"`
			} `json:"data"`
		}
		if err := getJSON(ctx, api+"keyword_search?"+query.Encode(), &result); err != nil {
			return false, err
		}
		if result.Data == nil {
			return false, errors.New("hasil pencarian Threads tidak valid")
		}
		public := false
		for _, entry := range result.Data {
			link := socialPermalink("Threads", safeURL(entry.Permalink))
			author, _, _ := strings.Cut(strings.TrimPrefix(link, "https://www.threads.com/@"), "/")
			at := parseTime(entry.Timestamp)
			if link == "" || strings.EqualFold(author, me.Username) || at.IsZero() {
				continue
			}
			public = true
			p := post{source: "Threads", url: link, at: at, text: entry.Text + " " + entry.AltText}
			if entry.Link != "" {
				p.links = []string{entry.Link}
			}
			emit(p)
		}
		return public, nil
	}
	return func(ctx context.Context, emit func(post)) error {
		// Before review, keyword_search can return HTTP 200 with only the
		// token owner's posts. Never report those as successful public scans.
		if me.Username == "" {
			if err := getJSON(ctx, api+"me?fields=username&access_token="+url.QueryEscape(token), &me); err != nil {
				return err
			}
			if me.Username == "" {
				return errors.New("profil Threads tidak tersedia")
			}
		}
		public, err := search(ctx, "claude", emit)
		if err != nil || !public {
			return err
		}
		// 1,728 primary + at most 288 extra searches per uninterrupted day,
		// leaving headroom under Meta's shared 2,200/user rolling limit.
		publicPolls++
		if publicPolls%6 == 0 {
			_, err = search(ctx, alternates[(publicPolls/6-1)%len(alternates)], emit)
			return err
		}
		return nil
	}
}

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

func facebook(page, token string) func(context.Context, func(post)) error {
	const fields = "created_time,message,permalink_url,is_published,attachments{unshimmed_url,url}"
	endpoint := "https://graph.facebook.com/v27.0/" + page + "/feed?fields=" + url.QueryEscape(fields) + "&limit=50"
	headers := http.Header{"Authorization": {"Bearer " + token}}
	return func(ctx context.Context, emit func(post)) error {
		var result struct {
			Data []struct {
				Permalink   string `json:"permalink_url"`
				Created     string `json:"created_time"`
				Message     string `json:"message"`
				Published   bool   `json:"is_published"`
				Attachments struct {
					Data []struct {
						Unshimmed string `json:"unshimmed_url"`
						URL       string `json:"url"`
					} `json:"data"`
				} `json:"attachments"`
			} `json:"data"`
		}
		if err := request(ctx, http.MethodGet, endpoint, headers, nil, &result); err != nil {
			return err
		}
		if result.Data == nil {
			return errors.New("respons Facebook tidak sesuai")
		}
		for _, entry := range result.Data {
			if !entry.Published {
				continue
			}
			p := post{source: "Facebook", url: entry.Permalink, at: parseTime(entry.Created), text: entry.Message}
			for _, attachment := range entry.Attachments.Data {
				link := attachment.Unshimmed
				if link == "" {
					link = attachment.URL
				}
				if link != "" {
					p.links = append(p.links, link)
				}
			}
			emit(p)
		}
		return nil
	}
}

func reddit(id, secret, user string) func(context.Context, func(post)) error {
	agent := runtime.GOOS + ":claude-radar:v1 (by /u/" + user + ")"
	auth := base64.StdEncoding.EncodeToString([]byte(id + ":" + secret))
	oauthHeaders := http.Header{"User-Agent": {agent}, "Authorization": {"Basic " + auth}, "Content-Type": {"application/x-www-form-urlencoded"}}
	headers := http.Header{"User-Agent": {agent}}
	var renewAt time.Time
	return func(ctx context.Context, emit func(post)) error {
		if !time.Now().Before(renewAt) {
			var result struct {
				Token     string `json:"access_token"`
				ExpiresIn int64  `json:"expires_in"`
			}
			body := strings.NewReader("grant_type=client_credentials")
			if err := request(ctx, http.MethodPost, "https://www.reddit.com/api/v1/access_token", oauthHeaders, body, &result); err != nil {
				return err
			}
			if result.Token == "" {
				return errors.New("OAuth Reddit ditolak")
			}
			headers.Set("Authorization", "Bearer "+result.Token)
			renewAt = time.Now().Add(time.Duration(result.ExpiresIn-60) * time.Second)
		}
		for _, feed := range []string{"new", "comments"} {
			endpoint := "https://oauth.reddit.com/r/claude+ClaudeAI+ClaudeCode/" + feed + "?limit=100&raw_json=1"
			var result struct {
				Data struct {
					Children []struct {
						Data struct {
							Permalink string  `json:"permalink"`
							Created   float64 `json:"created_utc"`
							Title     string  `json:"title"`
							SelfText  string  `json:"selftext"`
							Body      string  `json:"body"`
							Link      string  `json:"url_overridden_by_dest"`
							Crosspost string  `json:"crosspost_parent"`
						} `json:"data"`
					} `json:"children"`
				} `json:"data"`
			}
			if err := request(ctx, http.MethodGet, endpoint, headers, nil, &result); err != nil {
				if statusCode(err) == http.StatusUnauthorized {
					renewAt = time.Time{} // Revoked before expiry: renew on the next poll.
					return errors.New("token Reddit ditolak; diperbarui pada polling berikutnya")
				}
				return err
			}
			if result.Data.Children == nil {
				return errors.New("hasil Reddit tidak sesuai")
			}
			for _, child := range result.Data.Children {
				entry := child.Data
				if !strings.HasPrefix(entry.Permalink, "/r/") || entry.Created <= 0 || entry.Crosspost != "" {
					continue
				}
				p := post{source: "Reddit", url: "https://www.reddit.com" + entry.Permalink, at: time.Unix(int64(entry.Created), 0), text: entry.Title + " " + entry.SelfText + " " + entry.Body}
				if entry.Link != "" {
					p.links = []string{entry.Link}
				}
				emit(p)
			}
		}
		return nil
	}
}
