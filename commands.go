package main

import (
	"context"
	"fmt"
	"html"
	"log"
	"slices"
	"strings"
	"time"
)

// The menu answers only the paired private chat. Other senders get no reply,
// so strangers learn nothing about the radar from the bot.

var feedbackButtons = []button{{Text: "Berhasil", Data: "vote:ok"}, {Text: "Habis", Data: "vote:habis"}}

var menuKeyboard = &markup{Rows: [][]button{
	{{Text: "🎟 Pass terbaru", Data: "pass"}, {Text: "📡 Jalur", Data: "jalur"}},
	{{Text: "📈 Performa", Data: "performa"}, {Text: "🔄 Perbarui", Data: "menu"}},
}}

var botCommands = []struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}{
	{"menu", "Ringkasan radar"},
	{"pass", "10 pass terbaru dan asalnya"},
	{"jalur", "Status semua jalur"},
	{"performa", "Hasil 7 hari terakhir"},
}

// commands long-polls the bot for menu requests until ctx ends. Telegram allows
// one getUpdates reader per bot, so a concurrent --pair gets HTTP 409.
func (t *telegram) commands(ctx context.Context, feeds []source) {
	menu := struct {
		Commands any `json:"commands"`
		Scope    struct {
			Type string `json:"type"`
			Chat int64  `json:"chat_id"`
		} `json:"scope"`
	}{Commands: botCommands}
	menu.Scope.Type, menu.Scope.Chat = "chat", t.chat
	var done bool
	if err := t.call(ctx, "setMyCommands", menu, &done); err != nil && ctx.Err() == nil {
		log.Printf("Telegram menu: %v", err)
	}
	params := struct {
		Offset  int64    `json:"offset,omitempty"`
		Timeout int      `json:"timeout"`
		Allowed []string `json:"allowed_updates"`
	}{Timeout: 18, Allowed: []string{"message", "callback_query"}}
	backoff := time.Second
	for {
		started := time.Now()
		var updates []telegramUpdate
		err := t.call(ctx, "getUpdates", params, &updates)
		if ctx.Err() != nil {
			return
		}
		var delay time.Duration
		if err != nil {
			log.Printf("Telegram getUpdates: %v", err)
			delay, backoff = max(backoff, retryDelay(err)), min(2*backoff, time.Minute)
		} else {
			backoff = time.Second
			for i := range updates {
				params.Offset = updates[i].ID + 1
				t.handle(ctx, &updates[i], feeds)
			}
			// A long poll normally blocks; never spin if one returns at once.
			if len(updates) == 0 && time.Since(started) < time.Second {
				delay = time.Second
			}
		}
		if delay > 0 && !wait(ctx, delay) {
			return
		}
	}
}

// handle answers one update from the paired chat and ignores everyone else,
// including requests left over from more than 10 minutes ago.
func (t *telegram) handle(ctx context.Context, u *telegramUpdate, feeds []source) {
	var choice string
	if cb := u.Callback; cb != nil {
		if cb.From.ID != t.chat || cb.Message == nil || cb.Message.Chat.Type != "private" || cb.Message.Chat.ID != t.chat || cb.Message.ID <= 0 {
			return
		}
		answer := map[string]string{"callback_query_id": cb.ID}
		vote, voting := strings.CutPrefix(cb.Data, "vote:")
		var saved bool
		if voting {
			answer["text"], saved = t.perf.feedback(cb.Message.ID, vote)
		}
		var done bool
		t.call(ctx, "answerCallbackQuery", answer, &done)
		if saved {
			t.markVote(ctx, cb.Message.ID, cb.Message.Reply, cb.Data)
		}
		if voting {
			return // Never replace a pass or its buttons with a menu.
		}
		choice = cb.Data
	} else {
		m := &u.Message
		if m.Chat.Type != "private" || m.Chat.ID != t.chat || m.From.ID != t.chat || m.From.IsBot || time.Since(time.Unix(m.Date, 0)) > 10*time.Minute {
			return
		}
		word, _, _ := strings.Cut(strings.TrimSpace(m.Text), " ")
		word, _, _ = strings.Cut(word, "@")
		choice = strings.ToLower(strings.TrimPrefix(word, "/"))
	}
	var text string
	keyboard := &markup{Rows: [][]button{{{Text: "🔄 Perbarui", Data: choice}, {Text: "‹ Menu", Data: "menu"}}}}
	switch choice {
	case "pass":
		text = t.passText()
	case "jalur":
		text = t.routesText(feeds)
	case "performa":
		text = t.perf.report()
	default: // Also the buttons of menus sent by older versions.
		text, keyboard = t.menuText(), menuKeyboard
	}
	msg := message{ChatID: t.chat, Text: clip(text), Mode: "HTML", Reply: keyboard, Preview: &preview{Disabled: true}}
	var err error
	if cb := u.Callback; cb != nil {
		if plain, _ := htmlContent(msg.Text); cb.Message.Text == plain {
			return // Telegram rejects an unchanged edit.
		}
		edit := struct {
			message
			ID int64 `json:"message_id"`
		}{msg, cb.Message.ID}
		var edited struct{}
		err = t.call(ctx, "editMessageText", edit, &edited)
	} else {
		_, err = t.send(ctx, msg)
	}
	if err != nil && ctx.Err() == nil {
		log.Printf("Telegram balasan menu: %v", err)
	}
}

// markVote ticks the chosen button, so a rated alert keeps showing its rating.
func (t *telegram) markVote(ctx context.Context, messageID int64, reply markup, choice string) {
	if len(reply.Rows) == 0 {
		return // Telegram leaves the buttons out of very old messages.
	}
	votes := slices.Clone(feedbackButtons)
	for i := range votes {
		if votes[i].Data == choice {
			votes[i].Text = "✓ " + votes[i].Text
		}
	}
	reply.Rows[len(reply.Rows)-1] = votes
	edit := struct {
		ChatID int64  `json:"chat_id"`
		ID     int64  `json:"message_id"`
		Reply  markup `json:"reply_markup"`
	}{t.chat, messageID, reply}
	var edited struct{}
	if err := t.call(ctx, "editMessageReplyMarkup", edit, &edited); err != nil && ctx.Err() == nil {
		log.Printf("Telegram tanda penilaian: %v", err)
	}
}

// clip keeps a page within Telegram's 4096-character limit. It cuts between
// lines: pages close every tag on the line that opens it.
func clip(text string) string {
	r := []rune(text)
	if len(r) <= 4000 {
		return text
	}
	cut := string(r[:4000])
	return cut[:max(0, strings.LastIndexByte(cut, '\n'))] + "\n…"
}

// heading carries the time, so a refresh visibly changes the page.
func heading(icon, title string) string {
	return fmt.Sprintf("%s <b>%s</b> · %s WIB", icon, title, time.Now().In(wib).Format("15:04"))
}

func (t *telegram) menuText() string {
	v := t.board.view()
	var active int
	var issues strings.Builder
	for i, s := range v.sources {
		switch {
		case s.State == "ok":
			active++
			if s.quiet {
				fmt.Fprintf(&issues, "\n🟡 %s: tidak ada pos baru 24 jam", html.EscapeString(routeLabel(v.names[i])))
			}
		case s.State != "menyambung" && !s.check.full():
			fmt.Fprintf(&issues, "\n%s %s: %s", stateIcon(s.State), html.EscapeString(routeLabel(v.names[i])), trouble(s))
		}
	}
	if v.retrying > 0 {
		fmt.Fprintf(&issues, "\n🔴 %d pass menunggu Telegram", v.retrying)
	}
	health := "🟢 Normal"
	if t.board.health() == "down" {
		health = "🔴 Terganggu"
	} else if issues.Len() > 0 {
		health = "🟡 Perlu dicek"
	}
	now := time.Now().In(wib)
	year, month, day := now.Date()
	today, _ := t.perf.tally(time.Date(year, month, day, 0, 0, 0, 0, wib))
	week, votes := t.perf.tally(time.Time{})
	var b strings.Builder
	b.WriteString(heading("🛰", "Claude Radar"))
	fmt.Fprintf(&b, "\n%s · %d/%d jalur aktif", health, active, len(v.sources))
	fmt.Fprintf(&b, "\n\n<b>Hari ini</b>  %d alert", today)
	fmt.Fprintf(&b, "\n<b>7 hari</b>  %d alert · %d berhasil · %d habis", week, votes[0], votes[1])
	if rows := t.passes.list(); len(rows) > 0 {
		b.WriteString("\n\n<b>Terakhir</b>\n" + passCard(rows[0].item(), now))
	}
	if issues.Len() > 0 {
		b.WriteString("\n\n<b>Perlu dicek</b>" + issues.String())
	}
	return b.String()
}

func (t *telegram) routesText(feeds []source) string {
	v := t.board.view()
	var active int
	var groups [3]string // With a sound, without one, and routes that never alert.
	for i, f := range feeds {
		s := v.sources[i]
		platform, _, _ := strings.Cut(f.name, " ")
		group := 0
		switch {
		case strings.HasSuffix(f.name, alertSuffix):
			group = 2
		case contested(platform):
			group = 1
		}
		detail := trouble(s)
		if s.State == "ok" {
			active++
			detail = "real-time"
			if every := t.board.interval(f); every > 0 {
				detail = "tiap " + span(every)
			}
			if f.quota != nil {
				used, limit := f.quota()
				detail += fmt.Sprintf(" · kuota %d%%", 100*used/max(limit, 1))
			}
		}
		groups[group] += fmt.Sprintf("\n%s <b>%s</b>  %s", stateIcon(s.State), html.EscapeString(routeLabel(f.name)), detail)
	}
	var b strings.Builder
	b.WriteString(heading("📡", "Jalur"))
	fmt.Fprintf(&b, "\n%d/%d aktif", active, len(feeds))
	for i, title := range [...]string{"🔔 Berbunyi", "🔕 Tanpa suara", "🧭 Pencari grup baru"} {
		if groups[i] != "" {
			b.WriteString("\n\n" + title + groups[i])
		}
	}
	fmt.Fprintf(&b, "\n\n<i>Umur pos maksimal %s. Facebook dan Reddit %s, note %s.</i>", span(alertAge), span(slowAlertAge), span(noteAlertAge))
	return b.String()
}

// trouble says why a route is not running, in a few words.
func trouble(s sourceStatus) string {
	switch s.State {
	case "menyambung":
		return "menyambung"
	case "jeda kuota":
		return "kuota habis, lanjut 07.00 WIB"
	}
	reason := "tidak merespons"
	switch {
	case s.check.full():
		reason = "kapasitas gratis penuh"
	case s.check.timeout:
		reason = "waktu habis"
	case s.check.code == 429:
		reason = "dibatasi sementara"
	case s.check.code != 0:
		reason = strings.TrimSpace(fmt.Sprintf("HTTP %d %s", s.check.code, s.check.reason))
	}
	if s.check.usage {
		reason = "cek kuota gagal, " + reason
	}
	if s.State == "berhenti" {
		return reason + ", perlu restart"
	}
	if left := time.Until(s.check.retryAt); left > 0 {
		reason += ", coba lagi " + span(left)
	}
	return reason
}

func stateIcon(state string) string {
	switch state {
	case "ok":
		return "🟢"
	case "berhenti":
		return "🔴"
	case "menyambung":
		return "⚪"
	}
	return "🟡"
}

// span renders a duration in at most two short Indonesian units.
func span(d time.Duration) string {
	s := int64(max(d, 0).Round(time.Second) / time.Second)
	two := func(n int64, unit string, rest int64, small string) string {
		if rest == 0 {
			return fmt.Sprintf("%d %s", n, unit)
		}
		return fmt.Sprintf("%d %s %d %s", n, unit, rest, small)
	}
	switch {
	case s < 60:
		return fmt.Sprintf("%d dtk", s)
	case s < 3600:
		return two(s/60, "mnt", s%60, "dtk")
	case s < 86400:
		return two(s/3600, "jam", s%3600/60, "mnt")
	}
	return two(s/86400, "hari", s%86400/3600, "jam")
}
