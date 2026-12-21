package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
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
var voteLabels = [...]string{"ok", "habis", "palsu", "promo"}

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
	Posts      []byte
	Outcomes   [len(rejectionLabels)]int64
	Duplicates int64
}

type performanceAlert struct {
	At, ID int64
	Route  string
	Lag    time.Duration
	Codes  []string `json:",omitempty"` // SHA-256 keys, never the codes themselves
	Vote   string   `json:",omitempty"`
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

func (p *performance) duplicate(route string, count int) {
	if p == nil || count <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bucket(route).Duplicates += int64(count)
}

func (p *performance) delivered(route string, keys []string, codeCount int, lag time.Duration, messageID int64) {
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
		Codes: slices.Clone(keys[:min(codeCount, len(keys))]),
	})
}

func (p *performance) feedback(messageID int64, vote string) string {
	if p == nil || messageID <= 0 || !slices.Contains(voteLabels[:], vote) {
		return "Penilaian tidak valid."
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
			return "Penilaian ini sudah tercatat."
		}
		old := a.Vote
		a.Vote = vote
		if p.saveLocked() != nil {
			a.Vote = old
			return "Gagal menyimpan penilaian. Coba lagi."
		}
		if vote == "ok" {
			vote = "berhasil"
		}
		return "Tercatat: " + vote + "."
	}
	return "Alert tidak ditemukan atau sudah lewat 7 hari."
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
	name         string
	unique, sent int
	lag          time.Duration
	votes        [len(voteLabels)]int
}

func (p *performance) ranking(feeds []source) []*performanceRow {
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
	for _, f := range feeds {
		row(f.name)
	}
	for _, routes := range p.Hours {
		for name, s := range routes {
			r := row(name)
			r.Duplicates += s.Duplicates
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
		r.sent++
		r.lag += a.Lag
		for _, key := range a.Codes {
			if !seen[key] {
				seen[key] = true
				r.unique++
			}
		}
		if i := slices.Index(voteLabels[:], a.Vote); i >= 0 {
			r.votes[i]++
		}
	}
	slices.SortFunc(rows, func(a, b *performanceRow) int {
		return cmp.Or(cmp.Compare(b.votes[0], a.votes[0]), cmp.Compare(b.unique, a.unique), cmp.Compare(a.name, b.name))
	})
	return rows
}

func (p *performance) report(feeds []source) string {
	if p == nil {
		return "Performa belum tersedia."
	}
	var b strings.Builder
	b.WriteString("Performa · 7 hari terakhir\nUrutan: suara berhasil, lalu kode unik (jalur pertama). Pos unik berupa estimasi; penolakan per pemindaian.\n")
	for _, f := range feeds {
		if f.quota != nil {
			used, limit := f.quota()
			fmt.Fprintf(&b, "Kuota live hari ini (UTC): %.1f / %d MiB\n", float64(used)/(1<<20), limit>>20)
			break
		}
	}
	rows := p.ranking(feeds)
	for i, r := range rows {
		var line strings.Builder
		fmt.Fprintf(&line, "\n%d. %s · %d kode unik · %d duplikat\n~%s pos unik · %d kandidat · %d alert", i+1, r.name, r.unique, r.Duplicates, thousands(r.distinctPosts()), r.Outcomes[0], r.sent)
		if r.sent > 0 {
			fmt.Fprintf(&line, " · rata-rata %d ms\nSuara: berhasil %d, habis %d, palsu %d, promo %d", r.lag.Milliseconds()/int64(r.sent), r.votes[0], r.votes[1], r.votes[2], r.votes[3])
		}
		sep := "\nDitolak: "
		for j, n := range r.Outcomes {
			if j != 0 && n > 0 {
				fmt.Fprintf(&line, "%s%s %s", sep, rejectionLabels[j], thousands(n))
				sep = ", "
			}
		}
		if b.Len()+line.Len() > 3750 {
			fmt.Fprintf(&b, "\n%d jalur lain tidak ditampilkan.", len(rows)-i)
			break
		}
		b.WriteString(line.String())
		b.WriteByte('\n')
	}
	return b.String()
}
