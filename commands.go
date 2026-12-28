package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The menu answers only the paired private chat. Other senders get no reply,
// so strangers learn nothing about the radar from the bot.

var feedbackButtons = []button{
	{Text: "Berhasil", Data: "vote:ok"}, {Text: "Habis", Data: "vote:habis"},
	{Text: "Palsu", Data: "vote:palsu"}, {Text: "Promo", Data: "vote:promo"},
}

var menuKeyboard = &markup{Rows: [][]button{
	{{Text: "📊 Status", Data: "status"}, {Text: "📡 Sumber", Data: "sumber"}},
	{{Text: "📈 Performa", Data: "performa"}, {Text: "🏘 Komunitas", Data: "komunitas"}},
	{{Text: "🔎 Kode janggal", Data: "janggal"}, {Text: "🚫 Disaring", Data: "ditolak"}},
	{{Text: "🔔 Tes notifikasi", Data: "tesnotif"}, {Text: "ℹ️ Cara kerja", Data: "cara"}},
	manualSearch,
}}

var backButton = button{Text: "Menu utama", Data: "menu"}

func refreshRow(data string) []button {
	return []button{{Text: "Perbarui", Data: data}, backButton}
}

var botCommands = []struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}{
	{"menu", "Menu utama dan pencarian manual"},
	{"status", "Kesehatan radar, alert terkirim dan jalur terganggu"},
	{"sumber", "Media yang dipantau, jadwal dan batasannya"},
	{"performa", "Kode unik, jeda dan penilaian 7 hari terakhir"},
	{"komunitas", "Grup dan akun yang paling sering memuat link"},
	{"janggal", "Kode berformat tidak lazim, 24 jam terakhir"},
	{"ditolak", "Postingan berkode yang disaring, 20 terakhir"},
	{"tesnotif", "Kirim notifikasi tes 8 detik lagi"},
	{"cara", "Apa yang dikirim dan apa yang dilewati"},
}

const howItWorks = `ℹ️ Cara kerja

Dikirim: postingan yang memuat kode guest pass Claude.
• link claude.ai/referral/KODE di teks, lampiran atau pratinjau
• link yang ditulis terpisah, misalnya claude [.] ai / referral / KODE
• kode berlabel, misalnya “kode referral: …”, di postingan tentang Claude

Dilewati:
• tawaran tanpa link atau kode
• orang yang meminta pass, jual-beli, promo, syarat follow, dan pass yang ditandai habis. Cek hasil saringannya di /ditolak
• postingan berumur 2,5 menit atau lebih. Khusus Facebook dan Reddit batasnya 5 menit
• kode yang sudah dikirim dalam 24 jam terakhir
• kode berformat tidak lazim, yang hanya muncul di /janggal

Paling cepat: ketuk link di teks alert. Tombol Buka pass biasanya meminta konfirmasi dulu.

Radar tidak membuka link dan tidak mengklaim pass, jadi pass di alert bisa saja sudah terpakai. Teks di dalam gambar tidak dibaca.

Syarat resmi: pass hanya untuk orang yang belum pernah langganan atau trial produk Claude, termasuk lewat Team dan Enterprise, satu kali per orang. Trial 7 hari butuh metode pembayaran dan berlanjut menjadi Pro berbayar kalau tidak dibatalkan.

Tekan Berhasil, Habis, Palsu atau Promo di alert supaya /performa tahu jalur mana yang berguna.`

// A guide entry covers every route of one platform. When route is not
// running, the page explains how to enable it.
type mediaGuide struct{ name, about, route, enable string }

// Use stable media names in callbacks: changing the feed order must not
// redirect old buttons to another platform.
var sourceGuide = []mediaGuide{
	{"X", `Yahoo JP: pos berbahasa Jepang yang menautkan claude.ai/referral, biasanya terbaca di bawah 20 detik.
Weir: semua bahasa, maksimal 5 hasil per cek, tiap menit selama kredit gratis cukup. Di jam ramai kapasitas gratisnya sering penuh, jadi banyak pos di luar Jepang yang terlewat.
Akun dengan lebih dari 3 pos referral dalam 24 jam disaring.`, weirName, "RADAR_WEIR_KEY (izin read:x)"},
	{"Reddit", "Redlisten: semua pos dan komentar publik yang memuat claude.ai/referral. Pos masuk dalam hitungan detik, komentar sekitar 40 detik. Komentar di thread guest pass mingguan r/claude bisa telat 3–18 menit.", redlistenName, "RADAR_REDLISTEN_SECRET"},
	{"Threads", "Pencarian threads.com tanpa login, bergiliran “claude guest pass”, “claude referral” dan “claude invite”. Tiap cek berisi 20–30 pos campuran teratas dan terbaru. Meta kadang membatasi akses, lalu radar mencoba lagi sendiri.", "Threads (web)", ""},
	{"Facebook", "Chrome yang login Facebook membuka grup pilihan dan membaca pos berumur di bawah 5 menit. Pos terbaru yang meminta atau membahas pass dibuka lagi tiap cek selama 2 jam untuk mencari link di komentarnya, satu pos sekali cek. Komentar di pos lain dan teks di gambar tidak dibaca. Halaman login atau checkpoint menghentikan jalur ini sampai akunnya dibereskan dan bot di-restart.", facebookName, "RADAR_FB_GROUPS, serta RADAR_FB_SOCKET (Chrome di VPS) atau RADAR_BOX_KEY (box Simular)"},
	{"Telegram", "Pratinjau kanal publik di t.me/s: teks, link dan kartu forum. Grup privat dan komentar tidak dibaca.", "Telegram", "RADAR_TG_CHANNELS"},
	{"Bluesky", "Live: semua pos baru lewat Jetstream sampai kuota harian habis.\nDomain dan teks: 100 pos terbaru yang menautkan claude.ai atau menyebut “claude”, tiap 30 detik saat live mati.", "Bluesky (live Zstd)", "RADAR_JETSTREAM_MIB_DAY di atas 0"},
	{"Mastodon", "40 pos terbaru dengan tag #claude, #claudeai, #claudepro atau #claudecode yang terlihat di mastodon.social.", "", ""},
	{"RSS/Atom", "Feed forum pilihan sendiri.", "RSS/Atom", "RADAR_FEEDS"},
	{"Google Alerts", "Cuplikan postingan publik yang diindeks Google. Umur aslinya tidak diketahui, jadi tidak pernah menjadi alert. Gunanya menemukan komunitas baru di /komunitas.", "Google Alerts", "RADAR_FB_RSS, RADAR_FB_LINKS_RSS atau RADAR_DISCOVERY_RSS"},
}

// Google Alerts routes carry a platform name too, but share one guide entry.
func sameSource(kind, name string) bool {
	if strings.HasSuffix(name, alertSuffix) {
		return kind == "Google Alerts"
	}
	return name == kind || strings.HasPrefix(name, kind+" ")
}

func configured(feeds []source, kind string) bool {
	return slices.ContainsFunc(feeds, func(f source) bool { return sameSource(kind, f.name) })
}

// Sent before the first scan. Configuration is not proof of connectivity.
func menuText(feeds []source) string {
	var on []string
	for _, g := range sourceGuide {
		if configured(feeds, g.name) {
			on = append(on, g.name)
		}
	}
	return fmt.Sprintf("🛰 Claude Radar\n\nMemantau %d jalur: %s.\n\nAlert dikirim hanya untuk postingan yang memuat link atau kode guest pass Claude. Klaim tetap manual.", len(feeds), strings.Join(on, ", "))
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
	keyboard := &markup{Rows: [][]button{refreshRow(choice)}}
	switch choice {
	case "tesnotif":
		t.testNotification(ctx)
		return
	case "status":
		text = t.statusText(ctx, feeds)
	case "sumber":
		text, keyboard = t.sourcesText(feeds)
	case "performa":
		text = t.perf.report(feeds)
	case "komunitas":
		text = t.perf.communities()
	case "janggal":
		text = t.review.text(time.Now())
	case "ditolak":
		text = t.review.droppedText()
	case "cara":
		text, keyboard = howItWorks, &markup{Rows: [][]button{{backButton}}}
	default:
		if name, ok := strings.CutPrefix(choice, "media:"); ok {
			text = t.mediaText(feeds, name)
			keyboard = &markup{Rows: [][]button{
				{{Text: "Perbarui", Data: choice}, {Text: "Semua sumber", Data: "sumber"}},
				{backButton},
			}}
		}
		if text == "" {
			text, keyboard = menuText(feeds), menuKeyboard
		}
	}
	text = clip(text)
	msg := message{ChatID: t.chat, Text: text, Reply: keyboard, Preview: &preview{Disabled: true}, Protect: true}
	var err error
	if cb := u.Callback; cb != nil {
		if cb.Message.Text == text {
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

// testNotification sends a new message even for button taps: editing the menu
// does not exercise push notifications. Tests stay out of the pass statistics.
func (t *telegram) testNotification(ctx context.Context) {
	const delay = 8 * time.Second
	now := time.Now()
	if now.Before(t.nextTest) {
		return
	}
	t.nextTest = now.Add(delay)
	go func() {
		if !wait(ctx, delay) {
			return
		}
		msg := message{Text: "🔔 Tes notifikasi Claude Radar, bukan guest pass.\nKalau tidak bunyi, cek mute chat ini, izin notifikasi Telegram, dan mode Jangan Ganggu di HP.", Protect: true}
		if _, err := t.send(ctx, msg); err != nil && ctx.Err() == nil {
			log.Printf("Telegram tes notifikasi: %v", err)
		}
	}()
}

// clip keeps a page within Telegram's 4096-character limit.
func clip(text string) string {
	if len(text) > 4000 {
		if r := []rune(text); len(r) > 4000 {
			return string(r[:4000]) + "…"
		}
	}
	return text
}

func (t *telegram) statusText(ctx context.Context, feeds []source) string {
	started := time.Now()
	ping := "gagal"
	var me struct{}
	if err := t.call(ctx, "getMe", struct{}{}, &me); err == nil {
		ping = fmt.Sprintf("%d ms", time.Since(started).Milliseconds())
	}
	v := t.board.view()
	var online, connecting int
	var trouble strings.Builder
	for i, s := range v.sources {
		switch s.State {
		case "ok":
			online++
			if s.quiet {
				fmt.Fprintf(&trouble, "\n⚠️ %s: sepi lebih dari 24 jam, postingan terakhir %s", v.names[i], ago(s.Newest))
			}
		case "menyambung":
			connecting++
		default:
			fmt.Fprintf(&trouble, "\n%s %s: %s", stateIcon(s.State), v.names[i], connectionInfo(feeds[i], s))
		}
	}
	health := "✅ Radar normal"
	switch t.board.health() {
	case "degraded":
		health = "⚠️ Sebagian jalur terganggu"
	case "down":
		health = "⛔ Radar terganggu"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "📊 Status · %s WIB\n\n%s · aktif %s\nJalur: %d/%d berjalan", time.Now().In(wib).Format("15:04:05"), health, span(time.Since(v.started)), online, len(v.sources))
	if connecting > 0 {
		fmt.Fprintf(&b, " · %d menyambung", connecting)
	}
	fmt.Fprintf(&b, "\nAlert terkirim: %d", v.alerts)
	if v.alerts > 0 {
		fmt.Fprintf(&b, ", terakhir %s", ago(v.lastAlert))
	}
	fmt.Fprintf(&b, "\nAntrean: %d", v.pending)
	if v.retrying > 0 {
		fmt.Fprintf(&b, " · %d dicoba ulang", v.retrying)
	}
	if v.dropped > 0 {
		fmt.Fprintf(&b, "\nGagal terkirim: %d", v.dropped)
	}
	fmt.Fprintf(&b, "\nTelegram: %s", ping)
	for _, feed := range feeds {
		if feed.quota != nil {
			used, limit := feed.quota()
			fmt.Fprintf(&b, "\nKuota Bluesky live: %d/%d MiB, reset 07.00 WIB", used>>20, limit>>20)
		}
	}
	if trouble.Len() > 0 {
		b.WriteString("\n\nSedang terganggu:")
		b.WriteString(trouble.String())
	}
	return b.String()
}

func (t *telegram) sourcesText(feeds []source) (string, *markup) {
	v := t.board.view()
	var b strings.Builder
	fmt.Fprintf(&b, "📡 Sumber · %d jalur\n", len(feeds))
	var buttons []button
	for _, g := range sourceGuide {
		buttons = append(buttons, button{Text: g.name, Data: "media:" + g.name})
		var total, online int
		icon := "✅"
		for i, f := range feeds {
			if !sameSource(g.name, f.name) {
				continue
			}
			total++
			if state := v.sources[i].State; state == "ok" {
				online++
			} else if icon == "✅" || icon == "🔄" {
				icon = stateIcon(state)
			}
		}
		switch {
		case total == 0:
			fmt.Fprintf(&b, "\n▫️ %s · belum aktif", g.name)
		case online < total:
			fmt.Fprintf(&b, "\n%s %s · %d/%d berjalan", icon, g.name, online, total)
		case total == 1:
			fmt.Fprintf(&b, "\n%s %s", icon, g.name)
		default:
			fmt.Fprintf(&b, "\n%s %s · %d jalur", icon, g.name, total)
		}
	}
	b.WriteString("\n\nPilih media untuk melihat jadwal, hasil dan batasannya.")
	rows := slices.Collect(slices.Chunk(buttons, 3))
	return b.String(), &markup{Rows: append(rows, refreshRow("sumber"))}
}

func (t *telegram) mediaText(feeds []source, name string) string {
	i := slices.IndexFunc(sourceGuide, func(g mediaGuide) bool { return g.name == name })
	if i < 0 {
		return ""
	}
	g := sourceGuide[i]
	v := t.board.view()
	var b strings.Builder
	fmt.Fprintf(&b, "📡 %s\n\n", name)
	for i, f := range feeds {
		if !sameSource(name, f.name) {
			continue
		}
		s := v.sources[i]
		fmt.Fprintf(&b, "%s %s · %s\n", stateIcon(s.State), f.name, every(t.board.interval(f)))
		if s.Scanned > 0 {
			fmt.Fprintf(&b, "~%s pos baru · %d alert · terbaru %s\n", thousands(s.Fresh), s.Delivered, ago(s.Newest))
		}
		b.WriteString(connectionInfo(f, s))
		if s.Failures > 0 {
			fmt.Fprintf(&b, " · %dx gagal sejak mulai", s.Failures)
		}
		b.WriteString("\n\n")
	}
	b.WriteString(g.about)
	if g.route != "" && !configured(feeds, g.route) {
		fmt.Fprintf(&b, "\n\n%s belum aktif.", g.route)
		if g.enable != "" {
			fmt.Fprintf(&b, " Isi %s di env VPS lalu restart bot. Jangan kirim token ke chat.", g.enable)
		}
	}
	return b.String()
}

func connectionInfo(f source, s sourceStatus) string {
	switch s.State {
	case "ok":
		if f.interval == 0 {
			return "Pos terakhir masuk: " + ago(s.lastPost)
		}
		return fmt.Sprintf("Sukses %s · proses cek %d ms", ago(s.LastOK), s.check.elapsed.Milliseconds())
	case "gagal", "berhenti":
		reason := s.State
		if s.check.usage {
			reason = "cek kuota Weir gagal"
		}
		switch {
		case s.check.full():
			reason = "kapasitas gratis Weir sedang penuh"
		case s.check.timeout:
			reason += " (timeout)"
		case s.check.code != 0:
			detail := fmt.Sprintf("HTTP %d", s.check.code)
			switch s.check.code {
			case 429:
				detail += ", dibatasi"
			case 503:
				detail += ", layanan tidak tersedia"
			}
			if s.check.reason != "" {
				detail += ", " + s.check.reason
			}
			reason += " (" + detail + ")"
		}
		if s.State == "berhenti" {
			return reason + " · cek akses lalu restart"
		}
		retry := "sedang mencoba ulang"
		if left := time.Until(s.check.retryAt); left > 0 {
			retry = "coba lagi dalam " + span(left)
		}
		return fmt.Sprintf("%s sejak %s · %s", reason, ago(s.Since), retry)
	case "jeda kuota":
		return "kuota habis · lanjut 07.00 WIB"
	}
	return "Menunggu data pertama"
}

func stateIcon(state string) string {
	switch state {
	case "ok":
		return "✅"
	case "gagal":
		return "⚠️"
	case "berhenti":
		return "⛔"
	case "jeda kuota":
		return "⏸"
	}
	return "🔄"
}

func every(d time.Duration) string {
	if d == 0 {
		return "real-time"
	}
	return "tiap " + span(d)
}

// span renders a duration in at most two short Indonesian units.
func span(d time.Duration) string {
	s := int64(max(d, 0).Round(time.Second) / time.Second)
	switch {
	case s < 60:
		return fmt.Sprintf("%d dtk", s)
	case s < 3600 && s%60 == 0:
		return fmt.Sprintf("%d mnt", s/60)
	case s < 3600:
		return fmt.Sprintf("%d mnt %d dtk", s/60, s%60)
	case s < 86400:
		return fmt.Sprintf("%d jam %d mnt", s/3600, s%3600/60)
	}
	return fmt.Sprintf("%d hari %d jam", s/86400, s%86400/3600)
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "belum ada"
	}
	return span(time.Since(t)) + " lalu"
}

func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "." + s[i:]
	}
	return s
}
