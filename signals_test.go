package main

import (
	"crypto/sha256"
	"fmt"
	"net/url"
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
	p.source, p.url, p.links = "Bluesky", "https://bsky.app/profile/did:plc:abc/post/xyz", nil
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
		{"X", "https://x.com/i/status/2251799813685248001", "", true},
		{"Facebook", "https://www.facebook.com/post/xyz", "", true},
		{"Threads", "https://threads.net/@test/post/xyz", "", true},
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

func TestSignalIgnoresOffersWithoutCode(t *testing.T) {
	p := signalFixture()
	for _, p.text = range []string{
		"I have 3 Claude guest passes left, FCFS", "Bagi 2 guest pass Claude, siapa cepat",
		"Free week of Claude Pro", "送Claude体验码", "I have 3 guest passes for Claude Pro https://t.co/abc",
	} {
		if it, reason := classify(p, p.at); it != nil || reason != "pola" {
			t.Errorf("offer without a code %q: %+v, %q", p.text, it, reason)
		}
	}
	// A later edit that adds the link still alerts.
	p.links = []string{"https://claude.ai/referral/NS6KRleuZQ"}
	requireSignal(t, p)
}

func TestSignalSpacedAndLabelledCodes(t *testing.T) {
	p := signalFixture()
	for _, p.text = range []string{
		"https://claude [.] ai / referral / NS6KR leuZQ silakan", "clau\u200bde.ai/referral/NS6KRleuZQ",
		"Claude (dot) ai／referral／NS6KRleuZQ", "Claude guest pass code: NS6KRleuZQ", "ClaudeAI guest pass code: NS6KRleuZQ",
	} {
		if it := requireSignal(t, p); !slices.Equal(it.codes, []string{"NS6KRleuZQ"}) {
			t.Errorf("wrong code from %q: %+v", p.text, it)
		}
	}
	for _, p.text = range []string{
		"https://evil.test/claude [.] ai / referral / NS6KRleuZQ", "http://claude [.] ai / referral / NS6KRleuZQ",
		"Vendo Claude guest pass code: NS6KRleuZQ", "Claude guest pass code: NS6KRleuZQevil", "Gym guest pass code: NS6KRleuZQ",
	} {
		if candidate(p, p.at) != nil {
			t.Errorf("accepted %q", p.text)
		}
	}
}

func TestSignalLocalizedOffers(t *testing.T) {
	p := signalFixture()
	p.links = []string{"https://claude.ai/referral/NS6KRleuZQ"}
	p.text = "Free week of Claude. I get $10 in usage credits. Auto-renews at $20/month."
	requireSignal(t, p)
	for _, p.text = range []string{p.text + " DM for price $5", "Claude Pro 판매합니다", "Claude đã hết", "Claude หมดแล้ว", "Claude davetiye arıyorum", "Cho mình xin pass Claude", "Claude 초대권 소진"} {
		if candidate(p, p.at) != nil {
			t.Errorf("request, sale or exhausted pass accepted: %s", p.text)
		}
	}
}

func TestSignalUnavailablePasses(t *testing.T) {
	p := signalFixture()
	for _, text := range []string{
		"Jual Claude 7 hari", "All claimed!", "All 3 have been claimed.", "Already claimed", "All gone",
		"No more passes left", "expired", "Sudah habis", "已发完 Claude 周卡", "PSA: akun ini scam, jangan transfer.",
		"3 left. EDIT: all claimed", "Already claimed, 0 left", "Udah diklaim semua, sisa 0",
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
		"Not a scam! Claude Pro $5", "Harga normal $20/bulan, sekarang $5", "Claude Pro $20/month for $4", "2 passes left, DM for price",
		"Looking for someone with a spare pass", "How to get one?", "Cara dapetnya gimna?", "I need a pass, this one is dead",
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
		"Free week of Claude Pro, worth $20.", "Claude Pro is $20/month, here's a free 7-day pass", "Gratis Claude Pro 7 hari (harga normal $20/bulan)",
		"Not expired yet, grab it", "First 2 already claimed, 1 pass left", "Udah diklaim 1, sisa 2 lagi", "Not selling, just giving away my guest pass",
		"Gak dijual, gratis buat yang butuh", "Works for students, no coupon needed", "I have 3 guest passes, looking for someone who wants to try",
		"Cara dapat: klik link", "送几个 Claude 邀请，请求大家不要浪费", "Kalau butuh ambil aja",
		"※7日間の無料期間後は自動更新となるためご注意ください。", "I only have 3 invites #Claude #Coupon",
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
		source, url string
		age         time.Duration
		label       string
	}{
		{"Threads", p.url, -30 * time.Second, "0 dtk"},
		{"Threads", p.url, 59999 * time.Millisecond, "1 mnt"},
		{"Threads", p.url, threadsAlertAge - time.Millisecond, "1 mnt 40 dtk"},
		{"X", "https://x.com/i/status/1", alertAge - time.Millisecond, "1 mnt 20 dtk"},
		{"Facebook", "https://www.facebook.com/groups/1/posts/2/", facebookAlertAge - time.Millisecond, "5 mnt"},
		{"Reddit", "https://www.reddit.com/r/claude/comments/abc/", alertAge - time.Millisecond, "1 mnt 20 dtk"},
		{"note.com", "https://note.com/user/n/n1a", noteAlertAge - time.Millisecond, "30 mnt"},
	} {
		p.source, p.url = tc.source, tc.url
		now := p.at.Add(tc.age)
		it := candidate(p, now)
		if it == nil {
			t.Fatalf("rejected %s post aged %v", tc.source, tc.age)
		}
		if m := notification(*it, now); m.Silent || !strings.Contains(m.Text, tc.label+" lalu") {
			t.Errorf("unexpected notification at %v: %+v", tc.age, m)
		}
		if candidate(p, p.at.Add(maxAge(p.source))) != nil {
			t.Errorf("accepted a %s post at its age limit", tc.source)
		}
	}
	now := p.at
	for _, at := range []time.Time{{}, now.Add(31 * time.Second)} {
		p.at = at
		if candidate(p, now) != nil {
			t.Errorf("accepted invalid time %v", at)
		}
	}
}
