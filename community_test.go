package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestCommunityDeliveryFeedbackAndReview(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		perf, _ := loadPerformance("")
		tg := &telegram{endpoint: "https://api.telegram.org/bot42:test/", path: filepath.Join(t.TempDir(), "42.json"), chat: 23, seen: make(map[string]int64), perf: perf}
		var votes, sent int
		useTestTransport(t, func(r *http.Request) (int, string) {
			if strings.HasSuffix(r.URL.Path, "/answerCallbackQuery") {
				var answer map[string]string
				if json.NewDecoder(r.Body).Decode(&answer) != nil || !strings.Contains(answer["text"], "berhasil") {
					t.Error("missing vote confirmation")
				}
				votes++
				return 200, `{"ok":true,"result":true}`
			}
			var msg message
			if !strings.HasSuffix(r.URL.Path, "/sendMessage") || json.NewDecoder(r.Body).Decode(&msg) != nil || !msg.Silent || strings.Contains(msg.Text, "12345678") || !strings.Contains(msg.Text, "NS6KRleuZQ") || msg.Reply.Rows[1][0].Data != "vote:ok" {
				t.Errorf("unexpected alert or menu edit: %v", msg)
			}
			sent++
			return 200, `{"ok":true,"result":{"chat":{"type":"private","id":23},"message_id":45}}`
		})
		p := signalFixture()
		p.at = time.Now()
		p.text = "claude.ai/referral/12345678 claude.ai/referral/NS6KRleuZQ"
		for range 2 {
			it := requireSignal(t, p)
			it.route = "Threads (web)"
			if err := drainAlert(t, tg, *it); err != nil {
				t.Fatal(err)
			}
		}
		var tap telegramUpdate
		if err := json.Unmarshal([]byte(`{"callback_query":{"id":"b","data":"vote:ok","from":{"id":99},"message":{"message_id":45,"chat":{"id":23,"type":"private"}}}}`), &tap); err != nil {
			t.Fatal(err)
		}
		tg.handle(t.Context(), &tap, nil)
		tap.Callback.From.ID = 23
		tg.handle(t.Context(), &tap, nil)
		text := perf.report()
		if sent != 1 || votes != 1 || !strings.Contains(text, "1 berhasil") || !strings.Contains(text, "1 alert</b> · 1 kode unik") {
			t.Fatalf("invalid delivery attribution: %d sends, %d votes, %s", sent, votes, text)
		}
		restarted := &telegram{path: tg.path, seen: make(map[string]int64), perf: perf}
		if err := restarted.load(); err != nil {
			t.Fatal(err)
		}
		const card = `<b><a href="https://www.threads.com/@test/post/xyz">Threads · test</a></b>` + "\nhttps://claude.ai/referral/NS6KRleuZQ\nvia web · 0 dtk lalu · berhasil"
		if text := restarted.passText(); !strings.Contains(text, card) {
			t.Fatalf("lost the pass, its origin or its rating on restart: %s", text)
		}
		if strings.Count(tg.review.text(p.at), "12345678") != 1 || strings.Contains(tg.review.text(p.at.Add(reviewAge)), "12345678") {
			t.Fatal("private review leaked, repeated or missing")
		}
	})
}

func TestCommunityRankingByDistinctLinks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ranking.json")
		perf, err := loadPerformance(path)
		if err != nil {
			t.Fatal(err)
		}
		add := func(group, text string) {
			entry := post{source: "Facebook", url: "https://www.facebook.com/groups/" + group + "/posts/123/", at: time.Now(), text: text}
			it, reason := classify(entry, time.Now())
			perf.discover(entry, time.Now(), it, reason)
		}
		const one = "claude.ai/referral/NS6KRleuZQ"
		add("first", one)
		time.Sleep(time.Hour)
		add("first", "claude.ai/referral/012345678Q")
		time.Sleep(time.Hour)
		add("second", one)
		add("second", one)
		add("second", "jual claude.ai/referral/012345678Q")
		add("second", "claude.ai/referral/12345678")
		if err := perf.save(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil || strings.Contains(string(data), "NS6KRleuZQ") {
			t.Fatal("stored plaintext referral")
		}
		perf, err = loadPerformance(path)
		if err != nil {
			t.Fatal(err)
		}
		report := perf.communities(5)
		if !strings.Contains(report, "2 link") || !strings.Contains(report, "1 link") || strings.Index(report, "grup first") >= strings.Index(report, "grup second") {
			t.Fatal(report)
		}
		time.Sleep(performanceWindow - 2*time.Hour)
		if report := perf.communities(5); strings.Contains(report, "2 link") || !strings.Contains(report, "grup first") {
			t.Fatal("old links survived a newer post: " + report)
		}
	})
}
