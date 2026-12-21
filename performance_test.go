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

func TestPerformanceReport(t *testing.T) {
	p, err := loadPerformance("")
	if err != nil {
		t.Fatal(err)
	}
	feeds := []source{{name: "A", quota: func() (int64, int64) { return 3 << 19, 128 << 20 }}, {name: "B"}}
	entry := post{url: "https://example.org/1"}
	for _, reason := range []string{"", "", "usia", "iklan", "habis", "minta", "pola", "url"} {
		p.observe("A", postHash(entry.url), reason)
	}
	p.duplicate("A", 3)
	p.delivered("A", []string{digest("one"), digest("two")}, 2, 500*time.Millisecond, 10)
	p.delivered("A", []string{digest(entry.url)}, 0, 1500*time.Millisecond, 11)
	p.delivered("B", []string{digest("one"), digest("three")}, 2, time.Second, 12)
	p.delivered("B", []string{digest("four")}, 1, time.Second, 12)
	text := p.report(feeds)
	for _, want := range []string{"1.5 / 128 MiB", "1. A · 2 kode unik · 3 duplikat", "~1 pos unik · 2 kandidat · 2 alert · rata-rata 1000 ms", "usia 1, iklan 1, habis 1, minta 1, pola 1, url 1", "2. B · 1 kode unik"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %q", want, text)
		}
	}
	p.feedback(12, "ok")
	if text = p.report(feeds); !strings.Contains(text, "1. B · 1 kode unik") {
		t.Fatal(text)
	}
	for i := range 200 {
		feeds = append(feeds, source{name: "Feed " + strconv.Itoa(i)})
	}
	if text = p.report(feeds); len(text) > 3800 || !strings.Contains(text, "jalur lain") || !strings.Contains(text, "1. B") {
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
	p.delivered("A", []string{digest("private-code")}, 1, time.Second, 42)
	if err := p.save(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.feedback(0, "ok"), "tidak valid") || !strings.Contains(p.feedback(43, "ok"), "tidak ditemukan") || !strings.Contains(p.feedback(42, "other"), "tidak valid") {
		t.Fatal("invalid vote or unrelated message accepted")
	}
	p.feedback(42, "palsu")
	p.feedback(42, "promo")
	p.feedback(42, "habis")
	p.feedback(42, "ok")
	if !strings.Contains(p.feedback(42, "ok"), "sudah") {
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
	if !strings.Contains(text, "~1 pos unik") || !strings.Contains(text, "berhasil 1, habis 0, palsu 0, promo 0") {
		t.Fatal(text)
	}
	restored.path = filepath.Join(path, "invalid.json")
	if !strings.Contains(restored.feedback(42, "promo"), "Gagal") || restored.report(nil) != text {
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
		p.delivered("old", keys, 1, time.Second, 1)
		p.feedback(1, "ok")
		p.duplicate("old", 1)
		for day := range 2 {
			if day == 1 {
				time.Sleep(24 * time.Hour)
			}
			for i := range 10000 {
				p.observe("live", postHash("https://example.org/"+digest(strconv.Itoa(i))), "pola")
			}
		}
		p.delivered("live", keys, 1, time.Second, 2)
		if rows := p.ranking(nil); len(rows) != 2 || rows[1].unique != 0 || rows[1].distinctPosts() < 8000 || rows[1].distinctPosts() > 12000 {
			t.Fatal("repeated posts or codes counted twice across buckets")
		}
		time.Sleep(6 * 24 * time.Hour)
		if !strings.Contains(p.feedback(1, "ok"), "lewat") {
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
