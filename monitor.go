package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

func monitor(ctx context.Context, feed source, tg *telegram, queue chan<- item) {
	var started time.Time
	var connected bool
	var weirBackoff time.Duration
	backoff := time.Second
	ready := func() {
		elapsed := time.Since(started)
		if !connected {
			log.Printf("%s: terhubung", feed.name)
		}
		connected = true
		weirBackoff = 0
		backoff = time.Second
		tg.board.set(feed.name, "ok", checkInfo{elapsed: elapsed})
	}
	// Google reports when it indexed a post, not when it was written, so these
	// routes cannot prove a post is fresh. They only feed /komunitas.
	indexed := strings.HasSuffix(feed.name, alertSuffix)
	emit := func(p post) {
		if feed.interval == 0 && !connected {
			ready()
		}
		now := time.Now()
		it, reason := classify(p, now)
		if indexed {
			it, reason = nil, "usia"
		}
		if reason == "iklan" || reason == "habis" || reason == "minta" {
			tg.review.drop(p, reason)
		}
		hash := postHash(p.url)
		tg.perf.observe(feed.name, hash, reason)
		tg.perf.discover(p, now, it, reason)
		tg.board.scan(feed.name, hash, p.at, it != nil)
		if it != nil {
			it.route = feed.name
			select {
			case queue <- *it:
			case <-ctx.Done():
			}
		}
	}
	for ctx.Err() == nil {
		started = time.Now()
		if feed.hook != nil {
			ready() // A webhook is up once it listens, before any match arrives.
		}
		err := feed.run(ctx, emit)
		if ctx.Err() != nil {
			return
		}
		var delay time.Duration
		if err != nil && feed.pollDelay != nil {
			// Weir never charges a refused call, but a timed-out search may
			// have completed. Never borrow another route's budget for retries.
			delay = feed.pollDelay()
		} else {
			delay = tg.board.interval(feed)
		}
		switch {
		case err == nil:
			ready()
		case errors.Is(err, errBudget):
			log.Print(err)
			delay = time.Until(time.Now().UTC().Truncate(24 * time.Hour).Add(24 * time.Hour))
			connected = false
			tg.board.set(feed.name, "jeda kuota", checkInfo{retryAt: time.Now().Add(delay)})
		default:
			connected = false
			code, retry := statusCode(err), retryDelay(err)
			usage := errors.Is(err, errWeirUsage)
			delay = max(delay, retry, backoff)
			if feed.pollDelay != nil {
				switch {
				case retry > 0 && (code == 429 || code == 503 || code == 504):
					// Refusals are free and Weir's Retry-After marks when
					// capacity returns. Waiting longer only misses posts.
					delay = retry
				case usage || code == 503:
					// Only accelerate uncharged failures. A search timeout may
					// have spent credits; keep its normal grant-based interval.
					weirBackoff = min(15*time.Minute, max(2*time.Minute, 2*weirBackoff))
					delay = weirBackoff
				}
			}
			// Jetstream can reject a retired dictionary or a single region;
			// try a new dictionary and region instead of stopping permanently.
			if feed.interval > 0 && code >= 400 && code <= 404 {
				if feed.keyed && code <= 402 {
					log.Printf("%s: %v, berhenti", feed.name, err)
					tg.board.set(feed.name, "berhenti", checkInfo{code: code, reason: failureReason(err)})
					tg.status(ctx, fmt.Sprintf("Claude Radar: %s berhenti (%v). Periksa akses lalu restart radar.", feed.name, err))
					return
				}
				// Public sites refuse a busy address for a while. Don't hammer
				// them, but don't require a manual restart after recovery.
				delay = max(delay, 15*time.Minute)
			}
			log.Printf("%s: %v, coba lagi dalam %v", feed.name, err, delay.Round(time.Second))
			tg.board.set(feed.name, "gagal", checkInfo{
				code: code, reason: failureReason(err), retryAt: time.Now().Add(delay),
				usage: usage, timeout: errors.Is(err, context.DeadlineExceeded),
			})
			backoff = min(time.Minute, 2*backoff)
		}
		if !wait(ctx, delay) {
			return
		}
	}
}

func (t *telegram) watchCoverage(ctx context.Context, feeds []source) {
	var warned, notified bool
	var ticks int
	var evaluated bool
	var told []string // Quiet routes already reported.
	var toldOdd bool
	for wait(ctx, time.Minute) {
		ticks++
		if ticks%5 == 0 {
			t.savePerformance()
			if !evaluated && t.perf.due(time.Now()) {
				msg := message{Text: clip("Evaluasi 7 hari pertama\n\n" + t.perf.report(feeds)), Silent: true, Protect: true}
				if _, err := t.send(ctx, msg); err != nil {
					log.Print("Evaluasi 7 hari belum terkirim.")
					continue
				}
				evaluated = true
				if err := t.perf.reported(); err != nil {
					log.Print("Penanda evaluasi tidak tersimpan.")
				}
			}
		}
		online, outage := t.board.coverage()
		switch {
		case outage && !warned:
			notified = t.status(ctx, "Claude Radar: semua jalur pemantauan terganggu ≥30 menit. Cek /status. Ini bukan kegagalan kirim Telegram.")
			warned = true
		case online && warned:
			if notified {
				t.status(ctx, "Claude Radar: pemantauan berjalan lagi. Detail tiap jalur di /status.")
			}
			warned = false
		}
		quiet := t.board.quietRoutes()
		for _, name := range quiet {
			if !slices.Contains(told, name) && t.status(ctx, fmt.Sprintf("Claude Radar: %s tidak menemukan postingan baru selama 24 jam. Kemungkinan penyedianya bermasalah. Cek /status.", name)) {
				told = append(told, name)
			}
		}
		told = slices.DeleteFunc(told, func(name string) bool { return !slices.Contains(quiet, name) })
		if !t.review.surge(time.Now()) {
			toldOdd = false
		} else if !toldOdd {
			toldOdd = t.status(ctx, fmt.Sprintf("Claude Radar: %d postingan atau lebih dalam 24 jam memuat kode berformat tidak lazim. Kalau format kode Claude berubah, alert akan terlewat. Cek /janggal.", oddPosts))
		}
	}
}

// Ping only while alerts can reach Telegram and some route works. The first
// ping waits one interval, so a crash loop never looks alive.
func heartbeat(ctx context.Context, endpoint string, b *statusBoard) {
	for wait(ctx, 5*time.Minute) {
		if b.health() == "down" {
			continue
		}
		err := fetch(ctx, http.MethodGet, endpoint, nil, nil, func(r io.Reader) error {
			_, err := io.Copy(io.Discard, r)
			return err
		})
		if err != nil && ctx.Err() == nil {
			log.Printf("Heartbeat: %v", err)
		}
	}
}

func watch(ctx context.Context, feeds []source, tg *telegram) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	tg.board = newStatusBoard(feeds)
	tg.board.logOnly = tg.logOnly
	tg.board.queueState(tg.pending)
	if ping := env("RADAR_PING_URL"); ping != "" {
		go heartbeat(ctx, ping, tg.board)
	}
	if addr := env("RADAR_STATUS_ADDR"); addr != "" {
		go serveStatus(ctx, addr, tg.board, feeds)
	}
	if tg.bot != "" {
		var err error
		tg.perf, err = loadPerformance(tg.path + "." + digest(fmt.Sprint(tg.chat))[:12] + ".performance")
		if err != nil {
			log.Print("Statistik persisten tidak tersedia; memakai memori sementara.")
			tg.perf, _ = loadPerformance("")
		}
		defer tg.savePerformance()
		go tg.commands(ctx, feeds)
	}
	// No volatile backlog: the outbox checkpoints arrivals even during send.
	queue := make(chan item)
	var wg sync.WaitGroup
	// Only source workers own the queue. The observer stops on cancellation,
	// including when the last source exits with a permanent error.
	go tg.watchCoverage(ctx, feeds)
	for _, feed := range feeds {
		wg.Go(func() { monitor(ctx, feed, tg, queue) })
	}
	go func() {
		wg.Wait()
		close(queue)
	}()
	if err := tg.deliver(ctx, queue); err != nil {
		cancel()
		wg.Wait()
		return err
	}
	wg.Wait() // Let the stream checkpoint its quota on shutdown.
	if ctx.Err() == nil {
		return errors.New("semua sumber berhenti")
	}
	return nil
}
