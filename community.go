package main

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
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

// discover ranks where links come from, including posts too old to alert.
func (p *performance) discover(entry post, now time.Time, it *item, reason string) {
	if p == nil || now.Sub(entry.at) >= performanceWindow || entry.at.After(now.Add(30*time.Second)) {
		return
	}
	if reason == "usia" {
		it, reason = classify(entry, entry.at)
	}
	// An unknown host has no original-post button, but it is worth listing.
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
	b.WriteString("🏘 Komunitas · 7 hari terakhir\nTempat yang paling banyak memuat link unik, lalu yang terbaru (WIB). Belum tentu link-nya masih aktif.\n")
	var ranked int
	var sites []string
	if p != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.prune(time.Now())
		rankCommunities(p.Discoveries)
		for _, d := range p.Discoveries {
			if len(d.Links) == 0 {
				if !strings.Contains(d.Label, " ") {
					sites = append(sites, d.Label)
				}
				continue
			}
			if ranked++; ranked > 20 {
				continue
			}
			label := d.Label
			if id, ok := strings.CutPrefix(label, "Facebook · grup "); ok && focusGroups[id] != "" {
				label = "Facebook · " + focusGroups[id]
			}
			suffix := ""
			if len(d.Links) == 64 {
				suffix = "+"
			}
			fmt.Fprintf(&b, "\n%d. %s · %d%s link · %s", ranked, label, len(d.Links), suffix, d.At.In(wib).Format("02/01 15:04"))
		}
	}
	if ranked == 0 {
		b.WriteString("\nBelum ada.")
	}
	if len(sites) > 0 {
		fmt.Fprintf(&b, "\n\nSitus lain yang memuat link: %s", strings.Join(sites[:min(10, len(sites))], ", "))
	}
	return b.String()
}
