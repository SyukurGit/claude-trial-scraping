package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var postHosts = map[string][]string{
	"Bluesky":     {"bsky.app"},
	"Mastodon":    {"mastodon.social"},
	"V2EX":        {"www.v2ex.com"},
	"X":           {"x.com"},
	"Threads":     {"www.threads.com", "threads.com", "www.threads.net", "threads.net"},
	"Facebook":    {"www.facebook.com", "facebook.com"},
	"Reddit":      {"www.reddit.com"},
	"Hacker News": {"news.ycombinator.com"},
	"Telegram":    {"t.me"},
	"Komunitas":   {"linux.do", "www.nodeloc.com", "www.nodeseek.com", "www.v2ex.com", "onehack.st"},
}

// Bare "pass", "trial", and durations also describe code reviews, tests
// and ordinary usage. Require an access phrase near the product name.
const (
	claudeProduct = `\bclaude(?:ai|code|pro)?\b`
	guestAccess   = `\b(?:guest[ -]?pass(?:es)?|invites?|free week|week (?:of|for) free|pases?|invitaciones|convites?|invitations?|semana gratis|` +
		`(?:free|gratis|(?:7|seven|tujuh)[ -]?(?:d|days?|hari)) trial|trial (?:gratis|(?:7|seven|tujuh)[ -]?(?:d|days?|hari))|` +
		`(?:7[ -]?(?:days?|hari|d[ií]as)|seminggu) (?:gratis|free)|slot gratis)\b`
)

var (
	postURL      = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(https://[^\s\p{Z}<>"'\x60“”\])，。！、；」）]+)|(?:^|[^A-Za-z0-9._@/-])(claude\.ai/[^\s\p{Z}<>"'\x60“”\])，。！、；」）]+)`)
	referralPath = regexp.MustCompile(`^/referral/([A-Za-z0-9_-]{8,128})/?$`)
	struck       = regexp.MustCompile(`(?s)~~.*?~~`)
	unavailable  = regexp.MustCompile(`(?i)\b(?:` +
		`all (?:\d+ )?(?:(?:guest )?passes )?(?:(?:are|have been|already) )?(?:gone|claimed|used|taken|redeemed)|` +
		`already (?:gone|claimed|used|taken|redeemed)|none left|no (?:more )?passes left|0 (?:passes )?left|no longer valid|expired|sold out|` +
		`(?:sudah|udah) (?:habis|abis|diambil semua|diklaim|terpakai)|habis semua|sisa 0|ludes|` +
		`jual|dijual|wts|selling|for sale|scam\w*|penipu\w*` +
		`|agotad[oa]s?|vend[oa]|se acabaron|esgotad[oa]s?|vendendo|expirad[oa]s?|vendu|terjual` +
		`)\b|épuisés?|已[发送领抢用]完|已失效|已过期|已送出|领完了|出售|有偿|配布終了|終了しました|закончились|продам|đã hết|hết lượt|หมดแล้ว|마감|소진|tükendi|pass(?:es)? (?:are )?gone|these are gone`)
	promotional = regexp.MustCompile(`(?i)\b(?:` +
		`promo(?:si|tion|tional|code)?|diskon|discounts?|coupons?|kupon|voucher|cashback|affiliate|afiliasi|sponsored|paid partnership|` +
		`beli|harga|murah|berbayar|sewa|reseller|garansi|order (?:now|via)|buy now|for only|dm (?:for )?(?:price|harga)|` +
		`(?:rp\.?|idr|usd)\s*[1-9]\d*(?:k|rb|ribu)?|[1-9]\d*(?:k|rb|ribu) (?:aja|per|only)|\d+\s*%\s*(?:off|discount)|` +
		`link (?:in|di) (?:my )?bio|(?:follow|like|retweet|repost|rt|subscribe|tag) (?:me |us )?(?:first|dulu|to (?:get|claim|win)|(?:and|&|\+) (?:rt|like|follow|share|retweet|repost|tag))|` +
		`(?:join|gabung) (?:my |our |the )?(?:channel|grup|group|discord|telegram)|(?:use|pakai) (?:my |our )?(?:promo )?(?:kode|code) (?:for|to save)` +
		`)\b|#ad\b|[$€£₹]\s*[1-9]\d*|限时优惠|折扣|代充|低价|出租|求购|싸게 판매|판매합니다|ขาย|bán (?:tài khoản|pass)|satılık|jualin`)
	// Only exempt the disclosure itself. A second price or sales pitch still blocks the post.
	// The reward is 10 in the sharer's currency, so a bare $10, €10 or £10 is one in any language.
	disclosure = regexp.MustCompile(`(?i)\b(?:(?:gets?|got|receives?|earns?) (?:an? )?[$€£₹]\s?[0-9]+(?:[.,][0-9]{2})?|(?:auto[- ]?renews?|automatically renews?) (?:at |for )?[$€£₹][0-9]+(?:\.[0-9]{2})?(?:/month| per month|/mo)\b)|[$€£₹]\s?10(?:[.,]?(?:$|[^0-9.,]))|[$€£₹][0-9]+\s*(?:分?の)?(?:使用|利用|Duet ?)?クレジット`)
	passRequest = regexp.MustCompile(`(?i)\b(?:` +
		`looking for|(?:can|could) (?:i (?:get|have|borrow)|(?:you|anyone|someone) (?:give|send|share|dm|spare))|does anyone have|anyone (?:have|got|willing to)|i (?:want (?:a|an|one)|need)|please share|` +
		`share dong|minta|nyari|cari|butuh|siapa (?:(?:yang|yg) )?punya|ada (?:(?:yang|yg) )?(?:punya|mau bagi)|how to get|cara (?:dapat|dapet)` +
		`|busco|alguien tiene|preciso de|procuro|je cherche|quelqu.un a|anyone spare` +
		`|dicari|tolong kirim|xin (?:một |1 )?(?:pass|link)|preciso de um|me regalan|arayan` +
		`)\b|求|谁有|哪位.*有|ください|(?:パス|リンク|コード|招待|枠)\s?(?:が|を)?\s?(?:欲しい|ほしい)|ищу|у кого есть|있으신|부탁|ขอหน่อย|ใครมี|cho mình xin|arıyorum`)
	claudeName = regexp.MustCompile(`(?i)` + claudeProduct)
	passTerms = regexp.MustCompile(`(?i)` + claudeProduct + `[^.!?;]{0,36}` + guestAccess + `|` + guestAccess + `[^.!?;]{0,36}` + claudeProduct +
		`|\b(?:(?:\d+|spare|extra|free) claude (?:pro )?passes|(?:passes|pass) (?:for )?claude(?: pro)?|claude (?:pro )?pass(?:es)? (?:left|available)|slot claude gratis)\b` +
		`|周卡|[七7]\s*天(?:免费|试用|体验)|体验[码卡]|體驗卡|一周免费|免费[一1七7][周天]|招待枠|ゲストパス|無料体験|гостев(?:ой|ых) пропуск|инвайт` +
		`|초대권|게스트 패스|무료 체험|ฟรี\s*7\s*วัน|สิทธิ์|dùng thử|7 ngày miễn phí|davetiye|ücretsiz deneme|essai gratuit|teste grátis|undangan gratis|trial seminggu`)
	offerTerms = regexp.MustCompile(`(?i)\b(?:` +
		`i (?:have|got)|i['’]ve got|giving away|sharing|here(?:['’]s| is)|on me|passes (?:left|available)|fcfs|first come|grab|invites? left|` +
		`anyone (?:need|want)|who (?:needs|wants)|dm me for|link (?:below|di|ini)|bagi(?:in)?|berbagi|share|ambil|monggo|silakan|` +
		`siapa (?:cepat|mau)|sikat|sisa|(?:ada|punya) (?:\d+ )?(?:slot|pass|guest pass)|ada (?:(?:yang|yg) )?mau` +
		`|regalo|comparto|tengo|estou dando|tenho|distribuindo|je donne|je partage|gue bagi|gw bagi|ngasih|bagikan` +
		`|gas ambil|sisa undangan|nih ambil|gue kasih|gw kasih|take one|grab yours|up for grabs|pases disponibles|partilho|j['’]ai|je vous offre` +
		`)\b|随意领取|请大家领取|免费邀请|分享给|发个免费|送|自取|配布中|先着|раздаю|дарю|나눔|공유합니다|แจก|chia sẻ|tặng|paylaşıyorum|veriyorum`)
	directOffer = regexp.MustCompile(`(?i)\b(?:free week (?:of|for) claude|dm me for free claude (?:pro )?access|(?:ada|siapa) (?:(?:yang|yg) )?mau akses claude (?:pro )?gratis|` +
		`(?:bagi(?:in)?|berbagi|sharing|giving away|grab|sikat) (?:a |trial )?(?:claude (?:pro )?(?:7[ -]?(?:days?|d|hari)|seminggu)|(?:7[ -]?(?:days?|d|hari)|seminggu) (?:of )?claude))\b|招待リンク`)
	// Offers can read like requests: お使いください, 欲しい人, anyone looking for, yang butuh, 有需求的自取.
	politeOffer = regexp.MustCompile(`(?:お?使い|ご?利用|ご?活用|お?試し|お?受け?取り|ご?登録|(?:使っ|触っ|試し|利用し|活用し|登録し|受け?取っ|思っ)(?:て(?:おいて)?|といて)|てみて)\s?(?:ください|下さい)|欲しい(?:人|方)` +
		`|(?i:\b(?:anyone|anybody|those|people|whoever|you(?:['’]re| are)?)(?: who(?:['’]s| is| are)?)? looking for\b|\b(?:yang|yg|siapa(?: aja)?) (?:lagi |masih )?(?:butuh|cari|nyari|minta)\b)|需求|要求|追求|有需要`)
)

// Most stream posts have no relevant text or metadata. Skip URL parsing and
// regular expressions unless a Claude mention or a platform wrapper is possible.
func signalHint(s string) bool {
	for i := 0; i+len("claude") <= len(s); i++ {
		switch s[i] {
		case 'c', 'C':
			if strings.EqualFold(s[i:i+len("claude")], "claude") {
				return true
			}
		case 'l', 'L':
			if (s[i+1] == '.' || s[i+2] == '.') && (hasFoldPrefix(s[i:], "l.threads.") || hasFoldPrefix(s[i:], "l.facebook.") || hasFoldPrefix(s[i:], "lm.facebook.")) {
				return true
			}
		}
	}
	return false
}

func hasFoldPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func safeURL(raw string) *url.URL {
	if strings.ContainsAny(raw, " \\") {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" {
		return nil
	}
	host := u.Hostname()
	if host == "" || (u.Host != host && u.Host != host+":443") {
		return nil
	}
	u.Host = strings.ToLower(host)
	if u.Path == "" {
		u.Path = "/"
	}
	return u
}

// Only unwrap known platform metadata, once. Never fetch links from posts.
func referral(raw string) string {
	if hasFoldPrefix(raw, "claude.ai/") {
		raw = "https://" + raw
	}
	u := safeURL(raw)
	if u == nil {
		return ""
	}
	switch u.Host {
	case "l.threads.com", "l.threads.net", "l.facebook.com", "lm.facebook.com":
		u = safeURL(u.Query().Get("u"))
	}
	if u == nil || u.Host != "claude.ai" {
		return ""
	}
	if m := referralPath.FindStringSubmatch(u.EscapedPath()); m != nil {
		return m[1]
	}
	return ""
}

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func textOffer(text string) bool {
	return directOffer.MatchString(text) || passTerms.MatchString(text) && offerTerms.MatchString(text)
}

func candidate(p post, now time.Time) *item {
	it, _ := classify(p, now)
	return it
}

func classify(p post, now time.Time) (*item, string) {
	age := now.Sub(p.at)
	if p.at.IsZero() || age < -30*time.Second || age >= indexAge || now.Sub(windowStart(p.at, p.arrived)) >= staleAge {
		return nil, "usia"
	}
	originalText := p.text
	if strings.Contains(originalText, "referral") || strings.ContainsAny(originalText, "\u200b\u200c\u200d\ufeff\u2060") {
		p.text = normalizePass(originalText)
	}
	hint := signalHint(p.text)
	if !hint && len(p.links) == 0 {
		return nil, "pola"
	}
	text := p.text
	// Only Markdown renders ~~ as a strike; elsewhere it is decoration.
	if (p.source == "Reddit" || p.source == "V2EX") && strings.Contains(text, "~~") {
		text = struck.ReplaceAllString(text, " ")
	}
	var codes []string
	unique := make(map[string]bool)
	add := func(raw string) {
		// Bound untrusted lists so even a post full of odd codes (shown
		// twice in the warning) stays within Telegram's 4096-char limit.
		if len(codes) == 12 {
			return
		}
		if code := referral(raw); code != "" && !unique[code] {
			unique[code] = true
			codes = append(codes, code)
		}
	}
	for _, link := range p.links {
		if len(text) != len(p.text) && strings.Contains(originalText, link) && !strings.Contains(text, normalizePass(link)) {
			continue
		}
		if signalHint(link) {
			add(link)
		}
	}
	if !hint && len(codes) == 0 {
		return nil, "pola"
	}
	// Match intent in prose, not in a URL's path, code or tracking parameters.
	if strings.Contains(text, "://") || strings.Contains(text, "/referral/") {
		var prose strings.Builder
		pos := 0
		for _, m := range postURL.FindAllStringSubmatchIndex(text, -1) {
			start, end := m[2], m[3]
			if start < 0 {
				start, end = m[4], m[5]
			}
			// Codes are ASCII: a glued word, emphasis or strike ends the link and stays prose.
			if i := strings.IndexFunc(text[start:end], func(r rune) bool { return r == '*' || r == '~' || r >= utf8.RuneSelf && r != '…' }); i >= 0 {
				end = start + i
			}
			link := text[start:end]
			raw := strings.TrimRight(link, ".,;:!?")
			if !strings.HasSuffix(raw, "…") && !strings.Contains(link[len(raw):], "...") {
				add(strings.ReplaceAll(raw, `\_`, "_"))
			}
			prose.WriteString(text[pos:start])
			pos = end
		}
		if pos > 0 {
			prose.WriteString(text[pos:])
			text = prose.String()
		}
	}
	if claudeName.MatchString(text) {
		for _, m := range codeLabel.FindAllStringSubmatch(text, 12) {
			add("claude.ai/referral/" + m[1])
		}
		if len(codes) == 0 && !textOffer(text) {
			return nil, "pola"
		}
	} else if len(codes) == 0 {
		return nil, "pola"
	}
	if unavailable.MatchString(text) {
		return nil, "habis"
	}
	if passRequest.MatchString(text) && passRequest.MatchString(politeOffer.ReplaceAllString(text, " ")) {
		return nil, "minta"
	}
	if len(codes) != 0 && strings.ContainsAny(text, "$€£₹") {
		text = disclosure.ReplaceAllString(text, " ")
	}
	if promotional.MatchString(text) {
		return nil, "iklan"
	}
	u := safeURL(p.url)
	if u == nil {
		return nil, "url"
	}
	if p.source == "RSS" {
		if !strings.EqualFold(u.Host, p.feedHost) {
			return nil, "url"
		}
	} else if !slices.Contains(postHosts[p.source], u.Host) {
		return nil, "url"
	}
	original := u.String()
	if len(original) > 2048 {
		return nil, "url"
	}
	it := &item{source: p.source, url: original, at: p.at, arrived: p.arrived, codes: codes}
	// A later edit with actual codes must alert even after a text-only offer.
	if len(codes) == 0 {
		it.keys = []string{digest(it.url)}
	} else {
		it.keys = make([]string, len(codes))
		for i, code := range codes {
			it.keys[i] = digest(code)
		}
	}
	return it, ""
}

// Another source may have delivered part of this post while it was queued.
func unseen(it item, seen map[string]int64) *item {
	first := slices.IndexFunc(it.keys, func(key string) bool {
		_, found := seen[key]
		return found
	})
	if first < 0 {
		return &it
	}
	keys, codes := it.keys[:first:first], it.codes[:first:first]
	for i := first + 1; i < len(it.keys); i++ {
		if _, found := seen[it.keys[i]]; !found {
			keys = append(keys, it.keys[i])
			codes = append(codes, it.codes[i])
		}
	}
	if len(keys) == 0 {
		return nil
	}
	it.keys, it.codes = keys, codes
	return &it
}

func notification(it item, now time.Time) message {
	age := now.Sub(it.at)
	elapsed, unit := max(age, 0)/time.Second, "dtk"
	switch {
	case elapsed >= 2*3600: // A Google Alerts entry can be hours old.
		elapsed, unit = elapsed/3600, "jam"
	case elapsed >= 120:
		elapsed, unit = elapsed/60, "mnt"
	}
	signal := "Tawaran tanpa URL terdeteksi."
	n := min(5, len(it.codes))
	rows := make([][]button, 0, n+2)
	if n > 0 {
		var odd []string
		for _, code := range it.codes {
			if !usualCode(code) {
				odd = append(odd, code)
			}
		}
		signal = "Kode: " + strings.Join(it.codes, ", ")
		if len(odd) > 0 {
			signal += " (format janggal: " + strings.Join(odd, ", ") + "; kemungkinan palsu)"
		}
		// Rebuild from the validated code, never from the raw referral URL.
		for i, code := range it.codes[:n] {
			label := "Buka pass"
			if n > 1 {
				label = fmt.Sprintf("Buka pass %d", i+1)
			}
			rows = append(rows, []button{{Text: label, URL: "https://claude.ai/referral/" + code}})
		}
	}
	rows = append(rows, []button{{Text: "Buka postingan asli", URL: it.url}})
	source := it.source
	if strings.HasSuffix(it.route, alertSuffix) {
		source += " · entri Google Alerts"
	} else if it.source == "Threads" && (it.route == "Threads (Fediverse)" || it.route == "Mastodon") {
		source += " · Fediverse"
	}
	rows = append(rows, feedbackButtons)
	rank := priority(it.codes)
	return message{
		Text:  fmt.Sprintf("%s · %s · %d %s lalu\nClaude · %s\nDurasi dan sisa kuota belum terverifikasi.", priorityLabel[rank], source, elapsed, unit, signal),
		Reply: &markup{Rows: rows}, Preview: &preview{Disabled: true}, Protect: true, Silent: rank != directPass,
	}
}
