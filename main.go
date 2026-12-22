package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

func sources(check bool) ([]source, error) {
	feeds, err := socialSources()
	if err != nil {
		return nil, err
	}
	forums, err := feedSources()
	if err != nil {
		return nil, err
	}
	channels, err := channelSources()
	if err != nil {
		return nil, err
	}
	feeds = append(feeds, channels...)
	feeds = append(feeds, discussionSources()...)
	live, err := liveSource(check)
	if err != nil {
		return nil, err
	}
	if live.run != nil {
		feeds = append(feeds, live)
	}
	// Matches are pushed, so a one-off check has nothing to poll.
	if secret := env("RADAR_REDLISTEN_SECRET"); secret != "" && !check {
		if env("RADAR_STATUS_ADDR") == "" {
			return nil, errors.New("RADAR_REDLISTEN_SECRET membutuhkan RADAR_STATUS_ADDR untuk menerima webhook")
		}
		feeds = append(feeds, redlistenSource(secret))
	}
	// These scans stay independent so either can cover a dropped stream,
	// a daily budget pause, or a late index entry missed by the other.
	feeds = append(feeds, blueskySearch("Bluesky (domain)", "*&domain=claude.ai"), blueskySearch("Bluesky (teks)", "claude"))
	return append(feeds, forums...), nil
}

func checkFeeds(ctx context.Context, feeds []source) error {
	var wg sync.WaitGroup
	failures := make(chan error, len(feeds))
	for _, feed := range feeds {
		wg.Go(func() {
			// Weir checks the free balance before its separate search request.
			timeout := 45 * time.Second
			if feed.pollDelay != nil {
				timeout = 70 * time.Second
			}
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			var records, matches, fresh int
			err := feed.run(ctx, func(p post) {
				records++
				if it := candidate(p, p.at); it != nil && len(it.codes) > 0 {
					matches++
				}
				if candidate(p, time.Now()) != nil {
					fresh++
				}
			})
			if err != nil {
				failures <- fmt.Errorf("%s: %w", feed.name, err)
				return
			}
			log.Printf("%s: %d postingan, %d pola referral termasuk arsip, %d kandidat baru.", feed.name, records, matches, fresh)
		})
	}
	wg.Wait()
	close(failures)
	var errs []error
	for err := range failures {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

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
	emit := func(p post) {
		if feed.interval == 0 && !connected {
			ready()
		}
		now := time.Now()
		it, reason := classify(p, now)
		if it != nil && feed.name == "X (Weir Free)" && now.Sub(p.at) > weirXAge {
			it, reason = nil, "usia"
		}
		hash := postHash(p.url)
		tg.perf.observe(feed.name, hash, reason)
		if strings.HasSuffix(feed.name, alertSuffix) || p.source == "Threads" {
			tg.perf.discover(p, now, it, reason)
		}
		tg.board.scan(feed.name, hash, windowStart(p.at, p.arrived), it != nil)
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
			log.Printf("%s: %v", feed.name, err)
			usage := errors.Is(err, errWeirUsage)
			if feed.pollDelay != nil {
				switch code := statusCode(err); {
				case (code == 429 || code == 503 || code == 504) && retryDelay(err) > 0:
					// Refusals are free and Weir's Retry-After marks when
					// capacity returns. Waiting longer only misses posts.
					delay = retryDelay(err)
				case usage || code == 429 || code == 503:
					// Only accelerate uncharged failures. A search timeout may
					// have spent credits; keep its normal grant-based interval.
					weirBackoff = min(15*time.Minute, max(2*time.Minute, 2*weirBackoff))
					delay = weirBackoff
				}
			}
			// Jetstream can reject a retired dictionary or a single region;
			// try a new dictionary and region instead of stopping permanently.
			if feed.interval > 0 {
				switch statusCode(err) {
				case 403, 404:
					// Public feeds can be temporarily restricted. Don't hammer
					// them, but don't require a manual restart after recovery.
					delay = max(delay, 15*time.Minute)
				case 400, 401, 402:
					tg.board.set(feed.name, "berhenti", checkInfo{code: statusCode(err), reason: failureReason(err)})
					tg.status(ctx, fmt.Sprintf("Claude Radar: %s berhenti (%v). Periksa akses lalu restart radar.", feed.name, err))
					return
				}
			}
			delay = max(delay, retryDelay(err), backoff)
			tg.board.set(feed.name, "gagal", checkInfo{
				code: statusCode(err), reason: failureReason(err), retryAt: time.Now().Add(delay),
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
	for wait(ctx, time.Minute) {
		ticks++
		if ticks%5 == 0 {
			t.savePerformance()
			if !evaluated && t.perf.due(time.Now()) {
				msg := message{Text: "Evaluasi pertama · " + t.perf.report(feeds), Silent: true, Protect: true}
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
			notified = t.status(ctx, "Claude Radar: semua jalur pemantauan terganggu ≥30 menit. Cek /koneksi. Ini bukan kegagalan kirim Telegram.")
			warned = true
		case online && warned:
			if notified {
				t.status(ctx, "Claude Radar: pemantauan berjalan lagi. Detail tiap jalur di /koneksi.")
			}
			warned = false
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

func run() int {
	check := flag.Bool("check", false, "cek semua sumber dan token tanpa mengirim pesan")
	pair := flag.Bool("pair", false, "pasangkan chat Telegram pribadi lalu keluar")
	flag.Parse()
	if flag.NArg() != 0 || *check && *pair {
		flag.Usage()
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	feeds, err := sources(*check)
	if err == nil {
		err = validStatusAddr(env("RADAR_STATUS_ADDR"))
	}
	if err != nil {
		log.Print(err)
		return 2
	}
	names := make([]string, 0, len(feeds))
	for _, f := range feeds {
		names = append(names, f.name)
	}
	log.Printf("Sumber dipilih: %s.", strings.Join(names, ", "))
	if !configured(feeds, "X") {
		log.Print("X otomatis nonaktif. Gunakan RADAR_WEIR_KEY, RADAR_X_RSS atau tombol pencarian manual di Telegram.")
	}
	tg, err := connectTelegram(ctx, env("RADAR_TG_TOKEN"), *check, *pair, feeds)
	if err == nil && !*pair {
		if *check {
			err = checkFeeds(ctx, feeds)
		} else {
			err = watch(ctx, feeds, tg)
		}
	}
	if err != nil && ctx.Err() == nil {
		log.Printf("Claude Radar: %v", err)
		if tg == nil && !*check && (!telegramToken.MatchString(env("RADAR_TG_TOKEN")) || statusCode(err) == 401 || statusCode(err) == 404 || errors.Is(err, errPairRequired) || errors.Is(err, errChatID)) {
			return 2
		}
		return 1
	}
	return 0
}

func main() {
	log.SetFlags(0)
	os.Exit(run())
}
