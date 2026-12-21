package templates

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/HallelujahHomeChurch/notification-api/internal/contracts"
	"github.com/google/uuid"
)

var (
	ErrUnknownTemplate    = errors.New("unknown template")
	ErrUnsupportedChannel = errors.New("unsupported channel")
	ErrForbiddenCaller    = errors.New("forbidden template caller")
	ErrInvalidPayload     = errors.New("invalid template payload")
)

type DeliveryClass string

const (
	DeliveryClassTransactional DeliveryClass = "transactional"
	DeliveryClassBulk          DeliveryClass = "bulk"
)

type Definition struct {
	ID              string
	Version         int
	Channel         string
	DeliveryClass   DeliveryClass
	AllowedCallers  map[string]bool
	RequiredFields  map[string]bool
	AllowedFields   map[string]bool
	SupportedLocale map[string]bool
	TTL             time.Duration
}

const familyInvitation = "account.family-invitation"

var definitions = map[string]map[int]Definition{
	familyInvitation: {1: {ID: familyInvitation, Version: 1, Channel: "email", DeliveryClass: DeliveryClassTransactional,
		AllowedCallers: set("account-api"), AllowedFields: set(), RequiredFields: set(),
		SupportedLocale: set("zh-Hant", "zh-Hans", "en", "ja", "ko"), TTL: 24 * time.Hour}},
	RegistrationVerification:          {1: registrationTemplate(RegistrationVerification, "proof", 10*time.Minute)},
	RegistrationNotice:                {1: registrationTemplate(RegistrationNotice, "notice", 24*time.Hour)},
	AnnualFees:                        {1: registrationTemplate(AnnualFees, "notice", 24*time.Hour)},
	bookingManager:                    {1: managerTemplate()},
	bookingCode:                       {1: bookingTemplate(bookingCode, "code", 10*time.Minute)},
	bookingDecision:                   {1: decisionTemplate()},
	"account.email-correction-verify": {1: {ID: "account.email-correction-verify", Version: 1, Channel: "email", DeliveryClass: DeliveryClassTransactional, AllowedCallers: set("account-api"), RequiredFields: set("verifyUrl"), AllowedFields: set("verifyUrl"), SupportedLocale: set("zh-Hant", "zh-Hans", "en", "ja", "ko"), TTL: 30 * time.Minute}},

	"account.email-correction-security-notice": {1: {ID: "account.email-correction-security-notice", Version: 1, Channel: "email", DeliveryClass: DeliveryClassTransactional, AllowedCallers: set("account-api"), RequiredFields: set("actionUrl"), AllowedFields: set("actionUrl"), SupportedLocale: set("zh-Hant", "zh-Hans", "en", "ja", "ko"), TTL: 24 * time.Hour}},

	"account.email-correction-admin-review": {1: {ID: "account.email-correction-admin-review", Version: 1, Channel: "email", DeliveryClass: DeliveryClassTransactional, AllowedCallers: set("account-api"), RequiredFields: set("reviewUrl"), AllowedFields: set("reviewUrl"), SupportedLocale: set("zh-Hant", "zh-Hans", "en", "ja", "ko"), TTL: 24 * time.Hour}},

	"account.email-correction-completed": {1: {ID: "account.email-correction-completed", Version: 1, Channel: "email", DeliveryClass: DeliveryClassTransactional, AllowedCallers: set("account-api"), RequiredFields: set("actionUrl"), AllowedFields: set("actionUrl"), SupportedLocale: set("zh-Hant", "zh-Hans", "en", "ja", "ko"), TTL: 24 * time.Hour}},

	"account.verify-email": {
		1: {
			ID:              "account.verify-email",
			Version:         1,
			Channel:         "email",
			DeliveryClass:   DeliveryClassTransactional,
			AllowedCallers:  set("account-api"),
			RequiredFields:  set("verifyUrl"),
			AllowedFields:   set("verifyUrl"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en"),
			TTL:             24 * time.Hour,
		},
		2: {
			ID:              "account.verify-email",
			Version:         2,
			Channel:         "email",
			DeliveryClass:   DeliveryClassTransactional,
			AllowedCallers:  set("account-api"),
			RequiredFields:  set("verifyUrl"),
			AllowedFields:   set("verifyUrl"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en"),
			TTL:             24 * time.Hour,
		},
		3: {
			ID:              "account.verify-email",
			Version:         3,
			Channel:         "email",
			DeliveryClass:   DeliveryClassTransactional,
			AllowedCallers:  set("account-api"),
			RequiredFields:  set("verifyUrl"),
			AllowedFields:   set("verifyUrl"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en", "ja", "ko"),
			TTL:             24 * time.Hour,
		},
	},
	"account.reset-password": {
		1: {
			ID:              "account.reset-password",
			Version:         1,
			Channel:         "email",
			DeliveryClass:   DeliveryClassTransactional,
			AllowedCallers:  set("account-api"),
			RequiredFields:  set("resetUrl"),
			AllowedFields:   set("resetUrl"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en"),
			TTL:             time.Hour,
		},
		2: {
			ID:              "account.reset-password",
			Version:         2,
			Channel:         "email",
			DeliveryClass:   DeliveryClassTransactional,
			AllowedCallers:  set("account-api"),
			RequiredFields:  set("resetUrl"),
			AllowedFields:   set("resetUrl"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en"),
			TTL:             time.Hour,
		},
		3: {
			ID:              "account.reset-password",
			Version:         3,
			Channel:         "email",
			DeliveryClass:   DeliveryClassTransactional,
			AllowedCallers:  set("account-api"),
			RequiredFields:  set("resetUrl"),
			AllowedFields:   set("resetUrl"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en", "ja", "ko"),
			TTL:             time.Hour,
		},
	},
	"account.oauth-link-confirmation": {
		1: {
			ID:              "account.oauth-link-confirmation",
			Version:         1,
			Channel:         "email",
			DeliveryClass:   DeliveryClassTransactional,
			AllowedCallers:  set("account-api"),
			RequiredFields:  set("confirmUrl", "provider"),
			AllowedFields:   set("confirmUrl", "provider"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en"),
			TTL:             15 * time.Minute,
		},
		2: {
			ID:              "account.oauth-link-confirmation",
			Version:         2,
			Channel:         "email",
			DeliveryClass:   DeliveryClassTransactional,
			AllowedCallers:  set("account-api"),
			RequiredFields:  set("confirmUrl", "provider"),
			AllowedFields:   set("confirmUrl", "provider"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en"),
			TTL:             15 * time.Minute,
		},
		3: {
			ID:              "account.oauth-link-confirmation",
			Version:         3,
			Channel:         "email",
			DeliveryClass:   DeliveryClassTransactional,
			AllowedCallers:  set("account-api"),
			RequiredFields:  set("confirmUrl", "provider"),
			AllowedFields:   set("confirmUrl", "provider"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en", "ja", "ko"),
			TTL:             15 * time.Minute,
		},
	},
	"account.oauth-onboarding-code": {
		1: {
			ID:              "account.oauth-onboarding-code",
			Version:         1,
			Channel:         "email",
			DeliveryClass:   DeliveryClassTransactional,
			AllowedCallers:  set("account-api"),
			RequiredFields:  set("code", "provider"),
			AllowedFields:   set("code", "provider"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en"),
			TTL:             15 * time.Minute,
		},
		2: {
			ID:              "account.oauth-onboarding-code",
			Version:         2,
			Channel:         "email",
			DeliveryClass:   DeliveryClassTransactional,
			AllowedCallers:  set("account-api"),
			RequiredFields:  set("code", "provider"),
			AllowedFields:   set("code", "provider"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en"),
			TTL:             15 * time.Minute,
		},
		3: {
			ID:              "account.oauth-onboarding-code",
			Version:         3,
			Channel:         "email",
			DeliveryClass:   DeliveryClassTransactional,
			AllowedCallers:  set("account-api"),
			RequiredFields:  set("code", "provider"),
			AllowedFields:   set("code", "provider"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en", "ja", "ko"),
			TTL:             15 * time.Minute,
		},
		4: {
			ID: "account.oauth-onboarding-code", Version: 4, Channel: "email", DeliveryClass: DeliveryClassTransactional,
			AllowedCallers: set("account-api"), RequiredFields: set("code", "provider"),
			AllowedFields:   set("code", "provider", "expiresAt"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en"), TTL: 30 * time.Minute,
		},
	},
	"engagement.newsletter": {
		1: {
			ID:              "engagement.newsletter",
			Version:         1,
			Channel:         "email",
			DeliveryClass:   DeliveryClassBulk,
			AllowedCallers:  set("engagement-api"),
			RequiredFields:  set("subject", "body", "unsubscribeUrl"),
			AllowedFields:   set("subject", "body", "actionUrl", "unsubscribeUrl"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en"),
			TTL:             7 * 24 * time.Hour,
		},
		2: {
			ID:              "engagement.newsletter",
			Version:         2,
			Channel:         "email",
			DeliveryClass:   DeliveryClassBulk,
			AllowedCallers:  set("engagement-api"),
			RequiredFields:  set("subject", "body", "unsubscribeUrl", "oneClickUnsubscribeUrl"),
			AllowedFields:   set("subject", "body", "actionUrl", "unsubscribeUrl", "oneClickUnsubscribeUrl"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en"),
			TTL:             7 * 24 * time.Hour,
		},
		3: {
			ID:              "engagement.newsletter",
			Version:         3,
			Channel:         "email",
			DeliveryClass:   DeliveryClassBulk,
			AllowedCallers:  set("engagement-api"),
			RequiredFields:  set("subject", "body", "unsubscribeUrl", "oneClickUnsubscribeUrl"),
			AllowedFields:   set("subject", "body", "actionUrl", "unsubscribeUrl", "oneClickUnsubscribeUrl"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en", "ja", "ko"),
			TTL:             7 * 24 * time.Hour,
		},
	},
	"engagement.web-push": {
		1: {
			ID:              "engagement.web-push",
			Version:         1,
			Channel:         "web_push",
			DeliveryClass:   DeliveryClassBulk,
			AllowedCallers:  set("engagement-api"),
			RequiredFields:  set("title", "body"),
			AllowedFields:   set("title", "body", "actionUrl"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en"),
			TTL:             24 * time.Hour,
		},
		2: {
			ID:              "engagement.web-push",
			Version:         2,
			Channel:         "web_push",
			DeliveryClass:   DeliveryClassBulk,
			AllowedCallers:  set("engagement-api"),
			RequiredFields:  set("title", "body", "clickBehavior"),
			AllowedFields:   set("title", "body", "clickBehavior", "actionUrl"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en"),
			TTL:             24 * time.Hour,
		},
		3: {
			ID:              "engagement.web-push",
			Version:         3,
			Channel:         "web_push",
			DeliveryClass:   DeliveryClassBulk,
			AllowedCallers:  set("engagement-api"),
			RequiredFields:  set("title", "body", "clickBehavior"),
			AllowedFields:   set("title", "body", "clickBehavior", "actionUrl"),
			SupportedLocale: set("zh-Hant", "zh-Hans", "en", "ja", "ko"),
			TTL:             24 * time.Hour,
		},
	},
}

var currentVersions = map[string]int{
	familyInvitation:         1,
	RegistrationVerification: 1, RegistrationNotice: 1,
	AnnualFees:  1,
	bookingCode: 1, bookingDecision: 1, bookingManager: 1,
	"account.email-correction-verify":          1,
	"account.email-correction-security-notice": 1,
	"account.email-correction-admin-review":    1,
	"account.email-correction-completed":       1,

	"account.verify-email":            2,
	"account.reset-password":          2,
	"account.oauth-link-confirmation": 2,
	"account.oauth-onboarding-code":   4,
	"engagement.newsletter":           2,
	"engagement.web-push":             2,
}

// DeliveryClassFor reads policy for a persisted template version without copying render metadata.
func DeliveryClassFor(templateID string, version int) DeliveryClass {
	return definitions[templateID][version].DeliveryClass
}

func Resolve(templateID, channel string) (Definition, error) {
	version, ok := currentVersions[templateID]
	if !ok {
		return Definition{}, fmt.Errorf("%w: %s", ErrUnknownTemplate, templateID)
	}
	return ResolveVersion(templateID, version, channel)
}

func ResolveVersion(templateID string, version int, channel string) (Definition, error) {
	versions, ok := definitions[templateID]
	if !ok {
		return Definition{}, fmt.Errorf("%w: %s", ErrUnknownTemplate, templateID)
	}
	definition, ok := versions[version]
	if !ok {
		return Definition{}, fmt.Errorf("%w: %s version %d", ErrUnknownTemplate, templateID, version)
	}
	if definition.Channel != channel {
		return Definition{}, fmt.Errorf("%w: %s", ErrUnsupportedChannel, channel)
	}
	return cloneDefinition(definition), nil
}

func IsBooking(id string) bool {
	return id == bookingCode || id == bookingDecision || id == bookingManager
}

func Validate(definition Definition, caller string, request contracts.SendRequest) (map[string]string, error) {
	canonical, err := ResolveVersion(definition.ID, definition.Version, definition.Channel)
	if err != nil {
		return nil, err
	}
	if request.TemplateID != canonical.ID || request.Channel != canonical.Channel {
		return nil, fmt.Errorf("%w: template does not match request", ErrInvalidPayload)
	}
	if !canonical.AllowedCallers[caller] {
		return nil, fmt.Errorf("%w: %s", ErrForbiddenCaller, caller)
	}
	if canonical.ID == familyInvitation && (!canonicalNonzeroUUID(request.SubjectAccountID) ||
		request.Resource.Type != "account" || request.Resource.ID != request.SubjectAccountID || request.ExpiresAt == nil || request.ExpiresAt.IsZero()) {
		return nil, ErrInvalidPayload
	}
	if IsRegistration(canonical.ID) && !validRegistrationReference(request) {
		return nil, ErrInvalidPayload
	}
	if canonical.ID == bookingManager && (!canonicalNonzeroUUID(request.SubjectAccountID) || request.Resource.Type != "resource_booking") {
		return nil, ErrInvalidPayload
	}
	if IsBooking(canonical.ID) {
		if (request.Resource.Type != "resource_booking" && request.Resource.Type != "visitor_resource_booking") || (request.Resource.Type == "visitor_resource_booking" && request.SubjectAccountID != "") || !canonicalNonzeroUUID(request.Resource.ID) || request.ExpiresAt == nil || request.ExpiresAt.IsZero() {
			return nil, fmt.Errorf("%w: booking reference and expiry required", ErrInvalidPayload)
		}
	}
	if strings.HasPrefix(canonical.ID, "account.email-correction-") {
		if !canonicalNonzeroUUID(request.SubjectAccountID) || request.Resource.Type != "email_correction" || !canonicalNonzeroUUID(request.Resource.ID) {
			return nil, fmt.Errorf("%w: email correction requires applicant subject and request UUID", ErrInvalidPayload)
		}
		if canonical.ID == "account.email-correction-verify" && (request.ExpiresAt == nil || request.ExpiresAt.IsZero()) {
			return nil, fmt.Errorf("%w: verification expiresAt is required", ErrInvalidPayload)
		}
		if canonical.ID == "account.email-correction-admin-review" {
			parsed, err := url.Parse(request.Payload["reviewUrl"])
			if err != nil || parsed.Path != "/data-requests/"+request.Resource.ID {
				return nil, fmt.Errorf("%w: review URL must identify the correction request", ErrInvalidPayload)
			}
		}
	}
	if canonical.ID == "account.oauth-onboarding-code" && canonical.Version == 4 {
		if value, ok := request.Payload["expiresAt"]; ok {
			deadline, err := time.Parse(time.RFC3339Nano, value)
			if err != nil || deadline.IsZero() || request.ExpiresAt == nil || !deadline.Equal(*request.ExpiresAt) {
				return nil, fmt.Errorf("%w: code expiry must match delivery expiresAt", ErrInvalidPayload)
			}
		}
	}
	return validatePayload(canonical, request.Payload)
}

func validatePayload(definition Definition, payload map[string]string) (map[string]string, error) {
	if IsRegistration(definition.ID) {
		return validateRegistrationPayload(definition.ID, payload)
	}
	if definition.ID == bookingManager || definition.ID == bookingDecision {
		return validateBookingPayload(definition, payload)
	}
	validated := make(map[string]string, len(payload))
	for key, value := range payload {
		if !definition.AllowedFields[key] {
			return nil, fmt.Errorf("%w: unexpected field %q", ErrInvalidPayload, key)
		}
		if key == "expiresAt" {
			deadline, err := time.Parse(time.RFC3339Nano, value)
			if err != nil || deadline.IsZero() {
				return nil, fmt.Errorf("%w: invalid code expiry", ErrInvalidPayload)
			}
			validated[key] = deadline.UTC().Format(time.RFC3339Nano)
			continue
		}
		if key == "provider" {
			if value != "google" && value != "line" && value != "microsoft" {
				return nil, fmt.Errorf("%w: unsupported provider", ErrInvalidPayload)
			}
			validated[key] = value
			continue
		}
		if key == "code" {
			if len(value) != 6 || strings.Trim(value, "0123456789") != "" {
				return nil, fmt.Errorf("%w: code must contain six digits", ErrInvalidPayload)
			}
			validated[key] = value
			continue
		}
		if key == "clickBehavior" {
			if value != "home" && value != "url" && value != "dismiss" {
				return nil, fmt.Errorf("%w: unsupported click behavior", ErrInvalidPayload)
			}
			validated[key] = value
			continue
		}
		if key == "subject" || key == "title" || key == "body" {
			maximum := 200
			if key == "body" {
				maximum = 20000
			}
			if strings.TrimSpace(value) == "" || len(value) > maximum || key != "body" && strings.ContainsAny(value, "\r\n") {
				return nil, fmt.Errorf("%w: invalid %s", ErrInvalidPayload, key)
			}
			validated[key] = strings.TrimSpace(value)
			continue
		}
		parsed, err := url.Parse(value)
		if err != nil || parsed.Host == "" || parsed.User != nil {
			return nil, fmt.Errorf("%w: %s must be an approved URL", ErrInvalidPayload, key)
		}
		host := strings.ToLower(parsed.Hostname())
		isHHC := host == "alive.org.tw" || strings.HasSuffix(host, ".alive.org.tw")
		isLocal := host == "localhost" || host == "127.0.0.1" || host == "::1"
		if (parsed.Scheme != "https" || !isHHC) && (parsed.Scheme != "http" || !isLocal) {
			return nil, fmt.Errorf("%w: %s must use an approved origin", ErrInvalidPayload, key)
		}
		if strings.HasPrefix(definition.ID, "account.email-correction-") && (value != parsed.String() || !validEmailCorrectionURL(definition.ID, parsed, isLocal)) {
			return nil, fmt.Errorf("%w: invalid email correction URL", ErrInvalidPayload)
		}
		validated[key] = parsed.String()
	}
	for key := range definition.RequiredFields {
		if validated[key] == "" {
			return nil, fmt.Errorf("%w: %s is required", ErrInvalidPayload, key)
		}
	}
	if definition.ID == "engagement.web-push" && definition.Version >= 2 {
		switch validated["clickBehavior"] {
		case "url":
			if validated["actionUrl"] == "" {
				return nil, fmt.Errorf("%w: actionUrl is required for URL clicks", ErrInvalidPayload)
			}
		case "home", "dismiss":
			if validated["actionUrl"] != "" {
				return nil, fmt.Errorf("%w: actionUrl is not allowed for this click behavior", ErrInvalidPayload)
			}
		}
	}
	return validated, nil
}

func cloneDefinition(definition Definition) Definition {
	definition.AllowedCallers = cloneSet(definition.AllowedCallers)
	definition.RequiredFields = cloneSet(definition.RequiredFields)
	definition.AllowedFields = cloneSet(definition.AllowedFields)
	definition.SupportedLocale = cloneSet(definition.SupportedLocale)
	return definition
}

func set(values ...string) map[string]bool {
	result := make(map[string]bool, len(values))
	for _, value := range values {
		result[value] = true
	}
	return result
}

func cloneSet(source map[string]bool) map[string]bool {
	clone := make(map[string]bool, len(source))
	for value, present := range source {
		clone[value] = present
	}
	return clone
}

func canonicalNonzeroUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func validEmailCorrectionURL(templateID string, parsed *url.URL, isLocal bool) bool {
	host := "account.alive.org.tw"
	if templateID == "account.email-correction-admin-review" {
		host = "admin.alive.org.tw"
	}
	if !(parsed.Scheme == "https" && parsed.Host == host) && !(parsed.Scheme == "http" && isLocal) {
		return false
	}
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.RawPath != "" {
		return false
	}
	switch templateID {
	case "account.email-correction-verify":
		token, ok := strings.CutPrefix(parsed.Fragment, "token=")
		return parsed.Path == "/data-requests/verify-email" && ok && token != "" && parsed.RawFragment == "" && strings.Trim(token, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") == ""
	case "account.email-correction-admin-review":
		id, ok := strings.CutPrefix(parsed.Path, "/data-requests/")
		return ok && canonicalNonzeroUUID(id) && parsed.Fragment == ""
	case "account.email-correction-security-notice":
		return parsed.Path == "/security" && parsed.Fragment == ""
	case "account.email-correction-completed":
		return parsed.Path == "/login" && parsed.Fragment == ""
	}
	return false
}
