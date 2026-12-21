package main

import (
	"crypto/sha256"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func signalFixture() post {
	return post{
		source: "Threads", url: "https://www.threads.com/@test/post/xyz",
		at: time.Date(2026, time.October, 1, 10, 0, 0, 0, time.UTC),
	}
}

func requireSignal(t *testing.T, p post) *item {
	t.Helper()
	it := candidate(p, p.at)
	if it == nil {
		t.Fatalf("missed candidate: %+v", p)
	}
	return it
}

func TestSignalCanonicalReferrals(t *testing.T) {
	p := signalFixture()
	const link = "https://claude.ai/referral/aB0-cD_e12"
	p.text = "Gas (" + link + ")."
	base := requireSignal(t, p)
	if !slices.Equal(base.keys, []string{fmt.Sprintf("%x", sha256.Sum256([]byte("aB0-cD_e12")))}) {
		t.Fatalf("expected SHA-256 of the case-sensitive code, got %v", base.keys)
	}
	for _, host := range []string{"l.threads.com", "l.threads.net", "l.facebook.com", "lm.facebook.com"} {
		p.text = "https://" + host + "/?u=" + url.QueryEscape(link+"?s=duet&e=android_chat") + "&e=other"
		if got := requireSignal(t, p); !slices.Equal(got.keys, base.keys) {
			t.Errorf("wrapper %s changed keys: %v", host, got.keys)
		}
	}
	p.links = []string{p.text, link + "?s=ios", strings.ToLower(link)}
	p.text = "领取：CLAUDE.ai/referral/aB0-cD_e12。"
	got := requireSignal(t, p)
	if !slices.Equal(got.codes, []string{"aB0-cD_e12", "ab0-cd_e12"}) || got.keys[0] != base.keys[0] || got.keys[1] == got.keys[0] {
		t.Fatalf("lost code order, deduplication or case: %+v", got)
	}
	p.source, p.url, p.links = "V2EX", "https://www.v2ex.com/t/123", nil
	if got := requireSignal(t, p); !slices.Equal(got.keys, base.keys) {
		t.Errorf("unexpected keys for punctuated bare URL: %v", got.keys)
	}
	for _, p.text = range []string{
		"1.https://claude.ai/referral/aB0-cD_e12", "链接:https://claude.ai/referral/aB0-cD_e12先到先得",
		"**https://claude.ai/referral/aB0-cD_e12**", `https://claude.ai/referral/aB0-cD\_e12`,
	} {
		if got := requireSignal(t, p); !slices.Equal(got.keys, base.keys) {
			t.Errorf("lost glued or escaped link %q: %v", p.text, got.keys)
		}
	}
}

func TestSignalRejectsUnsafeReferrals(t *testing.T) {
	p := signalFixture()
	const link = "https://claude.ai/referral/aB0-cD_e12"
	for _, raw := range []string{
		"https://claude.ai.example/referral/aB0-cD_e12", "https://evil.test/?q=" + link,
		"https://evil.test@claude.ai/referral/aB0-cD_e12", "https://claude.ai@evil.test/referral/aB0-cD_e12",
		"https://claude.ai:8443/referral/aB0-cD_e12", "http://claude.ai/referral/aB0-cD_e12",
		"https://claude.ai/referral/abcd…", "https://claude.ai/referral/", "https://claude.ai/referral/1234567",
		"https://claude.ai/share/aB0-cD_e12", link + "/extra", link + "%2F", link + "…", link + "...",
		"https://l.threads.com.evil.test/?u=" + url.QueryEscape(link),
		"https://l.facebook.com/?u=" + url.QueryEscape("https://l.threads.com/?u="+url.QueryEscape(link)),
		"https://t.co/abc",
	} {
		p.text, p.links = raw, []string{raw}
		if it := candidate(p, p.at); it != nil {
			t.Errorf("accepted unsafe or incomplete link %q: %+v", raw, it)
		}
	}
}

func TestSignalOriginalPostHosts(t *testing.T) {
	p := signalFixture()
	p.text = "https://claude.ai/referral/NS6KRleuZQ"
	for _, tc := range []struct {
		source, address, feedHost string
		ok                        bool
	}{
		{"Bluesky", "https://bsky.app/profile/did:plc:abc/post/xyz", "", true},
		{"Mastodon", "https://mastodon.social/@alice@example.org/123", "", true},
		{"X", "https://x.com/i/status/2251799813685248001", "", true},
		{"Facebook", "https://www.facebook.com/post/xyz", "", true},
		{"Threads", "https://threads.net/@test/post/xyz", "", true},
		{"Hacker News", "https://news.ycombinator.com/item?id=123", "", true},
		{"Threads", "https://www.threads.com.evil.test/", "", false},
		{"X", "https://x.com@evil.test/", "", false},
		{"Reddit", "https://evil.test@www.reddit.com/", "", false},
		{"X", "https://x.com:8443/", "", false},
		{"X", "https://blog.example/post/123", "blog.example", false},
		{"Unknown", "https://x.com/", "x.com", false},
		{"RSS", "https://Blog.Example:443/post/123", "blog.example", true},
		{"RSS", "https://blog.example/post/123", "", false},
		{"RSS", "https://blog.example/post/123", "blog.example:443", false},
		{"RSS", "https://blog.example/post/123", "example", false},
		{"RSS", "https://blog.example.evil.test/post/123", "blog.example", false},
		{"RSS", "https://evil.test@blog.example/post/123", "blog.example", false},
		{"RSS", "http://blog.example/post/123", "blog.example", false},
	} {
		p.source, p.url, p.feedHost = tc.source, tc.address, tc.feedHost
		if it := candidate(p, p.at); (it != nil) != tc.ok {
			t.Errorf("source validation for %+v: %+v", tc, it)
		}
	}
}

func TestSignalTextOffersAndEdits(t *testing.T) {
	p := signalFixture()
	for _, text := range []string{
		"I have 3 Claude guest passes left, FCFS", "Punya 2 guest pass Claude, silakan DM",
		"I have 3 Claude passes left", "Anyone need a Claude invite?", "Giving away my guest passes for Claude",
		"Free week of Claude Pro", "DM me for free Claude access", "Ada yang mau akses Claude gratis?",
		"Bagi Claude Pro 7 hari", "Sharing a 7-day trial for Claude", "Bagi 2 guest pass Claude, siapa cepat",
		"Masih ada slot Claude gratis", "送Claude体验码", "Claude 招待リンク", "Claude 周卡，随意领取",
		"I have 3 guest passes for Claude Pro https://t.co/abc",
	} {
		p.text = text
		it := requireSignal(t, p)
		if len(it.codes) != 0 || !slices.Equal(it.keys, []string{fmt.Sprintf("%x", sha256.Sum256([]byte(p.url)))}) {
			t.Errorf("text offer should key on original URL alone: %+v", it)
		}
	}
	it := requireSignal(t, p)
	m := notification(*it, p.at)
	if !strings.Contains(m.Text, "Tawaran tanpa URL terdeteksi.") || !m.Silent || !reflect.DeepEqual(m.Reply.Rows, [][]button{{{Text: "Buka postingan asli", URL: p.url}}, feedbackButtons}) {
		t.Fatalf("unexpected text-only message: %+v", m)
	}
	seen := map[string]int64{it.keys[0]: p.at.UnixMilli()}
	p.links = []string{"https://claude.ai/referral/NS6KRleuZQ"}
	if unseen(*it, seen) != nil || unseen(*requireSignal(t, p), seen) == nil {
		t.Error("a duplicate offer must be silent, but a later edit with a link must alert")
	}
}

func TestSignalNotAnOffer(t *testing.T) {
	p := signalFixture()
	for _, text := range []string{
		"Giving away my guest passes", "Anyone need an invite?", "I have Claude Pro access",
		"Anyone got a spare Claude guest pass? Please share", "Ada yg punya Claude guest pass? Share dong",
		"Looking for a free week of Claude Pro", "Can anyone DM me for Claude access?",
		"求送Claude体验码", "Claude 招待リンクください",
		"DM me for Claude access", "Ada yang mau akses Claude?",
		"If you want Claude Code to run a structured review pass over its own diff, here's a code review skill",
		"I have a Claude Conjectures question about verification and wet lab bench trial stuff",
		"I have used Claude for 7 days", "Here is my first pass at a Claude plugin",
		"Here is how Claude passes tests", "I have a new slot for the Claude workshop",
		"Sharing my free trial of a design editor. It now integrates with Claude",
		"I have 2 Claude guest passes, follow me to claim", "Promo Claude Pro, free week of Claude",
	} {
		p.text = text
		if it := candidate(p, p.at); it != nil {
			t.Errorf("accepted non-offer %q", text)
		}
	}
	for _, text := range []string{
		"Jual Claude 7 hari", "All claimed!", "All 3 have been claimed.", "Already claimed", "All gone",
		"No more passes left", "expired", "Sudah habis", "已发完 Claude 周卡", "PSA: akun ini scam, jangan transfer.",
	} {
		p.text = text + " https://claude.ai/referral/aB0-cD_e12"
		if it := candidate(p, p.at); it != nil {
			t.Errorf("accepted unavailable or suspicious post %q", text)
		}
	}
}

func TestSignalCommercialIntentWithReferral(t *testing.T) {
	p := signalFixture()
	const link = "https://claude.ai/referral/NS6KRleuZQ"
	for _, text := range []string{
		"PROMO Claude Pro Rp25.000", "Claude Pro private 15rb aja", "Claim free trial, 50% off",
		"Claude Pro Rp15k", "Like + repost to enter",
		"Claude for only $9 per month", "Join my Telegram for your free guest pass",
		"#ad Try Claude now", "Follow & RT to win a Claude pass", "Ada yg punya pass seperti ini?",
		"Claude guest pass code: NS6KRleuZQ · beli paket murah", "Claudeの招待リンク送ってください",
		"招待リンク欲しいです", "I'm looking for a pass like this", "求一个Claude体验码，要求不高",
	} {
		for _, metadata := range []bool{false, true} {
			p.text, p.links = text+" "+link, nil
			if metadata {
				p.text, p.links = text, []string{link}
			}
			if it := candidate(p, p.at); it != nil {
				t.Errorf("sent promotion or request %q (metadata=%t)", text, metadata)
			}
		}
	}
	p.links = nil
	for _, text := range []string{
		"", "I want to share a spare guest pass", "Gratis, tidak perlu kartu", "Nih, ambil aja",
		"よかったらお使いください！(先着3名)", "欲しい人いたらどうぞ", "誰か使っといてください", "興味ある方はぜひ活用してみてください",
		"Share Claude Code and earn $10 in usage credits", "毎週$500分のDuetクレジットが無料で付きます",
		"ゲストパス 1 枚につき、Pro プランを 1 週間ご利用いただけます。ご友人がサブスクリプションに登録すると、$10 分の使用クレジットを受け取れます。",
		"If they subscribe, you’ll get €10 of usage credits", "I'd get £10 if you sub. Win-win", "dostanę €10 🥺", "$10のクレジットが付いているかも",
		"For anyone looking for a guest pass", "Yang butuh silakan ambil", "有需求的自取，领取要求：绑卡", "欲しい形に近づけてくれる",
	} {
		p.text = text + " " + link + "?promo=discount"
		if got := requireSignal(t, p); !slices.Equal(got.codes, []string{"NS6KRleuZQ"}) {
			t.Errorf("lost a legitimate referral: %+v", got)
		}
	}
}

func TestSignalStruckPasses(t *testing.T) {
	p := signalFixture()
	p.source, p.url = "Reddit", "https://www.reddit.com/r/claude/comments/abc/"
	const old = "https://claude.ai/referral/aB0-cD_e12?s=claude_ai"
	p.text, p.links = "~~3 guest passes here~~ ~~"+old+"~~", []string{old}
	if candidate(p, p.at) != nil {
		t.Fatal("accepted a struck pass")
	}
	p.text += " https://claude.ai/referral/NS6KRleuZQ"
	if got := requireSignal(t, p); !slices.Equal(got.codes, []string{"NS6KRleuZQ"}) {
		t.Fatalf("expected only the unstruck code: %+v", got)
	}
	p.text, p.links = "~~Free week of Claude Pro~~", nil
	if candidate(p, p.at) != nil {
		t.Fatal("accepted a struck offer")
	}
	// Outside Markdown, ~~ is decoration.
	p = signalFixture()
	p.text = "Claude 招待リンク~~ ~~https://claude.ai/referral/NS6KRleuZQ~~"
	if got := requireSignal(t, p); !slices.Equal(got.codes, []string{"NS6KRleuZQ"}) {
		t.Fatalf("decoration hid a pass: %+v", got)
	}
}

func TestSignalAgeBoundaries(t *testing.T) {
	p := signalFixture()
	p.text = "https://claude.ai/referral/aB0-cD_e12"
	for _, tc := range []struct {
		age    time.Duration
		label  string
		silent bool
	}{
		{-30 * time.Second, "0 dtk", true}, {119999 * time.Millisecond, "119 dtk", true},
		{2 * time.Minute, "2 mnt", true}, {3 * time.Minute, "3 mnt", true},
		{181 * time.Second, "3 mnt", true}, {staleAge - time.Millisecond, "29 mnt", true},
	} {
		now := p.at.Add(tc.age)
		it := candidate(p, now)
		if it == nil {
			t.Fatalf("rejected post aged %v", tc.age)
		}
		if m := notification(*it, now); m.Silent != tc.silent || !strings.Contains(m.Text, tc.label+" lalu") {
			t.Errorf("unexpected notification at %v: %+v", tc.age, m)
		}
	}
	now := p.at
	for _, at := range []time.Time{{}, now.Add(31 * time.Second), now.Add(-staleAge), now.Add(-1801 * time.Second)} {
		p.at = at
		if candidate(p, now) != nil {
			t.Errorf("accepted invalid time %v", at)
		}
	}
}

func TestSignalLateDirectPassKeepsNormalNotification(t *testing.T) {
	p := signalFixture()
	p.source, p.url = "X", "https://x.com/i/status/123"
	for _, age := range []time.Duration{9 * time.Minute, 19 * time.Minute, 26 * time.Minute, staleAge - time.Nanosecond} {
		now := p.at.Add(age)
		for _, tc := range []struct {
			text   string
			silent bool
		}{
			{"https://claude.ai/referral/NS6KRleuZQ", false},
			{"https://claude.ai/referral/12345678 https://claude.ai/referral/NS6KRleuZQ", false},
			{"https://claude.ai/referral/12345678", true},
			{"I have 3 Claude guest passes", true},
		} {
			p.text = tc.text
			it := candidate(p, now)
			if it == nil || notification(*it, now).Silent != tc.silent {
				t.Errorf("wrong notification mode for %q at %v", tc.text, age)
			}
		}
	}
}

func TestSignalMetadataNotification(t *testing.T) {
	p := signalFixture()
	p.source, p.url, p.text = "Bluesky", "https://bsky.app/profile/did:plc:abc/post/xyz", "Nih! <untrusted>"
	const link = "https://claude.ai/referral/NS6KRleuZQ"
	p.links = []string{link + "?s=duet&e=web_menu#fragment"}
	m := notification(*requireSignal(t, p), p.at.Add(1234*time.Millisecond))
	want := [][]button{{{Text: "Buka pass", URL: link}}, {{Text: "Buka postingan asli", URL: p.url}}, feedbackButtons}
	if !reflect.DeepEqual(m.Reply.Rows, want) || m.Silent || !m.Protect || m.Preview == nil || !m.Preview.Disabled {
		t.Fatalf("unsafe buttons or message options: %+v", m)
	}
	if !strings.Contains(m.Text, "NS6KRleuZQ") || strings.Contains(m.Text, "janggal") || strings.Contains(m.Text, "<untrusted>") {
		t.Errorf("unexpected notification text: %q", m.Text)
	}
	p.links = append(p.links, "https://claude.ai/referral/aB0-cD_e12")
	for i := range 5 {
		p.links = append(p.links, fmt.Sprintf("https://claude.ai/referral/NS6KRleu%dQ", i))
	}
	m = notification(*requireSignal(t, p), p.at)
	if len(m.Reply.Rows) != 7 || m.Reply.Rows[5][0].URL != p.url || !strings.Contains(m.Text, "format janggal: aB0-cD_e12; kemungkinan palsu") {
		t.Fatalf("expected warning, five passes and original: %+v", m)
	}
	for i, row := range m.Reply.Rows[:5] {
		if row[0].Text != fmt.Sprintf("Buka pass %d", i+1) || row[0].URL != strings.Split(p.links[i], "?")[0] {
			t.Errorf("unexpected pass button %d: %+v", i+1, row)
		}
	}
}

func TestSignalUnseenMixed(t *testing.T) {
	p := signalFixture()
	const next = "https://claude.ai/referral/NS6KRleuZQ"
	p.links = []string{"https://claude.ai/referral/aB0-cD_e12", next}
	mixed := requireSignal(t, p)
	seen := map[string]int64{mixed.keys[0]: p.at.UnixMilli()}
	fresh := unseen(*mixed, seen)
	p.links = []string{next}
	if !reflect.DeepEqual(fresh, requireSignal(t, p)) {
		t.Fatalf("expected only the second code and its key, got %+v", fresh)
	}
	want := [][]button{{{Text: "Buka pass", URL: next}}, {{Text: "Buka postingan asli", URL: p.url}}, feedbackButtons}
	if m := notification(*fresh, p.at); !reflect.DeepEqual(m.Reply.Rows, want) {
		t.Fatalf("unexpected new pass buttons: %+v", m.Reply.Rows)
	}
	seen[fresh.keys[0]] = p.at.Add(time.Minute).UnixMilli()
	if unseen(*mixed, seen) != nil || seen[mixed.keys[0]] != p.at.UnixMilli() || len(mixed.keys) != 2 {
		t.Error("duplicate redelivered, prior timestamp extended or original item mutated")
	}
}
