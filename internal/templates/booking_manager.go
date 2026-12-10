package templates

import (
	"fmt"
	"strings"
	"time"
	"unicode"
)

const bookingManager = "operations.booking-manager"

var managerEvents = map[string][2]string{
	"requested":     {"新預約待審核", "New reservation awaiting approval"},
	"auto_approved": {"新預約已自動核准", "New reservation automatically approved"},
	"rescheduled":   {"預約已改期", "Reservation rescheduled"},
	"cancelled":     {"預約已取消", "Reservation cancelled"},
}

func managerTemplate() Definition {
	d := bookingTemplate(bookingManager, "event", 24*time.Hour)
	d.RequiredFields = set("event", "resourceName", "startsAt", "endsAt")
	d.AllowedFields = set("event", "resourceName", "startsAt", "endsAt", "previousStartsAt", "previousEndsAt")
	return d
}

func validateManagerPayload(d Definition, p map[string]string) (map[string]string, error) {
	if _, ok := managerEvents[p["event"]]; !ok {
		return nil, ErrInvalidPayload
	}
	name := p["resourceName"]
	if strings.TrimSpace(name) == "" || len([]rune(name)) > 500 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return nil, ErrInvalidPayload
	}
	out := make(map[string]string, len(p))
	for k, v := range p {
		if !d.AllowedFields[k] {
			return nil, ErrInvalidPayload
		}
		out[k] = v
	}
	period := func(start, end string) bool {
		a, e := time.Parse(time.RFC3339Nano, p[start])
		b, f := time.Parse(time.RFC3339Nano, p[end])
		return e == nil && f == nil && b.After(a)
	}
	if !period("startsAt", "endsAt") {
		return nil, ErrInvalidPayload
	}
	if p["event"] == "rescheduled" {
		if !period("previousStartsAt", "previousEndsAt") {
			return nil, ErrInvalidPayload
		}
	} else if _, a := p["previousStartsAt"]; a {
		return nil, ErrInvalidPayload
	} else if _, b := p["previousEndsAt"]; b {
		return nil, ErrInvalidPayload
	}
	return out, nil
}

func renderManager(locale, to string, p map[string]string) Email {
	format := func(key string) string {
		v, _ := time.Parse(time.RFC3339Nano, p[key])
		return v.In(time.FixedZone("UTC+8", 8*3600)).Format("2006-01-02 15:04")
	}
	period := func(a, b string) string { return fmt.Sprintf("%s – %s (UTC+8)", format(a), format(b)) }
	title := managerEvents[p["event"]][0]
	label, old, next := "預約時段", "原時段", "新時段"
	if locale != "zh-Hant" {
		title = managerEvents[p["event"]][1]
		label, old, next = "Reservation time", "Previous time", "New time"
	}
	lines := []string{title, p["resourceName"]}
	if p["event"] == "rescheduled" {
		lines = append(lines, old+"："+period("previousStartsAt", "previousEndsAt"))
		label = next
	}
	lines = append(lines, label+"："+period("startsAt", "endsAt"))
	return Email{To: to, Subject: title, Body: strings.Join(lines, "\n")}
}
