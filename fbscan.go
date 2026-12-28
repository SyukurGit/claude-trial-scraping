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
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const facebookName = "Facebook (grup)"

// fbScanner reads group feeds in a signed-in Chrome through its DevTools port.
//
//go:embed fbscan.mjs
var fbScanner string

// facebookSource scans with Chrome on this server when socket is set, or else
// on a paid box. Never both: one account in two places invites a checkpoint.
func facebookSource(socket, key, groups string) (source, error) {
	var ids []string
	for raw := range strings.SplitSeq(groups, ",") {
		id := strings.TrimSpace(raw)
		if socket == "" && key == "" || !socialDigits.MatchString(id) {
			return source{}, errors.New("Facebook membutuhkan RADAR_FB_GROUPS berisi ID grup numerik dipisah koma, serta RADAR_FB_SOCKET atau RADAR_BOX_KEY")
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	// The gap runs from the end of one scan to the start of the next. With up
	// to a minute of scanning, 4 minutes keeps every post within slowAlertAge.
	run, minutes := localFacebook(socket, ids), 4
	if socket == "" {
		run, minutes = boxFacebook(key, ids), 15
	}
	if raw := env("RADAR_FB_MINUTES"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 3 || n > 25 {
			return source{}, errors.New("RADAR_FB_MINUTES harus bilangan bulat 3-25")
		}
		minutes = n
	}
	return source{name: facebookName, interval: time.Duration(minutes) * time.Minute, keyed: true, run: run}, nil
}

// scanArgs are the scanner's arguments: the age limit in seconds, then groups.
func scanArgs(groups []string) string {
	return strconv.Itoa(int(slowAlertAge/time.Second)) + " " + strings.Join(groups, " ")
}

// localFacebook asks systemd's socket for one scan. The connection starts
// scanFacebook in a unit of its own, so Chrome can neither take the radar's
// memory nor read its secrets.
func localFacebook(socket string, groups []string) func(context.Context, func(post)) error {
	return func(ctx context.Context, emit func(post)) error {
		ctx, cancel := context.WithTimeout(ctx, 150*time.Second)
		defer cancel()
		conn, err := new(net.Dialer).DialContext(ctx, "unix", socket)
		if err != nil {
			return err
		}
		defer context.AfterFunc(ctx, func() { conn.Close() })()
		defer conn.Close()
		if _, err := io.WriteString(conn, scanArgs(groups)+"\n"); err != nil {
			return err
		}
		out, err := io.ReadAll(io.LimitReader(conn, 4<<20))
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		return emitScan(string(out), emit)
	}
}

// scanFacebook serves one --fbscan connection: it reads scanArgs, starts
// Chrome with the saved profile, and lets the scanner write its result to out.
func scanFacebook(ctx context.Context, in io.Reader, out io.Writer) error {
	line, err := bufio.NewReader(io.LimitReader(in, 4<<10)).ReadString('\n')
	args := strings.Fields(line)
	if err != nil || len(args) < 2 || slices.ContainsFunc(args, func(arg string) bool { return !socialDigits.MatchString(arg) }) {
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
		return invalid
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
		log.Printf("%s: %d dari %d grup gagal dibaca", facebookName, failed, len(scan.Groups))
	}
	return nil
}
