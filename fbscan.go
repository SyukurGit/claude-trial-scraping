package main

import (
	"bufio"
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
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	facebookName = "Facebook (grup)"
	threadAge    = 2 * time.Hour // How long a post about passes keeps its comments watched.
	maxThreads   = 1             // Posts reopened per scan: each is one more page for the account.
)

var (
	// A group ID, an age limit, or one post as GROUP/POST.
	scanTarget = regexp.MustCompile(`^[0-9]+$|^[A-Za-z0-9._-]+/[0-9]+$`)
	groupPost  = regexp.MustCompile(`^https://www\.facebook\.com/groups/([A-Za-z0-9._-]+)/(?:posts|permalink)/([0-9]+)/$`)
	// Posts that ask for or offer a pass, in the languages of the watched groups.
	passTalk = regexp.MustCompile(`(?i)\bpass(?:es)?\b|guest ?pass|referral|\binvit(?:e|ation|aci)|free (?:week|trial)|\b7[- ]days?\b` +
		`|\bpases?\b|semana gratis|prueba gratis|7 d[ií]as|c[oó]digo (?:de|para) (?:invit|refer|claude)` +
		`|7 ngày|1 tuần|(?:dùng|xài) thử|giới thiệu|mã (?:mời|claude|pass|free)|(?:link|lời) mời` +
		`|7 ?วัน|1 ?สัปดาห์|ทดลองใช้|ใช้ฟรี|เชิญ|(?:ขอ|แจก|แบ่ง)(?:โค้ด|โค๊ด|ลิงก์|ลิ้งค์|ลิงค์)`)
)

// fbScanner reads group feeds in a signed-in Chrome through its DevTools port.
//
//go:embed fbscan.mjs
var fbScanner string

// facebookSource scans with Chrome on this server when socket is set, or else
// on a paid box. Never both: one account in two places invites a checkpoint.
func facebookSource(socket, key, groups string) (source, error) {
	targets := []string{strconv.Itoa(int(facebookAlertAge / time.Second))}
	for raw := range strings.SplitSeq(groups, ",") {
		id := strings.TrimSpace(raw)
		if socket == "" && key == "" || !socialDigits.MatchString(id) {
			return source{}, errors.New("Facebook membutuhkan RADAR_FB_GROUPS berisi ID grup numerik dipisah koma, serta RADAR_FB_SOCKET atau RADAR_BOX_KEY")
		}
		if !slices.Contains(targets[1:], id) {
			targets = append(targets, id)
		}
	}
	// The gap runs from the end of one scan to the start of the next. Scanning
	// takes up to a minute, and no post may outlive facebookAlertAge between scans.
	scan, gap := localScan(socket), 3*time.Minute+45*time.Second
	if socket == "" {
		scan, gap = boxScan(key), 15*time.Minute
	}
	if raw := env("RADAR_FB_MINUTES"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 3 || n > 25 {
			return source{}, errors.New("RADAR_FB_MINUTES harus bilangan bulat 3-25")
		}
		gap = time.Duration(n) * time.Minute
	}
	var threads passThreads
	run := func(ctx context.Context, emit func(post)) error {
		out, err := scan(ctx, strings.Join(slices.Concat(targets, threads.open(time.Now())), " "))
		if err != nil {
			return err
		}
		return emitScan(out, func(p post) {
			threads.add(p)
			emit(p)
		})
	}
	return source{name: facebookName, interval: gap, keyed: true, run: run}, nil
}

// passThreads are recent posts that talk about a pass but carry no link.
// Someone asks, and minutes later another member answers in the comments.
type passThreads []passThread

type passThread struct {
	id string // GROUP/POST
	at time.Time
}

func (t *passThreads) add(p post) {
	m := groupPost.FindStringSubmatch(p.url)
	if m == nil || len(p.links) > 0 || !passTalk.MatchString(p.text) {
		return
	}
	id := m[1] + "/" + m[2]
	if !slices.ContainsFunc(*t, func(open passThread) bool { return open.id == id }) {
		*t = append(*t, passThread{id, p.at})
	}
}

// open lists the newest threads. Most answers come early, so older ones wait
// while more than maxThreads are open.
func (t *passThreads) open(now time.Time) []string {
	*t = slices.DeleteFunc(*t, func(open passThread) bool { return now.Sub(open.at) >= threadAge })
	slices.SortFunc(*t, func(a, b passThread) int { return b.at.Compare(a.at) })
	var ids []string
	for _, open := range (*t)[:min(len(*t), maxThreads)] {
		ids = append(ids, open.id)
	}
	return ids
}

// localScan asks systemd's socket for one scan. The connection starts
// scanFacebook in a unit of its own, so Chrome can neither take the radar's
// memory nor read its secrets.
func localScan(socket string) func(context.Context, string) (string, error) {
	return func(ctx context.Context, targets string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 150*time.Second)
		defer cancel()
		conn, err := new(net.Dialer).DialContext(ctx, "unix", socket)
		if err != nil {
			return "", err
		}
		defer context.AfterFunc(ctx, func() { conn.Close() })()
		defer conn.Close()
		if _, err := io.WriteString(conn, targets+"\n"); err != nil {
			return "", err
		}
		out, err := io.ReadAll(io.LimitReader(conn, 4<<20))
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return string(out), err
	}
}

// scanFacebook serves one --fbscan connection: it reads the scanner's arguments,
// starts Chrome with the saved profile, and lets the scanner write to out.
func scanFacebook(ctx context.Context, in io.Reader, out io.Writer) error {
	line, err := bufio.NewReader(io.LimitReader(in, 4<<10)).ReadString('\n')
	args := strings.Fields(line)
	if err != nil || len(args) < 2 || slices.ContainsFunc(args, func(arg string) bool { return !scanTarget.MatchString(arg) }) {
		return errors.New("permintaan pemindaian Facebook tidak valid")
	}
	ctx, stop := context.WithCancel(ctx)
	// Without images and background work, five groups peak near 660 MB.
	chrome := exec.CommandContext(ctx, "google-chrome-stable", "--user-data-dir="+filepath.Join(env("STATE_DIRECTORY"), "chrome"),
		"--remote-debugging-port=9222", "--no-first-run", "--no-default-browser-check", "--disable-extensions",
		"--disable-gpu", "--mute-audio", "--renderer-process-limit=1", "--disable-background-networking",
		"--disable-component-update", "--disable-sync", "--blink-settings=imagesEnabled=false",
		"--autoplay-policy=user-gesture-required", "about:blank")
	// Chrome saves renewed session cookies on SIGTERM; a kill would lose them.
	chrome.Cancel = func() error { return chrome.Process.Signal(syscall.SIGTERM) }
	chrome.WaitDelay = 10 * time.Second
	if err := chrome.Start(); err != nil {
		stop()
		return err
	}
	defer chrome.Wait()
	defer stop()
	for deadline := time.Now().Add(30 * time.Second); ; {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:9222", time.Second)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) || !wait(ctx, 250*time.Millisecond) {
			return fmt.Errorf("Chrome tidak siap: %w", err)
		}
	}
	node := exec.CommandContext(ctx, "node", append([]string{"--input-type=module", "-"}, args...)...)
	node.Stdin, node.Stdout, node.Stderr = strings.NewReader(fbScanner), out, os.Stderr
	return node.Run()
}

// emitScan reads the scanner's gzip+base64 JSON line, which a box shell wraps
// in other output.
func emitScan(out string, emit func(post)) error {
	invalid := errors.New("output pemindai Facebook tidak sesuai")
	start := strings.Index(out, "H4sI")
	if start < 0 {
		return invalid
	}
	data, err := base64.StdEncoding.DecodeString(strings.Fields(out[start:])[0])
	if err != nil {
		return invalid
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return invalid
	}
	type entry struct {
		URL   string   `json:"url"`
		At    int64    `json:"at"`
		Text  string   `json:"text"`
		Links []string `json:"links"`
	}
	var scan struct {
		Wall   string `json:"wall"`
		Groups []struct {
			Failed bool    `json:"failed"`
			Posts  []entry `json:"posts"`
		} `json:"groups"`
		Comments []entry `json:"comments"`
	}
	if json.NewDecoder(io.LimitReader(zr, 4<<20)).Decode(&scan) != nil {
		return invalid
	}
	emitAll := func(entries []entry) {
		for _, e := range entries {
			emit(post{source: "Facebook", url: e.URL, text: e.Text, at: time.Unix(e.At, 0), links: e.Links})
		}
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
		}
		emitAll(g.Posts)
	}
	emitAll(scan.Comments)
	if failed == len(scan.Groups) {
		return errors.New("semua grup Facebook gagal dibaca")
	}
	if failed > 0 {
		log.Printf("%s: %d dari %d grup gagal dibaca", facebookName, failed, len(scan.Groups))
	}
	return nil
}
