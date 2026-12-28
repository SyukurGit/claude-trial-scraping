package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestStatusPageIsLoopbackOnlyAndRedacted(t *testing.T) {
	for addr, ok := range map[string]bool{"": true, "127.0.0.1:8091": true, "[::1]:8091": true, "0.0.0.0:8091": false, "10.0.0.5:8091": false, "localhost:8091": false, "127.0.0.1:0": false} {
		if err := validStatusAddr(addr); (err == nil) != ok {
			t.Errorf("validStatusAddr(%q) = %v", addr, err)
		}
	}
	b := newStatusBoard([]source{{name: "Threads (web)"}, {name: "Facebook 1234567890"}, {name: "RSS/Atom intranet.corp.example"}})
	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		b.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}
	b.set("Threads (web)", "ok", checkInfo{})
	b.alert("Threads (web)")
	if code, body := get("/healthz"); code != http.StatusOK {
		t.Fatalf("healthy radar reported %d %s", code, body)
	}
	b.set("Facebook 1234567890", "berhenti", checkInfo{code: 403})
	code, body := get("/")
	if code != http.StatusOK || !strings.Contains(body, `"degraded"`) || !strings.Contains(body, "Threads (web)") || strings.Contains(body, "1234567890") || strings.Contains(body, "intranet") {
		t.Fatalf("status page leaks or hides state: %s", body)
	}
	if code, body := get("/healthz"); code != http.StatusOK || body != "degraded\n" {
		t.Fatalf("one stopped route must not fail the health check: %d %s", code, body)
	}
	b.queueState([]*queuedAlert{{Attempts: 1}})
	if code, body := get("/healthz"); code != http.StatusServiceUnavailable || body != "down\n" {
		t.Fatalf("undeliverable alerts must fail the health check: %d %s", code, body)
	}
}

func TestHealthDownOnlyWhenEveryRouteFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newStatusBoard([]source{{name: yahooName}, {name: "Threads (web)"}})
		b.set(yahooName, "gagal", checkInfo{})
		b.set("Threads (web)", "ok", checkInfo{})
		time.Sleep(unhealthyAfter)
		if got := b.health(); got != "degraded" {
			t.Fatalf("one prolonged route outage reported %s", got)
		}
		b.set("Threads (web)", "gagal", checkInfo{})
		time.Sleep(unhealthyAfter - time.Second)
		if got := b.health(); got != "degraded" {
			t.Fatalf("a fresh failure counted as a full outage: %s", got)
		}
		time.Sleep(time.Second)
		if got := b.health(); got != "down" {
			t.Fatalf("every route failing for the outage window reported %s", got)
		}
	})
}

func TestStatusBudgetPauseDegradesOnly(t *testing.T) {
	live := source{name: "Bluesky (live Zstd)"}
	b := newStatusBoard([]source{live, {name: "Threads (web)"}})
	b.set("Threads (web)", "ok", checkInfo{})
	b.set(live.name, "jeda kuota", checkInfo{})
	r := httptest.NewRecorder()
	b.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if r.Code != http.StatusOK || r.Body.String() != "degraded\n" {
		t.Fatalf("quota pause mishandled: %d %s", r.Code, r.Body)
	}
	b.set(live.name, "ok", checkInfo{})
	if b.health() != "ok" {
		t.Fatal("recovery did not reset health")
	}
}

func TestStatusDistinguishesRecentFromRepeated(t *testing.T) {
	b := newStatusBoard([]source{{name: "Facebook" + alertSuffix}})
	name := b.order[0]
	b.set(name, "ok", checkInfo{})
	b.scan(name, postHash("old"), b.started.Add(-time.Hour), false)
	if b.view().sources[0].Fresh != 0 {
		t.Fatal("old indexed result counted as new")
	}
	b.scan(name, postHash("new"), b.started, false)
	b.scan(name, postHash("new"), b.started, true)
	v := b.view().sources[0]
	raw, err := json.Marshal(v)
	if err != nil || v.Scanned != 3 || v.Matched != 1 || v.Fresh != 1 || !v.Newest.Equal(b.started) || !strings.Contains(string(raw), `"fresh_unique_estimate":1`) {
		t.Fatalf("repeat poll counted as fresh or missing status: %s", raw)
	}
}
