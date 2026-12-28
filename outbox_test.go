package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestOutboxRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "42.json")
		first := &telegram{path: path, chat: 23, seen: make(map[string]int64)}
		p := signalFixture()
		p.at = time.Now()
		codes := []string{"012345678Q", "NS6KRleuZQ"}
		for _, code := range []string{"12345678", codes[0], codes[1], codes[1]} {
			p.text = "claude.ai/referral/" + code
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
		var order []string
		useTestTransport(t, func(req *http.Request) (int, string) {
			var m message
			if err := json.NewDecoder(req.Body).Decode(&m); err != nil || m.ChatID != 23 {
				t.Errorf("unexpected destination: %v, %v", m, err)
			}
			for _, code := range codes {
				if strings.Contains(m.Text, code) {
					order = append(order, code)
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
		if !slices.Equal(order, []string{codes[0], codes[1], codes[0]}) || time.Since(p.at) != time.Second {
			t.Fatalf("blocked or duplicated sends: %v", order)
		}
		saved := telegram{path: path, seen: make(map[string]int64)}
		if err := saved.load(); err != nil || len(saved.pending) != 0 || len(saved.seen) != 2 {
			t.Fatalf("acknowledgements not persisted: %v", err)
		}
		v := board.view()
		if v.alerts != 2 || v.sources[0].Delivered != 2 || v.pending != 0 || v.retrying != 0 {
			t.Fatalf("bad stats: %+v", v)
		}
	})
}

func TestOutboxCooldownAndPrivateStats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const route = "RSS/Atom intranet.example"
		tg := &telegram{
			path: filepath.Join(t.TempDir(), "42.json"), chat: 23, endpoint: "https://api.telegram.org/bot42:test/",
			seen: make(map[string]int64), board: newStatusBoard([]source{{name: route}}),
		}
		p := signalFixture()
		p.at, p.text = time.Now(), "claude.ai/referral/012345678Q"
		it := requireSignal(t, p)
		it.route = route
		if err := tg.enqueue(*it); err != nil {
			t.Fatal(err)
		}
		if err := tg.finish(tg.pending[0], 0, &httpFailure{status: 429, delay: 12 * time.Second}); err != nil {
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
		if !strings.Contains(tg.passText(), "via "+route) || tg.board.view().sources[0].Delivered != 2 {
			t.Fatal("lost private route attribution")
		}
		r := httptest.NewRecorder()
		tg.board.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/", nil))
		if strings.Contains(r.Body.String(), "intranet") || strings.Contains(r.Body.String(), fast.codes[0]) {
			t.Fatal("public status disclosed private details")
		}
	})
}

func TestNotification(t *testing.T) {
	p := signalFixture()
	p.source, p.url, p.text = "Bluesky", "https://bsky.app/profile/did:plc:abc/post/xyz", "Nih! <untrusted>"
	const link = "https://claude.ai/referral/NS6KRleuZQ"
	p.links = []string{link + "?s=duet&e=web_menu#fragment"}
	m := notification(*requireSignal(t, p), p.at.Add(1234*time.Millisecond))
	want := [][]button{{{Text: "Buka pass", URL: link}, {Text: "Postingan asli", URL: p.url}}, feedbackButtons}
	if !reflect.DeepEqual(m.Reply.Rows, want) || !m.Silent || m.Preview == nil || !m.Preview.Disabled {
		t.Fatalf("unsafe buttons or message options: %+v", m)
	}
	if !strings.Contains(m.Text, "\n"+link+"\n") || strings.Contains(m.Text, "<untrusted>") {
		t.Errorf("unexpected notification text: %q", m.Text)
	}
	p.links = append(p.links, "https://claude.ai/referral/aB0-cD_e1Q")
	for i := range 5 {
		p.links = append(p.links, fmt.Sprintf("https://claude.ai/referral/NS6KRleu%dQ", i))
	}
	m = notification(*requireSignal(t, p), p.at)
	rows := m.Reply.Rows
	if len(rows) != 4 || rows[2][0].URL != p.url || !strings.Contains(m.Text, "https://claude.ai/referral/NS6KRleu4Q") {
		t.Fatalf("expected six passes, the original and every code: %+v", m)
	}
	for i, pass := range append(rows[0], rows[1]...) {
		if pass.Text != fmt.Sprintf("Pass %d", i+1) || pass.URL != strings.Split(p.links[i], "?")[0] {
			t.Errorf("unexpected pass button %d: %+v", i+1, pass)
		}
	}
	// Telegram refuses broken HTML, and a refused alert is lost.
	m = notification(item{source: "RSS <b>", route: "RSS/Atom a&b", url: "https://forum.example/t?id=1&p=2", codes: []string{"NS6KRleuZQ"}}, p.at)
	if !strings.Contains(m.Text, `<b><a href="https://forum.example/t?id=1&amp;p=2">RSS &lt;b&gt;</a></b>`) || !strings.Contains(m.Text, "via RSS/Atom a&amp;b") {
		t.Errorf("unescaped alert: %s", m.Text)
	}
}

func TestUnseenMixed(t *testing.T) {
	p := signalFixture()
	const next = "https://claude.ai/referral/NS6KRleuZQ"
	p.links = []string{"https://claude.ai/referral/aB0-cD_e12", next}
	mixed := requireSignal(t, p)
	seen := map[string]int64{mixed.keys[0]: p.at.UnixMilli()}
	fresh := unseen(*mixed, seen)
	p.links = []string{next}
	if !reflect.DeepEqual(fresh, requireSignal(t, p)) {
		t.Fatalf("expected only the second code and its key, got %+v", fresh)
	}
	want := [][]button{{{Text: "Buka pass", URL: next}, {Text: "Postingan asli", URL: p.url}}, feedbackButtons}
	if m := notification(*fresh, p.at); !reflect.DeepEqual(m.Reply.Rows, want) {
		t.Fatalf("unexpected new pass buttons: %+v", m.Reply.Rows)
	}
	seen[fresh.keys[0]] = p.at.Add(time.Minute).UnixMilli()
	if unseen(*mixed, seen) != nil || seen[mixed.keys[0]] != p.at.UnixMilli() || len(mixed.keys) != 2 {
		t.Error("duplicate redelivered, prior timestamp extended or original item mutated")
	}
}
