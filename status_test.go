package main

import (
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
	b := newStatusBoard([]source{{name: "Mastodon"}, {name: "Facebook 1234567890"}, {name: "RSS/Atom intranet.corp.example"}})
	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		b.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}
	b.set("Mastodon", "ok", checkInfo{})
	b.alert("Mastodon", directPass, time.Second, false)
	if code, body := get("/healthz"); code != http.StatusOK {
		t.Fatalf("healthy radar reported %d %s", code, body)
	}
	b.set("Facebook 1234567890", "berhenti", checkInfo{code: 403})
	code, body := get("/")
	if code != http.StatusOK || !strings.Contains(body, `"degraded"`) || !strings.Contains(body, "Mastodon") || strings.Contains(body, "1234567890") || strings.Contains(body, "intranet") {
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
		b := newStatusBoard([]source{{name: "Mastodon"}, {name: "V2EX"}})
		b.set("Mastodon", "gagal", checkInfo{})
		b.set("V2EX", "ok", checkInfo{})
		time.Sleep(unhealthyAfter)
		if got := b.health(); got != "degraded" {
			t.Fatalf("one prolonged route outage reported %s", got)
		}
		b.set("V2EX", "gagal", checkInfo{})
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
