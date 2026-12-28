package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestMonitorRecoveryAndDuplicateDelivery(t *testing.T) {
	t.Setenv("RADAR_PING_URL", "")
	t.Setenv("RADAR_STATUS_ADDR", "")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		tg := &telegram{endpoint: "https://api.telegram.org/bot42:test/", chat: 23, path: filepath.Join(t.TempDir(), "42.json"), seen: make(map[string]int64)}
		var notices, alerts int
		useTestTransport(t, func(r *http.Request) (int, string) {
			var msg message
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
				return 400, ""
			}
			if msg.Reply != nil {
				alerts++
			} else {
				notices++
				if !msg.Silent {
					t.Error("an outage notice must not sound like a pass")
				}
			}
			return 200, `{"ok":true,"result":{"chat":{"type":"private","id":23},"message_id":1}}`
		})
		attempt := 0
		feed := source{name: "Threads", interval: 15 * time.Minute, run: func(ctx context.Context, emit func(post)) error {
			attempt++
			if attempt <= 3 {
				return errors.New("offline")
			}
			if attempt == 5 {
				cancel()
				return ctx.Err()
			}
			p := post{source: "Threads", url: "https://threads.com/@a/post/1", text: "https://claude.ai/referral/NS6KRleuZQ", at: time.Now()}
			emit(p)
			p.source, p.url = "Reddit", "https://www.reddit.com/r/claude/comments/1/"
			emit(p)
			return nil
		}}
		if err := watch(ctx, []source{feed}, tg); err != nil || notices != 2 || alerts != 1 || len(tg.seen) != 1 {
			t.Fatalf("expected outage, recovery and one confirmed alert; notices=%d alerts=%d seen=%d err=%v", notices, alerts, len(tg.seen), err)
		}
	})
}

func TestMonitorPartialWeirOutage(t *testing.T) {
	t.Setenv("RADAR_PING_URL", "")
	t.Setenv("RADAR_STATUS_ADDR", "")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		start := time.Now()
		var checks []time.Duration
		useTestTransport(t, func(r *http.Request) (int, string) {
			if r.URL.Path != "/v1/usage" {
				t.Errorf("unexpected search or Telegram notice: %s", r.URL.Path)
				return 400, ""
			}
			checks = append(checks, time.Since(start))
			if len(checks) == 6 {
				cancel()
			}
			return 503, `{"error":{"code":"internal_error","retryable":true}}`
		})
		feed := weirSource("test")
		healthy := source{name: "Threads", interval: time.Minute, run: func(context.Context, func(post)) error { return nil }}
		tg := &telegram{endpoint: "https://api.telegram.org/bot42:test/", chat: 23}
		if err := watch(ctx, []source{feed, healthy}, tg); err != nil {
			t.Fatal(err)
		}
		for i, minutes := range []int{0, 2, 6, 14, 29, 44} {
			if i >= len(checks) || checks[i] != time.Duration(minutes)*time.Minute {
				t.Fatalf("unbounded retries or slow recovery: %v", checks)
			}
		}
		v := tg.board.view()
		detail := connectionInfo(feed, v.sources[0])
		if tg.board.health() != "degraded" || v.sources[1].State != "ok" || !strings.Contains(detail, "503") || !strings.Contains(detail, "kuota") || !strings.Contains(detail, "internal_error") {
			t.Fatalf("partial outage must stay visible: %+v, %s", v, detail)
		}
	})
}

func TestMonitorWeirHonorsRefusalAndAmbiguousSearch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		start := time.Now()
		attempts := 0
		feed := source{name: "X (Weir Free)", interval: weirInterval,
			pollDelay: func() time.Duration { return weirInterval },
			run: func(context.Context, func(post)) error {
				attempts++
				switch attempts {
				case 1:
					return &httpFailure{status: 503, delay: 30 * time.Minute}
				case 2:
					if time.Since(start) != 30*time.Minute {
						t.Error("ignored Retry-After")
					}
					return context.DeadlineExceeded
				default:
					cancel()
					return ctx.Err()
				}
			},
		}
		tg := &telegram{logOnly: true, board: newStatusBoard([]source{feed})}
		monitor(ctx, feed, tg, nil)
		if time.Since(start) != 50*time.Minute {
			t.Fatal("a timed-out search might still have spent credits")
		}
	})
}

func TestMonitorDropsPostsTooOldToAlert(t *testing.T) {
	const x, group = "https://x.com/i/status/1", "https://www.facebook.com/groups/1/posts/2/"
	for _, tc := range []struct {
		route, source, url string
		age                time.Duration
		sent               int
	}{
		{weirName, "X", x, alertAge - time.Second, 1},
		{weirName, "X", x, alertAge, 0},
		{boxFacebookName, "Facebook", group, slowAlertAge - time.Second, 1},
		{boxFacebookName, "Facebook", group, slowAlertAge, 0},
		{"Facebook" + alertSuffix, "Facebook", group, 0, 0}, // Google's time is not the post's.
	} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			feed := source{name: tc.route, interval: weirInterval}
			feed.run = func(_ context.Context, emit func(post)) error {
				emit(post{source: tc.source, url: tc.url, at: time.Now().Add(-tc.age), text: "https://claude.ai/referral/aB0-cD_e12"})
				cancel()
				return nil
			}
			queue := make(chan item, 1)
			monitor(ctx, feed, &telegram{logOnly: true, board: newStatusBoard([]source{feed})}, queue)
			if len(queue) != tc.sent {
				t.Errorf("%s at %v: queued %d alerts, want %d", tc.route, tc.age, len(queue), tc.sent)
			}
		})
	}
}

func TestMonitorListsPostsDroppedForWording(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	feed := source{name: yahooName, interval: time.Second}
	feed.run = func(_ context.Context, emit func(post)) error {
		p := post{source: "X", url: "https://x.com/i/status/1", at: time.Now(), text: "Jual claude.ai/referral/NS6KRleuZQ"}
		emit(p)
		emit(p)
		p.url, p.text = "https://x.com/i/status/2", "Claude itu bagus"
		emit(p)
		cancel()
		return nil
	}
	tg := &telegram{logOnly: true, board: newStatusBoard([]source{feed})}
	monitor(ctx, feed, tg, nil)
	if text := tg.review.droppedText(); strings.Count(text, "status/1") != 1 || !strings.Contains(text, "X · habis") || strings.Contains(text, "status/2") {
		t.Fatalf("want only the filtered post with a code, once: %s", text)
	}
}

func TestCoverageWarnsOnceAboutQuietRoutesAndOddCodes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var notices []string
		useTestTransport(t, func(r *http.Request) (int, string) {
			var msg message
			if json.NewDecoder(r.Body).Decode(&msg) != nil || !msg.Silent {
				t.Error("a warning must not sound like a pass")
			}
			notices = append(notices, msg.Text)
			return 200, `{"ok":true,"result":{"chat":{"type":"private","id":23},"message_id":1}}`
		})
		feeds := []source{{name: redlistenName}, {name: yahooName}, {name: "Mastodon"}}
		tg := &telegram{endpoint: "https://api.telegram.org/bot42:test/", chat: 23, board: newStatusBoard(feeds)}
		for _, feed := range feeds {
			tg.board.set(feed.name, "ok", checkInfo{})
		}
		go tg.watchCoverage(ctx, feeds)
		time.Sleep(12 * time.Hour)
		tg.board.scan(yahooName, 1, time.Now(), false)
		time.Sleep(13 * time.Hour)
		synctest.Wait()
		if len(notices) != 1 || !strings.Contains(notices[0], redlistenName) || tg.board.health() != "degraded" {
			t.Fatalf("want one warning about the quiet webhook: %q", notices)
		}
		tg.board.scan(redlistenName, 2, time.Now(), true)
		if tg.board.health() != "ok" {
			t.Fatal("a new post did not clear the warning")
		}
		add := func(code, url string) { tg.review.add(oddCode{code: code, url: url, at: time.Now()}, time.Now()) }
		for _, code := range strings.Fields("a b c d e f g h") {
			add(code, "https://x.com/i/status/1")
		}
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if len(notices) != 1 {
			t.Fatalf("one post full of odd codes looked like a new format: %q", notices)
		}
		for _, code := range strings.Fields("i j k l") {
			add(code, "https://x.com/i/status/"+code)
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if len(notices) != 2 || !strings.Contains(notices[1], "/janggal") {
			t.Fatalf("want one warning about odd codes: %q", notices)
		}
	})
}

func TestWeirRefusalRetriesWhenCapacityReturns(t *testing.T) {
	res := &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"37"}},
		Body: io.NopCloser(strings.NewReader(`{"error":{"code":"rate_limit_exceeded","message":"Busy","details":{"reason":"free_capacity","retryAfterSeconds":37}}}`))}
	refusal := responseError(res)
	if retryDelay(refusal) != 37*time.Second || refusal.Error() != "HTTP 429 free_capacity" {
		t.Fatalf("lost Weir refusal detail: %v after %v", refusal, retryDelay(refusal))
	}
	res.Body = io.NopCloser(strings.NewReader(`{"error":{"code":"Bearer secret.token"}}`))
	if err := responseError(res); err.Error() != "HTTP 429" {
		t.Fatalf("free text from a response reached the error: %v", err)
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		start := time.Now()
		var checks []time.Duration
		feed := source{name: "X (Weir Free)", interval: weirInterval, pollDelay: func() time.Duration { return 12 * time.Minute }}
		feed.run = func(context.Context, func(post)) error {
			checks = append(checks, time.Since(start))
			if len(checks) == 9 {
				cancel()
				return ctx.Err()
			}
			return refusal
		}
		tg := &telegram{logOnly: true, board: newStatusBoard([]source{feed})}
		monitor(ctx, feed, tg, nil)
		for i, at := range checks {
			if at != time.Duration(i)*37*time.Second {
				t.Fatalf("free refusal was not retried when capacity returned: %v", checks)
			}
		}
		s := tg.board.view().sources[0]
		if detail := connectionInfo(feed, s); !strings.Contains(detail, "kapasitas gratis Weir sedang penuh") || s.Failures != 0 {
			t.Fatalf("a full window looked like a broken route: %s, %d failures", detail, s.Failures)
		}
	})
}

func TestHeartbeatWaitsAndPausesWhileDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		start := time.Now()
		pings := make(chan time.Duration, 4)
		useTestTransport(t, func(*http.Request) (int, string) {
			pings <- time.Since(start)
			return 200, "OK"
		})
		b := newStatusBoard([]source{{name: "Mastodon"}})
		b.set("Mastodon", "ok", checkInfo{})
		b.queueState([]*queuedAlert{{Attempts: 1}})
		go heartbeat(ctx, "https://hc-ping.com/test", b)
		time.Sleep(7 * time.Minute)
		b.queueState(nil)
		time.Sleep(4 * time.Minute)
		cancel()
		if len(pings) != 1 || <-pings != 10*time.Minute {
			t.Fatal("heartbeat must wait one interval and pause while alerts cannot be delivered")
		}
	})
}

func TestMonitorRefusedAccess(t *testing.T) {
	for _, tc := range []struct {
		status int
		keyed  bool
		stops  bool
	}{{403, true, false}, {402, false, false}, {402, true, true}} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			start := time.Now()
			n := 0
			feed := source{name: "Mastodon", interval: time.Minute, keyed: tc.keyed, run: func(context.Context, func(post)) error {
				n++
				switch n {
				case 1:
					return &httpFailure{status: tc.status}
				case 3:
					cancel()
				}
				return nil
			}}
			tg := &telegram{logOnly: true, board: newStatusBoard([]source{feed})}
			monitor(ctx, feed, tg, nil)
			state := tg.board.view().sources[0].State
			if tc.stops {
				if n != 1 || state != "berhenti" {
					t.Errorf("HTTP %d kept a keyed route polling: %d checks, %s", tc.status, n, state)
				}
			} else if n != 3 || time.Since(start) != 16*time.Minute || state != "ok" {
				t.Errorf("HTTP %d, keyed %v: did not recover after cooldown: %d checks, %v", tc.status, tc.keyed, n, time.Since(start))
			}
		})
	}
}
