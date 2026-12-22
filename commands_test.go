package main

import (
	"encoding/json"
	"net/http"
	"path"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestCommandsAnswerOnlyPairedChat(t *testing.T) {
	var replies []message
	useTestTransport(t, func(req *http.Request) (int, string) {
		switch path.Base(req.URL.Path) {
		case "sendMessage", "editMessageText":
			var msg struct {
				message
				ID int64 `json:"message_id"`
			}
			if err := json.NewDecoder(req.Body).Decode(&msg); err != nil || msg.ChatID != 23 {
				t.Fatalf("reply to chat %d: %v", msg.ChatID, err)
			}
			if len(replies) == 1 && (path.Base(req.URL.Path) != "editMessageText" || msg.ID != 7) {
				t.Fatal("media selector must replace the tapped menu, not send another message")
			}
			replies = append(replies, msg.message)
			return 200, `{"ok":true,"result":{"message_id":1,"chat":{"id":23,"type":"private"}}}`
		case "getMe", "answerCallbackQuery":
			return 200, `{"ok":true,"result":true}`
		}
		t.Fatalf("unexpected Telegram call %s", req.URL.Path)
		return 0, ""
	})
	feeds := []source{{name: "Mastodon", interval: time.Minute}, {name: "RSS/Atom feeds.example.org", interval: 3 * time.Minute}}
	tg := &telegram{endpoint: "https://api.telegram.org/bot42:test-key/", chat: 23, board: newStatusBoard(feeds)}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	var updates []telegramUpdate
	err := json.Unmarshal([]byte(`[
		{"update_id":1,"message":{"date":`+now+`,"chat":{"id":99,"type":"private"},"from":{"id":99},"text":"/status"}},
		{"update_id":2,"message":{"date":`+now+`,"chat":{"id":-23,"type":"group"},"from":{"id":23},"text":"/status"}},
		{"update_id":3,"callback_query":{"id":"a","from":{"id":99},"data":"sumber","message":{"message_id":7,"chat":{"id":23,"type":"private"}}}},
		{"update_id":4,"message":{"date":1,"chat":{"id":23,"type":"private"},"from":{"id":23},"text":"/status"}},
		{"update_id":5,"message":{"date":`+now+`,"chat":{"id":23,"type":"private"},"from":{"id":23},"text":"/status@radar_test_bot"}},
		{"update_id":6,"callback_query":{"id":"b","from":{"id":23},"data":"sumber","message":{"message_id":7,"chat":{"id":23,"type":"private"}}}}
	]`), &updates)
	if err != nil {
		t.Fatal(err)
	}
	for i := range updates {
		tg.handle(t.Context(), &updates[i], feeds)
	}
	if len(replies) != 2 {
		t.Fatalf("got %d replies, want 2: strangers, groups and stale requests get none", len(replies))
	}
	if !strings.Contains(replies[0].Text, "0/2") || !strings.Contains(replies[1].Text, "RSS/Atom") {
		t.Fatalf("unexpected replies: %q, %q", replies[0].Text, replies[1].Text)
	}
	// The owner sees the private source names the public status page hides.
	if detail := tg.mediaText(feeds, "RSS/Atom"); !strings.Contains(detail, "RSS/Atom feeds.example.org") {
		t.Fatal(detail)
	}
}

func TestVoteTicksItsButton(t *testing.T) {
	var edits [][][]button
	useTestTransport(t, func(req *http.Request) (int, string) {
		if path.Base(req.URL.Path) == "editMessageReplyMarkup" {
			var edit struct {
				ID    int64  `json:"message_id"`
				Reply markup `json:"reply_markup"`
			}
			if err := json.NewDecoder(req.Body).Decode(&edit); err != nil || edit.ID != 7 {
				t.Errorf("edited message %d: %v", edit.ID, err)
			}
			edits = append(edits, edit.Reply.Rows)
		}
		return 200, `{"ok":true,"result":true}`
	})
	perf, err := loadPerformance("")
	if err != nil {
		t.Fatal(err)
	}
	perf.delivered("A", []string{digest("one")}, time.Second, 7)
	tg := &telegram{endpoint: "https://api.telegram.org/bot42:test/", chat: 23, perf: perf}
	pass := []button{{Text: "Buka pass", URL: "https://claude.ai/referral/NS6KRleuZQ"}}
	shown := [][]button{pass, feedbackButtons}
	for _, choice := range []string{"habis", "habis", "ok"} {
		reply, err := json.Marshal(markup{Rows: shown})
		if err != nil {
			t.Fatal(err)
		}
		var tap telegramUpdate
		if err := json.Unmarshal([]byte(`{"callback_query":{"id":"a","from":{"id":23},"data":"vote:`+choice+`","message":{"message_id":7,"chat":{"id":23,"type":"private"},"reply_markup":`+string(reply)+`}}}`), &tap); err != nil {
			t.Fatal(err)
		}
		tg.handle(t.Context(), &tap, nil)
		if len(edits) > 0 {
			shown = edits[len(edits)-1]
		}
	}
	row := func(ok, gone string) []button {
		return []button{{Text: ok, Data: "vote:ok"}, {Text: gone, Data: "vote:habis"}, {Text: "Palsu", Data: "vote:palsu"}, {Text: "Promo", Data: "vote:promo"}}
	}
	want := [][][]button{{pass, row("Berhasil", "✓ Habis")}, {pass, row("✓ Berhasil", "Habis")}}
	if !reflect.DeepEqual(edits, want) {
		t.Fatalf("a rating must tick only its own button and keep the pass: %+v", edits)
	}
}

func TestMediaPanelSeparatesSearchFromPausedStream(t *testing.T) {
	feeds := []source{
		{name: "Bluesky (domain)", interval: time.Minute},
		{name: "Mastodon", interval: time.Minute},
		{name: "Bluesky (live Zstd)"},
	}
	tg := &telegram{board: newStatusBoard(feeds)}
	tg.board.set(feeds[0].name, "ok", checkInfo{elapsed: 127 * time.Millisecond})
	tg.board.set(feeds[1].name, "berhenti", checkInfo{code: 403})
	tg.board.set(feeds[2].name, "jeda kuota", checkInfo{})
	detail := tg.mediaText(feeds, "Bluesky")
	if !strings.Contains(detail, "127 ms") || !strings.Contains(detail, "07.00 WIB") || strings.Contains(detail, "403") {
		t.Fatalf("search, pause or unrelated failure reported incorrectly: %s", detail)
	}
	if detail := tg.mediaText(feeds, "Mastodon"); !strings.Contains(detail, "403") {
		t.Fatalf("access failure missing: %s", detail)
	}
	t.Setenv("RADAR_BOX_KEY", "private-value")
	if detail := tg.mediaText(feeds, "Facebook"); !strings.Contains(detail, "RADAR_FB_BOX_GROUPS") || strings.Contains(detail, "private-value") {
		t.Fatalf("inactive platform must show required settings, never secrets: %s", detail)
	}
}

func TestStatusNamesOnlyTroubledRoutes(t *testing.T) {
	useTestTransport(t, func(*http.Request) (int, string) { return 200, `{"ok":true,"result":{"id":42}}` })
	feeds := []source{{name: "Bluesky (live Zstd)"}, {name: "Bluesky (teks)", interval: time.Minute}}
	tg := &telegram{endpoint: "https://api.telegram.org/bot42:test/", chat: 23, board: newStatusBoard(feeds)}
	tg.board.set(feeds[0].name, "jeda kuota", checkInfo{})
	tg.board.set(feeds[1].name, "ok", checkInfo{})
	status := tg.statusText(t.Context(), feeds)
	if !strings.Contains(status, "1/2 berjalan") || !strings.Contains(status, "Bluesky (live Zstd): kuota habis") || strings.Contains(status, feeds[1].name) || strings.Contains(status, "Telegram: gagal") {
		t.Fatal(status)
	}
}

func TestCommandsDelayedNotificationProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tg := &telegram{endpoint: "https://api.telegram.org/bot42:test/", chat: 23, board: newStatusBoard(nil)}
		start := time.Now()
		var sends int
		useTestTransport(t, func(req *http.Request) (int, string) {
			if path.Base(req.URL.Path) == "answerCallbackQuery" {
				return 200, `{"ok":true,"result":true}`
			}
			var msg message
			if path.Base(req.URL.Path) != "sendMessage" || json.NewDecoder(req.Body).Decode(&msg) != nil ||
				msg.ChatID != 23 || msg.Silent || time.Since(start) != 8*time.Second {
				t.Errorf("expected delayed normal notification to owner, got %+v at %v", msg, time.Since(start))
			}
			sends++
			return 200, `{"ok":true,"result":{"message_id":1,"chat":{"id":23,"type":"private"}}}`
		})
		var tap telegramUpdate
		if err := json.Unmarshal([]byte(`{"callback_query":{"id":"a","from":{"id":23},"data":"tesnotif","message":{"message_id":7,"chat":{"id":23,"type":"private"}}}}`), &tap); err != nil {
			t.Fatal(err)
		}
		tg.handle(t.Context(), &tap, nil)
		tg.handle(t.Context(), &tap, nil)
		synctest.Wait()
		time.Sleep(9 * time.Second)
		synctest.Wait()
		if sends != 1 || tg.board.view().alerts != 0 {
			t.Fatalf("expected one test and no pass, got %d sends and %d alerts", sends, tg.board.view().alerts)
		}
	})
}
