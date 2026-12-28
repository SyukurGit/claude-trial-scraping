package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var postHosts = map[string][]string{
	"Bluesky":  {"bsky.app"},
	"X":        {"x.com"},
	"Threads":  {"www.threads.com", "threads.com", "www.threads.net", "threads.net"},
	"Facebook": {"www.facebook.com", "facebook.com"},
	"Reddit":   {"www.reddit.com"},
	"note.com": {"note.com"},
}

// Never request a destination from an untrusted post. Normalize only the
// referral path; safeURL and referral still validate the complete token.
var (
	invisible  = strings.NewReplacer("\u200b", "", "\u200c", "", "\u200d", "", "\ufeff", "", "\u2060", "")
	spacedPath = regexp.MustCompile(`(?i:claude)\s*(?:[.．。]|\[\.\]|\((?i:dot)\)|\[(?i:dot)\]|\s+(?i:dot)\s+)\s*(?i:ai)\s*[/／]\s*referral\s*[/／]\s*`)
	splitCode  = regexp.MustCompile(`claude\.ai/referral/([A-Za-z0-9_-](?:[ \t]{0,3}[A-Za-z0-9_-]){8}[ \t]{0,3}[AQgw])(?:$|[\s?#.,;:!，。)\]])`)
	codeLabel  = regexp.MustCompile(`(?i:\b(?:referral|guest pass|pass|invite) (?:code|kode)|\bkode (?:referral|guest pass|pass)|邀请码|招待コード)\s*[:：=]\s*([A-Za-z0-9_-]{9}[AQgw])(?:$|[\s.,;!，。])`)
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
	// Claude's own price, named to show what a pass is worth, is no pitch either, nor is a hashtag.
	disclosure = regexp.MustCompile(`(?i)\b(?:(?:gets?|got|receives?|earns?) (?:an? )?[$€£₹]\s?[0-9]+(?:[.,][0-9]{2})?|(?:auto[- ]?renews?|automatically renews?) (?:at |for )?[$€£₹][0-9]+(?:\.[0-9]{2})?(?:/month| per month|/mo)\b)|[$€£₹]\s?10(?:[.,]?(?:$|[^0-9.,]))|[$€£₹][0-9]+\s*(?:分?の)?(?:使用|利用|Duet ?)?クレジット` +
		`|\b(?:worth|valued at|normally|usually|regularly|senilai|biasanya|harga (?:normal|asli)(?:nya)?):? (?:around |about |sekitar )?(?:[$€£₹]|rp\.?)\s?[0-9][0-9.,]*(?:k|rb|ribu)?` +
		`|[$€£]\s?(?:17|18|20|100|200)(?:[.,]00)?\s?(?:/ ?(?:month|mo|bulan|bln)|(?:per|a) month|per bulan|sebulan)\b|#coupons?\b`)
	// "Not selling", "belum habis" and 配布終了していたら (if it has run out) say the
	// opposite of the words they contain.
	denied = regexp.MustCompile(`(?i)\b(?:not|never|no|isn['’]t|aren['’]t|hasn['’]t|haven['’]t|belum|bukan|gak|ga|nggak|enggak|tidak|tanpa)(?: (?:been|yet|for|an?|pernah|perlu|usah|harus))? ` +
		`(?:expired|gone|claimed|used|taken|redeemed|sold out|sale|selling|scam|affiliate|coupons?|discounts?|promo|(?:di)?jual(?:an)?|beli|habis|diklaim|terpakai|penipuan)\b|配布終了[^。！!\n]{0,12}(?:たら|場合)`)
	// A count of what is left outweighs "already claimed": the link still works.
	remaining   = regexp.MustCompile(`(?i)\b[1-9]\d? (?:more |guest )?(?:pass(?:es)? |spots? |slots? |invites? |links? )?(?:still )?(?:left|remaining|available)\b|\b(?:sisa|tinggal|masih ada) [1-9]\d?\b|剩(?:下|余)?\s?[1-9]|残り\s?[1-9]|あと\s?[1-9]`)
	partlyUsed  = regexp.MustCompile(`(?i)\b(?:already (?:gone|claimed|used|taken|redeemed)|(?:sudah|udah) (?:habis|diklaim|terpakai))\b`)
	passRequest = regexp.MustCompile(`(?i)\b(?:` +
		`looking for|(?:can|could) (?:i (?:get|have|borrow)|(?:you|anyone|someone) (?:give|send|share|dm|spare))|does anyone have|anyone (?:have|got|willing to)|i (?:want|need) (?:an?|one|some|this|it|claude)|please share|` +
		`share dong|minta|nyari|cari|butuh|siapa (?:(?:yang|yg) )?punya|ada (?:(?:yang|yg) )?(?:punya|mau bagi)` +
		`|busco|alguien tiene|preciso de|procuro|je cherche|quelqu.un a|anyone spare` +
		`|dicari|tolong kirim|xin (?:một |1 )?(?:pass|link)|preciso de um|me regalan|arayan` +
		`)\b|\b(?:how to get|cara (?:dapat|dapet))[^.!?\n]*\?|求|谁有|哪位.*有|ください|(?:パス|リンク|コード|招待|枠)\s?(?:が|を)?\s?(?:欲しい|ほしい)|ищу|у кого есть|있으신|부탁|ขอหน่อย|ใครมี|cho mình xin|arıyorum`)
	claudeName = regexp.MustCompile(`(?i)\bclaude(?:ai|code|pro)?\b`)
	// Offers can read like requests: お使いください, ご注意ください, 欲しい人, anyone looking for, yang butuh, 有需求的自取.
	politeOffer = regexp.MustCompile(`(?:お?使い|ご?利用|ご?活用|お?試し|お?受け?取り|ご?登録|注意|確認|了承|ご覧|(?:使っ|触っ|試し|利用し|活用し|登録し|受け?取っ|思っ)(?:て(?:おいて)?|といて)|てみて)\s?(?:ください|下さい)|欲しい(?:人|方)` +
		`|(?i:\b(?:anyone|anybody|those|people|whoever|you(?:['’]re| are)?)(?: who(?:['’]s| is| are)?)? looking for\b|\blooking for (?:someone|somebody|anyone|people) (?:who (?:wants?|needs?|can use)|to (?:try|use|take))\b` +
		`|\b(?:yang|yg|siapa(?: aja)?|kalau|kalo|klo|jika|siapa tau|siapa tahu) (?:ada (?:yang |yg )?)?(?:lagi |masih )?(?:butuh|cari|nyari|minta)\b)|需求|要求|追求|请求|有需要`)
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

func normalizePass(text string) string {
	if strings.ContainsAny(text, "\u200b\u200c\u200d\ufeff\u2060") {
		text = invisible.Replace(text)
	}
	if !strings.Contains(text, "referral") || !strings.ContainsAny(text, " \t\n[（(．。／") {
		return text
	}
	text = spacedPath.ReplaceAllString(text, "claude.ai/referral/")
	return splitCode.ReplaceAllStringFunc(text, func(m string) string {
		if !strings.ContainsAny(m, " \t") {
			return m
		}
		// Keep the trailing delimiter, including a space before the next word.
		end := len(m)
		if m[end-1] == ' ' || m[end-1] == '\t' {
			end--
		}
		return strings.ReplaceAll(strings.ReplaceAll(m[:end], " ", ""), "\t", "") + m[end:]
	})
}

// usualCode reports whether code looks like the ones Claude issues: seven
// bytes in unpadded base64url, whose last character has only four forms.
func usualCode(code string) bool {
	return len(code) == 10 && strings.ContainsRune("AQgw", rune(code[9]))
}

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// candidate returns an item only for a post that carries a referral code.
func candidate(p post, now time.Time) *item {
	it, _ := classify(p, now)
	return it
}

func classify(p post, now time.Time) (*item, string) {
	if age := now.Sub(p.at); p.at.IsZero() || age < -30*time.Second || age >= maxAge(p.source) {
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
	if p.source == "Reddit" && strings.Contains(text, "~~") {
		text = struck.ReplaceAllString(text, " ")
	}
	var codes []string
	unique := make(map[string]bool)
	add := func(raw string) {
		// Bound untrusted lists so a post full of codes stays within
		// Telegram's 4096-character limit.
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
	}
	if len(codes) == 0 {
		return nil, "pola"
	}
	text = denied.ReplaceAllString(text, " ")
	if remaining.MatchString(text) {
		text = partlyUsed.ReplaceAllString(text, " ")
	}
	if unavailable.MatchString(text) {
		return nil, "habis"
	}
	// An article with its author's own link never asks for one; its ください are instructions.
	if p.source != "note.com" && passRequest.MatchString(text) && passRequest.MatchString(politeOffer.ReplaceAllString(text, " ")) {
		return nil, "minta"
	}
	if promotional.MatchString(disclosure.ReplaceAllString(text, " ")) {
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
	it := &item{source: p.source, url: original, at: p.at, codes: codes, keys: make([]string, len(codes))}
	for i, code := range codes {
		it.keys[i] = digest(code)
	}
	return it, ""
}
