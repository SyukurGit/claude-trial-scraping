package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestCommunityDiscoveryDoesNotPublishUnknownHosts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		p, _ := loadPerformance("")
		base, _ := url.Parse("https://www.google.com/alerts/feeds/1/2")
		feed := feedSpec{base: base, platform: "Komunitas"}
		for _, tc := range []struct {
			target, want string
		}{
			{"https://www.nodeloc.com/t/topic/1337?track=a", "https://www.nodeloc.com/t/topic/1337"},
			{"https://reddit.com/r/ClaudeAI/comments/xy/", "https://www.reddit.com/r/ClaudeAI/comments/xy/"},
			{"https://t.me/s/xanllu/32", "https://t.me/xanllu/32"},
			{"https://unknown.test/gift?track=a", ""},
			{"https://linux.do/redirect?url=https://evil.test", ""},
		} {
			raw := `<feed><entry><title>https://claude.ai/referral/NS6KRleuZQ</title><published>` + now.UTC().Format(time.RFC3339) + `</published><link href="https://www.google.com/url?url=` + url.QueryEscape(tc.target) + `"/></entry></feed>`
			var link string
			err := parseFeed(strings.NewReader(raw), feed, func(entry post) {
				it, reason := classify(entry, now)
				p.discover(entry, now, it, reason)
				if it != nil {
					link = it.url
				}
			})
			if err != nil || link != tc.want {
				t.Fatalf("original post %q, want %q: %v", link, tc.want, err)
			}
		}
		text := p.communities()
		if !strings.Contains(text, "unknown[.]test") || !strings.Contains(text, "r/ClaudeAI") || strings.Contains(text, "https:") || strings.Contains(text, "track=") {
			t.Fatal(text)
		}
		time.Sleep(performanceWindow)
		if strings.Contains(p.communities(), "unknown") {
			t.Fatal("retained an expired community")
		}
	})
}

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
			if !strings.HasSuffix(r.URL.Path, "/sendMessage") || json.NewDecoder(r.Body).Decode(&msg) != nil || msg.Silent || strings.Contains(msg.Text, "12345678") || !strings.Contains(msg.Text, "NS6KRleuZQ") || msg.Reply.Rows[2][0].Data != "vote:ok" {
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
			it.route = "Threads"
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
		text := perf.report(nil)
		if sent != 1 || votes != 1 || !strings.Contains(text, "berhasil 1") || !strings.Contains(text, "1 alert · 1 kode unik") {
			t.Fatalf("invalid delivery attribution: %d sends, %d votes, %s", sent, votes, text)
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
		report := perf.communities()
		if !strings.Contains(report, "2 link") || !strings.Contains(report, "1 link") || strings.Index(report, "grup first") >= strings.Index(report, "grup second") {
			t.Fatal(report)
		}
		time.Sleep(performanceWindow - 2*time.Hour)
		if report := perf.communities(); strings.Contains(report, "2 link") || !strings.Contains(report, "grup first") {
			t.Fatal("old links survived a newer post: " + report)
		}
	})
}
