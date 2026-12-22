package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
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
	{{Text: "📊 Status", Data: "status"}, {Text: "🔌 Koneksi", Data: "koneksi"}},
	{{Text: "📡 Sumber", Data: "sumber"}, {Text: "ℹ️ Cara kerja", Data: "cara"}},
	{{Text: "Efektivitas & delay", Data: "statistik"}, {Text: "Tes notif · 8 dtk", Data: "tesnotif"}},
	{{Text: "Performa 7 hari", Data: "performa"}, {Text: "Komunitas", Data: "komunitas"}},
	{{Text: "Cek kode janggal", Data: "janggal"}},
	manualSearch,
}}

var backKeyboard = &markup{Rows: [][]button{
	{{Text: "Semua sumber", Data: "sumber"}, {Text: "Menu utama", Data: "menu"}},
}}

var botCommands = []struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}{
	{"menu", "Ringkasan pantauan dan pencarian manual"},
	{"status", "Koneksi, pos baru per jalur, kandidat dan alert terkirim"},
	{"statistik", "Alert per jalur, jenis sinyal, antrean dan jeda ke Telegram"},
	{"performa", "Peringkat 7 hari, kode unik, duplikat, filter dan penilaian"},
	{"komunitas", "Peringkat grup dan akun berdasarkan link unik selama 7 hari"},
	{"janggal", "Cek manual kode tidak lazim dari 30 menit terakhir"},
	{"sumber", "Pilih media untuk melihat cakupan dan batasannya"},
	{"koneksi", "Cek Telegram, waktu respons, gangguan, dan kuota"},
	{"tesnotif", "Tes notifikasi biasa dalam 8 detik. Keluar dari chat dulu"},
	{"cara", "Contoh tawaran yang lolos dan yang dilewati"},
}

const howItWorks = `ℹ️ Dari postingan ke notifikasi

Ada dua cara untuk lolos. Tulisan “trial 7d” tidak wajib.

1. Ada tautan claude.ai/referral/KODE di teks atau lampiran. Radar juga membaca tujuan tautan yang dibungkus Facebook atau Threads, tanpa membukanya.
2. Ada tawaran jelas seperti “Bagi 2 guest pass Claude, siapa cepat”. Tanpa tautan, alert mengarah ke postingan asli.

Radar mengenali penulisan seperti claude [.] ai / referral / KODE dan kode berlabel. Format kode bukan bukti pass aktif.

Tanpa kode, harus ada konteks akses Claude. “Review pass”, “lab trial” atau sekadar “7 hari” tidak cukup. Permintaan, iklan, harga, syarat follow, jual-beli dan penanda pass habis disaring meski ada tautan. Teks di dalam gambar tidak dibaca.

Link langsung dengan format kode normal: notifikasi biasa selama umur postingan di bawah 30 menit.
Tawaran tanpa kode: selalu senyap. Kode berformat tidak lazim hanya muncul di /janggal.
Mulai 30 menit: dilewati. Khusus X lewat Weir: dilewati jika lebih dari 1 menit. Mode biasa tetap mengikuti pengaturan Telegram dan HP.
Google Alerts baru memuat entri sekitar 30 menit setelah waktu indeksnya. Untuk jalur ini, 30 menit dihitung sejak entri pertama terlihat radar, selama entri berumur di bawah 6 jam. Entri yang sudah ada saat radar mulai memakai waktu entri.

Kode yang sama, atau postingan yang sama tanpa kode, tidak dikirim ulang selama 24 jam. Edit yang menambah kode bisa terdeteksi selama postingan masih dipantau. Klaim tetap manual.

Pilih Berhasil, Habis, Palsu atau Promo di alert. Pilihan terakhir per pesan dihitung di /performa. Laporan pertama dikirim senyap setelah 7 hari.`

// Use stable media names in callbacks: changing the feed order must not
// redirect old buttons to another platform.
var sourceGuide = []struct{ name, about, enable string }{
	{"Telegram", "Radar membaca teks, tautan dan kartu pratinjau forum dari kanal publik t.me/s. Pesan dibaca ulang untuk menangkap edit. Pesan yang sudah tergeser bisa terlewat. Tidak membaca grup privat atau komentar.", "RADAR_TG_CHANNELS berisi username kanal publik dipisah spasi"},
	{"Komunitas", "Google Alerts lintas bahasa dan pencarian URL referral. Radar memeriksa cuplikan yang terindeks, bukan seluruh web. Domain baru hanya dicatat di /komunitas, tidak dibuka atau diaktifkan otomatis. Entri Google bisa terlambat.", "RADAR_LANGUAGE_RSS dan RADAR_DISCOVERY_RSS"},
	{"Bluesky", `Live: Jetstream mengirim postingan lewat WebSocket. Radar membaca teks, tautan di balik teks, kartu tautan, dan deskripsi gambar.

Domain: hingga 100 hasil terbaru yang menautkan claude.ai, meski teksnya tidak menyebut Claude.

Teks: hingga 100 hasil terbaru untuk “claude”, termasuk tawaran tanpa tautan.

Pencarian berjalan tiap 60 detik saat live aktif, 30 detik saat live terganggu atau dijeda. Hasil bergantung pada waktu pengindeksan Bluesky.`, ""},
	{"Mastodon", "Radar mengambil hingga 40 postingan publik dari timeline #claude, #claudeai, #claudepro dan #claudecode di mastodon.social. Teks, deskripsi media, dan tautan ikut diperiksa. Postingan tanpa tag atau yang tidak terlihat di server ini bisa terlewat.", ""},
	{"Hacker News", "Algolia mencari “claude.ai/referral” dan “claude” di judul, isi, komentar, dan tautan. Jalur terpisah memeriksa balasan pada utas terpilih. Indeks bisa terlambat.", ""},
	{"V2EX", "API publik memantau topik terbaru. Feed Claude memperluas jangkauan dan jalur terpisah memeriksa balasan utas terpilih, bukan semua komentar situs.", ""},
	{"RSS/Atom", "Feed bawaan: V2EX Claude dan topik terbaru NodeLoc. Judul, ringkasan, isi, dan tautan dibaca ulang, bukan hanya judul. Feed HTTPS tambahan bisa diatur lewat RADAR_FEEDS.", ""},
	{"Threads", "API resmi: hingga 100 pos terbaru untuk “claude” per cek. Setelah 6 cek dengan hasil dari akun lain, bergantian mencari “claude.ai/referral” dan “guest pass”. Pencarian publik perlu persetujuan Meta. Pos akun sendiri tidak dihitung.", "RADAR_THREADS_TOKEN dengan persetujuan pencarian publik atau RADAR_THREADS_RSS untuk Google Alerts"},
	{"Facebook", "Graph API mengambil hingga 50 postingan terbit per halaman pilihan. Teks dan tautan lampiran diperiksa. Ini bukan pencarian seluruh Facebook, grup privat, atau profil pribadi.", "RADAR_FB_TOKEN dan RADAR_FB_PAGES (ID halaman yang diizinkan), RADAR_BOX_KEY dan RADAR_FB_BOX_GROUPS untuk grup lewat box Simular, atau RADAR_FB_RSS untuk Google Alerts"},
	{"X", "Weir Free mencari referral dan tawaran pass Claude, maksimal 5 hasil per cek. Postingan berumur lebih dari 1 menit tidak dikirim karena pass di X cepat habis. Kutipan dibaca dengan waktu asli bila tersedia. Akun dengan lebih dari 3 postingan referral terdeteksi dalam 24 jam disaring. Jadwal mengikuti kredit gratis, minimal 5 menit.", "RADAR_WEIR_KEY dengan izin read:x atau RADAR_X_RSS untuk Google Alerts"},
	{"Reddit", "Redlisten memantau postingan dan komentar publik se-Reddit, lalu mengirim yang menautkan claude.ai/referral atau menawarkan guest pass Claude ke radar. Postingan biasanya masuk dalam beberapa detik, komentar sekitar 40 detik. Komentar di thread guest pass mingguan r/claude sering telat beberapa menit atau terlewat. Postingan silang dan yang dihapus dilewati.", "RADAR_REDLISTEN_SECRET dengan webhook Redlisten atau RADAR_REDDIT_RSS untuk Google Alerts"},
}

func sameSource(kind, name string) bool {
	return name == kind || strings.HasPrefix(name, kind+" ")
}

func configured(feeds []source, kind string) bool {
	return slices.ContainsFunc(feeds, func(f source) bool { return sameSource(kind, f.name) })
}

// Sent before the first scan. Configuration is not proof of connectivity.
func menuText(feeds []source) string {
	var on, off []string
	for _, g := range sourceGuide {
		count := 0
		for _, f := range feeds {
			if sameSource(g.name, f.name) {
				count++
			}
		}
		if count > 0 {
			label := g.name
			if count == 1 && configured(feeds, g.name+alertSuffix) {
				label += alertSuffix
			}
			if count > 1 {
				label += fmt.Sprintf(" (%d)", count)
			}
			on = append(on, label)
		} else if g.enable != "" {
			off = append(off, g.name)
		}
	}
	var b strings.Builder
	b.WriteString("Claude Radar V2 · Telegram terhubung\n\nPantau referral dan tawaran guest pass meski tanpa kata “7 hari”. Link langsung diprioritaskan. Klaim tetap manual.\n")
	fmt.Fprintf(&b, "\n%d jalur terpasang: %s.\n", len(feeds), strings.Join(on, ", "))
	if len(off) > 0 {
		fmt.Fprintf(&b, "Belum dipantau otomatis: %s.\n", strings.Join(off, ", "))
	}
	b.WriteString("\n/statistik · alert per jalur, delay dan antrean tersimpan")
	b.WriteString("\n/performa · ranking 7 hari dan penilaian alert\n/komunitas · peringkat grup dan akun berdasarkan link unik\n/janggal · tinjau kode tidak lazim")
	b.WriteString("\n/tesnotif · keluar dari chat, pesan tes biasa dikirim 8 detik lagi")
	b.WriteString("\n/sumber · pilih media untuk melihat apa yang dibaca dan jadwalnya\n/status · pemindaian, kandidat, dan alert\n/koneksi · cek gangguan dan kuota live\n/cara · contoh yang lolos dan ditolak\n\nKetik /menu untuk kembali. Tombol pencarian manual hanya membuka situs.")
	return b.String()
}

func (t *telegram) statisticsText() string {
	v := t.board.view()
	var b strings.Builder
	var buckets [4]int64
	fmt.Fprintf(&b, "Efektivitas · sejak %s WIB\n%d alert dikonfirmasi Telegram · %d biasa · %d senyap\n%d antre · %d menunggu kirim ulang · %d dilewati\n\n",
		v.started.In(wib).Format("02/01 15:04"), v.alerts, v.alerts-v.silent, v.silent, v.pending, v.retrying, v.dropped)
	for i, s := range v.sources {
		fmt.Fprintf(&b, "%s · %d kandidat → %d alert\n", v.names[i], s.Matched, s.Delivered)
		if s.Delivered > 0 {
			fmt.Fprintf(&b, "Langsung %d · potensial %d · janggal %d\nRata-rata %d ms\n",
				s.Direct, s.Delivered-s.Direct-s.Odd, s.Odd, s.DelayMS)
			for j, n := range s.delays {
				buckets[j] += n
			}
		}
	}
	fmt.Fprintf(&b, "\nWaktu posting atau entri Google Alerts → konfirmasi Telegram\n≤5 dtk: %d · >5–30 dtk: %d\n>30 dtk–3 mnt: %d · >3 mnt: %d\n",
		buckets[0], buckets[1], buckets[2], buckets[3])
	b.WriteString("\nKandidat bisa berulang. Alert dihitung untuk jalur pertama yang memasukkan sinyal baru, bukan jumlah pass yang berhasil diklaim.")
	return b.String()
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
		fmt.Fprintln(os.Stderr, "Telegram menu:", err)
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
			fmt.Fprintln(os.Stderr, "Telegram getUpdates:", err)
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
		if voting {
			answer["text"] = t.perf.feedback(cb.Message.ID, vote)
		}
		var done bool
		t.call(ctx, "answerCallbackQuery", answer, &done)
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
	keyboard := backKeyboard
	switch choice {
	case "tesnotif":
		now := time.Now()
		if now.Before(t.nextTest) {
			return
		}
		const delay = 8 * time.Second
		t.nextTest = now.Add(delay)
		// Send a new message even for button taps. Editing the menu does
		// not exercise push notifications. Keep tests out of pass statistics.
		go func() {
			if !wait(ctx, delay) {
				return
			}
			msg := message{Text: "Tes notifikasi Claude Radar · bukan guest pass.\nMode biasa. Kalau tidak bunyi, cek mute chat ini, izin notifikasi Telegram, dan mode Jangan Ganggu di HP.", Protect: true}
			if _, err := t.send(ctx, msg); err != nil && ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "Telegram tes notifikasi:", err)
			}
		}()
		return
	case "performa":
		text = t.perf.report(feeds)
	case "komunitas":
		text = t.perf.communities()
	case "janggal":
		text = t.review.text(time.Now())
	case "status":
		text = t.statusText()
	case "statistik":
		text = t.statisticsText()
	case "sumber":
		text, keyboard = t.sourcesText(feeds)
	case "koneksi":
		text = t.connectionText(ctx, feeds)
	case "cara":
		text = howItWorks
	default:
		if name, ok := strings.CutPrefix(choice, "media:"); ok {
			text = t.mediaText(feeds, name)
		}
		if text == "" {
			text, keyboard = menuText(feeds), menuKeyboard
		}
	}
	if slices.Contains([]string{"status", "koneksi", "statistik", "performa", "komunitas", "janggal"}, choice) {
		other := button{Text: "Koneksi", Data: "koneksi"}
		if choice == "koneksi" {
			other = button{Text: "Status", Data: "status"}
		}
		keyboard = &markup{Rows: [][]button{
			{{Text: "Perbarui", Data: choice}, other},
			backKeyboard.Rows[0],
		}}
	}
	if len(text) > 4000 {
		if r := []rune(text); len(r) > 4000 {
			text = string(r[:4000]) + "…"
		}
	}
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
		fmt.Fprintln(os.Stderr, "Telegram balasan menu:", err)
	}
}

var wib = time.FixedZone("WIB", 7*60*60)

func (t *telegram) statusText() string {
	v := t.board.view()
	var scanned, matched int64
	connected := 0
	for _, s := range v.sources {
		if s.State == "ok" {
			connected++
		}
		scanned += s.Scanned
		matched += s.Matched
	}
	alerts := "belum ada"
	if v.alerts > 0 {
		alerts = fmt.Sprintf("%d (%d biasa · %d senyap), terakhir %s", v.alerts, v.alerts-v.silent, v.silent, ago(v.lastAlert))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "📊 Status · %s WIB\n%d/%d jalur terhubung · aktif %s\n\n%s pemindaian · %s kandidat\nAlert terkirim: %s\n\n", time.Now().In(wib).Format("15:04:05"), connected, len(v.sources), span(time.Since(v.started)), thousands(scanned), thousands(matched), alerts)
	fmt.Fprintf(&b, "Antrean: %d · coba ulang: %d · dilewati: %d\n", v.pending, v.retrying, v.dropped)
	for i, s := range v.sources {
		fmt.Fprintf(&b, "%s %s: ", stateIcon(s.State), v.names[i])
		switch s.State {
		case "ok":
			fmt.Fprintf(&b, "%s · %s kandidat\n", activityInfo(s), thousands(s.Matched))
		case "gagal":
			fmt.Fprintf(&b, "terganggu sejak %s · detail di /koneksi\n", ago(s.Since))
		case "berhenti":
			b.WriteString("berhenti; cek akses lalu restart\n")
		case "jeda kuota":
			b.WriteString("kuota habis, lanjut 07.00 WIB\n")
		default:
			b.WriteString("menyambung…\n")
		}
	}
	b.WriteString("\nBaru ≈ pos unik bertanggal sejak bot mulai, dibaca saat berumur <30 menit. Google Alerts memakai waktu entri pertama terlihat. Pemindaian dan kandidat bisa berulang. Konfirmasi Telegram bukan bukti HP berbunyi.")
	return b.String()
}

func activityInfo(s sourceStatus) string {
	if s.Scanned == 0 {
		return "belum ada pos"
	}
	return fmt.Sprintf("~%s baru · %s pindai · terbaru %s", thousands(s.Fresh), thousands(s.Scanned), ago(s.Newest))
}

func (t *telegram) sourcesText(feeds []source) (string, *markup) {
	v := t.board.view()
	var b strings.Builder
	fmt.Fprintf(&b, "📡 %d jalur terpasang\n\n", len(feeds))
	for i, feed := range feeds {
		s := v.sources[i]
		fmt.Fprintf(&b, "%s %s · %s", stateIcon(s.State), feed.name, every(t.board.interval(feed)))
		if s.State != "ok" {
			fmt.Fprintf(&b, " · %s", s.State)
		}
		b.WriteByte('\n')
	}
	var off []string
	var buttons []button
	for _, g := range sourceGuide {
		if !configured(feeds, g.name) {
			if g.enable == "" {
				continue
			}
			off = append(off, g.name)
		}
		buttons = append(buttons, button{Text: g.name, Data: "media:" + g.name})
	}
	if len(off) != 0 {
		fmt.Fprintf(&b, "\nTidak dipantau otomatis: %s.\n", strings.Join(off, ", "))
	}
	b.WriteString("\nJadwal cek bukan jaminan waktu notifikasi. Pilih media untuk melihat cara kerja, batasan, dan aksesnya.")
	rows := slices.Collect(slices.Chunk(buttons, 2))
	rows = append(rows, []button{{Text: "Perbarui", Data: "sumber"}, {Text: "Menu utama", Data: "menu"}})
	return b.String(), &markup{Rows: rows}
}

func (t *telegram) mediaText(feeds []source, name string) string {
	for _, g := range sourceGuide {
		if g.name != name {
			continue
		}
		var b strings.Builder
		fmt.Fprintf(&b, "📡 %s\n\n", name)
		if !configured(feeds, name) {
			b.WriteString("Tidak dipantau otomatis.\n\n" + g.about)
			if g.enable != "" {
				b.WriteString("\n\nUntuk mengaktifkan: atur " + g.enable + " di env VPS lalu restart bot. Jangan kirim token ke chat.")
			}
			return b.String()
		}
		v := t.board.view()
		for i, f := range feeds {
			if sameSource(name, f.name) {
				s := v.sources[i]
				fmt.Fprintf(&b, "%s %s · %s\n%s · %s kandidat\n%s\n\n", stateIcon(s.State), f.name, every(t.board.interval(f)), activityInfo(s), thousands(s.Matched), connectionInfo(f, s))
			}
		}
		if name == "Bluesky" && !configured(feeds, "Bluesky (live Zstd)") {
			b.WriteString("Live nonaktif. Untuk mengaktifkan, atur RADAR_JETSTREAM_MIB_DAY di atas 0.\n\n")
		}
		if slices.ContainsFunc(v.names, func(n string) bool { return sameSource(name, n) && strings.HasSuffix(n, alertSuffix) }) {
			b.WriteString("Google Alerts: judul, cuplikan, dan tautan postingan publik yang diindeks Google. Jalur ini tidak memakai Weir atau API media sosial. Hasil bisa terlambat atau terlewat. Jendela 30 menit dihitung sejak entri pertama terlihat, selama entri berumur di bawah 6 jam, bukan dari waktu posting.\n\n")
			if name == "Facebook" && slices.Contains(v.names, "Facebook grup fokus"+alertSuffix) {
				b.WriteString("Grup fokus: Claude Code en Español, Claude Thailand Community, Claude Cowork Thailand, Claude AI & AI Agents Việt Nam dan Claude VN. Peringkat berdasarkan temuan ada di /komunitas.\n\n")
			}
			if !slices.ContainsFunc(v.names, func(n string) bool { return sameSource(name, n) && !strings.HasSuffix(n, alertSuffix) }) {
				b.WriteString("Hanya Google Alerts yang terpasang. Tidak ada koneksi API langsung.")
				if name == "Facebook" {
					b.WriteString(" Grup publik hanya terlihat lewat indeks, bukan akses langsung ke grup atau komentarnya.")
				}
				return b.String()
			}
		}
		if name == "Threads" {
			if slices.Contains(v.names, "Threads (web)") {
				b.WriteString("Web: pencarian threads.com tanpa login, bergiliran “claude guest pass”, “claude referral” dan “claude invite”. Halaman pertama berisi sekitar 20–30 pos campuran teratas dan terbaru, bukan seluruh Threads. Teks, deskripsi gambar, tautan, dan pratinjau tautan diperiksa.\n\n")
			}
			if slices.Contains(v.names, "Threads (Fediverse)") {
				b.WriteString("Fediverse: hanya akun Threads yang berbagi secara publik ke mastodon.social. Pantau tag Anthropic, GuestPass, AIThreads dan ClaudeMax. Empat tag Claude di jalur Mastodon juga mengenali pos Threads. Bukan seluruh Threads.\n\n")
			}
			if !slices.Contains(v.names, "Threads") {
				b.WriteString("API resmi nonaktif. Akses publik perlu persetujuan Meta untuk penggunaan yang diizinkan.")
				return b.String()
			}
		}
		if name == "X" && slices.Contains(v.names, "X (Yahoo JP)") {
			b.WriteString("Yahoo JP: pencarian realtime Yahoo! JAPAN tanpa login, 10 pos X berbahasa Jepang terbaru yang menautkan claude.ai/referral, apa pun kata-katanya. Yahoo membuka tautan t.co sendiri dan pos muncul sekitar 8 detik setelah diposting. Pos bukan bahasa Jepang dan tawaran tanpa tautan tidak terjangkau.\n\n")
			if !slices.Contains(v.names, "X (Weir Free)") {
				b.WriteString("Weir nonaktif. Untuk pencarian X global, atur RADAR_WEIR_KEY dengan izin read:x di env VPS lalu restart bot. Jangan kirim token ke chat.")
				return b.String()
			}
		}
		if name == "Facebook" && slices.Contains(v.names, boxFacebookName) {
			b.WriteString("Box: Chrome di box Simular yang login Facebook membuka grup pilihan satu per satu, urut postingan baru, lalu membaca teks dan tautan postingan berumur di bawah 30 menit. Box yang dibangunkan untuk cek ditidurkan lagi setelahnya. Komentar dan teks di gambar tidak dibaca. Halaman login atau checkpoint menghentikan jalur ini sampai akun di box dibereskan dan radar di-restart.")
			if !slices.ContainsFunc(v.names, func(n string) bool {
				page, ok := strings.CutPrefix(n, "Facebook ")
				return ok && socialDigits.MatchString(page)
			}) {
				return b.String()
			}
			b.WriteString("\n\n")
		}
		if name != "Reddit" || configured(feeds, redlistenName) {
			b.WriteString(g.about)
		}
		if name == "Reddit" && slices.Contains(v.names, "Reddit") {
			b.WriteString("\nReddit OAuth memeriksa postingan dan komentar terbaru di r/claude, r/ClaudeAI dan r/ClaudeCode.")
		}
		return b.String()
	}
	return ""
}

func connectionInfo(f source, s sourceStatus) string {
	switch s.State {
	case "ok":
		if f.name == "Threads" && s.Scanned == 0 {
			return "API merespons · belum ada hasil akun lain, akses publik belum terbukti"
		}
		if f.interval == 0 {
			return "Post masuk " + ago(s.lastPost)
		}
		return fmt.Sprintf("Sukses %s · proses cek %d ms", ago(s.LastOK), s.check.elapsed.Milliseconds())
	case "gagal", "berhenti":
		reason := s.State
		if s.check.usage {
			reason = "cek kuota Weir gagal"
		}
		switch {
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
		return "Kuota habis · lanjut 07.00 WIB"
	}
	return "Menunggu data pertama"
}

func (t *telegram) connectionText(ctx context.Context, feeds []source) string {
	var b strings.Builder
	fmt.Fprintf(&b, "🔌 Koneksi · %s WIB\n", time.Now().In(wib).Format("15:04:05"))
	started := time.Now()
	var me struct{ ID int64 }
	if err := t.call(ctx, "getMe", struct{}{}, &me); err != nil {
		fmt.Fprintf(&b, "Telegram API: gagal (%v)\n", err)
	} else {
		fmt.Fprintf(&b, "Telegram API: %d ms\n", time.Since(started).Milliseconds())
	}
	for _, feed := range feeds {
		if feed.quota != nil {
			used, limit := feed.quota()
			reset := time.Now().UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
			fmt.Fprintf(&b, "Bluesky live: %.1f / %d MiB terpakai · sisa %.1f MiB\nReset 07.00 WIB (%s lagi)\n", float64(used)/(1<<20), limit>>20, float64(max(limit-used, 0))/(1<<20), span(time.Until(reset)))
		}
	}
	if !slices.ContainsFunc(feeds, func(f source) bool { return f.name == "Threads" }) {
		b.WriteString("Threads API: nonaktif · web, indeks dan Fediverse terpisah\n")
	}
	fmt.Fprintf(&b, "Kesehatan radar: %s\n", t.board.health())
	if env("RADAR_PING_URL") != "" {
		b.WriteString("Heartbeat: ping tiap 5 mnt, ditahan saat down (alert gagal terkirim atau semua jalur terganggu ≥30 mnt)\n")
	} else {
		b.WriteString("Heartbeat: nonaktif (isi RADAR_PING_URL untuk alarm kalau radar mati)\n")
	}
	if env("RADAR_STATUS_ADDR") != "" {
		b.WriteString("Status HTTP lokal: dikonfigurasi\n")
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	v := t.board.view()
	fmt.Fprintf(&b, "Memori runtime Go: %d MiB · aktif %s\n\n", mem.Sys>>20, span(time.Since(v.started)))
	for i, s := range v.sources {
		f := feeds[i]
		fmt.Fprintf(&b, "%s %s · %s\n%s", stateIcon(s.State), f.name, every(t.board.interval(f)), connectionInfo(f, s))
		if s.Failures > 0 {
			fmt.Fprintf(&b, " · %dx gagal sejak mulai", s.Failures)
		}
		b.WriteByte('\n')
	}
	b.WriteString("\nGangguan sumber bukan kegagalan kirim Telegram. Cek /statistik untuk antrean kirim. Peringatan senyap hanya jika perlu tindakan, semua jalur terganggu ≥30 menit, atau pemantauan kembali berjalan.")
	return b.String()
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
