package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	staleAge       = 30 * time.Minute // How long the status page counts a post as new.
	maxSafeInteger = 1<<53 - 1

	// Passes are claimed within minutes, so an older post is not worth an
	// alert. Facebook and Reddit reach the radar later and get more time, and a
	// note.com article has few readers but shows up as much as 15 minutes late.
	alertAge     = 150 * time.Second
	slowAlertAge = 5 * time.Minute
	noteAlertAge = 30 * time.Minute
)

func maxAge(platform string) time.Duration {
	switch platform {
	case "Facebook", "Reddit":
		return slowAlertAge
	case "note.com":
		return noteAlertAge
	}
	return alertAge
}

// contested platforms are watched by many other radars. Their passes are mostly
// gone within seconds, so those alerts arrive without a sound.
func contested(platform string) bool {
	return platform == "X" || platform == "Threads" || platform == "Bluesky"
}

var (
	socialDigits = regexp.MustCompile(`^[0-9]+$`)
	wib          = time.FixedZone("WIB", 7*60*60)
)

type post struct {
	source, url, text string
	at                time.Time
	links             []string
	feedHost          string // Only configured RSS/Atom hosts, never taken from a post.
}

type source struct {
	name      string
	interval  time.Duration        // Zero for a continuous stream.
	pollDelay func() time.Duration // Weir adjusts the next poll to the remaining free grant.
	keyed     bool                 // Reads through an account or key, so a refusal may be permanent.
	run       func(context.Context, func(post)) error
	hook      http.HandlerFunc           // Receives pushed matches on the status server.
	quota     func() (used, limit int64) // Daily payload bytes; only the live stream has one.
}

type item struct {
	route       string // Exact feed, distinct from the platform shown on the alert.
	source, url string
	at          time.Time
	keys, codes []string
}

type button struct {
	Text string `json:"text"`
	URL  string `json:"url,omitempty"`
	Data string `json:"callback_data,omitempty"`
}

type markup struct {
	Rows [][]button `json:"inline_keyboard"`
}

type preview struct {
	Disabled bool `json:"is_disabled"`
}

type message struct {
	ChatID  int64    `json:"chat_id"`
	Text    string   `json:"text"`
	Mode    string   `json:"parse_mode,omitempty"`
	Reply   *markup  `json:"reply_markup,omitempty"`
	Preview *preview `json:"link_preview_options,omitempty"`
	Silent  bool     `json:"disable_notification,omitempty"`
}

func env(key string) string { return strings.TrimSpace(os.Getenv(key)) }

func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05-0700", time.RubyDate, time.RFC1123Z, time.RFC1123} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	// RFC 5322 also allows a one-digit day and no weekday.
	if t, err := mail.ParseDate(s); err == nil {
		return t
	}
	return time.Time{}
}

func wait(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func stateDir() (string, error) {
	home := env("LOCALAPPDATA")
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", err
		}
	}
	dir := filepath.Join(home, "ClaudeRadar")
	return dir, os.MkdirAll(dir, 0700)
}

// Rename within the same directory so a failed write cannot truncate live state.
func saveJSON(path string, v any) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".radar-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(v)
	if err == nil {
		err = f.Sync() // A crash after the rename must not leave an empty file.
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
