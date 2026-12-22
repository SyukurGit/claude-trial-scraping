package main

import (
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestJetstreamLinkMetadataAndClock(t *testing.T) {
	const at = "2026-10-01T10:00:00Z"
	const link = "https://claude.ai/referral/NS6KRleuZQ"
	var stream jetstream
	for _, extra := range []string{
		`"embed":{"external":{"uri":"` + link + `?source=web"}}`,
		`"facets":[{"features":[{"uri":"` + link + `"}]}]`,
		`"embed":{"media":{"images":[{"alt":"` + link + `"}]}}`,
	} {
		p, err := stream.decode([]byte(`{"$type":"message","payload":{"did":"did:plc:abc","rkey":"xyz","collection":"app.bsky.feed.post","time":"` + at + `","witnessedAt":"2026-10-01T10:00:01Z","record":{"createdAt":"2030-01-01T00:00:00Z","text":"Nih!",` + extra + `}}}`))
		if err != nil || stream.cursor != parseTime(at).Add(-time.Second).UnixMicro() {
			t.Fatalf("bad rewind cursor %d, %v", stream.cursor, err)
		}
		it := candidate(p, parseTime(at))
		if it == nil || !slices.Equal(it.codes, []string{"NS6KRleuZQ"}) || it.url != "https://bsky.app/profile/did:plc:abc/post/xyz" {
			t.Fatalf("lost stream referral or used client clock: %+v", it)
		}
	}
	if _, err := stream.decode([]byte(`{"$type":"error","error":"ConsumerTooSlow"}`)); err == nil {
		t.Fatal("terminal stream error should trigger reconnect")
	}
}

func TestJetstreamBudgetSurvivesRestartAndResetsUTC(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	t.Setenv("RADAR_JETSTREAM_MIB_DAY", "1")
	t.Setenv("RADAR_TG_TOKEN", "42:test") // Each bot keeps its own budget file.
	day := time.Date(2026, time.October, 1, 23, 59, 59, 0, time.UTC)
	var u streamUsage
	if u.count(day, 99, 100) || !u.count(day, 1, 100) || u.count(day.Add(time.Second), 1, 100) || u.Bytes != 1 {
		t.Fatalf("incorrect rollover: %+v", u)
	}
	dir, err := stateDir()
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		if err := saveJSON(dir+"/42.jetstream.json", streamUsage{Day: time.Now().Unix() / 86400, Bytes: 1 << 20}); err != nil {
			t.Fatal(err)
		}
		feed, err := liveSource(false)
		if err != nil {
			t.Fatal(err)
		}
		if err := feed.run(t.Context(), nil); !errors.Is(err, errBudget) {
			t.Fatalf("expected persistent quota pause, got %v", err)
		}
	})
}
