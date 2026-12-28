package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type boxTransport func(*http.Request) *http.Response

func (f boxTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req), nil }

func boxOutput(t *testing.T, scan string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(scan)); err != nil || zw.Close() != nil {
		t.Fatal("gzip failed")
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()) + "\n[exit status 0]"
}

func TestLocalFacebookPoll(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	replies := []string{
		boxOutput(t, fmt.Sprintf(`{"wall":"","groups":[{"group":"2","posts":[{"url":"https://www.facebook.com/groups/2/posts/3/","at":%d,"text":"Claude guest pass","links":["https://claude.ai/referral/AbCdEf1234"]}]}]}`, time.Now().Unix())),
		boxOutput(t, `{"wall":"checkpoint","groups":[]}`),
		"", // Chrome died, for example at its memory limit.
	}
	go func() {
		for _, reply := range replies {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if line, err := bufio.NewReader(conn).ReadString('\n'); err != nil || line != "300 1 2\n" {
				t.Errorf("request %q, %v", line, err)
			}
			io.WriteString(conn, reply)
			conn.Close()
		}
	}()
	feed, err := facebookSource(socket, "", "1, 2,1")
	if err != nil {
		t.Fatal(err)
	}
	var got []post
	if err := feed.run(t.Context(), func(p post) { got = append(got, p) }); err != nil || len(got) != 1 || candidate(got[0], time.Now()) == nil {
		t.Fatalf("got %v and %+v", err, got)
	}
	if err := feed.run(t.Context(), nil); statusCode(err) != http.StatusUnauthorized || failureReason(err) != "facebook_checkpoint" || !feed.keyed {
		t.Fatalf("a checkpoint must stop the route: %v", err)
	}
	if err := feed.run(t.Context(), nil); err == nil || statusCode(err) != 0 {
		t.Fatalf("a crashed scan must be retried: %v", err)
	}
}

func TestBoxFacebookPoll(t *testing.T) {
	at := time.Now().Add(-time.Minute).Unix()
	posts := fmt.Sprintf(`{"wall":"","groups":[{"group":"1","failed":true},{"group":"2","posts":[{"url":"https://www.facebook.com/groups/2/posts/3/","at":%d,"text":"Claude guest pass","links":["https://claude.ai/referral/AbCdEf1234"]}]}]}`, at)
	for _, tc := range []struct {
		name, state, scan string
		calls             []string
		reason            string
	}{
		{"woken box hibernates again", "hibernated", posts, []string{"initialize", "notifications/initialized", "box_status", "box_ensure", "shell", "box_hibernate", "DELETE"}, ""},
		{"box in use stays awake", "running", posts, []string{"initialize", "notifications/initialized", "box_status", "shell", "DELETE"}, ""},
		{"checkpoint stops the source", "hibernated", `{"wall":"checkpoint","groups":[{"group":"1","wall":"checkpoint"}]}`, []string{"initialize", "notifications/initialized", "box_status", "box_ensure", "shell", "box_hibernate", "DELETE"}, "facebook_checkpoint"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			previous := client.Transport
			client.Transport = boxTransport(func(req *http.Request) *http.Response {
				res := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}
				if req.Header.Get("Authorization") != "Bearer cb_test" {
					t.Error("box request without the key")
				}
				if req.Method == http.MethodDelete {
					calls = append(calls, "DELETE")
					return res
				}
				var msg struct {
					ID     int    `json:"id"`
					Method string `json:"method"`
					Params struct {
						Name string `json:"name"`
					} `json:"params"`
				}
				if json.NewDecoder(req.Body).Decode(&msg) != nil {
					t.Fatal("bad JSON-RPC body")
				}
				name := msg.Method
				if name == "tools/call" {
					name = msg.Params.Name
				}
				calls = append(calls, name)
				if name != "initialize" && (req.Header.Get("Mcp-Session-Id") != "s1" || req.Header.Get("Mcp-Protocol-Version") != "2025-11-25") {
					t.Errorf("%s without the negotiated session", name)
				}
				var text string
				switch name {
				case "initialize":
					res.Header.Set("Mcp-Session-Id", "s1")
					res.Body = io.NopCloser(strings.NewReader(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"protocolVersion":"2025-11-25"}}`, msg.ID)))
					return res
				case "notifications/initialized":
					res.StatusCode = http.StatusAccepted
					return res
				case "box_status":
					text = `{"state":"` + tc.state + `"}`
				case "box_ensure", "box_hibernate":
					text = `{"state":"running"}`
				case "shell":
					text = boxOutput(t, tc.scan)
				}
				quoted, _ := json.Marshal(text)
				// Replies stream as SSE after unrelated server messages.
				res.Header.Set("Content-Type", "text/event-stream")
				res.Body = io.NopCloser(strings.NewReader(fmt.Sprintf("event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\",\"params\":{}}\n\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"content\":[{\"type\":\"text\",\"text\":%s}]}}\n\n", msg.ID, quoted)))
				return res
			})
			t.Cleanup(func() { client.Transport = previous })
			var got []post
			err := boxFacebook("cb_test", []string{"1", "2"})(t.Context(), func(p post) { got = append(got, p) })
			if !slices.Equal(calls, tc.calls) {
				t.Fatalf("calls %v, want %v", calls, tc.calls)
			}
			if tc.reason != "" {
				if statusCode(err) != http.StatusUnauthorized || failureReason(err) != tc.reason || len(got) != 0 {
					t.Fatalf("got %v and %d posts, want a 401 %s stop", err, len(got), tc.reason)
				}
				return
			}
			if err != nil || len(got) != 1 {
				t.Fatalf("got %v and %d posts", err, len(got))
			}
			if p := got[0]; p.source != "Facebook" || p.url != "https://www.facebook.com/groups/2/posts/3/" || p.at.Unix() != at || len(p.links) != 1 || candidate(p, time.Now()) == nil {
				t.Fatalf("post %+v", p)
			}
		})
	}
}
