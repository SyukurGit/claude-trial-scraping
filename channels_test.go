package main

import (
	"slices"
	"strings"
	"testing"
)

func TestChannelPreview(t *testing.T) {
	const page = `<div class="bio">https://claude.ai/referral/111111111Q</div>
<div data-post="Other/51"><div class="tgme_widget_message_text">Free week of Claude</div><time datetime="2026-10-01T10:00:00Z"></time></div>
<div class="tgme_widget_message" data-post="Linuxdo_TG/52"><div><a class="tgme_widget_message_reply"><div class="tgme_widget_message_text js-message_reply_text">Sudah habis</div></a><div class="tgme_widget_message_text js-message_text">Bagi<br/><a href="https://claude.ai/referral/NS6KRleuZQ?s=ios">pass</a></div></div><time datetime="2026-10-01T10:00:00+00:00"></time></div>
<div data-post="linuxdo_tg/53"><div class="tgme_widget_message_text">Halo</div><time datetime="2026-10-01T10:00:01Z"></time></div>`
	var posts []post
	emit := func(p post) { posts = append(posts, p) }
	if err := parseChannel(strings.NewReader(page), "linuxdo_tg", emit); err != nil || len(posts) != 2 {
		t.Fatalf("preview: %+v, %v", posts, err)
	}
	at := parseTime("2026-10-01T10:00:02Z")
	it := candidate(posts[0], at)
	if it == nil || it.url != "https://t.me/linuxdo_tg/52" || !slices.Equal(it.codes, []string{"NS6KRleuZQ"}) || candidate(posts[1], at) != nil {
		t.Fatalf("mixed messages or missing referral: %+v", posts)
	}
	if parseChannel(strings.NewReader(`<html>login</html>`), "linuxdo_tg", emit) == nil {
		t.Fatal("unavailable channel reported healthy")
	}
	t.Setenv("RADAR_TG_CHANNELS", "linuxdo_tg ../evil")
	if _, err := channelSources(); err == nil {
		t.Fatal("accepted path instead of channel name")
	}
}

func TestCommunityChannelCards(t *testing.T) {
	const page = `<div data-post="xanllu/123"><div class="tgme_widget_message_text"><a href="https://linux.do/t/topic/321/1">Linux.do</a></div>
		<a class="tgme_widget_message_link_preview" href="https://linux.do/t/topic/321/1"><div class="link_preview_title">Claude</div><div class="link_preview_description">https://claude.ai/referral/NS6KRleuZQ</div></a>
		<div class="link_preview_description">https://claude.ai/referral/000000000Q</div><time datetime="2026-10-01T09:00:00Z"></time></div>
		<div data-post="xanllu/124"><a class="tgme_widget_message_link_preview" href="https://linux.do.evil.test/t/topic/321"><div class="link_preview_description">https://claude.ai/referral/111111111Q</div></a><time datetime="2026-10-01T09:00:02Z"></time></div>`
	var got []string
	err := parseChannel(strings.NewReader(page), "xanllu", func(p post) {
		if it := candidate(p, p.at); it != nil {
			got = append(got, it.url, strings.Join(it.codes, ","))
		}
	})
	if err != nil || !slices.Equal(got, []string{"https://t.me/xanllu/123", "NS6KRleuZQ"}) {
		t.Fatalf("cross-card contamination or missed code: %v %v", got, err)
	}
}
