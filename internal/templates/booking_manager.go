package templates

import (
	"strings"
	"time"
)

const bookingManager = "operations.booking-manager"

var managerEvents = map[string][2]string{
	"requested":          {"新預約待審核", "New reservation awaiting approval"},
	"auto_approved":      {"新預約已自動核准", "New reservation automatically approved"},
	"change_requested":   pendingChange.subject,
	"vehicle_issue":      {"車況異常待處理", "Vehicle issue reported"},
	"return_unconfirmed": {"尚未確認還車", "Vehicle return unconfirmed"},
	"rescheduled":        {"預約已改期", "Reservation rescheduled"},
	"cancelled":          {"預約已取消", "Reservation cancelled"},
}

func managerTemplate() Definition {
	d := bookingTemplate(bookingManager, "event", 24*time.Hour)
	d.RequiredFields = set("event", "resourceName", "startsAt", "endsAt")
	d.AllowedFields = set("event", "resourceName", "startsAt", "endsAt", "previousStartsAt", "previousEndsAt")
	return d
}

func renderManager(locale, to string, p map[string]string) Email {
	title := managerEvents[p["event"]][0]
	label, old, next := "預約時段", "原時段", "新時段"
	if locale != "zh-Hant" {
		title = managerEvents[p["event"]][1]
		label, old, next = "Reservation time", "Previous time", "New time"
	}
	lines := []string{title, p["resourceName"]}
	if p["event"] == "change_requested" {
		lines = append(lines, pendingChangeBody(locale, p))
		return Email{To: to, Subject: title, Body: strings.Join(lines, "\n")}
	}
	if p["event"] == "rescheduled" {
		lines = append(lines, old+"："+bookingPeriod(p["previousStartsAt"], p["previousEndsAt"]))
		label = next
	}
	lines = append(lines, label+"："+bookingPeriod(p["startsAt"], p["endsAt"]))
	return Email{To: to, Subject: title, Body: strings.Join(lines, "\n")}
}
