package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// A Telegram alert stays quiet on a muted phone. The ntfy app can ring through
// that, so every pass also goes there, at the priority the app repeats until
// someone answers. The topic name is the only secret on a public server.
const alarmLength = time.Minute

var alarmURL = regexp.MustCompile(`^(https://[a-z0-9.-]+)/([A-Za-z0-9_-]{16,64})$`)

func validAlarmURL(raw string) error {
	if raw != "" && !alarmURL.MatchString(raw) {
		return errors.New("RADAR_NTFY_URL harus seperti https://ntfy.sh/TOPIK, dengan topik acak minimal 16 karakter")
	}
	return nil
}

type alarmButton struct {
	Action string `json:"action"`
	Label  string `json:"label"`
	URL    string `json:"url"`
	Clear  bool   `json:"clear"`
}

type alarmMessage struct {
	Topic    string        `json:"topic"`
	Title    string        `json:"title"`
	Message  string        `json:"message"`
	Tags     []string      `json:"tags"`
	Priority int           `json:"priority"`
	Actions  []alarmButton `json:"actions"`
}

// Only a button with clear set both opens its link and stops the sound. A click
// URL would open the link and leave the phone ringing.
func newAlarm(topic string, it item, now time.Time) alarmMessage {
	text := span(now.Sub(it.at)) + " lalu"
	if it.route != "" {
		text = "via " + it.provider() + " · " + text
	}
	m := alarmMessage{Topic: topic, Title: it.place(), Message: text, Tags: []string{"ticket"}, Priority: 5}
	add := func(label, url string) {
		m.Actions = append(m.Actions, alarmButton{Action: "view", Label: label, URL: url, Clear: true})
	}
	if len(it.codes) == 1 {
		add("Buka pass", "https://claude.ai/referral/"+it.codes[0])
		add("Postingan asli", it.url)
		return m
	}
	for i, code := range it.codes[:min(3, len(it.codes))] { // ntfy shows at most three.
		add(fmt.Sprintf("Pass %d", i+1), "https://claude.ai/referral/"+code)
	}
	return m
}

// ringAlarms rings for each pass and stops alarmLength after the last one, so a
// sleeping owner does not wake up to a phone that never stopped. Clearing is the
// only way to stop the sound, but it also removes the notification, and a phone
// that was offline then never shows the pass at all. So each cleared pass is
// sent once more without a sound.
func ringAlarms(ctx context.Context, endpoint string, passes <-chan item) {
	parts := alarmURL.FindStringSubmatch(endpoint)
	if parts == nil {
		return
	}
	server, topic := parts[1], parts[2]
	send := func(m alarmMessage) (string, error) {
		var sent struct{ ID string }
		err := postJSON(ctx, server+"/", nil, m, &sent)
		if err != nil && wait(ctx, 2*time.Second) {
			err = postJSON(ctx, server+"/", nil, m, &sent)
		}
		return sent.ID, err
	}
	type alarm struct {
		id   string
		pass item
	}
	var ringing []alarm
	var stop <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case it := <-passes:
			id, err := send(newAlarm(topic, it, time.Now()))
			if err != nil {
				log.Printf("Alarm HP: %v", err)
				continue
			}
			ringing, stop = append(ringing, alarm{id, it}), time.After(alarmLength)
		case <-stop:
			for _, a := range ringing {
				var cleared struct{}
				if err := request(ctx, http.MethodPut, strings.Join([]string{server, topic, a.id, "clear"}, "/"), nil, nil, &cleared); err != nil {
					log.Printf("Alarm HP: gagal dihentikan: %v", err)
				}
				quiet := newAlarm(topic, a.pass, time.Now())
				quiet.Priority, quiet.Message = 2, "Alarm sudah berhenti · "+quiet.Message
				if _, err := send(quiet); err != nil {
					log.Printf("Alarm HP: %v", err)
				}
			}
			ringing, stop = nil, nil
		}
	}
}
