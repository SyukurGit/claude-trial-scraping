package main

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A box by Simular is a Linux desktop whose Chrome stays signed in to
// Facebook. Each poll wakes it over MCP, runs the scanner in its shell and
// hibernates it again: the box bills every second it is awake.
//
//go:embed boxfb.mjs
var boxScanner string

const (
	boxFacebookName = "Facebook (box)"
	boxEndpoint     = "https://mcp.box.simular.ai/mcp"
)

var boxExit = regexp.MustCompile(`\[exit status (\d+)\]`)

func boxFacebookSource(key, groups string) (source, error) {
	var ids []string
	for raw := range strings.SplitSeq(groups, ",") {
		id := strings.TrimSpace(raw)
		if key == "" || !socialDigits.MatchString(id) {
			return source{}, errors.New("Facebook box membutuhkan RADAR_BOX_KEY dan RADAR_FB_BOX_GROUPS berisi ID grup numerik dipisah koma")
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	minutes := 15
	if raw := env("RADAR_FB_BOX_MINUTES"); raw != "" {
		n, err := strconv.Atoi(raw)
		// Each scan reads only the last slowAlertAge: longer gaps cost less but skip posts.
		if err != nil || n < 5 || n > 25 {
			return source{}, errors.New("RADAR_FB_BOX_MINUTES harus bilangan bulat 5-25")
		}
		minutes = n
	}
	return source{name: boxFacebookName, interval: time.Duration(minutes) * time.Minute, keyed: true, run: boxFacebook(key, ids)}, nil
}

func boxFacebook(key string, groups []string) func(context.Context, func(post)) error {
	// The scanner travels with every poll, so the box keeps no radar state.
	command := "cat > /tmp/claude-radar-fb.mjs <<'CLAUDE_RADAR_EOF'\n" + boxScanner + "\nCLAUDE_RADAR_EOF\nnode /tmp/claude-radar-fb.mjs " +
		strconv.Itoa(int(slowAlertAge/time.Second)) + " " + strings.Join(groups, " ")
	return func(ctx context.Context, emit func(post)) error {
		c := &boxClient{key: key}
		defer c.close()
		if err := c.open(ctx); err != nil {
			return err
		}
		var box struct {
			State      string `json:"state"`
			RetryAfter int64  `json:"retry_after_s"`
		}
		if err := c.tool(ctx, "box_status", nil, 30*time.Second, &box); err != nil {
			return err
		}
		if box.State != "running" {
			// Hibernate only a box this poll woke: a running one may be in use.
			// A box still queued for a machine leaves the queue too.
			defer func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
				defer cancel()
				if err := c.tool(ctx, "box_hibernate", nil, 30*time.Second, nil); err != nil {
					log.Printf("%s: hibernate gagal: %v", boxFacebookName, err)
				}
			}()
			if err := c.tool(ctx, "box_ensure", map[string]any{"wait": true}, 90*time.Second, &box); err != nil {
				return err
			}
			if box.State != "running" {
				return &httpFailure{status: http.StatusServiceUnavailable, delay: time.Duration(box.RetryAfter) * time.Second, reason: "box_queued"}
			}
		}
		var out string
		if err := c.tool(ctx, "shell", map[string]any{"command": command, "timeout_s": 110}, 120*time.Second, &out); err != nil {
			return err
		}
		return emitBoxScan(out, emit)
	}
}

// The scanner prints gzip+base64 JSON on one line and keeps it short: the
// shell drops the middle of any output over about 30 KB.
func emitBoxScan(out string, emit func(post)) error {
	start := strings.Index(out, "H4sI")
	if start < 0 {
		return errors.New("output pemindai box tidak sesuai")
	}
	data, err := base64.StdEncoding.DecodeString(strings.Fields(out[start:])[0])
	if err != nil {
		return errors.New("output pemindai box tidak sesuai")
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return errors.New("output pemindai box tidak sesuai")
	}
	var scan struct {
		Wall   string `json:"wall"`
		Groups []struct {
			Failed bool `json:"failed"`
			Posts  []struct {
				URL   string   `json:"url"`
				At    int64    `json:"at"`
				Text  string   `json:"text"`
				Links []string `json:"links"`
			} `json:"posts"`
		} `json:"groups"`
	}
	if json.NewDecoder(io.LimitReader(zr, 4<<20)).Decode(&scan) != nil {
		return errors.New("output pemindai box tidak sesuai")
	}
	if scan.Wall != "" {
		// Polling through a login or checkpoint page only worsens the account.
		reason := "facebook_" + scan.Wall
		if !failureCode.MatchString(reason) {
			reason = "facebook_wall"
		}
		return &httpFailure{status: http.StatusUnauthorized, reason: reason}
	}
	failed := 0
	for _, g := range scan.Groups {
		if g.Failed {
			failed++
			continue
		}
		for _, p := range g.Posts {
			emit(post{source: "Facebook", url: p.URL, text: p.Text, at: time.Unix(p.At, 0), links: p.Links})
		}
	}
	if failed == len(scan.Groups) {
		return errors.New("semua grup Facebook gagal dibaca")
	}
	if failed > 0 {
		log.Printf("%s: %d dari %d grup gagal dibaca", boxFacebookName, failed, len(scan.Groups))
	}
	return nil
}

// boxClient speaks MCP over Streamable HTTP. A reply may come as plain JSON
// or as an SSE stream; each session also owns one shell on the box.
type boxClient struct {
	key, session, version string
	id                    int
}

func (c *boxClient) open(ctx context.Context) error {
	raw, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": "claude-radar", "version": "2"},
	}, 30*time.Second)
	if err != nil {
		return err
	}
	var init struct {
		Version string `json:"protocolVersion"`
	}
	if json.Unmarshal(raw, &init) != nil || init.Version == "" {
		return errors.New("respons box tidak sesuai")
	}
	c.version = init.Version
	_, err = c.call(ctx, "notifications/initialized", nil, 30*time.Second)
	return err
}

// tool decodes a JSON reply into dst, or stores plain text in a *string.
func (c *boxClient) tool(ctx context.Context, name string, args map[string]any, timeout time.Duration, dst any) error {
	if args == nil {
		args = map[string]any{}
	}
	raw, err := c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, timeout)
	if err != nil {
		return err
	}
	var result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &result) != nil {
		return errors.New("respons box tidak sesuai")
	}
	var text strings.Builder
	for _, part := range result.Content {
		if part.Type == "text" {
			text.WriteString(part.Text)
		}
	}
	// Tool errors are free text; report only known conditions and exit codes.
	if result.IsError {
		if strings.Contains(text.String(), "wallet is empty") {
			return &httpFailure{status: http.StatusPaymentRequired, reason: "box_credits"}
		}
		if m := boxExit.FindStringSubmatch(text.String()); m != nil {
			return fmt.Errorf("box %s keluar dengan status %s", name, m[1])
		}
		return fmt.Errorf("box %s gagal", name)
	}
	switch dst := dst.(type) {
	case nil:
	case *string:
		*dst = text.String()
	default:
		if json.Unmarshal([]byte(text.String()), dst) != nil {
			return errors.New("respons box tidak sesuai")
		}
	}
	return nil
}

func (c *boxClient) call(ctx context.Context, method string, params any, timeout time.Duration) (json.RawMessage, error) {
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	notify := strings.HasPrefix(method, "notifications/")
	if !notify {
		c.id++
		msg["id"] = c.id
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return nil, errors.New("permintaan JSON tidak valid")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, boxEndpoint, bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("alamat API tidak valid")
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if c.session != "" {
		req.Header.Set("Mcp-Session-Id", c.session)
	}
	if c.version != "" {
		req.Header.Set("Mcp-Protocol-Version", c.version)
	}
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("koneksi box gagal")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, responseError(res)
	}
	if id := res.Header.Get("Mcp-Session-Id"); id != "" {
		c.session = id
	}
	if notify {
		return nil, nil
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("koneksi box gagal")
	}
	return rpcReply(body, strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream"), c.id)
}

// rpcReply picks the reply to id; an SSE stream may carry other messages first.
func rpcReply(body []byte, sse bool, id int) (json.RawMessage, error) {
	events := [][]byte{body}
	if sse {
		events = nil
		var data []byte
		for line := range bytes.Lines(body) {
			line = bytes.TrimRight(line, "\r\n")
			if len(line) == 0 {
				if data != nil {
					events = append(events, data)
				}
				data = nil
			} else if rest, ok := bytes.CutPrefix(line, []byte("data:")); ok {
				if data != nil {
					data = append(data, '\n')
				}
				data = append(data, bytes.TrimPrefix(rest, []byte(" "))...)
			}
		}
		if data != nil {
			events = append(events, data)
		}
	}
	for _, event := range events {
		var reply struct {
			ID     *int            `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(event, &reply) != nil || reply.ID == nil || *reply.ID != id {
			continue
		}
		if reply.Error != nil {
			return nil, fmt.Errorf("box menolak permintaan (kode %d)", reply.Error.Code)
		}
		return reply.Result, nil
	}
	return nil, errors.New("respons box tidak sesuai")
}

// Each session holds a shell on the box; end it rather than let it expire.
func (c *boxClient) close() {
	if c.session == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, boxEndpoint, nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Mcp-Session-Id", c.session)
	if c.version != "" {
		req.Header.Set("Mcp-Protocol-Version", c.version)
	}
	if res, err := client.Do(req); err == nil {
		res.Body.Close()
	}
}
