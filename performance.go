package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math"
	"math/bits"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	performanceWindow = 7 * 24 * time.Hour
	postRegisters     = 512
)

var rejectionLabels = [...]string{"", "usia", "iklan", "habis", "minta", "pola", "url"}
var voteLabels = [...]string{"ok", "habis"}

// Hourly aggregates bound the cost of the live stream independently of its
// volume. Only confirmed Telegram alerts need individual attribution.
type performance struct {
	mu          sync.Mutex
	path        string
	Started     time.Time
	Reported    bool
	Hours       map[int64]map[string]*scanTotals
	Alerts      []performanceAlert
	Discoveries []discovery `json:",omitempty"`
}

type scanTotals struct {
	Posts    []byte
	Outcomes [len(rejectionLabels)]int64
}

type performanceAlert struct {
	At, ID int64
	Route  string
	Lag    time.Duration
	Codes  []string `json:",omitempty"` // SHA-256 keys, never the codes themselves
	Vote   string   `json:",omitempty"`
	Voted  int64    `json:",omitempty"` // First rating, in Unix milliseconds like At.
}

func loadPerformance(path string) (*performance, error) {
	p := &performance{path: path, Started: time.Now().UTC(), Hours: make(map[int64]map[string]*scanTotals)}
	if path == "" {
		return p, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := p.saveLocked(); err != nil {
			return nil, err
		}
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	invalid := errors.New("data performa tidak valid")
	if json.Unmarshal(data, p) != nil || p.Hours == nil {
		return nil, invalid
	}
	p.prune(time.Now())
	for _, routes := range p.Hours {
		for _, s := range routes {
			if s == nil || len(s.Posts) != postRegisters {
				return nil, invalid
			}
		}
	}
	return p, nil
}

// The first evaluation is a one-off, independent of the rolling data window.
func (p *performance) due(now time.Time) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.Reported && !now.Before(p.Started.Add(performanceWindow))
}

func (p *performance) reported() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.Reported {
		return nil
	}
	p.prune(time.Now())
	p.Reported = true
	if err := p.saveLocked(); err != nil {
		p.Reported = false
		return err
	}
	return nil
}

func (p *performance) prune(now time.Time) {
	cutoff := now.Add(-performanceWindow)
	for hour := range p.Hours {
		if hour <= cutoff.Unix()/3600 {
			delete(p.Hours, hour)
		}
	}
	p.Alerts = slices.DeleteFunc(p.Alerts, func(a performanceAlert) bool { return a.At <= cutoff.UnixMilli() })
	p.Discoveries = slices.DeleteFunc(p.Discoveries, func(d discovery) bool { return !d.At.After(cutoff) })
	for _, d := range p.Discoveries {
		for key, at := range d.Links {
			if !at.After(cutoff) {
				delete(d.Links, key)
			}
		}
	}
}

func (p *performance) saveLocked() error {
	if p.path == "" {
		return nil
	}
	return saveJSON(p.path, p)
}

func (p *performance) save() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(time.Now())
	return p.saveLocked()
}

func (p *performance) bucket(route string) *scanTotals {
	now := time.Now()
	hour := now.Unix() / 3600
	routes := p.Hours[hour]
	if routes == nil {
		p.prune(now)
		routes = make(map[string]*scanTotals)
		p.Hours[hour] = routes
	}
	if routes[route] == nil {
		routes[route] = &scanTotals{Posts: make([]byte, postRegisters)}
	}
	return routes[route]
}

func postHash(link string) uint64 {
	if link == "" {
		return 0
	}
	// HyperLogLog: use a stable hash (FNV-1a) so registers merge across restarts.
	// Mix the high bits too, as many permalinks differ only in the last digit.
	h := uint64(14695981039346656037)
	for i := 0; i < len(link); i++ {
		h = (h ^ uint64(link[i])) * 1099511628211
	}
	return h * 0x9e3779b97f4a7c15
}

func (s *scanTotals) countPost(hash uint64) {
	if hash != 0 {
		i := hash >> 55
		rank := byte(bits.LeadingZeros64(hash<<9|1<<8) + 1)
		s.Posts[i] = max(s.Posts[i], rank)
	}
}

func (p *performance) observe(route string, hash uint64, rejection string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.bucket(route)
	s.countPost(hash)
	if n := slices.Index(rejectionLabels[:], rejection); n >= 0 {
		s.Outcomes[n]++
	}
}

func (p *performance) delivered(route string, keys []string, lag time.Duration, messageID int64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.prune(now)
	if messageID > 0 && slices.ContainsFunc(p.Alerts, func(a performanceAlert) bool { return a.ID == messageID }) {
		return
	}
	p.Alerts = append(p.Alerts, performanceAlert{
		At: now.UnixMilli(), ID: messageID, Route: route, Lag: max(lag, 0),
		Codes: slices.Clone(keys),
	})
}

// feedback stores a rating and reports whether it changed.
func (p *performance) feedback(messageID int64, vote string) (reply string, saved bool) {
	if p == nil || messageID <= 0 || !slices.Contains(voteLabels[:], vote) {
		return "Penilaian tidak valid.", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(time.Now())
	for i := range p.Alerts {
		a := &p.Alerts[i]
		if a.ID != messageID {
			continue
		}
		if a.Vote == vote {
			return "Penilaian ini sudah tercatat.", false
		}
		old := *a
		if a.Vote == "" {
			a.Voted = time.Now().UnixMilli()
		}
		a.Vote = vote
		if p.saveLocked() != nil {
			*a = old
			return "Gagal menyimpan penilaian. Coba lagi.", false
		}
		if vote == "ok" {
			vote = "berhasil"
		}
		return "Tercatat: " + vote + ".", true
	}
	return "Alert tidak ditemukan atau sudah lewat 7 hari.", false
}

// rating returns how an alert was rated, or nothing.
func (p *performance) rating(messageID int64) string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range p.Alerts {
		if a.ID == messageID {
			if a.Vote == "ok" {
				return "berhasil"
			}
			return a.Vote
		}
	}
	return ""
}

// tally counts the alerts and ratings since a time within the window.
func (p *performance) tally(since time.Time) (alerts int, votes [len(voteLabels)]int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(time.Now())
	for _, a := range p.Alerts {
		if a.At < since.UnixMilli() {
			continue
		}
		alerts++
		if i := slices.Index(voteLabels[:], a.Vote); i >= 0 {
			votes[i]++
		}
	}
	return
}

func (s *scanTotals) distinctPosts() int64 {
	var sum, empty float64
	for _, rank := range s.Posts {
		sum += math.Ldexp(1, -int(rank))
		if rank == 0 {
			empty++
		}
	}
	const m = float64(postRegisters)
	estimate := 0.7213 / (1 + 1.079/m) * m * m / sum
	if estimate <= 2.5*m && empty > 0 {
		estimate = m * math.Log(m/empty)
	}
	return int64(math.Round(estimate))
}

type performanceRow struct {
	scanTotals
	name   string
	unique int
	lags   []time.Duration
	votes  [len(voteLabels)]int
	waits  []time.Duration // From alert to first rating.
}

func (p *performance) ranking() []*performanceRow {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(time.Now())
	var rows []*performanceRow
	byName := make(map[string]*performanceRow)
	row := func(name string) *performanceRow {
		if byName[name] == nil {
			r := &performanceRow{name: name}
			r.Posts = make([]byte, postRegisters)
			byName[name] = r
			rows = append(rows, r)
		}
		return byName[name]
	}
	for _, routes := range p.Hours {
		for name, s := range routes {
			r := row(name)
			for i, n := range s.Outcomes {
				r.Outcomes[i] += n
			}
			for i, rank := range s.Posts {
				r.Posts[i] = max(r.Posts[i], rank)
			}
		}
	}
	// Attribute each code to its first confirmed delivery still in the window.
	seen := make(map[string]bool)
	for _, a := range p.Alerts {
		r := row(a.Route)
		r.lags = append(r.lags, a.Lag)
		for _, key := range a.Codes {
			if !seen[key] {
				seen[key] = true
				r.unique++
			}
		}
		if i := slices.Index(voteLabels[:], a.Vote); i >= 0 {
			r.votes[i]++
		}
		if a.Voted > 0 {
			r.waits = append(r.waits, time.Duration(a.Voted-a.At)*time.Millisecond)
		}
	}
	slices.SortFunc(rows, func(a, b *performanceRow) int {
		return cmp.Or(cmp.Compare(b.votes[0], a.votes[0]), cmp.Compare(b.unique, a.unique), cmp.Compare(a.name, b.name))
	})
	return rows
}

func median(d []time.Duration) time.Duration {
	slices.Sort(d)
	return d[len(d)/2]
}

func (p *performance) report() string {
	var b strings.Builder
	b.WriteString(heading("📈", "Performa 7 hari"))
	if p == nil {
		return b.String() + "\n\nBelum ada data."
	}
	rows := p.ranking()
	var unique int
	var votes [len(voteLabels)]int
	var lags, waits []time.Duration
	for _, r := range rows {
		unique += r.unique
		lags = append(lags, r.lags...)
		waits = append(waits, r.waits...)
		for i, n := range r.votes {
			votes[i] += n
		}
	}
	if len(lags) == 0 {
		b.WriteString("\n\nBelum ada alert.")
	} else {
		fmt.Fprintf(&b, "\n\n<b>%d alert</b> · %d kode unik", len(lags), unique)
		fmt.Fprintf(&b, "\n%d berhasil · %d habis · %d belum dinilai", votes[0], votes[1], len(lags)-votes[0]-votes[1])
		fmt.Fprintf(&b, "\nMasuk median %s setelah diposting", span(median(lags)))
		if len(waits) > 0 {
			fmt.Fprintf(&b, "\nDinilai median %s setelah masuk", span(median(waits)))
		}
		b.WriteString("\n\n<b>Per jalur</b> · kode dan jeda median")
		var rank int
		for _, r := range rows {
			if r.unique == 0 {
				continue
			}
			if rank++; rank > 8 {
				break
			}
			fmt.Fprintf(&b, "\n%d. %s: %d kode · %s", rank, html.EscapeString(routeLabel(r.name)), r.unique, span(median(r.lags)))
			if r.votes[0] > 0 {
				fmt.Fprintf(&b, " · %d berhasil", r.votes[0])
			}
		}
	}
	if places := p.communities(5); places != "" {
		b.WriteString("\n\n<b>Paling sering bagi link</b>" + places)
	}
	return b.String()
}
