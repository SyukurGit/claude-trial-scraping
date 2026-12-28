package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/klauspost/compress/zstd"
)

const frameLimit = 1 << 20

var errBudget = errors.New("kuota payload Jetstream tercapai; hanya pencarian sampai 00:00 UTC")

// Only the stream goroutine owns this state. Count compressed frame bytes,
// not decoded JSON, HTTP polling, or the provider's network overhead.
type streamUsage struct {
	Day   int64 `json:"day"`
	Bytes int64 `json:"bytes"`
}

func (u *streamUsage) count(now time.Time, n, limit int64) bool {
	if day := now.Unix() / 86400; day != u.Day {
		*u = streamUsage{Day: day}
	}
	u.Bytes += n
	return u.Bytes >= limit
}

type jetstream struct {
	check  bool
	west   bool
	cursor int64
	limit  int64
	file   string
	usage  streamUsage
	used   atomic.Int64 // usage.Bytes for readers outside the stream goroutine.
}

func liveSource(check bool) (source, error) {
	mib := int64(2048)
	if raw := env("RADAR_JETSTREAM_MIB_DAY"); raw != "" {
		var err error
		mib, err = strconv.ParseInt(raw, 10, 32)
		if err != nil || mib < 0 {
			return source{}, errors.New("RADAR_JETSTREAM_MIB_DAY harus bilangan bulat >= 0")
		}
	}
	if mib == 0 {
		return source{}, nil
	}
	j := &jetstream{check: check, limit: mib << 20}
	if !check {
		dir, err := stateDir()
		if err != nil {
			return source{}, err
		}
		// Bots sharing a state directory must not share one daily budget.
		name := "jetstream.json"
		if token := env("RADAR_TG_TOKEN"); telegramToken.MatchString(token) {
			id, _, _ := strings.Cut(token, ":")
			name = id + ".jetstream.json"
		}
		j.file = filepath.Join(dir, name)
		data, err := os.ReadFile(j.file)
		if err == nil {
			if json.Unmarshal(data, &j.usage) != nil || j.usage.Bytes < 0 {
				// A torn file must not stop the radar for good; recount from zero.
				log.Print("State kuota Jetstream tidak valid; dihitung ulang dari nol.")
				j.usage = streamUsage{}
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return source{}, err
		}
	}
	return source{name: "Bluesky (live Zstd)", run: j.run, quota: func() (int64, int64) { return j.used.Load(), j.limit }}, nil
}

func streamDecoder(ctx context.Context, host string) (*zstd.Decoder, uint32, error) {
	var dict bytes.Buffer
	err := fetch(ctx, http.MethodGet, "https://"+host+"/xrpc/network.bsky.jetstream.getZstdDictionary", nil, nil, func(r io.Reader) error {
		_, err := dict.ReadFrom(r)
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	if dict.Len() < 8 {
		return nil, 0, errors.New("kamus Jetstream kosong")
	}
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderDicts(dict.Bytes()), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(frameLimit))
	if err != nil {
		return nil, 0, errors.New("kamus Jetstream tidak valid")
	}
	// RFC 8878: four-byte magic followed by the little-endian dictionary ID.
	return decoder, binary.LittleEndian.Uint32(dict.Bytes()[4:8]), nil
}

func (j *jetstream) run(ctx context.Context, emit func(post)) (err error) {
	exhausted := j.usage.count(time.Now(), 0, j.limit)
	j.used.Store(j.usage.Bytes)
	if exhausted {
		return errBudget
	}
	host := "jetstream.us-east.bsky.network"
	if j.west {
		host = "jetstream.us-west.bsky.network"
	}
	j.west = !j.west
	decoder, id, err := streamDecoder(ctx, host)
	if err != nil {
		return err
	}
	defer decoder.Close()
	endpoint := fmt.Sprintf("wss://%s/xrpc/network.bsky.jetstream.subscribeEvents?collections=app.bsky.feed.post&kinds=commit&zstdDictionary=%d&maxMessageSizeBytes=%d", host, id, frameLimit)
	// Replaying posts too old to alert would only burn the daily budget.
	if j.cursor < time.Now().Add(-alertAge).UnixMicro() {
		j.cursor = 0
	}
	if j.cursor > 0 {
		endpoint += "&cursor=" + strconv.FormatInt(j.cursor, 10)
	}
	dial, cancel := context.WithTimeout(ctx, 10*time.Second)
	ws, res, err := websocket.Dial(dial, endpoint, &websocket.DialOptions{HTTPClient: client, Subprotocols: []string{"xrpc.v1.json"}})
	cancel()
	if err != nil {
		if res != nil && res.StatusCode != http.StatusSwitchingProtocols {
			return responseError(res)
		}
		return errors.New("koneksi WebSocket Jetstream gagal")
	}
	defer ws.CloseNow()
	ws.SetReadLimit(frameLimit)
	if !j.check {
		defer func() {
			if saveErr := saveJSON(j.file, j.usage); saveErr != nil {
				err = saveErr
			}
		}()
	}
	lastSave := time.Now()
	var frame bytes.Buffer
	var decoded []byte
	posts := 0
	for {
		readCtx, stop := context.WithTimeout(ctx, 30*time.Second)
		kind, reader, readErr := ws.Reader(readCtx)
		frame.Reset()
		if readErr == nil {
			_, readErr = frame.ReadFrom(reader)
		}
		stop()
		if readErr != nil {
			return errors.New("Jetstream terputus atau timeout")
		}
		now := time.Now()
		exhausted := j.usage.count(now, int64(frame.Len()), j.limit)
		j.used.Store(j.usage.Bytes)
		if exhausted {
			j.cursor = 0 // Never replay the intentionally skipped window.
			return errBudget
		}
		if !j.check && now.Sub(lastSave) >= 5*time.Minute {
			if err := saveJSON(j.file, j.usage); err != nil {
				return err
			}
			if now.Hour() != lastSave.Hour() { // Hourly is enough for a daily budget.
				log.Printf("Jetstream: %.1f / %d MiB payload hari ini (UTC)", float64(j.usage.Bytes)/(1<<20), j.limit>>20)
			}
			lastSave = now
		}
		if kind != websocket.MessageBinary {
			return errors.New("Jetstream tidak menggunakan kompresi Zstd")
		}
		decoded, err = decoder.DecodeAll(frame.Bytes(), decoded[:0])
		if err != nil {
			return errors.New("dekompresi Jetstream gagal")
		}
		p, err := j.decode(decoded)
		if err != nil {
			return err
		}
		if p.url != "" {
			emit(p)
			posts++
			if j.check && posts == 20 {
				log.Printf("Jetstream: %d byte payload Zstd", j.usage.Bytes)
				return nil
			}
		}
	}
}

func (j *jetstream) decode(data []byte) (post, error) {
	var frame struct {
		Kind    string `json:"$type"`
		Payload struct {
			DID, RKey, Collection, Time, WitnessedAt string
			Record                                   *bskyRecord
		}
	}
	if err := json.Unmarshal(data, &frame); err != nil {
		// A malformed user record must not poison every reconnect replay.
		var invalidField *json.UnmarshalTypeError
		if errors.As(err, &invalidField) {
			return post{}, nil
		}
		return post{}, errors.New("frame Jetstream bukan JSON")
	}
	if frame.Kind == "error" {
		return post{}, errors.New("respons Jetstream tidak sesuai")
	}
	e := &frame.Payload
	if e.Collection != "app.bsky.feed.post" {
		return post{}, nil // Includes cursor advisories.
	}
	at := parseTime(e.Time)
	witnessed := parseTime(e.WitnessedAt)
	if witnessed.IsZero() {
		witnessed = at
	}
	if !witnessed.IsZero() {
		// Sequence numbers are instance-local; rewind across regions by time.
		j.cursor = witnessed.Add(-2 * time.Second).UnixMicro()
	}
	if e.Record == nil {
		return post{}, nil // Delete
	}
	return blueskyPost(e.DID, e.RKey, at, e.Record), nil
}
