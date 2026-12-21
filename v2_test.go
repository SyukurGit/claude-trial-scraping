package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestChannelPreview(t *testing.T) {
	const page = `<div class="bio">https://claude.ai/referral/111111111Q</div>
<div data-post="Other/51"><div class="tgme_widget_message_text">Free week of Claude</div><time datetime="2026-10-01T10:00:00Z"></time></div>
<div class="tgme_widget_message" data-post="Linuxdo_TG/52"><div><a class="tgme_widget_message_reply"><div class="tgme_widget_message_text js-message_reply_text">Sudah habis</div></a><div class="tgme_widget_message_text js-message_text">Bagi<br/><a href="https://claude.ai/referral/NS6KRleuZQ?s=ios">pass</a></div></div><time datetime="2026-10-01T10:00:00+00:00"></time></div>
<div data-post="linuxdo_tg/53"><div class="tgme_widget_message_text">Halo</div><time datetime="2026-10-01T10:00:01Z"></time></div>`
	var posts []post
	emit := func(p post) { posts = append(posts, p) }
	if err := parseChannel(strings.NewReader(page), "linuxdo_tg", emit); err != nil || len(posts) != 2 {
		t.Fatalf("preview: %+v, %v", posts, err)
	}
	at := parseTime("2026-10-01T10:00:02Z")
	it := candidate(posts[0], at)
	if it == nil || it.url != "https://t.me/linuxdo_tg/52" || !slices.Equal(it.codes, []string{"NS6KRleuZQ"}) || candidate(posts[1], at) != nil {
		t.Fatalf("mixed messages or missing referral: %+v", posts)
	}
	if parseChannel(strings.NewReader(`<html>login</html>`), "linuxdo_tg", emit) == nil {
		t.Fatal("unavailable channel reported healthy")
	}
	t.Setenv("RADAR_TG_CHANNELS", "linuxdo_tg ../evil")
	if _, err := channelSources(); err == nil {
		t.Fatal("accepted path instead of channel name")
	}
}

func TestSignalV2(t *testing.T) {
	p := signalFixture()
	for _, p.text = range []string{
		"https://claude [.] ai / referral / NS6KR leuZQ silakan", "clau\u200bde.ai/referral/NS6KRleuZQ",
		"Claude (dot) ai／referral／NS6KRleuZQ", "Claude guest pass code: NS6KRleuZQ",
	} {
		it := requireSignal(t, p)
		if !slices.Equal(it.codes, []string{"NS6KRleuZQ"}) || priority(it.codes) != directPass {
			t.Fatalf("wrong code from %q: %+v", p.text, it)
		}
	}
	for _, p.text = range []string{"Regalo 2 pases de Claude", "Tenho 3 convites para Claude", "Je donne des invitations Claude", "Раздаю инвайты Claude", "Claude ゲストパス配布中"} {
		if priority(requireSignal(t, p).codes) != possibleOffer {
			t.Fatalf("text treated as direct pass: %s", p.text)
		}
	}
	for _, p.text = range []string{"https://evil.test/claude [.] ai / referral / NS6KRleuZQ", "http://claude [.] ai / referral / NS6KRleuZQ", "Busco invitaciones para Claude", "Vendo Claude guest pass code: NS6KRleuZQ", "Claude guest pass code: NS6KRleuZQevil"} {
		if candidate(p, p.at) != nil {
			t.Fatalf("bad offer: %s", p.text)
		}
	}
}

func TestOutboxRecoveryAndPriority(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "42.json")
		first := &telegram{path: path, chat: 23, seen: make(map[string]int64)}
		p := signalFixture()
		p.at = time.Now()
		for _, p.text = range []string{"claude.ai/referral/12345678", "Free week of Claude", "claude.ai/referral/NS6KRleuZQ", "claude.ai/referral/NS6KRleuZQ"} {
			it := requireSignal(t, p)
			it.route = "Threads"
			if err := first.enqueue(*it); err != nil {
				t.Fatal(err)
			}
		}
		if !strings.Contains(first.review.text(p.at), "12345678") {
			t.Fatal("unusual code missing from private review")
		}
		board := newStatusBoard([]source{{name: "Threads"}})
		tg := &telegram{path: path, endpoint: "https://api.telegram.org/bot42:test/", seen: make(map[string]int64), board: board}
		if err := tg.load(); err != nil {
			t.Fatal(err)
		}
		var order []int
		useTestTransport(t, func(req *http.Request) (int, string) {
			var m message
			if err := json.NewDecoder(req.Body).Decode(&m); err != nil || m.ChatID != 23 {
				t.Errorf("unexpected destination: %v, %v", m, err)
			}
			for i, label := range priorityLabel {
				if strings.HasPrefix(m.Text, label) {
					order = append(order, i)
				}
			}
			if len(order) == 1 {
				return 503, ""
			}
			return 200, `{"ok":true,"result":{"chat":{"type":"private","id":23},"message_id":2}}`
		})
		if err := tg.deliver(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(order, []int{directPass, possibleOffer, directPass}) || time.Since(p.at) != time.Second {
			t.Fatalf("blocked or duplicated sends: %v", order)
		}
		saved := telegram{path: path, seen: make(map[string]int64)}
		if err := saved.load(); err != nil || len(saved.pending) != 0 || len(saved.seen) != 2 {
			t.Fatalf("acknowledgements not persisted: %v", err)
		}
		v := board.view()
		s := v.sources[0]
		if v.alerts != 2 || s.Direct != 1 || s.Odd != 0 || s.Delivered != 2 || s.DelayMS != 500 || s.delays[0] != 2 || v.pending != 0 || v.retrying != 0 {
			t.Fatalf("bad stats: %+v", v)
		}
	})
}

func TestMonitorTemporaryForbidden(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		start := time.Now()
		n := 0
		feed := source{name: "Mastodon", interval: time.Minute, run: func(context.Context, func(post)) error {
			n++
			switch n {
			case 1:
				return &httpFailure{status: 403}
			case 3:
				cancel()
			}
			return nil
		}}
		tg := &telegram{logOnly: true, board: newStatusBoard([]source{feed})}
		monitor(ctx, feed, tg, nil)
		if n != 3 || time.Since(start) != 16*time.Minute || tg.board.view().sources[0].State != "ok" {
			t.Fatalf("did not recover after cooldown: %d checks, %v", n, time.Since(start))
		}
	})
}

func TestStatusBudgetAndFallback(t *testing.T) {
	live := source{name: "Bluesky (live Zstd)"}
	search := blueskySearch("Bluesky (domain)", "claude")
	b := newStatusBoard([]source{live, search})
	b.set(live.name, "jeda kuota", checkInfo{})
	r := httptest.NewRecorder()
	b.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if r.Code != http.StatusOK || r.Body.String() != "degraded\n" || b.interval(search) != 30*time.Second {
		t.Fatalf("quota pause mishandled: %d %s, %s", r.Code, r.Body, b.interval(search))
	}
	b.set(live.name, "ok", checkInfo{})
	if b.health() != "ok" || b.interval(search) != time.Minute {
		t.Fatal("recovery did not reset search interval and health")
	}
}

func TestOutboxCooldownAndPrivateStats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const route = "Telegram @linuxdo_tg"
		tg := &telegram{
			path: filepath.Join(t.TempDir(), "42.json"), chat: 23, endpoint: "https://api.telegram.org/bot42:test/",
			seen: make(map[string]int64), board: newStatusBoard([]source{{name: route}}),
		}
		p := signalFixture()
		p.at, p.text = time.Now(), "Free week of Claude"
		it := requireSignal(t, p)
		it.route = route
		if err := tg.enqueue(*it); err != nil {
			t.Fatal(err)
		}
		if err := tg.finish(tg.pending[0], false, 0, &httpFailure{status: 429, delay: 12 * time.Second}); err != nil {
			t.Fatal(err)
		}
		if err := tg.load(); err != nil {
			t.Fatal(err)
		}
		if tg.board.health() != "down" {
			t.Fatal("retrying alerts were not reported")
		}
		p.text = "claude.ai/referral/NS6KRleuZQ"
		fast := requireSignal(t, p)
		fast.route = route
		useTestTransport(t, func(*http.Request) (int, string) {
			if time.Since(p.at) < 12*time.Second {
				t.Error("new alert bypassed Telegram cooldown")
			}
			return 200, `{"ok":true,"result":{"chat":{"type":"private","id":23},"message_id":5}}`
		})
		if err := drainAlert(t, tg, *fast); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(tg.statisticsText(), route) || tg.board.view().sources[0].delays[1] != 2 {
			t.Fatal("lost private route attribution or delay distribution")
		}
		r := httptest.NewRecorder()
		tg.board.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/", nil))
		if strings.Contains(r.Body.String(), "linuxdo_tg") || strings.Contains(r.Body.String(), fast.codes[0]) {
			t.Fatal("public status disclosed private details")
		}
	})
}

func TestOutboxReportsAcknowledgedNotificationMode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tg := &telegram{
			path: filepath.Join(t.TempDir(), "42.json"), chat: 23, endpoint: "https://api.telegram.org/bot42:test/",
			seen: make(map[string]int64), board: newStatusBoard([]source{{name: "Threads"}}),
		}
		p := signalFixture()
		p.at, p.text = time.Now().Add(-maxAge), "Free week of Claude"
		var modes []bool
		useTestTransport(t, func(req *http.Request) (int, string) {
			var m message
			if err := json.NewDecoder(req.Body).Decode(&m); err != nil {
				t.Error(err)
			}
			modes = append(modes, m.Silent)
			time.Sleep(time.Second)
			return 200, `{"ok":true,"result":{"chat":{"type":"private","id":23},"message_id":1}}`
		})
		for _, id := range []string{"one", "two"} {
			p.url = "https://www.threads.com/@test/post/" + id
			p.links = nil
			if id == "one" {
				p.links = []string{"https://claude.ai/referral/NS6KRleuZQ"}
			}
			it := requireSignal(t, p)
			it.route = "Threads"
			if err := drainAlert(t, tg, *it); err != nil {
				t.Fatal(err)
			}
		}
		if v := tg.board.view(); !slices.Equal(modes, []bool{false, true}) || v.alerts != 2 || v.silent != 1 {
			t.Fatalf("wrong modes: requests=%v, alerts=%d silent=%d", modes, v.alerts, v.silent)
		}
	})
}
