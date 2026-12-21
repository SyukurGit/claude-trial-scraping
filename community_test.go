package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestCommunityChannelCards(t *testing.T) {
	const page = `<div data-post="xanllu/123"><div class="tgme_widget_message_text"><a href="https://linux.do/t/topic/321/1">Linux.do</a></div>
		<a class="tgme_widget_message_link_preview" href="https://linux.do/t/topic/321/1"><div class="link_preview_title">Claude</div><div class="link_preview_description">https://claude.ai/referral/NS6KRleuZQ</div></a>
		<div class="link_preview_description">https://claude.ai/referral/000000000Q</div><time datetime="2026-10-01T09:00:00Z"></time></div>
		<div data-post="xanllu/124"><a class="tgme_widget_message_link_preview" href="https://linux.do.evil.test/t/topic/321"><div class="link_preview_description">https://claude.ai/referral/111111111Q</div></a><time datetime="2026-10-01T09:00:02Z"></time></div>`
	var got []string
	err := parseChannel(strings.NewReader(page), "xanllu", func(p post) {
		if it := candidate(p, p.at); it != nil {
			got = append(got, it.url, strings.Join(it.codes, ","))
		}
	})
	if err != nil || !slices.Equal(got, []string{"https://t.me/xanllu/123", "NS6KRleuZQ"}) {
		t.Fatalf("cross-card contamination or missed code: %v %v", got, err)
	}
}

func TestCommunityOffers(t *testing.T) {
	p := signalFixture()
	for _, p.text = range []string{"Claude 초대권 나눔", "แจก Claude Pro ฟรี 7 วัน", "Tặng Claude Pro 7 ngày miễn phí", "Claude davetiye paylaşıyorum", "送Claude Pro体验卡", "Je vous offre un essai gratuit de Claude"} {
		if m := notification(*requireSignal(t, p), p.at); !m.Silent {
			t.Errorf("text-only offer rang: %s", p.text)
		}
	}
	p.links = []string{"https://claude.ai/referral/NS6KRleuZQ"}
	p.text = "Free week of Claude. I get $10 in usage credits. Auto-renews at $20/month."
	if len(requireSignal(t, p).codes) != 1 {
		t.Fatal("referral disclosure masked the code")
	}
	for _, p.text = range []string{p.text + " DM for price $5", "Claude Pro 판매합니다", "Claude đã hết", "Claude หมดแล้ว", "Claude davetiye arıyorum", "Cho mình xin pass Claude", "Claude 초대권 소진"} {
		if candidate(p, p.at) != nil {
			t.Errorf("request, sale or exhausted pass accepted: %s", p.text)
		}
	}
}

func TestCommunityQuoteDoesNotRefreshOriginal(t *testing.T) {
	var batch []xResult
	if err := json.Unmarshal([]byte(`[{"id":"12","createdAt":"2026-10-01T09:30:00Z","text":"look at this","quotedPost":{"id":"10","createdAt":"2026-10-01T09:29:00Z","entities":{"urls":["https://claude.ai/referral/NS6KRleuZQ"]}}},{"id":"13","createdAt":"2026-10-01T09:30:00Z","quotedPost":{"id":"11","createdAt":"2026-10-01T09:00:00Z","text":"https://claude.ai/referral/012345678Q"}}]`), &batch); err != nil {
		t.Fatal(err)
	}
	now := parseTime(batch[0].CreatedAt)
	var got []string
	xHistory{}.publish(append(batch, *batch[0].QuotedPost), now, func(p post) {
		if it := candidate(p, now); it != nil {
			got = append(got, it.url, it.at.Format(time.RFC3339))
		}
	})
	if !slices.Equal(got, []string{"https://x.com/i/status/10", "2026-10-01T09:29:00Z"}) {
		t.Fatalf("lost identity, refreshed or duplicated quote: %v", got)
	}
}

func TestCommunityDiscoveryDoesNotPublishUnknownHosts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		p, _ := loadPerformance("")
		base, _ := url.Parse("https://www.google.com/alerts/feeds/1/2")
		feed := feedSpec{base: base, platform: "Komunitas global"}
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
		if sent != 1 || votes != 1 || !strings.Contains(text, "berhasil 1") || !strings.Contains(text, "1 kode unik · 1 duplikat") {
			t.Fatalf("invalid delivery attribution: %d sends, %d votes, %s", sent, votes, text)
		}
		if strings.Count(tg.review.text(p.at), "12345678") != 1 || strings.Contains(tg.review.text(p.at.Add(staleAge)), "12345678") {
			t.Fatal("private review leaked, repeated or missing")
		}
	})
}
