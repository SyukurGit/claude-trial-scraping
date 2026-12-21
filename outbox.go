package main

import (
	"context"
	"fmt"
	"log"
	"time"
)

// Persist only what is needed to rebuild the notification. The private
// state file is replaced atomically with seen and pending in one snapshot.
type queuedAlert struct {
	Route, Source, URL string
	At                 time.Time
	Keys, Codes        []string
	RetryAt            time.Time `json:"retry_at,omitzero"`
	Attempts           int       `json:"attempts,omitempty"`
	Arrived            time.Time `json:"arrived,omitzero"` // First sight of a late index entry.
}

func (q *queuedAlert) signal() item {
	return item{route: q.Route, source: q.Source, url: q.URL, at: q.At, arrived: q.Arrived, keys: q.Keys, codes: q.Codes}
}

func (t *telegram) enqueue(it item) error {
	now := time.Now()
	if !t.review.separate(&it, now) {
		return nil
	}
	cutoff := now.Add(-24 * time.Hour).UnixMilli()
	for key, at := range t.seen {
		if at <= cutoff {
			delete(t.seen, key)
		}
	}
	fresh := unseen(it, t.seen)
	if fresh != nil {
		fresh = unseen(*fresh, t.reserved)
	}
	duplicates := len(it.keys)
	if fresh != nil {
		duplicates -= len(fresh.keys)
	}
	t.perf.duplicate(it.route, duplicates)
	if fresh == nil || now.Sub(windowStart(it.at, it.arrived)) >= staleAge {
		return nil
	}
	if t.logOnly {
		for _, key := range fresh.keys {
			t.seen[key] = now.UnixMilli()
		}
		log.Printf("%s: kandidat baru (%d kode); Telegram nonaktif.", it.source, len(fresh.codes))
		return nil
	}
	if t.reserved == nil {
		t.reserved = make(map[string]int64)
	}
	for _, key := range fresh.keys {
		t.reserved[key] = 1
	}
	t.pending = append(t.pending, &queuedAlert{Route: it.route, Source: it.source, URL: it.url, At: it.at, Arrived: it.arrived, Keys: fresh.keys, Codes: fresh.codes})
	return t.save()
}

func (t *telegram) remove(i int) {
	for _, key := range t.pending[i].Keys {
		delete(t.reserved, key)
	}
	t.pending = append(t.pending[:i], t.pending[i+1:]...)
}

// Do not sleep on a single item. Only Telegram's Retry-After applies to
// the whole chat. An expired entry must wake us even during a long pause.
func (t *telegram) next(now time.Time) (*queuedAlert, time.Time, error) {
	var best *queuedAlert
	var wake time.Time
	before := len(t.pending)
	for i := 0; i < len(t.pending); {
		q := t.pending[i]
		expires := windowStart(q.At, q.Arrived).Add(staleAge)
		if !now.Before(expires) {
			t.remove(i)
			t.board.drop()
			log.Printf("%s: alert kedaluwarsa sebelum konfirmasi", q.Source)
			continue
		}
		i++
		due := q.RetryAt
		if t.blockedUntil.After(due) {
			due = t.blockedUntil
		}
		if !due.After(now) {
			if best == nil || priority(q.Codes) < priority(best.Codes) {
				best = q
			}
			continue
		}
		if expires.Before(due) {
			due = expires
		}
		if wake.IsZero() || due.Before(wake) {
			wake = due
		}
	}
	if before != len(t.pending) {
		return best, wake, t.save()
	}
	return best, wake, nil
}

func (t *telegram) finish(q *queuedAlert, silent bool, messageID int64, err error) error {
	now := time.Now()
	if err != nil {
		log.Printf("Telegram: %v", err)
		switch code := statusCode(err); code {
		case 401, 404:
			return err // Invalid bot token. Leave pending intact.
		case 400:
			t.board.drop() // A malformed message must not poison the queue.
		default:
			delay := retryDelay(err)
			if delay <= 0 {
				delay = min(15*time.Second, time.Second<<min(q.Attempts, 4))
			}
			if code == 403 {
				// The owner blocked the bot. Exiting would only restart into the
				// same refusal: retry rarely, report down and let alerts expire.
				delay = max(delay, 10*time.Minute)
			}
			q.Attempts++
			q.RetryAt = now.Add(delay)
			if code == 429 || code == 403 {
				t.blockedUntil = q.RetryAt
			}
			return t.save()
		}
	} else {
		for _, key := range q.Keys {
			t.seen[key] = now.UnixMilli()
		}
	}
	for i, entry := range t.pending {
		if entry == q {
			t.remove(i)
			break
		}
	}
	if saveErr := t.save(); saveErr != nil {
		return saveErr
	}
	if err == nil {
		lag := max(now.Sub(q.At), 0)
		t.board.alert(q.Route, priority(q.Codes), lag, silent)
		t.perf.delivered(q.Route, q.Keys, len(q.Codes), lag, messageID)
		t.savePerformance()
		fmt.Printf("%s: Telegram mengonfirmasi pesan %d ms setelah waktu sumber (senyap=%t).\n", q.Source, lag.Milliseconds(), silent)
	}
	return nil
}

// This loop alone mutates on-disk state. Keep admitting and checkpointing
// candidates while one request is in flight, up to a bounded backlog.
func (t *telegram) deliver(ctx context.Context, input <-chan item) error {
	// Older versions queued unusual codes, sometimes alongside a normal pass.
	// Reclassify once on recovery without losing Retry-After or the good keys.
	changed := false
	for i := len(t.pending) - 1; i >= 0; i-- {
		q := t.pending[i]
		for j, code := range q.Codes {
			if !usualCode(code) {
				delete(t.reserved, q.Keys[j])
				changed = true
			}
		}
		it := q.signal()
		if !t.review.separate(&it, time.Now()) {
			t.pending = append(t.pending[:i], t.pending[i+1:]...)
			continue
		}
		q.Keys, q.Codes = it.keys, it.codes
	}
	if changed {
		if err := t.save(); err != nil {
			return err
		}
	}
	var sending *queuedAlert
	var silent bool // Record the request actually acknowledged, not its age after transit.
	type result struct {
		id  int64
		err error
	}
	done := make(chan result, 1)
	for input != nil || len(t.pending) > 0 {
		if ctx.Err() != nil {
			if sending != nil {
				if ack := <-done; ack.err == nil {
					return t.finish(sending, silent, ack.id, nil)
				}
			}
			return nil
		}
		var timer <-chan time.Time
		if sending == nil && len(t.pending) != 0 {
			now := time.Now()
			q, wake, err := t.next(now)
			if err != nil {
				return err
			}
			if q != nil {
				sending = q
				msg := notification(q.signal(), now)
				silent = msg.Silent
				// Finish a send already in flight on shutdown, or the restart would repeat it.
				go func() {
					id, err := t.send(context.WithoutCancel(ctx), msg)
					done <- result{id, err}
				}()
			} else if !wake.IsZero() {
				timer = time.After(time.Until(wake))
			} else {
				continue
			}
		}
		in := input
		if len(t.pending) >= 128 {
			in = nil
		}
		select {
		case <-ctx.Done():
		case <-timer:
		case it, ok := <-in:
			if !ok {
				input = nil
			} else if err := t.enqueue(it); err != nil {
				return err
			}
		case ack := <-done:
			if ack.err != nil && ctx.Err() != nil {
				return nil
			}
			if err := t.finish(sending, silent, ack.id, ack.err); err != nil {
				return err
			}
			sending = nil
		}
	}
	return nil
}
