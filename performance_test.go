package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// vote returns only the reply to a rating.
func vote(p *performance, id int64, choice string) string {
	reply, _ := p.feedback(id, choice)
	return reply
}

func TestPerformanceReport(t *testing.T) {
	p, err := loadPerformance("")
	if err != nil {
		t.Fatal(err)
	}
	feeds := []source{{name: "A"}, {name: "B"}}
	entry := post{url: "https://example.org/1"}
	for _, reason := range []string{"", "", "usia", "iklan", "habis", "minta", "pola", "url"} {
		p.observe("A", postHash(entry.url), reason)
	}
	p.delivered("A", []string{digest("one"), digest("two")}, 500*time.Millisecond, 10)
	p.delivered("A", []string{digest("one")}, 1500*time.Millisecond, 11)
	p.delivered("B", []string{digest("one"), digest("three")}, time.Minute, 12)
	p.delivered("B", []string{digest("four")}, time.Second, 12)
	text := p.report(feeds)
	for _, want := range []string{"3 alert · 3 kode unik", "≤30 dtk 2 · ≤3 mnt 1 · lebih lama 0", "iklan 1 · habis 1 · minta 1", "1. A · 2 kode unik\n~1 pos unik · median 2 dtk", "2. B · 1 kode unik"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %q", want, text)
		}
	}
	p.feedback(12, "ok")
	if text = p.report(feeds); !strings.Contains(text, "1. B · 1 kode unik") {
		t.Fatal(text)
	}
	for i := range 600 {
		feeds = append(feeds, source{name: "Feed " + strconv.Itoa(i)})
	}
	if text = clip(p.report(feeds)); len([]rune(text)) > 4096 || !strings.Contains(text, "1. B") {
		t.Fatal("oversized report did not preserve the ranking")
	}
}

func TestPerformanceFeedbackRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "performance.json")
	p, err := loadPerformance(path)
	if err != nil {
		t.Fatal(err)
	}
	entry := post{url: "https://private.example/post", text: "private content"}
	p.observe("A", postHash(entry.url), "")
	p.delivered("A", []string{digest("private-code")}, time.Second, 42)
	if err := p.save(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(vote(p, 0, "ok"), "tidak valid") || !strings.Contains(vote(p, 43, "ok"), "tidak ditemukan") || !strings.Contains(vote(p, 42, "other"), "tidak valid") {
		t.Fatal("invalid vote or unrelated message accepted")
	}
	p.feedback(42, "palsu")
	p.feedback(42, "promo")
	p.feedback(42, "habis")
	p.feedback(42, "ok")
	if !strings.Contains(vote(p, 42, "ok"), "sudah") {
		t.Fatal("replayed vote was not recognized")
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "private") {
		t.Fatalf("missing or sensitive analytics snapshot: %v", err)
	}
	restored, err := loadPerformance(path)
	if err != nil {
		t.Fatal(err)
	}
	text := restored.report(nil)
	if !strings.Contains(text, "~1 pos unik") || !strings.Contains(text, "berhasil 1 · habis 0 · palsu 0 · promo 0") {
		t.Fatal(text)
	}
	restored.path = filepath.Join(path, "invalid.json")
	if !strings.Contains(vote(restored, 42, "promo"), "Gagal") || restored.report(nil) != text {
		t.Fatal("failed save should not change the vote")
	}
}

func TestPerformanceWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, err := loadPerformance("")
		if err != nil {
			t.Fatal(err)
		}
		keys := []string{digest("shared")}
		p.delivered("old", keys, time.Second, 1)
		p.feedback(1, "ok")
		for day := range 2 {
			if day == 1 {
				time.Sleep(24 * time.Hour)
			}
			for i := range 10000 {
				p.observe("live", postHash("https://example.org/"+digest(strconv.Itoa(i))), "pola")
			}
		}
		p.delivered("live", keys, time.Second, 2)
		if rows := p.ranking(nil); len(rows) != 2 || rows[1].unique != 0 || rows[1].distinctPosts() < 8000 || rows[1].distinctPosts() > 12000 {
			t.Fatal("repeated posts or codes counted twice across buckets")
		}
		time.Sleep(6 * 24 * time.Hour)
		if !strings.Contains(vote(p, 1, "ok"), "lewat") {
			t.Fatal("expired message still accepted feedback")
		}
		if rows := p.ranking(nil); len(rows) != 1 || rows[0].name != "live" || rows[0].unique != 1 || rows[0].Outcomes[5] != 10000 {
			t.Fatal("expired bucket retained or first in-window code not credited")
		}
		time.Sleep(24 * time.Hour)
		if len(p.ranking(nil)) != 0 || len(p.Hours) != 0 || len(p.Alerts) != 0 {
			t.Fatal("expired analytics retained")
		}
	})
}

func TestPerformanceRatingDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, err := loadPerformance("")
		if err != nil {
			t.Fatal(err)
		}
		for id := range int64(3) {
			p.delivered("A", []string{digest(strconv.FormatInt(id, 10))}, 0, id+1)
		}
		time.Sleep(40 * time.Second)
		p.feedback(1, "habis")
		time.Sleep(50 * time.Second)
		p.feedback(2, "habis")
		time.Sleep(time.Hour)
		p.feedback(1, "ok") // A corrected rating keeps the time of the first.
		if text := p.report(nil); !strings.Contains(text, "Dinilai median 1 mnt 30 dtk") {
			t.Fatal(text)
		}
	})
}

func TestPerformanceFirstEvaluation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "performance.json")
	p, err := loadPerformance(path)
	if err != nil {
		t.Fatal(err)
	}
	at := p.Started.Add(7 * 24 * time.Hour)
	p, err = loadPerformance(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.due(at.Add(-time.Nanosecond)) || !p.due(at) {
		t.Fatal("first evaluation boundary changed on restart")
	}
	p.path = filepath.Join(path, "invalid.json")
	if p.reported() == nil || !p.due(at) {
		t.Fatal("failed save acknowledged the evaluation")
	}
	p.path = path
	if err := p.reported(); err != nil {
		t.Fatal(err)
	}
	p, err = loadPerformance(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.due(at.Add(7 * 24 * time.Hour)) {
		t.Fatal("acknowledged evaluation repeated")
	}
}
