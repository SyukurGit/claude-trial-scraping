package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// A route failing this long degrades the radar. Every route failing this long
// takes it down, as does an alert waiting for a Telegram retry.
const unhealthyAfter = 30 * time.Minute

// About twice the longest silence of the first week: 9 hours on Reddit, 11 on X.
const quietAfter = 24 * time.Hour

// Names safe to publish as-is. Others may embed a Facebook page ID or a private
// RSS host, so the status page shows only their kind and position.
var publicSources = map[string]bool{
	"Bluesky (live Zstd)": true, "Bluesky (domain)": true, "Bluesky (teks)": true,
	"Mastodon": true, weirName: true, yahooName: true, redlistenName: true,
	"Threads (web)": true, boxFacebookName: true,
}

func publicSource(name string) bool {
	if publicSources[name] {
		return true
	}
	for _, route := range alertRoutes {
		if name == route.name() {
			return true
		}
	}
	return false
}

// Private connection diagnostics. Never retain error strings or request URLs.
type checkInfo struct {
	elapsed time.Duration
	code    int
	reason  string // Validated provider code such as free_capacity.
	retryAt time.Time
	usage   bool
	timeout bool
}

// full reports that Weir had no X capacity to spare. Free accounts are served
// last, so this is routine at busy hours and nothing here is broken.
func (c checkInfo) full() bool {
	switch c.reason {
	case "free_capacity", "source_capacity", "free_account_share", "heavy_account":
		return true
	}
	return false
}

type sourceStatus struct {
	Name      string    `json:"name"`
	State     string    `json:"state"` // menyambung, ok, gagal, jeda kuota, berhenti
	Since     time.Time `json:"since"`
	LastOK    time.Time `json:"last_ok,omitzero"`
	Scanned   int64     `json:"scanned"`
	Fresh     int64     `json:"fresh_unique_estimate"`
	Newest    time.Time `json:"newest_at,omitzero"`
	Matched   int64     `json:"matched"`
	Failures  int64     `json:"failures"`
	Delivered int64     `json:"delivered"`
	recent    scanTotals
	lastPost  time.Time
	check     checkInfo
	quiet     bool // Set only in a boardView.
}

// statusBoard backs the opt-in RADAR_STATUS_ADDR page and the Telegram menu.
// Behind a tunnel the page is public, so it holds only labels, states and
// counters: never URLs, error text, chat IDs or post content.
type statusBoard struct {
	mu        sync.Mutex
	started   time.Time
	logOnly   bool
	order     []string
	sources   map[string]*sourceStatus
	alerts    int
	lastAlert time.Time
	pending   int
	retrying  int
	dropped   int
}

func newStatusBoard(feeds []source) *statusBoard {
	now := time.Now().UTC().Truncate(time.Second)
	b := &statusBoard{started: now, sources: make(map[string]*sourceStatus, len(feeds))}
	kinds := make(map[string]int)
	for _, feed := range feeds {
		label := feed.name
		if !publicSource(label) {
			kind, _, _ := strings.Cut(label, " ")
			kinds[kind]++
			label = fmt.Sprintf("%s #%d", kind, kinds[kind])
		}
		b.order = append(b.order, feed.name)
		b.sources[feed.name] = &sourceStatus{Name: label, State: "menyambung", Since: now, recent: scanTotals{Posts: make([]byte, postRegisters)}}
	}
	return b
}

// set, scan and alert do nothing on a nil board, so callers need no guard.
func (b *statusBoard) set(name, state string, check checkInfo) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sources[name]
	if s == nil {
		return
	}
	s.check = check
	now := time.Now().UTC().Truncate(time.Second)
	if s.State != state {
		s.State, s.Since = state, now
	}
	switch state {
	case "ok":
		s.LastOK = now
	case "gagal":
		if !check.full() {
			s.Failures++
		}
	}
}

// Count fresh permalinks once per route, not each re-read of an RSS archive.
func (b *statusBoard) scan(name string, hash uint64, at time.Time, matched bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if s := b.sources[name]; s != nil {
		s.Scanned++
		if matched {
			s.Matched++
		}
		s.lastPost = time.Now()
		if !at.IsZero() && !at.After(s.lastPost.Add(30*time.Second)) {
			if at.After(s.Newest) {
				s.Newest = at.UTC()
			}
			if !at.Before(b.started) && s.lastPost.Sub(at) < staleAge {
				s.recent.countPost(hash)
			}
		}
	}
}

func (b *statusBoard) alert(route string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.alerts++
	b.lastAlert = time.Now().UTC().Truncate(time.Second)
	if s := b.sources[route]; s != nil {
		s.Delivered++
	}
}

func (b *statusBoard) queueState(pending []*queuedAlert) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending, b.retrying = len(pending), 0
	for _, q := range pending {
		if q.Attempts > 0 {
			b.retrying++
		}
	}
}

func (b *statusBoard) drop() {
	if b != nil {
		b.mu.Lock()
		b.dropped++
		b.mu.Unlock()
	}
}

func (b *statusBoard) interval(feed source) time.Duration {
	if feed.pollDelay != nil {
		return feed.pollDelay()
	}
	if feed.name == "Bluesky (domain)" || feed.name == "Bluesky (teks)" {
		b.mu.Lock()
		defer b.mu.Unlock()
		live := b.sources["Bluesky (live Zstd)"]
		if live == nil || live.State != "ok" {
			return 30 * time.Second
		}
	}
	return feed.interval
}

// A single flaky provider belongs in /status, not in the pass inbox.
// Wait for every route to be unavailable for a full outage window.
func (b *statusBoard) coverage() (online, outage bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reach()
}

// reach is coverage for a caller that holds b.mu.
func (b *statusBoard) reach() (online, outage bool) {
	outage = len(b.sources) > 0
	for name, s := range b.sources {
		// A pushed route stays "ok" between matches, so it proves nothing here.
		if name == redlistenName {
			continue
		}
		if s.State == "ok" {
			return true, false
		}
		if time.Since(s.Since) < unhealthyAfter {
			outage = false
		}
	}
	return false, outage
}

// quiet reports that Reddit or X has shown no new post for quietAfter. Both
// stay "ok" when their provider stops finding posts: Redlisten pushes matches,
// and an empty Yahoo result is valid. The caller holds b.mu.
func (b *statusBoard) quiet(name string) bool {
	if name != redlistenName && name != yahooName {
		return false
	}
	last := b.started
	if s := b.sources[name]; s.Newest.After(last) {
		last = s.Newest
	}
	return time.Since(last) >= quietAfter
}

func (b *statusBoard) quietRoutes() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var names []string
	for _, name := range b.order {
		if b.quiet(name) {
			names = append(names, name)
		}
	}
	return names
}

// health is "down" while an alert waits for a Telegram retry or every route
// has failed for unhealthyAfter; only then do /healthz and the heartbeat fail.
// One route failing that long, stopped, quiet or out of quota makes it "degraded".
func (b *statusBoard) health() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, outage := b.reach(); outage || b.retrying > 0 {
		return "down"
	}
	for name, s := range b.sources {
		if s.State == "berhenti" || s.State == "jeda kuota" || s.State == "gagal" && time.Since(s.Since) >= unhealthyAfter || b.quiet(name) {
			return "degraded"
		}
	}
	return "ok"
}

// boardView is a consistent copy. names holds the internal source names, which
// may be private; sources[i].Name is the public label.
type boardView struct {
	started, lastAlert                 time.Time
	alerts, pending, retrying, dropped int
	telegram                           bool
	names                              []string
	sources                            []sourceStatus
}

func (b *statusBoard) view() boardView {
	b.mu.Lock()
	defer b.mu.Unlock()
	v := boardView{
		started: b.started, lastAlert: b.lastAlert, telegram: !b.logOnly, names: b.order,
		alerts: b.alerts, pending: b.pending, retrying: b.retrying, dropped: b.dropped,
	}
	v.sources = make([]sourceStatus, 0, len(b.order))
	for _, name := range b.order {
		s := *b.sources[name]
		s.Fresh = s.recent.distinctPosts()
		s.recent = scanTotals{}
		s.quiet = b.quiet(name)
		if name == "Bluesky (live Zstd)" && s.lastPost.After(s.LastOK) {
			s.LastOK = s.lastPost.UTC().Truncate(time.Second)
		}
		v.sources = append(v.sources, s)
	}
	return v
}

func (b *statusBoard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method tidak didukung", http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Path != "/" && r.URL.Path != "/healthz" {
		http.NotFound(w, r)
		return
	}
	v := b.view()
	report := struct {
		Status    string         `json:"status"`
		Started   time.Time      `json:"started"`
		Telegram  bool           `json:"telegram_enabled"`
		Alerts    int            `json:"alerts"`
		LastAlert *time.Time     `json:"last_alert,omitempty"`
		Pending   int            `json:"pending"`
		Retrying  int            `json:"retrying"`
		Dropped   int            `json:"dropped"`
		Sources   []sourceStatus `json:"sources"`
	}{
		Status: b.health(), Started: v.started, Telegram: v.telegram, Alerts: v.alerts,
		Pending: v.pending, Retrying: v.retrying, Dropped: v.dropped, Sources: v.sources,
	}
	if !v.lastAlert.IsZero() {
		report.LastAlert = &v.lastAlert
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if r.URL.Path == "/healthz" {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		if report.Status == "down" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		fmt.Fprintln(w, report.Status)
		return
	}
	h.Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(report)
}

// Loopback only: expose it through a reverse proxy or tunnel, never directly.
func validStatusAddr(addr string) error {
	if addr == "" {
		return nil
	}
	if ap, err := netip.ParseAddrPort(addr); err != nil || !ap.Addr().IsLoopback() || ap.Port() == 0 {
		return errors.New("RADAR_STATUS_ADDR harus alamat loopback dengan port, contoh 127.0.0.1:8091")
	}
	return nil
}

func serveStatus(ctx context.Context, addr string, b *statusBoard, feeds []source) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Printf("Status: %v", err)
		return
	}
	mux := http.NewServeMux()
	mux.Handle("/", b)
	for _, feed := range feeds {
		if feed.hook != nil {
			mux.HandleFunc("POST "+redlistenPath, feed.hook)
		}
	}
	srv := &http.Server{Handler: mux, ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	defer context.AfterFunc(ctx, func() { srv.Close() })()
	log.Printf("Status: http://%s", ln.Addr())
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		log.Printf("Status: %v", err)
	}
}
