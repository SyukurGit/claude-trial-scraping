package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

const (
	weirName     = "X (Weir Free)"
	xQuery       = `(url:claude.ai/referral OR "claude.ai/referral") -filter:retweets`
	weirInterval = 20 * time.Minute // Until the first search has read the credit balance.
	weirGap      = time.Minute      // The shortest time between searches.
	weirUsageURL = "https://api.weirapp.io/v1/usage"

	// Yahoo indexes the t.co target, so url: finds Japanese posts linking a
	// pass whatever their wording.
	yahooName  = "X (Yahoo JP)"
	yahooQuery = "url:claude.ai/referral"
)

var (
	errWeirUsage   = errors.New("cek kuota Weir")
	yahooHighlight = strings.NewReplacer("\tSTART\t", "", "\tEND\t", "")
)

type weirUsage struct {
	Tier           string `json:"tier"`
	SpendingPaused *bool  `json:"spendingPaused"`
	Available      int64  `json:"available"`
	Balance        int64  `json:"balance"`
	FreeGrant      struct {
		Granted   int64  `json:"granted"`
		Remaining int64  `json:"remaining"`
		ResetsAt  string `json:"resetsAt"`
	} `json:"freeGrant"`
	ReferralCredits struct {
		Remaining int64 `json:"remaining"`
	} `json:"referralCredits"`
}

// Return the affordable page size and the time one credit must cover until
// the monthly reset, or zero while credits are ahead of the calendar.
func freeWeirLimit(usage weirUsage, now time.Time) (int, time.Duration) {
	// Paid packs may be debited first. Require an explicit active free tier and account for every credit.
	grant, referral := usage.FreeGrant, usage.ReferralCredits.Remaining
	if usage.Tier != "free" || usage.SpendingPaused == nil || *usage.SpendingPaused ||
		grant.Remaining < 2 || grant.Remaining > maxSafeInteger || usage.Available < 2 || usage.Available > maxSafeInteger ||
		referral < 0 || referral > maxSafeInteger-grant.Remaining || usage.Balance != grant.Remaining+referral {
		return 0, 0
	}
	reset := parseTime(grant.ResetsAt)
	untilReset := reset.Sub(now)
	if untilReset <= 0 {
		return 0, 0
	}
	left := min(grant.Remaining, usage.Available)
	futurePolls := int64((untilReset - 1) / weirInterval)
	limit := int(min(5, max(1, left-2*futurePolls-1)))
	// Weir refuses most searches, and those are free. Pacing every search for
	// the whole month left 80% of December's grant unused.
	month := reset.Sub(reset.AddDate(0, -1, 0))
	if grant.Granted > 0 && float64(left)/float64(grant.Granted) >= float64(untilReset)/float64(month) {
		return limit, 0
	}
	return limit, untilReset / time.Duration(left)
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
			if candidate(p, now) != nil {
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

func weirSource(key string) source {
	search := weirX()
	headers := http.Header{"Authorization": {"Bearer " + key}}
	// The monitor owns the rolling cost. Telegram reads only the published delay.
	average := 1.0
	var delay atomic.Int64
	delay.Store(int64(weirInterval))
	feed := source{name: weirName, interval: weirInterval, keyed: true}
	feed.pollDelay = func() time.Duration { return time.Duration(delay.Load()) }
	feed.run = func(ctx context.Context, emit func(post)) error {
		var usage struct {
			Data weirUsage `json:"data"`
		}
		if err := request(ctx, http.MethodGet, weirUsageURL, headers, nil, &usage); err != nil {
			return fmt.Errorf("%w: %w", errWeirUsage, err)
		}
		now := time.Now().UTC()
		limit, perCredit := freeWeirLimit(usage.Data, now)
		if limit == 0 {
			return errors.New("pencarian dilewati: perlu akun Weir Free aktif dengan kuota gratis yang cukup")
		}
		count, err := search(ctx, headers, now, limit, emit)
		if err != nil {
			// Capacity returns at no fixed time. Over five days, waits of 13
			// minutes or more found it less than half as often per hour as
			// checks every minute, and a refused search costs nothing.
			var refusal *httpFailure
			if errors.As(err, &refusal) && refusal.status == http.StatusTooManyRequests {
				refusal.delay = min(refusal.delay, weirGap)
			}
			return err
		}
		// A successful search costs one credit plus every returned result,
		// even duplicates and posts later discarded by the referral filter.
		average += (float64(1+count) - average) / 8
		delay.Store(int64(max(weirGap, time.Duration(float64(perCredit)*average))))
		return nil
	}
	return feed
}

func weirX() func(context.Context, http.Header, time.Time, int, func(post)) (int, error) {
	history := make(xHistory)
	return func(ctx context.Context, headers http.Header, now time.Time, limit int, emit func(post)) (int, error) {
		params := struct {
			Query string `json:"query"`
			Sort  string `json:"sort"`
			Limit int    `json:"limit"`
			Since string `json:"since"`
		}{xQuery, "latest", limit, now.Add(-alertAge).Format(time.RFC3339Nano)}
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
		return len(results.Data), nil
	}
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
