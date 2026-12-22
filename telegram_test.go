package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type testTransport func(*http.Request) (int, string)

func (f testTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	code, body := f(req)
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func useTestTransport(t *testing.T, f testTransport) {
	t.Helper()
	previous := client.Transport
	client.Transport = f
	t.Cleanup(func() { client.Transport = previous })
}

func TestTelegramCheckOnly(t *testing.T) {
	t.Setenv("RADAR_LOG_ONLY_IF_UNSET", "")
	calls := 0
	useTestTransport(t, func(req *http.Request) (int, string) {
		calls++
		if req.Method != http.MethodPost || req.URL.Path != "/bot42:test-key/getMe" {
			t.Fatal("check must only call getMe")
		}
		return 200, `{"ok":true,"result":{"id":42,"username":"radar_test_bot"}}`
	})
	for _, token := range []string{"", " 42:test-key "} {
		if tg, err := connectTelegram(t.Context(), token, true, false, nil); tg != nil || err != nil {
			t.Fatalf("check: %v, %v", tg, err)
		}
	}
	for _, token := range []string{"", "42:test/key", "abc:test"} {
		if _, err := connectTelegram(t.Context(), token, false, false, nil); err == nil {
			t.Fatal("accepted missing or malformed token")
		}
	}
	if calls != 1 {
		t.Fatalf("got %d requests, want one", calls)
	}
}

func TestMonitorWithoutTelegram(t *testing.T) {
	t.Setenv("RADAR_LOG_ONLY_IF_UNSET", "1")
	useTestTransport(t, func(*http.Request) (int, string) {
		t.Fatal("unexpected Telegram request in monitor-only mode")
		return 0, ""
	})
	if _, err := connectTelegram(t.Context(), "", false, true, nil); err == nil {
		t.Fatal("pairing without a token must fail")
	}
	tg, err := connectTelegram(t.Context(), "", false, false, nil)
	if err != nil || tg == nil {
		t.Fatalf("monitor-only startup: %v", err)
	}
	tg.board = newStatusBoard(nil)
	tg.status(t.Context(), "offline")
	it := item{source: "X", at: time.Now(), keys: []string{"unique"}, codes: []string{"NS6KRleuZQ"}}
	if err := drainAlert(t, tg, it); err != nil {
		t.Fatal(err)
	}
	if unseen(it, tg.seen) != nil || tg.board.alerts != 0 || tg.path != "" {
		t.Fatal("expected in-memory dedup without recording a Telegram delivery")
	}
}

func TestTelegramPrivatePairing(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	t.Setenv("RADAR_TG_CHAT_ID", "123")
	out, err := os.CreateTemp(t.TempDir(), "pair")
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stdout
	os.Stdout = out
	t.Cleanup(func() { os.Stdout = original; out.Close() })
	polls := 0
	var nonce string
	useTestTransport(t, func(req *http.Request) (int, string) {
		switch req.URL.Path {
		case "/bot42:test/getMe":
			return 200, `{"ok":true,"result":{"id":42,"username":"radar_test_bot"}}`
		case "/bot42:test/getUpdates":
			var params struct{ Offset, Timeout int }
			if err := json.NewDecoder(req.Body).Decode(&params); err != nil || params.Timeout != 18 {
				t.Fatalf("bad poll: %+v, %v", params, err)
			}
			polls++
			if polls == 1 {
				data, err := os.ReadFile(out.Name())
				if err != nil {
					t.Fatal(err)
				}
				_, tail, ok := strings.Cut(string(data), "https://t.me/radar_test_bot?start=")
				nonce = strings.TrimSpace(tail)
				if !ok || len(nonce) != 24 {
					t.Fatal("missing pairing link or nonce")
				}
				return 200, `{"ok":true,"result":[
					{"update_id":1,"message":{"chat":{"type":"group","id":11},"from":{"id":11},"text":"/start ` + nonce + `"}},
					{"update_id":2,"message":{"chat":{"type":"private","id":12},"from":{"id":13},"text":"/start ` + nonce + `"}},
					{"update_id":3,"message":{"chat":{"type":"private","id":14},"from":{"id":14,"is_bot":true},"text":"/start ` + nonce + `"}},
					{"update_id":4,"message":{"chat":{"type":"private","id":15},"from":{"id":15},"text":"/start old"}}]}`
			}
			if params.Offset != 5 || polls != 2 {
				t.Fatalf("unexpected poll %d with offset %d", polls, params.Offset)
			}
			return 200, `{"ok":true,"result":[{"update_id":5,"message":{"chat":{"type":"private","id":23},"from":{"id":23,"is_bot":false},"text":"/start ` + nonce + `"}}]}`
		case "/bot42:test/sendMessage":
			var msg message
			if err := json.NewDecoder(req.Body).Decode(&msg); err != nil || msg.ChatID != 23 || msg.Reply == nil || len(msg.Reply.Rows) != 1 || len(msg.Reply.Rows[0]) != 3 {
				t.Fatalf("bad confirmation: %+v, %v", msg, err)
			}
			buttons := msg.Reply.Rows[0]
			x, err := url.Parse(buttons[0].URL)
			if err != nil || x.Host != "x.com" || x.Query().Get("q") != xQuery || x.Query().Get("f") != "live" || !strings.HasPrefix(buttons[1].URL, "https://www.reddit.com/r/claude/search/") {
				t.Fatalf("unexpected buttons: %+v", buttons)
			}
			threads, err := url.Parse(buttons[2].URL)
			if err != nil || threads.Scheme != "https" || threads.Host != "www.threads.com" || threads.Path != "/search/" || threads.Query().Get("q") != "Claude guest pass" {
				t.Fatalf("unexpected Threads search: %+v", buttons[2])
			}
			return 200, `{"ok":true,"result":{"chat":{"type":"private","id":23},"message_id":8}}`
		}
		t.Fatal("unexpected Telegram method")
		return 0, ""
	})
	tg, err := connectTelegram(t.Context(), "42:test", false, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(tg.path)
	if err != nil || strings.TrimSpace(string(data)) != `{"chat":23,"seen":[]}` {
		t.Fatalf("pairing state: %s, %v", data, err)
	}
}

func TestTelegramNodeStateAndChatChange(t *testing.T) {
	root := t.TempDir()
	t.Setenv("LOCALAPPDATA", root)
	t.Setenv("RADAR_TG_CHAT_ID", "")
	dir := filepath.Join(root, "ClaudeRadar")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "42.json")
	// The offer queued by an older version has no code and must not block startup.
	const old = `{"chat":23,"seen":[["digest",1790848800123]],"pending":[{"Route":"Threads","Source":"Threads","URL":"https://www.threads.com/@a/post/b","At":"2026-10-01T10:00:00Z","Keys":["offer"],"Codes":null}]}`
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	ack := `{"ok":true,"result":{"chat":{"type":"private","id":23},"message_id":11}}`
	sends := 0
	useTestTransport(t, func(req *http.Request) (int, string) {
		switch req.URL.Path {
		case "/bot42:test/getMe":
			return 200, `{"ok":true,"result":{"id":42,"username":"radar_test_bot"}}`
		case "/bot42:test/sendMessage":
			sends++
			return 200, ack
		}
		t.Fatal("unexpected request")
		return 0, ""
	})
	tg, err := connectTelegram(t.Context(), "42:test", false, false, nil)
	if err != nil || tg.chat != 23 || tg.seen["digest"] != 1790848800123 || len(tg.pending) != 0 || sends != 0 {
		t.Fatalf("old state not reused: %v, %v", tg, err)
	}
	t.Setenv("RADAR_TG_CHAT_ID", "24")
	if _, err := connectTelegram(t.Context(), "42:test", false, false, nil); err == nil {
		t.Fatal("accepted confirmation from a different chat")
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(data)) != old {
		t.Fatalf("old state changed without confirmation: %s, %v", data, err)
	}
	ack = `{"ok":true,"result":{"chat":{"type":"private","id":24},"message_id":12}}`
	tg, err = connectTelegram(t.Context(), "42:test", false, false, nil)
	if err != nil || tg.chat != 24 || len(tg.seen) != 0 {
		t.Fatalf("history leaked across chats: %v, %v", tg, err)
	}
}

func drainAlert(t *testing.T, tg *telegram, it item) error {
	t.Helper()
	input := make(chan item, 1)
	input <- it
	close(input)
	return tg.deliver(t.Context(), input)
}

func TestTelegramDeliveryRequiresPrivateAck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		tg := &telegram{endpoint: "https://api.telegram.org/bot42:test/", chat: 23, path: filepath.Join(t.TempDir(), "42.json"),
			seen: map[string]int64{"old": now.Add(-time.Hour).UnixMilli(), "new": now.Add(-24 * time.Hour).UnixMilli()}}
		it := item{source: "X", url: "https://x.com/test/status/123", at: now.Add(-3 * time.Minute), keys: []string{"old", "new"}, codes: []string{"aaaaaaaaaA", "bbbbbbbbbQ"}}
		calls := 0
		useTestTransport(t, func(req *http.Request) (int, string) {
			if _, seen := tg.seen["new"]; seen {
				t.Fatal("deduplicated without a private acknowledgement")
			}
			var msg message
			if err := json.NewDecoder(req.Body).Decode(&msg); err != nil || msg.ChatID != 23 || strings.Contains(msg.Text, it.codes[0]) || !strings.Contains(msg.Text, it.codes[1]) || msg.Silent {
				t.Fatalf("bad notification: %+v, %v", msg, err)
			}
			calls++
			switch calls {
			case 1:
				return 200, `{"ok":true,"result":{"chat":{"type":"group","id":23},"message_id":1}}`
			case 2:
				return 200, `{"ok":true,"result":{"chat":{"type":"private","id":23}}}`
			case 3:
				return 429, `{"ok":false,"parameters":{"retry_after":12}}`
			}
			return 200, `{"ok":true,"result":{"chat":{"type":"private","id":23},"message_id":2}}`
		})
		for range 2 {
			if err := drainAlert(t, tg, it); err != nil {
				t.Fatal(err)
			}
		}
		if calls != 4 || time.Since(now) != 15*time.Second {
			t.Fatalf("got %d calls in %s", calls, time.Since(now))
		}
		saved := telegram{path: tg.path, seen: make(map[string]int64)}
		if err := saved.load(); err != nil || saved.seen["new"] != time.Now().UnixMilli() || saved.seen["old"] != now.Add(-time.Hour).UnixMilli() {
			t.Fatalf("unexpected state after delivery: %v, %v", saved.seen, err)
		}
	})
}

func TestTelegramStaleRetryAndPermanentError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tg := &telegram{endpoint: "https://api.telegram.org/bot42:test/", chat: 23, path: filepath.Join(t.TempDir(), "42.json"), seen: make(map[string]int64)}
		calls, code := 0, 503
		useTestTransport(t, func(req *http.Request) (int, string) {
			calls++
			return code, `{"ok":false}`
		})
		start := time.Now().UTC()
		it := item{source: "X", url: "https://x.com/test/status/123", at: start.Add(-staleAge + 2*time.Second), keys: []string{"offer"}, codes: []string{"NS6KRleuZQ"}}
		if err := drainAlert(t, tg, it); err != nil || time.Since(start) != 2*time.Second || calls != 2 || len(tg.seen) != 0 {
			t.Fatalf("stale delivery: %d attempts, %v", calls, err)
		}
		// A blocked bot keeps the radar running: retry rarely until the alert expires.
		code, start = 403, time.Now().UTC()
		it.at = start
		if err := drainAlert(t, tg, it); err != nil || calls != 5 || time.Since(start) != staleAge || len(tg.seen) != 0 {
			t.Fatalf("blocked bot: %d attempts in %s, %v", calls, time.Since(start), err)
		}
		code = 401
		tg.status(t.Context(), "status")
		it.at = time.Now().UTC()
		if err := drainAlert(t, tg, it); statusCode(err) != code || calls != 7 || len(tg.seen) != 0 {
			t.Fatalf("permanent failure: %d attempts, %v", calls, err)
		}
	})
}
