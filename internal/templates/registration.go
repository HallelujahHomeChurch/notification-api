package templates

import (
	"encoding/base64"
	"time"

	"github.com/HallelujahHomeChurch/notification-api/internal/contracts"
)

const (
	RegistrationVerification = "operations.registration-verification"
	RegistrationNotice       = "operations.registration-notice"
	AnnualFees               = "operations.annual-fees"
)

func IsRegistration(id string) bool {
	return id == RegistrationVerification || id == RegistrationNotice || id == AnnualFees
}

func registrationTemplate(id, field string, ttl time.Duration) Definition {
	return Definition{ID: id, Version: 1, Channel: "email", DeliveryClass: DeliveryClassTransactional,
		AllowedCallers: set("operations-api"), RequiredFields: set(field), AllowedFields: set(field),
		SupportedLocale: set("zh-Hant", "en"), TTL: ttl}
}

func validRegistrationReference(r contracts.SendRequest) bool {
	if !canonicalNonzeroUUID(r.Resource.ID) || r.ExpiresAt == nil || r.ExpiresAt.IsZero() || r.EligibilityRef != nil {
		return false
	}
	if r.TemplateID == RegistrationVerification {
		return r.Resource.Type == "visitor_event_registration" && r.SubjectAccountID == ""
	}
	return r.Resource.Type == "event_registration" && canonicalNonzeroUUID(r.SubjectAccountID) && r.SubjectAccountID != r.Resource.ID
}

// Revalidate the stored payload at rendering too. Neither template accepts
// free text, destinations, account links, event details or form answers.
func validateRegistrationPayload(id string, p map[string]string) (map[string]string, error) {
	if len(p) == 1 {
		if id == RegistrationNotice && p["notice"] == "update" {
			return map[string]string{"notice": "update"}, nil
		}
		if notice := p["notice"]; id == AnnualFees && (notice == "published" || notice == "reminder") {
			return map[string]string{"notice": notice}, nil
		}
		if v := p["proof"]; id == RegistrationVerification && len(v) == 43 {
			raw, err := base64.RawURLEncoding.Strict().DecodeString(v)
			if err == nil && len(raw) == 32 {
				return map[string]string{"proof": v}, nil
			}
		}
	}
	return nil, ErrInvalidPayload
}

func renderRegistration(id, locale, to string, p map[string]string) Email {
	if id == AnnualFees {
		return renderAnnualFees(locale, to, p["notice"] == "reminder")
	}
	if id == RegistrationVerification {
		if locale == "zh-Hant" {
			return Email{To: to, Subject: "教會活動報名信箱驗證", Body: "請在報名頁顯示的期限內貼上以下驗證碼。請勿轉交他人。\n\n" + p["proof"] + "\n\n驗證信箱不代表已完成報名。若您沒有要求驗證，請忽略這封信。"}
		}
		return Email{To: to, Subject: "Church event email verification", Body: "Paste this code on the registration page before the displayed deadline. Do not share it.\n\n" + p["proof"] + "\n\nThis only verifies your email. It does not register you for the event. Ignore this message if you did not request it."}
	}
	if locale == "zh-Hant" {
		return Email{To: to, Subject: "教會活動報名通知", Body: "請登入官方網站，開啟「我的報名」查看最新資訊。"}
	}
	return Email{To: to, Subject: "Church event registration notice", Body: "Sign in to the official website and open My registrations for the latest information."}
}

func renderAnnualFees(locale, to string, reminder bool) Email {
	if locale == "zh-Hant" {
		subject := "費用明細已發布"
		if reminder {
			subject = "提醒您查看費用明細"
		}
		return Email{To: to, Subject: subject, Body: "請登入官方網站，在「我的報名」開啟「費用」。核對明細後，請按「我已查看」。若已確認，請忽略這封信。"}
	}
	subject := "Your fee statement is available"
	if reminder {
		subject = "Reminder to review your fee statement"
	}
	return Email{To: to, Subject: subject, Body: "Sign in to the official website and open Fees under My registrations. Review your statement and mark it as read. If you already did this, you can ignore this email."}
}
