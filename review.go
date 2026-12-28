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

// review holds unusual codes for a warning that the format may have changed.
// The list is bounded and in memory only, and never becomes an alert.
type review struct {
	mu  sync.Mutex
	odd []oddCode
}

type oddCode struct {
	code, url string
	at        time.Time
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

// text lists the codes, newest first.
func (r *review) text(now time.Time) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prune(now)
	var b strings.Builder
	for _, row := range slices.Backward(r.odd) {
		fmt.Fprintf(&b, "\n%s · %s", row.at.In(wib).Format("15:04"), row.code)
	}
	return b.String()
}
