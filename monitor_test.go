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
	if err := weirSource("test").run(t.Context(), nil); err == nil {
		t.Fatal("X did not signal unavailable free access")
	}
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
