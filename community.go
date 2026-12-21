package main

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

var (
	discourseTopic = regexp.MustCompile(`^/t/(?:[\pL\pN_.-]+/)?[0-9]+(?:/[0-9]+)?/?$`)
	nodeSeekTopic  = regexp.MustCompile(`^/post-[0-9]+(?:-[0-9]+)?/?$`)
	v2Topic        = regexp.MustCompile(`^/t/[0-9]+/?$`)
	publicMessage  = regexp.MustCompile(`^/(?:s/)?([A-Za-z][A-Za-z0-9_]{3,31})/([0-9]+)/?$`)
	publicDomain   = regexp.MustCompile(`^(?:[a-z0-9][a-z0-9-]*\.)+[a-z]{2,24}$`)
)

// Cards can only contribute text when the link is a topic, not a profile,
// an external redirect, or a URL containing an unrelated hostname.
func forumPost(raw string) string {
	u := safeURL(raw)
	if u == nil || strings.Contains(u.Path, "..") {
		return ""
	}
	switch u.Host {
	case "nodeloc.com", "nodeseek.com", "v2ex.com":
		u.Host = "www." + u.Host
	}
	switch u.Host {
	case "www.v2ex.com":
		if !v2Topic.MatchString(u.Path) {
			return ""
		}
	case "www.nodeseek.com":
		if !nodeSeekTopic.MatchString(u.Path) {
			return ""
		}
	case "linux.do", "www.nodeloc.com", "onehack.st":
		if !discourseTopic.MatchString(u.Path) {
			return ""
		}
	default:
		return ""
	}
	return "https://" + u.Host + u.EscapedPath()
}

// Only known, canonical post URLs may become buttons. Other indexed sites
// get a separate source with no allowed post hosts and no outbound requests.
func communityPost(raw string) (string, string) {
	u := indexedURL(raw)
	if u == nil || len(u.Host) > 96 || !publicDomain.MatchString(u.Host) {
		return "", ""
	}
	for _, kind := range [...]string{"Reddit", "Facebook", "Threads", "X"} {
		if link := socialPermalink(kind, u); link != "" {
			return kind, link
		}
	}
	if u.Host == "t.me" {
		if m := publicMessage.FindStringSubmatch(u.Path); m != nil {
			return "Telegram", "https://t.me/" + m[1] + "/" + m[2]
		}
	}
	if link := forumPost(u.String()); link != "" {
		return "Komunitas", link
	}
	return "Indeks", "https://" + u.Host + u.EscapedPath()
}

type discovery struct {
	Label string
	At    time.Time
	Links map[string]time.Time `json:",omitempty"` // Only hashes of normal-format codes.
}

var focusGroups = map[string]string{
	"1497902218311845": "Claude Code en Español",
	"1745892855948687": "Claude Thailand Community",
	"921168981090003":  "Claude Cowork Thailand",
	"861108920047086":  "Claude AI & AI Agents Việt Nam",
	"2403721346759140": "Claude VN",
}

func rankCommunities(rows []discovery) {
	slices.SortFunc(rows, func(a, b discovery) int {
		return cmp.Or(cmp.Compare(len(b.Links), len(a.Links)), b.At.Compare(a.At), cmp.Compare(a.Label, b.Label))
	})
}

func (p *performance) discover(entry post, now time.Time, it *item, reason string) {
	if p == nil || now.Sub(entry.at) >= performanceWindow || entry.at.After(now.Add(30*time.Second)) {
		return
	}
	// Older indexed offers can suggest a community but never enter the outbox.
	if reason == "usia" {
		it, reason = classify(entry, entry.at)
	}
	if reason != "" && !(reason == "url" && entry.source == "Indeks") {
		return
	}
	u := safeURL(entry.url)
	if u == nil {
		return
	}
	var label string
	switch entry.source {
	case "Facebook":
		if group, ok := strings.CutPrefix(u.Path, "/groups/"); ok {
			id, _, _ := strings.Cut(group, "/")
			label = "Facebook · grup " + id
		}
	case "Threads":
		if threadsPost.MatchString(u.Path) {
			user, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/@"), "/")
			label = "Threads · " + strings.ToLower(user)
		}
	case "Reddit":
		name, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/r/"), "/")
		label = "Reddit · r/" + name
	case "Telegram":
		name, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
		label = "Telegram · " + name
	case "Indeks", "Komunitas":
		label = strings.TrimPrefix(u.Host, "www.")
	}
	if label == "" || len(label) > 96 {
		return
	}
	label = strings.ReplaceAll(label, ".", "[.]")
	p.mu.Lock()
	defer p.mu.Unlock()
	i := slices.IndexFunc(p.Discoveries, func(d discovery) bool { return strings.EqualFold(d.Label, label) })
	if i < 0 {
		i = len(p.Discoveries)
		p.Discoveries = append(p.Discoveries, discovery{Label: label})
	}
	d := &p.Discoveries[i]
	if entry.at.After(d.At) {
		d.At = entry.at
	}
	if it != nil {
		for j, code := range it.codes {
			if !usualCode(code) {
				continue
			}
			key := it.keys[j]
			if d.Links == nil {
				d.Links = make(map[string]time.Time)
			}
			if entry.at.After(d.Links[key]) && (len(d.Links) < 64 || !d.Links[key].IsZero()) {
				d.Links[key] = entry.at
			}
		}
	}
	if len(p.Discoveries) > 64 {
		p.prune(now)
		rankCommunities(p.Discoveries)
		p.Discoveries = p.Discoveries[:min(64, len(p.Discoveries))]
	}
}

func (p *performance) communities() string {
	var b strings.Builder
	b.WriteString("Komunitas · 7 hari terakhir\n20 teratas berdasarkan link unik berformat normal per sumber, lalu waktu terbaru (WIB). Waktu indeks Google bisa terlambat. Bukan bukti pass aktif atau berhasil diklaim.\n")
	if p != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.prune(time.Now())
		rankCommunities(p.Discoveries)
		for i, d := range p.Discoveries[:min(20, len(p.Discoveries))] {
			label := d.Label
			if id, ok := strings.CutPrefix(label, "Facebook · grup "); ok && focusGroups[id] != "" {
				label = "Facebook · " + focusGroups[id] + " (" + id + ")"
			}
			suffix := ""
			if len(d.Links) == 64 {
				suffix = "+"
			}
			fmt.Fprintf(&b, "\n%d. %s · %d%s link · %s", i+1, label, len(d.Links), suffix, d.At.In(wib).Format("02/01 15:04"))
		}
	}
	if p == nil || len(p.Discoveries) == 0 {
		b.WriteString("\nBelum ada komunitas yang cocok.")
	}
	return b.String()
}

// Raw unusual codes stay in a bounded, owner-only, in-memory list. Neither
// a mixed post nor a repeat scan can push an unusual code to Telegram.
type oddReview struct {
	mu   sync.Mutex
	rows []discovery
}

func (r *oddReview) separate(it *item, now time.Time) bool {
	if len(it.codes) == 0 {
		return true
	}
	n := 0
	for i, code := range it.codes {
		if usualCode(code) {
			it.codes[n], it.keys[n] = code, it.keys[i]
			n++
			continue
		}
		r.add(code, windowStart(it.at, it.arrived), now)
	}
	clear(it.codes[n:])
	clear(it.keys[n:])
	it.codes, it.keys = it.codes[:n], it.keys[:n]
	return n > 0
}

func (r *oddReview) add(code string, at, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prune(now)
	for _, row := range r.rows {
		if row.Label == code {
			return
		}
	}
	if len(r.rows) == 16 {
		r.rows = slices.Delete(r.rows, 0, 1)
	}
	r.rows = append(r.rows, discovery{Label: strings.Clone(code), At: at})
}

func (r *oddReview) prune(now time.Time) {
	r.rows = slices.DeleteFunc(r.rows, func(d discovery) bool { return now.Sub(d.At) >= staleAge })
}

func (r *oddReview) text(now time.Time) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prune(now)
	if len(r.rows) == 0 {
		return "Belum ada kode janggal dalam 30 menit terakhir sejak bot aktif."
	}
	var b strings.Builder
	b.WriteString("Kode janggal · 30 menit terakhir\nFormat tidak lazim, bisa palsu. Periksa manual hanya di claude.ai.\n")
	for _, row := range slices.Backward(r.rows) {
		fmt.Fprintf(&b, "\n%s WIB · %s", row.At.In(wib).Format("15:04:05"), row.Label)
	}
	return b.String()
}
