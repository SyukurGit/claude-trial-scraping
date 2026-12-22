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
	weirXAge     = time.Minute      // Passes on X are claimed before a later alert helps.
	weirWindow   = 15 * time.Minute // X counts its rate limits over this long.
	weirUsageURL = "https://api.weirapp.io/v1/usage"

	// Yahoo indexes the t.co target, so url: finds Japanese posts linking a
	// pass whatever their wording.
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
		Remaining int64  `json:"remaining"`
		ResetsAt  string `json:"resetsAt"`
	} `json:"freeGrant"`
	ReferralCredits struct {
		Remaining int64 `json:"remaining"`
	} `json:"referralCredits"`
}

// Return the affordable page size and the time one credit must cover until
// the monthly reset.
func freeWeirLimit(usage weirUsage, now time.Time) (int, time.Duration) {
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
	futurePolls := int64((untilReset - 1) / weirInterval)
	limit := min(5, max(1, left-2*futurePolls-1))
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

// xWindow predicts when X's rate window reopens. At busy hours free accounts
// use up their share within 20 seconds of that, so a search must arrive then.
type xWindow struct {
	next time.Time // The expected reopening.
	full time.Time // When the window was last known to be used up.
}

// track learns from a search made at now and corrects a refusal's Retry-After.
// Weir names the second the window reopens, or a whole window when it does not
// know, which lands mid-window again and again; its estimate for the free
// share can overshoot too. So never wait past the expected reopening, search
// every 10 seconds around it, then once a minute until the window shows
// itself. Refused searches are free.
func (w *xWindow) track(err error, now time.Time) {
	var refusal *httpFailure
	errors.As(err, &refusal)
	switch {
	case failureReason(err) == "source_capacity":
		w.full = now
		if refusal.delay < weirWindow {
			w.next = now.Add(refusal.delay)
			w.full = w.next
		}
	case (err == nil || failureReason(err) == "free_capacity") && !w.full.IsZero():
		// It reopened since. One-minute checks place that within a minute.
		w.next, w.full = w.full.Add(weirWindow), time.Time{}
	}
	if refusal == nil || refusal.status != http.StatusTooManyRequests {
		return
	}
	switch wait := w.next.Sub(now); {
	case wait > 0:
		refusal.delay = min(refusal.delay, wait)
	case refusal.delay != weirWindow: // Weir knows.
	case wait > -75*time.Second:
		refusal.delay = 10 * time.Second
	default:
		refusal.delay = time.Minute
	}
}

func weirSource(key string) source {
	search := weirX()
	headers := http.Header{"Authorization": {"Bearer " + key}}
	// The monitor owns the rolling cost. Telegram reads only the published delay.
	average := 1.0
	var delay atomic.Int64
	delay.Store(int64(weirInterval))
	var window xWindow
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
		window.track(err, now)
		if err != nil {
			return err
		}
		// A successful search costs one credit plus every returned result,
		// even duplicates and posts later discarded by the referral filter.
		// Each one covers only the last weirXAge, so spend what is left of
		// the grant on shorter gaps.
		average += (float64(1+count) - average) / 8
		delay.Store(int64(max(weirXAge, time.Duration(float64(perCredit)*average))))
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
		}{xQuery, "latest", limit, now.Add(-weirXAge).Format(time.RFC3339Nano)}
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
