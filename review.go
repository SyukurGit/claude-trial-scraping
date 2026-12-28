package main

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	reviewAge = 24 * time.Hour
	// All 135 real posts checked on 28 December 2026 had the usual form, so a
	// handful of others within reviewAge suggests that Claude changed it.
	oddPosts = 5
)

// review holds what the owner may want to check by hand: raw unusual codes,
// and posts dropped for their wording despite a code. Both lists are bounded
// and in memory only, and neither ever becomes an alert.
type review struct {
	mu      sync.Mutex
	odd     []oddCode
	dropped []droppedPost
}

type oddCode struct {
	code, url string
	at        time.Time
}

type droppedPost struct {
	source, url, reason string
	at                  time.Time
}

// separate keeps the usual codes on the item and reports whether any is left.
func (r *review) separate(it *item, now time.Time) bool {
	n := 0
	for i, code := range it.codes {
		if usualCode(code) {
			it.codes[n], it.keys[n] = code, it.keys[i]
			n++
			continue
		}
		r.add(oddCode{code: strings.Clone(code), url: it.url, at: it.at}, now)
	}
	clear(it.codes[n:])
	clear(it.keys[n:])
	it.codes, it.keys = it.codes[:n], it.keys[:n]
	return n > 0
}

func (r *review) add(odd oddCode, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prune(now)
	if slices.ContainsFunc(r.odd, func(row oddCode) bool { return row.code == odd.code }) {
		return
	}
	if len(r.odd) == 32 {
		r.odd = slices.Delete(r.odd, 0, 1)
	}
	r.odd = append(r.odd, odd)
}

func (r *review) prune(now time.Time) {
	r.odd = slices.DeleteFunc(r.odd, func(row oddCode) bool { return now.Sub(row.at) >= reviewAge })
}

// surge counts posts, not codes: a single post can list a dozen fakes.
func (r *review) surge(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prune(now)
	posts := make(map[string]bool)
	for _, row := range r.odd {
		posts[row.url] = true
	}
	return len(posts) >= oddPosts
}

func (r *review) text(now time.Time) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prune(now)
	if len(r.odd) == 0 {
		return "🔎 Kode janggal\n\nTidak ada dalam 24 jam terakhir."
	}
	var b strings.Builder
	b.WriteString("🔎 Kode janggal · 24 jam terakhir\nFormatnya tidak lazim, bisa palsu. Periksa manual hanya di claude.ai.\n")
	for _, row := range slices.Backward(r.odd) {
		fmt.Fprintf(&b, "\n%s WIB · %s", row.at.In(wib).Format("15:04:05"), row.code)
	}
	return b.String()
}

func (r *review) drop(p post, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p.url == "" || slices.ContainsFunc(r.dropped, func(row droppedPost) bool { return row.url == p.url }) {
		return
	}
	if len(r.dropped) == 20 {
		r.dropped = slices.Delete(r.dropped, 0, 1)
	}
	r.dropped = append(r.dropped, droppedPost{p.source, strings.Clone(p.url), reason, p.at})
}

func (r *review) droppedText() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.dropped) == 0 {
		return "🚫 Disaring\n\nBelum ada sejak bot menyala."
	}
	var b strings.Builder
	b.WriteString("🚫 Disaring · 20 terakhir\nMemuat kode, tapi tidak dikirim karena kata-katanya terbaca sebagai iklan, pass habis atau permintaan.\n")
	for _, row := range slices.Backward(r.dropped) {
		fmt.Fprintf(&b, "\n%s WIB · %s · %s\n%s\n", row.at.In(wib).Format("02/01 15:04"), row.source, row.reason, row.url)
	}
	return b.String()
}
