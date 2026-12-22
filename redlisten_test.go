package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRedlistenWebhook(t *testing.T) {
	const secret = "test-secret"
	const code = "NS6KRleuZQ"
	now := time.Now().UTC()
	feed := redlistenSource(secret)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	got := make(chan post, 1)
	go feed.run(ctx, func(p post) { got <- p })

	link := "https://claude.ai/referral/" + code
	comment := fmt.Sprintf(`{"stream_id":"st_1","type":"comment","title":null,"community":"claude","author":{"name":"a"},"status":"live","created_at":%q,"permalink":"https://www.reddit.com/r/claude/comments/1/_/2/","body":"[%s](%s) enjoy"}`,
		now.Format("2006-01-02T15:04:05.000Z"), link, link)
	outbound := fmt.Sprintf(`{"type":"post","title":"Claude","body":"","community":{"name":"dealhunt"},"status":"live","created_at":%q,"permalink":"https://www.reddit.com/r/dealhunt/comments/1/x/","outbound_url":%q}`,
		now.Format("2006-01-02T15:04:05.000000-0700"), link)
	for _, tc := range []struct {
		name, body, key string
		status          int
		alert           bool
	}{
		{"comment", comment, secret, http.StatusNoContent, true},
		{"link post", outbound, secret, http.StatusNoContent, true},
		{"forged", comment, "other", http.StatusUnauthorized, false},
		{"removed", strings.Replace(comment, `"live"`, `"removed"`, 1), secret, http.StatusNoContent, false},
		{"crosspost", strings.Replace(outbound, `"title"`, `"crosspost_of":"t3_0","title"`, 1), secret, http.StatusNoContent, false},
	} {
		mac := hmac.New(sha256.New, []byte(tc.key))
		mac.Write([]byte(tc.body))
		req := httptest.NewRequest(http.MethodPost, redlistenPath, strings.NewReader(tc.body))
		req.Header.Set("X-Redlisten-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		rec := httptest.NewRecorder()
		feed.hook(rec, req)
		if rec.Code != tc.status {
			t.Errorf("%s: status %d, want %d", tc.name, rec.Code, tc.status)
		}
		if !tc.alert {
			continue
		}
		it := candidate(<-got, now)
		if it == nil || len(it.codes) != 1 || it.codes[0] != code || !strings.HasPrefix(it.url, "https://www.reddit.com/r/") {
			t.Errorf("%s: referral missing: %+v", tc.name, it)
		}
	}
	if len(got) != 0 {
		t.Errorf("a rejected item reached the radar: %+v", <-got)
	}
}
