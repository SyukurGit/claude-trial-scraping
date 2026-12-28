package main

import (
	"cmp"
	"fmt"
	"html"
	"net/url"
	"slices"
	"strings"
	"time"
)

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
	"1108191221217612": "AI Game Dev Thailand",
}

// origin names the group, subreddit or account behind a post link. It is empty
// when the link does not tell, as on X.
func origin(source string, u *url.URL) string {
	switch source {
	case "Facebook":
		if group, ok := strings.CutPrefix(u.Path, "/groups/"); ok {
			id, _, _ := strings.Cut(group, "/")
			return "Facebook · grup " + id
		}
	case "Threads":
		if threadsPost.MatchString(u.Path) {
			user, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/@"), "/")
			return "Threads · " + strings.ToLower(user)
		}
	case "Reddit":
		name, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/r/"), "/")
		return "Reddit · r/" + name
	case "note.com":
		user, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
		return "note · " + user
	}
	return ""
}

// groupName replaces the ID of a known Facebook group. The ranking keeps the ID.
func groupName(origin string) string {
	if id, ok := strings.CutPrefix(origin, "Facebook · grup "); ok && focusGroups[id] != "" {
		return "Facebook · " + focusGroups[id]
	}
	return origin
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
	if reason != "" {
		return
	}
	u := safeURL(entry.url)
	if u == nil {
		return
	}
	label := origin(entry.source, u)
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

// communities lists where most distinct links were posted, one per line.
func (p *performance) communities(limit int) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(time.Now())
	rankCommunities(p.Discoveries)
	var b strings.Builder
	for i, d := range p.Discoveries[:min(limit, len(p.Discoveries))] {
		if len(d.Links) == 0 {
			break
		}
		suffix := ""
		if len(d.Links) == 64 {
			suffix = "+"
		}
		fmt.Fprintf(&b, "\n%d. %s: %d%s link", i+1, html.EscapeString(groupName(d.Label)), len(d.Links), suffix)
	}
	return b.String()
}
