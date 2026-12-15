package templates

import (
	"fmt"
	"strings"
	"time"
	"unicode"
)

const bookingCode = "operations.booking-code"
const bookingDecision = "operations.booking-decision"

func bookingTemplate(id, field string, ttl time.Duration) Definition {
	return Definition{ID: id, Version: 1, Channel: "email", DeliveryClass: DeliveryClassTransactional, AllowedCallers: set("operations-api"), RequiredFields: set(field), AllowedFields: set(field), SupportedLocale: set("zh-Hant", "en"), TTL: ttl}
}

func decisionTemplate() Definition {
	d := bookingTemplate(bookingDecision, "decision", 24*time.Hour)
	d.AllowedFields = set("decision", "startsAt", "endsAt", "previousStartsAt", "previousEndsAt")
	return d
}

type bookingNotice struct {
	subject [2]string
	body    [2]string
}

var (
	reviewSubject = [2]string{"教會資源預約審核結果", "Church booking decision"}
	pendingChange = bookingNotice{
		[2]string{"改期申請待審核", "Reschedule request awaiting approval"},
		[2]string{"改期申請待審核，原預約仍有效，申請時段尚未保留。", "The reschedule request is pending. The original reservation remains valid. The requested time is not reserved."},
	}
	bookingDecisions = map[string]bookingNotice{
		"approved":         {reviewSubject, [2]string{"資源預約已核准。", "Your reservation has been approved."}},
		"rejected":         {reviewSubject, [2]string{"資源預約未獲核准。", "Your reservation was declined."}},
		"change_approved":  {reviewSubject, [2]string{"資源預約改期已核准，已改為核准後的新時段。", "Your reschedule request has been approved. Your reservation now uses the approved time."}},
		"change_rejected":  {reviewSubject, [2]string{"資源預約改期未獲核准，原預約維持原時段。", "Your reschedule request was declined. Your original reservation keeps its previous time."}},
		"change_requested": pendingChange,
		"requested": {
			[2]string{"預約申請待審核", "Reservation awaiting approval"},
			[2]string{"已收到你的預約申請。審核通過前，申請時段尚未保留。", "We received your reservation request. The time is not reserved until approval."},
		},
		"auto_approved": {
			[2]string{"預約已自動核准", "Reservation automatically approved"},
			[2]string{"你的預約已自動核准，可依預約時段使用。", "Your reservation was automatically approved. You can use the resource at the reserved time."},
		},
		"cancelled_by_staff": {
			[2]string{"同工已取消你的預約", "Reservation cancelled by staff"},
			[2]string{"同工已取消你先前確認的預約。請查看最新狀態，如需其他時段可重新申請。", "Staff have cancelled your confirmed reservation. Check its status and apply again if you need another time."},
		},
		"expired": {
			[2]string{"預約申請已到期", "Reservation request expired"},
			[2]string{"預約申請在審核期限內未獲核准，預約未成立。如有需要，請重新申請。", "Your request expired before approval. No reservation was made. You can submit a new request."},
		},
		"change_expired": {
			[2]string{"改期申請已到期", "Reschedule request expired"},
			[2]string{"改期申請已到期，原預約維持原時段。如需改期，可再提出申請。", "Your reschedule request expired. Your original reservation keeps its previous time. You can request another change."},
		},
		"return_due": {
			[2]string{"已到還車時間，請確認還車", "Please confirm your vehicle return"},
			[2]string{"已到還車時間，還車紀錄尚未確認。若已還車，請到「我的預約」補登。", "The vehicle return is due and has not been confirmed. If you have returned the vehicle, record the return in My reservations."},
		},
		"vehicle_affected": {
			[2]string{"用車預約可能受影響", "Vehicle reservation may be affected"},
			[2]string{"你的用車預約可能受影響。請在出發前查看預約狀態，並與同工確認能否取車。", "Your vehicle reservation may be affected. Check its status and confirm pickup with staff before you leave."},
		},
	}
)

func validateBookingPayload(d Definition, p map[string]string) (map[string]string, error) {
	event := p["event"]
	if d.ID == bookingManager {
		if _, ok := managerEvents[event]; !ok {
			return nil, ErrInvalidPayload
		}
		name := p["resourceName"]
		if strings.TrimSpace(name) == "" || len([]rune(name)) > 500 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			return nil, ErrInvalidPayload
		}
	} else {
		event = p["decision"]
		if _, ok := bookingDecisions[event]; !ok {
			return nil, ErrInvalidPayload
		}
		if event != "change_requested" {
			if len(p) != 1 {
				return nil, ErrInvalidPayload
			}
			return map[string]string{"decision": event}, nil
		}
	}
	out := make(map[string]string, len(p))
	for k, v := range p {
		if !d.AllowedFields[k] {
			return nil, ErrInvalidPayload
		}
		out[k] = v
	}
	if !validBookingPeriod(p["startsAt"], p["endsAt"]) {
		return nil, ErrInvalidPayload
	}
	if event == "rescheduled" || event == "change_requested" {
		if !validBookingPeriod(p["previousStartsAt"], p["previousEndsAt"]) {
			return nil, ErrInvalidPayload
		}
	} else if _, a := p["previousStartsAt"]; a {
		return nil, ErrInvalidPayload
	} else if _, b := p["previousEndsAt"]; b {
		return nil, ErrInvalidPayload
	}
	return out, nil
}

func validBookingPeriod(start, end string) bool {
	a, e := time.Parse(time.RFC3339Nano, start)
	b, f := time.Parse(time.RFC3339Nano, end)
	return e == nil && f == nil && b.After(a)
}

func bookingPeriod(start, end string) string {
	format := func(raw string) string {
		v, _ := time.Parse(time.RFC3339Nano, raw)
		return v.In(time.FixedZone("UTC+8", 8*3600)).Format("2006-01-02 15:04")
	}
	return fmt.Sprintf("%s – %s (UTC+8)", format(start), format(end))
}

func pendingChangeBody(locale string, p map[string]string) string {
	original := bookingPeriod(p["previousStartsAt"], p["previousEndsAt"])
	requested := bookingPeriod(p["startsAt"], p["endsAt"])
	if locale == "zh-Hant" {
		return pendingChange.body[0] + "\n原時段：" + original + "\n申請時段：" + requested
	}
	return pendingChange.body[1] + "\nOriginal time: " + original + "\nRequested time: " + requested
}

func renderBooking(id, locale, to string, payload map[string]string, testPortal bool) Email {
	if id == bookingCode {
		if locale == "zh-Hant" {
			return Email{To: to, Subject: "教會資源預約驗證碼", Body: "你的預約驗證碼是 " + payload["code"] + "。請在這筆預約顯示的驗證期限內輸入。"}
		}
		return Email{To: to, Subject: "Church booking verification code", Body: "Your booking verification code is " + payload["code"] + ". Enter it before the deadline shown on your booking screen."}
	}
	portal := "https://booking.alive.org.tw/reservations"
	if testPortal {
		portal = "https://booking-test.alive.org.tw/reservations"
	}
	result := bookingDecisions[payload["decision"]]
	lang := 1
	footer := "\nOpen My reservations for details. Guests can verify the email address used to book.\n"
	if locale == "zh-Hant" {
		lang = 0
		footer = "\n開啟「我的預約」查看詳情。訪客可使用申請時的電子信箱驗證。\n"
	}
	body := result.body[lang]
	if payload["decision"] == "change_requested" {
		body = pendingChangeBody(locale, payload)
	}
	return Email{To: to, Subject: result.subject[lang], Body: body + footer + portal}
}
