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
	"strconv"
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
	now := time.Now().Unix()
	exchanges := []struct{ request, reply string }{
		{"300 1 2\n", boxOutput(t, fmt.Sprintf(`{"wall":"","groups":[{"group":"2","posts":[
			{"url":"https://www.facebook.com/groups/2/posts/3/","at":%d,"text":"Claude guest pass","links":["https://claude.ai/referral/AbCdEf1234"]},
			{"url":"https://www.facebook.com/groups/some.name/posts/9/","at":%[1]d,"text":"e cần mua claude gói 7 ngày ai có pass cho e với ạ","links":[]},
			{"url":"https://www.facebook.com/groups/2/posts/5/","at":%[1]d,"text":"Claude Code ra bản mới","links":[]}]}]}`, now))},
		// The request for a pass is reopened, and its answer is a post of its own.
		{"300 1 2 some.name/9\n", boxOutput(t, fmt.Sprintf(`{"wall":"","groups":[{"group":"2","posts":[]}],"comments":[
			{"url":"https://www.facebook.com/groups/some.name/posts/9/?comment_id=11","at":%d,"text":"Mình có mã xài thử claude pro 1 tuần free nè https://claude.ai/referral/FIVdwJhhiA?s=ios","links":[]}]}`, now))},
		{"300 1 2 some.name/9\n", boxOutput(t, `{"wall":"checkpoint","groups":[]}`)},
		{"300 1 2 some.name/9\n", ""}, // Chrome died, for example at its memory limit.
	}
	go func() {
		for _, want := range exchanges {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if line, err := bufio.NewReader(conn).ReadString('\n'); err != nil || line != want.request {
				t.Errorf("request %q, want %q, %v", line, want.request, err)
			}
			io.WriteString(conn, want.reply)
			conn.Close()
		}
	}()
	feed, err := facebookSource(socket, "", "1, 2,1")
	if err != nil {
		t.Fatal(err)
	}
	var alerts []string
	collect := func(p post) {
		if it := candidate(p, time.Now()); it != nil {
			alerts = append(alerts, it.url)
		}
	}
	for range 2 {
		if err := feed.run(t.Context(), collect); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"https://www.facebook.com/groups/2/posts/3/", "https://www.facebook.com/groups/some.name/posts/9/?comment_id=11"}; !slices.Equal(alerts, want) {
		t.Fatalf("alerts %v, want %v", alerts, want)
	}
	if err := feed.run(t.Context(), nil); statusCode(err) != http.StatusUnauthorized || failureReason(err) != "facebook_checkpoint" || !feed.keyed {
		t.Fatalf("a checkpoint must stop the route: %v", err)
	}
	if err := feed.run(t.Context(), nil); err == nil || statusCode(err) != 0 {
		t.Fatalf("a crashed scan must be retried: %v", err)
	}
}

func TestPassThreads(t *testing.T) {
	now := time.Now()
	var threads passThreads
	add := func(id string, age time.Duration, text string) {
		threads.add(post{url: "https://www.facebook.com/groups/1/posts/" + id + "/", at: now.Add(-age), text: text})
	}
	for i, text := range []string{
		"mấy bác cho em hỏi điều kiện để có mã claude 7 ngày share cho bạn bè", "ใครมีลิงก์เชิญ Claude บ้างครับ",
		"¿Alguien tiene un pase de Claude?", "Anyone got a guest pass?",
	} {
		id := strconv.Itoa(i + 1)
		add(id, time.Duration(10-i)*time.Minute, text)
		add(id, time.Duration(10-i)*time.Minute, text) // Seen again by the next scan.
	}
	add("8", 0, "Chia sẻ mã nguồn dự án Claude Code")
	add("9", threadAge-time.Minute, "Anyone got a guest pass?")
	if got, want := threads.open(now), []string{"1/4", "1/3", "1/2"}; !slices.Equal(got, want) {
		t.Fatalf("open %v, want the newest %v", got, want)
	}
	threads.open(now.Add(threadAge - 9*time.Minute))
	if len(threads) != 2 {
		t.Fatalf("expired threads stay open: %+v", threads)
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
			feed, err := facebookSource("", "cb_test", "1,2")
			if err != nil {
				t.Fatal(err)
			}
			var got []post
			err = feed.run(t.Context(), func(p post) { got = append(got, p) })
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
