package main

import (
	"cmp"
	"fmt"
	"html"
	"slices"
	"strings"
	"sync"
	"time"
)

// Route names key the saved statistics, so they never change; the chat shows
// them as platform · provider.
var routeNames = strings.NewReplacer(" (grup)", " · Chrome", "live Zstd", "Jetstream", "Weir Free", "Weir", "note.com", "note", " (", " · ", ")", "")

func routeLabel(route string) string { return routeNames.Replace(route) }

// place names where the post is, as exactly as its link tells.
func (it item) place() string {
	if u := safeURL(it.url); u != nil {
		return cmp.Or(groupName(origin(it.source, u)), it.source)
	}
	return it.source
}

// provider names the service that found the post.
func (it item) provider() string {
	label := routeLabel(it.route)
	if _, provider, ok := strings.Cut(label, " · "); ok {
		return provider
	}
	return label
}

// passCard shows a pass the same way in an alert and in /pass: where it was
// posted, its links, and the provider that found it.
func passCard(it item, now time.Time) string {
	var b strings.Builder
	// Linking the name also keeps Telegram from turning an account like foo.id into a website.
	fmt.Fprintf(&b, `<b><a href="%s">%s</a></b>`, html.EscapeString(it.url), html.EscapeString(it.place()))
	// Rebuild from the validated code, never from the raw referral URL.
	for _, code := range it.codes {
		b.WriteString("\nhttps://claude.ai/referral/" + code)
	}
	b.WriteByte('\n')
	if it.route != "" {
		fmt.Fprintf(&b, "via %s · ", html.EscapeString(it.provider()))
	}
	b.WriteString(span(now.Sub(it.at)) + " lalu")
	return b.String()
}

const keptPasses = 10

type sentPass struct {
	ID                 int64
	Route, Source, URL string
	At                 time.Time
	Codes              []string
}

func (s sentPass) item() item {
	return item{route: s.Route, source: s.Source, url: s.URL, at: s.At, codes: s.Codes}
}

// sentPasses are the latest delivered alerts, newest first.
type sentPasses struct {
	mu   sync.Mutex
	rows []sentPass
}

func (s *sentPasses) add(pass sentPass) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = slices.Insert(s.rows, 0, pass)
	s.rows = s.rows[:min(keptPasses, len(s.rows))]
}

func (s *sentPasses) list() []sentPass {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.rows)
}

func (s *sentPasses) reset(rows []sentPass) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = rows
}

func (t *telegram) passText() string {
	var b strings.Builder
	b.WriteString(heading("🎟", "Pass terbaru"))
	rows := t.passes.list()
	if len(rows) == 0 {
		b.WriteString("\n\nBelum ada. Pass berikutnya muncul di sini, lengkap dengan asalnya.")
	}
	for _, row := range rows {
		b.WriteString("\n\n" + passCard(row.item(), time.Now()))
		if rating := t.perf.rating(row.ID); rating != "" {
			b.WriteString(" · " + rating)
		}
	}
	return b.String()
}
