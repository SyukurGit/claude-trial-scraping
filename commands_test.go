package main

import (
	"encoding/json"
	"net/http"
	"path"
	"reflect"
	"strconv"
	"strings"
	"testing"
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
			if err := json.NewDecoder(req.Body).Decode(&msg); err != nil || msg.ChatID != 23 || msg.Mode != "HTML" {
				t.Fatalf("reply to chat %d as %q: %v", msg.ChatID, msg.Mode, err)
			}
			if len(replies) == 1 && (path.Base(req.URL.Path) != "editMessageText" || msg.ID != 7) {
				t.Fatal("a button must replace the tapped menu, not send another message")
			}
			replies = append(replies, msg.message)
			return 200, `{"ok":true,"result":{"message_id":1,"chat":{"id":23,"type":"private"}}}`
		case "answerCallbackQuery":
			return 200, `{"ok":true,"result":true}`
		}
		t.Fatalf("unexpected Telegram call %s", req.URL.Path)
		return 0, ""
	})
	feeds := []source{{name: "Threads (web)", interval: time.Minute}, {name: "RSS/Atom feeds.example.org", interval: 3 * time.Minute}}
	tg := &telegram{endpoint: "https://api.telegram.org/bot42:test-key/", chat: 23, board: newStatusBoard(feeds)}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	var updates []telegramUpdate
	err := json.Unmarshal([]byte(`[
		{"update_id":1,"message":{"date":`+now+`,"chat":{"id":99,"type":"private"},"from":{"id":99},"text":"/menu"}},
		{"update_id":2,"message":{"date":`+now+`,"chat":{"id":-23,"type":"group"},"from":{"id":23},"text":"/menu"}},
		{"update_id":3,"callback_query":{"id":"a","from":{"id":99},"data":"jalur","message":{"message_id":7,"chat":{"id":23,"type":"private"}}}},
		{"update_id":4,"message":{"date":1,"chat":{"id":23,"type":"private"},"from":{"id":23},"text":"/menu"}},
		{"update_id":5,"message":{"date":`+now+`,"chat":{"id":23,"type":"private"},"from":{"id":23},"text":"/menu@radar_test_bot"}},
		{"update_id":6,"callback_query":{"id":"b","from":{"id":23},"data":"jalur","message":{"message_id":7,"chat":{"id":23,"type":"private"}}}}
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
	// The owner sees the private source names the public status page hides.
	if !strings.Contains(replies[0].Text, "0/2 jalur aktif") || !strings.Contains(replies[1].Text, "RSS/Atom feeds.example.org") {
		t.Fatalf("unexpected replies: %q, %q", replies[0].Text, replies[1].Text)
	}
	// Telegram returns a page without its tags and rejects an edit that changes nothing.
	for time.Now().Second() == 59 {
		time.Sleep(100 * time.Millisecond)
	}
	updates[5].Callback.Message.Text, _ = htmlContent(tg.routesText(feeds))
	tg.handle(t.Context(), &updates[5], feeds)
	if len(replies) != 2 {
		t.Fatal("edited a page that had not changed")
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
		return []button{{Text: ok, Data: "vote:ok"}, {Text: gone, Data: "vote:habis"}}
	}
	want := [][][]button{{pass, row("Berhasil", "✓ Habis")}, {pass, row("✓ Berhasil", "Habis")}}
	if !reflect.DeepEqual(edits, want) {
		t.Fatalf("a rating must tick only its own button and keep the pass: %+v", edits)
	}
}

func TestRoutesPageSortsBySoundAndExplainsTrouble(t *testing.T) {
	feeds := []source{
		{name: yahooName, interval: 5 * time.Second},
		{name: noteName, interval: 5 * time.Minute},
		{name: "Bluesky (live Zstd)", quota: func() (int64, int64) { return 3, 10 }},
		{name: facebookName, interval: 225 * time.Second},
		{name: "Facebook" + alertSuffix, interval: time.Minute},
	}
	tg := &telegram{board: newStatusBoard(feeds)}
	for _, feed := range feeds {
		tg.board.set(feed.name, "ok", checkInfo{})
	}
	tg.board.set(facebookName, "berhenti", checkInfo{code: 401, reason: "facebook_login"})
	page, _ := htmlContent(tg.routesText(feeds))
	at := 0
	for _, want := range []string{
		"4/5 aktif",
		"Berbunyi", "🟢 note · RSS  tiap 5 mnt", "🔴 Facebook · Chrome  HTTP 401 facebook_login, perlu restart",
		"Tanpa suara", "🟢 X · Yahoo JP  tiap 5 dtk", "🟢 Bluesky · Jetstream  real-time · kuota 30%",
		"Pencari grup baru", "🟢 Facebook · Google Alerts  tiap 1 mnt",
	} {
		i := strings.Index(page[at:], want)
		if i < 0 {
			t.Fatalf("missing or misplaced %q in:\n%s", want, page)
		}
		at += i
	}
}

func TestMenuNamesOnlyTroubleWorthActing(t *testing.T) {
	feeds := []source{{name: "Bluesky (live Zstd)"}, {name: "Threads (web)", interval: time.Minute}, {name: weirName}}
	tg := &telegram{board: newStatusBoard(feeds)}
	tg.board.set(feeds[0].name, "ok", checkInfo{})
	tg.board.set(feeds[1].name, "ok", checkInfo{})
	tg.board.set(weirName, "gagal", checkInfo{code: 429, reason: "free_capacity"})
	// Weir turning free accounts away is routine and nobody can fix it.
	if page := tg.menuText(); !strings.Contains(page, "🟢 Normal · 2/3 jalur aktif") || strings.Contains(page, "Perlu dicek") {
		t.Fatal(page)
	}
	tg.board.set(feeds[0].name, "jeda kuota", checkInfo{})
	if page := tg.menuText(); !strings.Contains(page, "🟡 Perlu dicek · 1/3") || !strings.Contains(page, "Bluesky · Jetstream: kuota habis") || strings.Contains(page, "Threads") {
		t.Fatal(page)
	}
}
