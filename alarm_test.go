package main

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestAlarmRingsOncePerPassThenStaysQuietly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		start := time.Now()
		var rung, quiet []alarmMessage
		var cleared []string
		var refused bool
		useTestTransport(t, func(req *http.Request) (int, string) {
			if req.Method == http.MethodPut {
				cleared = append(cleared, req.URL.String()+" "+time.Since(start).String())
				return 200, `{"event":"message_clear"}`
			}
			var m alarmMessage
			if req.URL.String() != "https://ntfy.sh/" || json.NewDecoder(req.Body).Decode(&m) != nil {
				t.Errorf("unexpected request %s %s", req.Method, req.URL)
			}
			if !refused {
				refused = true
				return 503, ""
			}
			if m.Priority < 3 {
				quiet = append(quiet, m)
				return 200, `{"id":"quiet"}`
			}
			rung = append(rung, m)
			return 200, `{"id":"id` + string(rune('0'+len(rung))) + `"}`
		})
		passes := make(chan item, 4)
		tg := &telegram{path: filepath.Join(t.TempDir(), "42.json"), chat: 23, seen: make(map[string]int64), alarms: passes}
		go ringAlarms(ctx, "https://ntfy.sh/radar-0123456789", passes)
		send := func(code string) {
			p := signalFixture()
			p.at, p.text = time.Now(), "claude.ai/referral/"+code
			it := requireSignal(t, p)
			it.route = "Threads (web)"
			if err := tg.enqueue(*it); err != nil {
				t.Fatal(err)
			}
		}
		send("NS6KRleuZQ")
		time.Sleep(30 * time.Second)
		send("NS6KRleuZQ") // Already announced by another route.
		send("012345678Q")
		time.Sleep(10 * time.Minute)
		cancel()
		synctest.Wait()
		want := alarmMessage{
			Topic: "radar-0123456789", Title: "Threads · test", Message: "via web · 0 dtk lalu", Tags: []string{"ticket"}, Priority: 5,
			Actions: []alarmButton{{"view", "Buka pass", "https://claude.ai/referral/NS6KRleuZQ", true}, {"view", "Postingan asli", "https://www.threads.com/@test/post/xyz", true}},
		}
		if len(rung) != 2 || !reflect.DeepEqual(rung[0], want) || !strings.HasSuffix(rung[1].Actions[0].URL, "/012345678Q") {
			t.Fatalf("want one alarm per pass, retried once: %+v", rung)
		}
		// The second pass rings a full minute; the first must not cut it short.
		if !slices.Equal(cleared, []string{"https://ntfy.sh/radar-0123456789/id1/clear 1m30s", "https://ntfy.sh/radar-0123456789/id2/clear 1m30s"}) {
			t.Fatalf("alarm kept ringing or stopped early: %v", cleared)
		}
		// Clearing removes a pass from the phone, so both must come back in silence.
		want.Priority, want.Message = 2, "Alarm sudah berhenti · via web · 1 mnt 30 dtk lalu"
		if len(quiet) != 2 || !reflect.DeepEqual(quiet[0], want) || !strings.HasSuffix(quiet[1].Actions[0].URL, "/012345678Q") {
			t.Fatalf("a stopped alarm left no trace: %+v", quiet)
		}
	})
}

func TestAlarmNeedsAPrivateTopic(t *testing.T) {
	for raw, ok := range map[string]bool{
		"": true, "https://ntfy.sh/radar-0123456789": true,
		"https://ntfy.sh/claude": false, "http://ntfy.sh/radar-0123456789": false, "https://ntfy.sh/radar-0123456789/json": false,
	} {
		if err := validAlarmURL(raw); (err == nil) != ok {
			t.Errorf("validAlarmURL(%q) = %v", raw, err)
		}
	}
}
