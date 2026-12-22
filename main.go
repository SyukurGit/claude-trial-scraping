package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

func sources(check bool) ([]source, error) {
	feeds := []source{
		{name: "X (Yahoo JP)", interval: 15 * time.Second, run: yahooRealtime()},
		// Meta answered 429 after about 1,400 searches in 12 hours at 30s.
		{name: "Threads (web)", interval: 2 * time.Minute, run: threadsWeb()},
		{name: "Mastodon", interval: time.Minute, run: mastodon},
		{name: "V2EX", interval: 90 * time.Second, run: v2ex},
		v2Discussions(),
		{name: "Hacker News", interval: 45 * time.Second, run: hackerNews},
		hnDiscussions(),
		// These scans stay independent so either can cover a dropped stream,
		// a daily budget pause, or a late index entry missed by the other.
		blueskySearch("Bluesky (domain)", "*&domain=claude.ai"),
		blueskySearch("Bluesky (teks)", "claude"),
	}
	live, err := liveSource(check)
	if err != nil {
		return nil, err
	}
	if live.run != nil {
		feeds = append(feeds, live)
	}
	if key := env("RADAR_WEIR_KEY"); key != "" {
		feeds = append(feeds, weirSource(key))
	}
	if key, groups := env("RADAR_BOX_KEY"), env("RADAR_FB_BOX_GROUPS"); key != "" || groups != "" {
		box, err := boxFacebookSource(key, groups)
		if err != nil {
			return nil, err
		}
		feeds = append(feeds, box)
	}
	// Matches are pushed, so a one-off check has nothing to poll.
	if secret := env("RADAR_REDLISTEN_SECRET"); secret != "" && !check {
		if env("RADAR_STATUS_ADDR") == "" {
			return nil, errors.New("RADAR_REDLISTEN_SECRET membutuhkan RADAR_STATUS_ADDR untuk menerima webhook")
		}
		feeds = append(feeds, redlistenSource(secret))
	}
	channels, err := channelSources()
	if err != nil {
		return nil, err
	}
	forums, err := feedSources()
	if err != nil {
		return nil, err
	}
	return append(append(feeds, channels...), forums...), nil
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
				if candidate(p, p.at) != nil {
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
