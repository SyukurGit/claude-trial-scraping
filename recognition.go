package main

import (
	"regexp"
	"strings"
)

// Never request a destination from an untrusted post. Normalize only the
// referral path; safeURL and referral still validate the complete token.
var (
	invisible = strings.NewReplacer("\u200b", "", "\u200c", "", "\u200d", "", "\ufeff", "", "\u2060", "")
	spacedPath = regexp.MustCompile(`(?i:claude)\s*(?:[.．。]|\[\.\]|\((?i:dot)\)|\[(?i:dot)\]|\s+(?i:dot)\s+)\s*(?i:ai)\s*[/／]\s*referral\s*[/／]\s*`)
	splitCode = regexp.MustCompile(`claude\.ai/referral/([A-Za-z0-9_-](?:[ \t]{0,3}[A-Za-z0-9_-]){8}[ \t]{0,3}[AQgw])(?:$|[\s?#.,;:!，。)\]])`)
	codeLabel = regexp.MustCompile(`(?i:\b(?:referral|guest pass|pass|invite) (?:code|kode)|\bkode (?:referral|guest pass|pass)|邀请码|招待コード)\s*[:：=]\s*([A-Za-z0-9_-]{9}[AQgw])(?:$|[\s.,;!，。])`)
)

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

const (
	directPass = iota
	possibleOffer
	oddPass
)

var priorityLabel = [...]string{"Link langsung", "Tawaran potensial", "Kode janggal"}

func usualCode(code string) bool {
	return len(code) == 10 && strings.ContainsRune("AQgw", rune(code[9]))
}

func priority(codes []string) int {
	if len(codes) == 0 {
		return possibleOffer
	}
	for _, code := range codes {
		if usualCode(code) {
			return directPass
		}
	}
	return oddPass
}
