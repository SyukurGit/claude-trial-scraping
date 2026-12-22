package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Public checks cannot exercise these sources without account credentials.
func TestOptionalSourceMetadata(t *testing.T) {
	const code = "NS6KRleuZQ"
	const link = "https://claude.ai/referral/" + code
	at := parseTime("2026-10-01T10:00:00Z")
	useTestTransport(t, func(r *http.Request) (int, string) {
		switch r.URL.Host {
		case "graph.threads.com":
			if r.URL.Path == "/v1.0/me" {
				return 200, `{"username":"owner"}`
			}
			return 200, `{"data":[{"permalink":"https://www.threads.com/@a/post/x","timestamp":"2026-10-01T10:00:00+0000","link_attachment_url":"` + link + `"}]}`
		case "graph.facebook.com":
			return 200, `{"data":[{"is_published":true,"permalink_url":"https://www.facebook.com/1/posts/2","created_time":"2026-10-01T10:00:00+0000","attachments":{"data":[{"unshimmed_url":"` + link + `"}]}},{"is_published":false,"permalink_url":"https://www.facebook.com/1/posts/3","created_time":"2026-10-01T10:00:00+0000","message":"` + link + `"}]}`
		case "www.reddit.com":
			return 200, `{"access_token":"test-access","expires_in":3600}`
		case "oauth.reddit.com":
			if r.Header.Get("Authorization") != "Bearer test-access" {
				return 401, ""
			}
			if strings.HasSuffix(r.URL.Path, "/comments") {
				return 200, fmt.Sprintf(`{"data":{"children":[{"data":{"created_utc":%d,"body":"%s","permalink":"/r/claude/comments/1/weekly/2/"}}]}}`, at.Unix(), link)
			}
			return 200, `{"data":{"children":[]}}`
		}
		return 404, ""
	})
	for _, scan := range []func(context.Context, func(post)) error{threads("test"), facebook("1", "test"), reddit("id", "secret", "reader")} {
		var received int
		err := scan(t.Context(), func(p post) {
			it := candidate(p, at)
			if it == nil || len(it.codes) != 1 || it.codes[0] != code {
				t.Fatalf("lost link: %+v", p)
			}
			received++
		})
		if err != nil || received != 1 {
			t.Fatalf("public referrals: %d, err=%v", received, err)
		}
	}
}

func TestWeirDoesNotSearchPaidAccount(t *testing.T) {
	useTestTransport(t, func(r *http.Request) (int, string) {
		if r.URL.Path != "/v1/usage" {
			t.Fatal("attempt to spend a paid balance")
		}
		return 200, `{"data":{"tier":"t1","spendingPaused":false,"available":50,"balance":50,"freeGrant":{"remaining":50,"resetsAt":"2099-01-01T00:00:00Z"}}}`
	})
	for _, feed := range []source{weirSource("X", "test", 1, true, weirX()), weirSource("Reddit", "test", 3, true, weirReddit)} {
		if err := feed.run(t.Context(), nil); err == nil {
			t.Fatalf("%s did not signal unavailable free access", feed.name)
		}
	}
}

func TestWeirRedditReferralAndSharedBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		const code = "NS6KRleuZQ"
		useTestTransport(t, func(req *http.Request) (int, string) {
			if req.Header.Get("Authorization") != "Bearer reddit-only" {
				t.Fatal("wrong key")
			}
			if req.URL.Path == "/v1/usage" {
				return 200, fmt.Sprintf(`{"data":{"tier":"free","spendingPaused":false,"balance":6,"available":6,"freeGrant":{"remaining":6,"resetsAt":%q}}}`, now.Add(time.Hour).Format(time.RFC3339))
			}
			var q struct {
				Limit int
				Sort, Time string
			}
			if req.URL.Path != "/v1/reddit/search" || json.NewDecoder(req.Body).Decode(&q) != nil || q.Sort != "new" || q.Time != "hour" || q.Limit != 1 {
				t.Fatalf("wrong or over-budget search: %+v", q)
			}
			return 200, fmt.Sprintf(`{"data":[{"permalink":"/r/ClaudeAI/comments/xyz/","createdAt":%q,"urlOverriddenByDest":"https://claude.ai/referral/%s"}]}`, now.Format(time.RFC3339), code)
		})
		feed := weirSource("Reddit", "reddit-only", 3, true, weirReddit)
		var got *item
		err := feed.run(t.Context(), func(p post) { got = candidate(p, now) })
		if err != nil || got == nil || got.url != "https://www.reddit.com/r/ClaudeAI/comments/xyz/" || len(got.codes) != 1 || got.codes[0] != code {
			t.Fatalf("Reddit referral missing: %+v, %v", got, err)
		}
		if newStatusBoard([]source{feed}).interval(feed) <= 15*time.Minute {
			t.Fatal("a charged Reddit result must slow polling compared with an empty search")
		}
	})
}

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
			if msg.Protect {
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
		feed := weirSource("X", "test", 1, false, weirX())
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
		feed := source{name: "Reddit (Weir Free)", interval: weirInterval,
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

func TestMonitorWeirReusesOnlyIdleRedditPace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		reddit := source{name: "Reddit (Weir Free)"}
		x := source{name: "X (Weir Free)", interval: weirInterval, pollDelay: func() time.Duration { return 12 * time.Minute }}
		tg := &telegram{logOnly: true, board: newStatusBoard([]source{x, reddit})}
		start := time.Now()
		attempts := 0
		x.run = func(context.Context, func(post)) error {
			attempts++
			switch attempts {
			case 1:
				tg.board.set(reddit.name, "gagal", checkInfo{code: 503})
			case 2:
				if time.Since(start) != 6*time.Minute {
					t.Error("unused grant pace was not available after Reddit refusal")
				}
				return context.DeadlineExceeded
			case 3:
				if time.Since(start) != 18*time.Minute {
					t.Error("search with unknown charge was retried early")
				}
				tg.board.set(reddit.name, "ok", checkInfo{})
			default:
				cancel()
			}
			return nil
		}
		monitor(ctx, x, tg, nil)
		if time.Since(start) != 30*time.Minute {
			t.Fatal("X did not return to shared pacing when Reddit recovered")
		}
	})
}

func TestMonitorDropsStaleWeirX(t *testing.T) {
	for _, tc := range []struct {
		route string
		age   time.Duration
		sent  int
	}{
		{"X (Weir Free)", time.Minute, 1},
		{"X (Weir Free)", time.Minute + time.Second, 0},
		{"X (Yahoo JP)", time.Minute + time.Second, 1},
	} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			feed := source{name: tc.route, interval: weirInterval}
			feed.run = func(_ context.Context, emit func(post)) error {
				emit(post{source: "X", url: "https://x.com/i/status/1", at: time.Now().Add(-tc.age), text: "https://claude.ai/referral/aB0-cD_e12"})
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
			if len(checks) == 3 {
				cancel()
				return ctx.Err()
			}
			return refusal
		}
		tg := &telegram{logOnly: true, board: newStatusBoard([]source{feed})}
		monitor(ctx, feed, tg, nil)
		if len(checks) != 3 || checks[1] != 37*time.Second || checks[2] != 74*time.Second {
			t.Fatalf("free refusal was not retried when capacity returned: %v", checks)
		}
		if detail := connectionInfo(feed, tg.board.view().sources[0]); !strings.Contains(detail, "free_capacity") {
			t.Fatalf("refusal reason hidden: %s", detail)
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
