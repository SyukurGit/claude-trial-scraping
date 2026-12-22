package main

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// Raw unusual codes stay in a bounded, owner-only, in-memory list. Neither
// a mixed post nor a repeat scan can push an unusual code to Telegram.
type oddReview struct {
	mu   sync.Mutex
	rows []oddCode
}

type oddCode struct {
	code string
	at   time.Time
}

// separate keeps the usual codes on the item and reports whether any is left.
func (r *oddReview) separate(it *item, now time.Time) bool {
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
	if slices.ContainsFunc(r.rows, func(row oddCode) bool { return row.code == code }) {
		return
	}
	if len(r.rows) == 16 {
		r.rows = slices.Delete(r.rows, 0, 1)
	}
	r.rows = append(r.rows, oddCode{code: strings.Clone(code), at: at})
}

func (r *oddReview) prune(now time.Time) {
	r.rows = slices.DeleteFunc(r.rows, func(row oddCode) bool { return now.Sub(row.at) >= staleAge })
}

func (r *oddReview) text(now time.Time) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prune(now)
	if len(r.rows) == 0 {
		return "🔎 Kode janggal\n\nTidak ada dalam 30 menit terakhir."
	}
	var b strings.Builder
	b.WriteString("🔎 Kode janggal · 30 menit terakhir\nFormatnya tidak lazim, bisa palsu. Periksa manual hanya di claude.ai.\n")
	for _, row := range slices.Backward(r.rows) {
		fmt.Fprintf(&b, "\n%s WIB · %s", row.at.In(wib).Format("15:04:05"), row.code)
	}
	return b.String()
}
