package templates

import "time"

const bookingCode = "operations.booking-code"
const bookingDecision = "operations.booking-decision"

func bookingTemplate(id, field string, ttl time.Duration) Definition {
	return Definition{ID: id, Version: 1, Channel: "email", DeliveryClass: DeliveryClassTransactional, AllowedCallers: set("operations-api"), RequiredFields: set(field), AllowedFields: set(field), SupportedLocale: set("zh-Hant", "en"), TTL: ttl}
}

var bookingDecisions = map[string][2]string{
	"approved":        {"資源預約已核准。", "Your reservation has been approved."},
	"rejected":        {"資源預約未獲核准。", "Your reservation was declined."},
	"change_approved": {"資源預約改期已核准，已改為核准後的新時段。", "Your reschedule request has been approved. Your reservation now uses the approved time."},
	"change_rejected": {"資源預約改期未獲核准，原預約維持原時段。", "Your reschedule request was declined. Your original reservation keeps its previous time."},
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
	if locale == "zh-Hant" {
		return Email{To: to, Subject: "教會資源預約審核結果", Body: result[0] + "\n開啟「我的預約」查看詳情。訪客可使用申請時的電子信箱驗證。\n" + portal}
	}
	return Email{To: to, Subject: "Church booking decision", Body: result[1] + "\nOpen My reservations for details. Guests can verify the email address used to book.\n" + portal}
}
