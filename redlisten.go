package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
)

const (
	redlistenName = "Reddit (Redlisten)"
	redlistenPath = "/redlisten"
)

type redlistenItem struct {
	Permalink string `json:"permalink"`
	CreatedAt string `json:"created_at"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	Link      string `json:"outbound_url"`
	Crosspost string `json:"crosspost_of"`
	Status    string `json:"status"`
}

// Redlisten runs the keyword streams and pushes each matching post or comment
// here. The free plan allows about one request per 45 minutes, so polling
// could not replace the webhook.
func redlistenSource(secret string) source {
	posts := make(chan post)
	run := func(ctx context.Context, emit func(post)) error {
		for {
			select {
			case p := <-posts:
				emit(p)
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	hook := func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			http.Error(w, "isi tidak terbaca", http.StatusBadRequest)
			return
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		if !hmac.Equal([]byte(want), []byte(r.Header.Get("X-Redlisten-Signature"))) {
			http.Error(w, "tanda tangan salah", http.StatusUnauthorized)
			return
		}
		var entry redlistenItem
		if json.Unmarshal(body, &entry) != nil {
			http.Error(w, "JSON tidak sesuai", http.StatusBadRequest)
			return
		}
		if entry.Crosspost == "" && entry.Status != "removed" && entry.Status != "deleted" {
			p := post{source: "Reddit", url: entry.Permalink, at: parseTime(entry.CreatedAt), text: entry.Title + " " + entry.Body}
			if entry.Link != "" {
				p.links = []string{entry.Link}
			}
			// Confirm only what the monitor took; Redlisten retries the rest.
			select {
			case posts <- p:
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}
	return source{name: redlistenName, run: run, hook: hook}
}
