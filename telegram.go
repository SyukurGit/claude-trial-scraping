package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"
)

type telegram struct {
	endpoint, path string
	bot            string // @username once getMe confirms the token; enables the menu.
	chat           int64
	seen           map[string]int64
	pending        []*queuedAlert
	reserved       map[string]int64
	blockedUntil   time.Time
	nextTest       time.Time // Only the serialized command handler schedules tests.
	logOnly        bool
	board          *statusBoard // Set by watch; nil in check and pair mode.
	perf           *performance
	review         oddReview
}

type telegramChat struct {
	ID   int64
	Type string
}

type telegramUpdate struct {
	ID      int64 `json:"update_id"`
	Message struct {
		Date int64
		Chat telegramChat
		From struct {
			ID    int64
			IsBot bool `json:"is_bot"`
		}
		Text string
	}
	Callback *struct {
		ID      string
		From    struct{ ID int64 }
		Data    string
		Message *struct {
			ID    int64 `json:"message_id"`
			Chat  telegramChat
			Text  string
			Reply markup `json:"reply_markup"`
		}
	} `json:"callback_query"`
}

func (t *telegram) call(ctx context.Context, method string, body, dst any) error {
	response := struct {
		OK     bool
		Result any
	}{Result: dst}
	if err := postJSON(ctx, t.endpoint+method, nil, body, &response); err != nil {
		return err
	}
	if !response.OK || response.Result == nil {
		return fmt.Errorf("Telegram %s ditolak", method)
	}
	return nil
}

func (t *telegram) awaitStart(ctx context.Context, nonce string) (int64, error) {
	poll, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	var params struct {
		Offset  int64 `json:"offset,omitempty"`
		Timeout int   `json:"timeout"`
	}
	params.Timeout = 18
	deadline, _ := poll.Deadline()
	for {
		var updates []telegramUpdate
		err := t.call(poll, "getUpdates", params, &updates)
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		if !time.Now().Before(deadline) {
			return 0, errors.New("Waktu pairing habis. Jalankan ulang dan tekan Start pada tautan baru.")
		}
		if err != nil {
			return 0, err
		}
		for i := range updates {
			params.Offset = updates[i].ID + 1
			m := &updates[i].Message
			if m.Chat.Type == "private" && m.Chat.ID > 0 && m.From.ID == m.Chat.ID && !m.From.IsBot && m.Text == "/start "+nonce {
				return m.Chat.ID, nil
			}
		}
	}
}

func (t *telegram) send(ctx context.Context, msg message) (int64, error) {
	msg.ChatID = t.chat
	var ack struct {
		ID   int64 `json:"message_id"`
		Chat telegramChat
	}
	if err := t.call(ctx, "sendMessage", msg, &ack); err != nil {
		return 0, err
	}
	if ack.Chat.Type != "private" || ack.Chat.ID != t.chat || ack.ID <= 0 {
		return 0, errors.New("Telegram tidak mengonfirmasi pesan pribadi")
	}
	return ack.ID, nil
}

// The original chat and seen pairs stay readable across upgrades.
type telegramState struct {
	Chat         int64          `json:"chat"`
	Seen         [][2]any       `json:"seen"`
	Pending      []*queuedAlert `json:"pending,omitempty"`
	BlockedUntil time.Time      `json:"blocked_until,omitzero"`
}

func (t *telegram) load() error {
	data, err := os.ReadFile(t.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var state telegramState
	if err := json.Unmarshal(data, &state); err != nil {
		return err
	}
	t.chat = state.Chat
	for _, pair := range state.Seen {
		key, validKey := pair[0].(string)
		at, validTime := pair[1].(float64)
		if !validKey || !validTime || at != float64(int64(at)) {
			return errors.New("Format riwayat Telegram tidak sesuai")
		}
		t.seen[key] = int64(at)
	}
	// Older versions also queued offers without a code.
	t.pending = slices.DeleteFunc(state.Pending, func(q *queuedAlert) bool { return q != nil && len(q.Codes) == 0 })
	t.blockedUntil = state.BlockedUntil
	t.reserved = make(map[string]int64)
	for _, q := range t.pending {
		if q == nil || q.At.IsZero() || q.Attempts < 0 || len(q.Keys) != len(q.Codes) {
			return errors.New("format antrean Telegram tidak sesuai")
		}
		for _, key := range q.Keys {
			t.reserved[key] = 1
		}
	}
	return nil
}

func (t *telegram) save() error {
	state := telegramState{Chat: t.chat, Seen: make([][2]any, 0, len(t.seen))}
	state.Pending, state.BlockedUntil = t.pending, t.blockedUntil
	t.board.queueState(t.pending)
	for key, at := range t.seen {
		state.Seen = append(state.Seen, [2]any{key, at})
	}
	return saveJSON(t.path, state)
}

var telegramToken = regexp.MustCompile(`^\d+:[\w-]+$`)
var errPairRequired = errors.New("Belum dipasangkan ke Telegram: jalankan sekali secara interaktif dengan --pair")
var errChatID = errors.New("Butuh ID chat Telegram pribadi")

var manualSearch = []button{
	{Text: "Cari di X", URL: "https://x.com/search?q=" + url.QueryEscape(xQuery) + "&f=live"},
	{Text: "Pass Reddit", URL: "https://www.reddit.com/r/claude/search/?q=title%3A%22Weekly%20Guest%20Pass%22&restrict_sr=1&sort=new"},
	{Text: "Threads", URL: "https://www.threads.com/search/?q=Claude%20guest%20pass&serp_type=default"},
}

func connectTelegram(ctx context.Context, token string, check, pair bool, feeds []source) (*telegram, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		if check {
			fmt.Println("Telegram: token belum diatur, tidak mengirim pesan.")
			return nil, nil
		}
		if !pair && env("RADAR_LOG_ONLY_IF_UNSET") == "1" {
			fmt.Println("Telegram belum diatur: mode pantau saja, tanpa mengirim pesan.")
			return &telegram{logOnly: true, seen: make(map[string]int64)}, nil
		}
		return nil, errors.New("Atur RADAR_TG_TOKEN lewat start.ps1 atau file env layanan di VPS.")
	}
	if !telegramToken.MatchString(token) {
		return nil, errors.New("Format token Telegram tidak sesuai")
	}
	t := &telegram{endpoint: "https://api.telegram.org/bot" + token + "/"}
	var bot struct {
		ID       int64
		Username string
	}
	if err := t.call(ctx, "getMe", struct{}{}, &bot); err != nil {
		return nil, err
	}
	if bot.ID <= 0 || bot.Username == "" {
		return nil, errors.New("Identitas bot Telegram tidak valid")
	}
	if check {
		fmt.Printf("Telegram @%s: token diterima, tanpa mengirim pesan.\n", bot.Username)
		return nil, nil
	}
	dir, err := stateDir()
	if err != nil {
		return nil, err
	}
	t.path = filepath.Join(dir, strconv.FormatInt(bot.ID, 10)+".json")
	t.bot = bot.Username
	t.seen = make(map[string]int64)
	if err := t.load(); err != nil {
		return nil, err
	}
	chat := t.chat
	configured := env("RADAR_TG_CHAT_ID")
	switch {
	case pair || (configured == "" && chat == 0):
		if !pair && !term.IsTerminal(int(os.Stdout.Fd())) {
			return nil, errPairRequired
		}
		var raw [18]byte
		rand.Read(raw[:])
		nonce := base64.RawURLEncoding.EncodeToString(raw[:])
		fmt.Printf("Buka sendiri dan tekan Start dalam 3 menit: https://t.me/%s?start=%s\n", bot.Username, nonce)
		chat, err = t.awaitStart(ctx, nonce)
		if err != nil {
			return nil, err
		}
	case configured != "":
		chat, err = strconv.ParseInt(configured, 10, 64)
	}
	if err != nil || chat <= 0 || chat > maxSafeInteger {
		return nil, errChatID
	}
	if !pair && chat == t.chat {
		// A restart must not resend the menu or bypass a saved Retry-After.
		fmt.Printf("Telegram @%s: token diterima, memakai chat terpasang.\n", bot.Username)
		return t, nil
	}
	if chat != t.chat {
		clear(t.seen)
		clear(t.reserved)
		t.pending = nil
		t.blockedUntil = time.Time{}
		t.chat = chat
	}
	msg := message{Reply: menuKeyboard, Preview: &preview{Disabled: true}}
	if pair {
		msg.Text = "Chat terpasang. Setelah layanan berjalan, ketik /menu."
		msg.Reply = &markup{Rows: [][]button{manualSearch}}
	} else {
		msg.Text = menuText(feeds)
	}
	if _, err := t.send(ctx, msg); err != nil {
		return nil, err
	}
	if err := t.save(); err != nil {
		return nil, err
	}
	fmt.Printf("Telegram @%s: pesan koneksi dikonfirmasi.\n", bot.Username)
	return t, nil
}

func (t *telegram) status(ctx context.Context, text string) bool {
	if t.logOnly {
		fmt.Println(text)
		return true
	}
	if _, err := t.send(ctx, message{Text: text, Silent: true}); err != nil {
		fmt.Fprintln(os.Stderr, "Telegram pemberitahuan:", err)
		return false
	}
	return true
}

func (t *telegram) savePerformance() {
	if err := t.perf.save(); err != nil {
		fmt.Fprintln(os.Stderr, "Statistik 7 hari gagal disimpan.")
	}
}
