package templates

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/HallelujahHomeChurch/notification-api/internal/contracts"
	"github.com/stretchr/testify/require"
)

func TestDeliveryClassForPersistedTemplateVersions(t *testing.T) {
	wantByTemplate := map[string]DeliveryClass{
		RegistrationVerification: DeliveryClassTransactional, RegistrationNotice: DeliveryClassTransactional,
		AnnualFees:     DeliveryClassTransactional,
		bookingManager: DeliveryClassTransactional, bookingCode: DeliveryClassTransactional, bookingDecision: DeliveryClassTransactional,
		"account.email-correction-verify":          DeliveryClassTransactional,
		"account.email-correction-security-notice": DeliveryClassTransactional,
		"account.email-correction-admin-review":    DeliveryClassTransactional,
		"account.family-invitation":                DeliveryClassTransactional,
		"account.email-correction-completed":       DeliveryClassTransactional,
		"account.verify-email":                     DeliveryClassTransactional,
		"account.reset-password":                   DeliveryClassTransactional,
		"account.oauth-link-confirmation":          DeliveryClassTransactional,
		"account.oauth-onboarding-code":            DeliveryClassTransactional,
		"engagement.newsletter":                    DeliveryClassBulk,
		"engagement.web-push":                      DeliveryClassBulk,
	}
	require.Len(t, wantByTemplate, len(definitions))
	for id, versions := range definitions {
		want, ok := wantByTemplate[id]
		require.True(t, ok, "missing class fixture for %s", id)
		for version, definition := range versions {
			got, err := ResolveVersion(id, version, definition.Channel)
			require.NoError(t, err)
			require.Equal(t, want, got.DeliveryClass, "%s version %d", id, version)
			require.Equal(t, want, DeliveryClassFor(id, version), "%s version %d", id, version)
		}
	}
}

func TestGovernanceKnownTemplatePayloadFieldsMatchRegistry(t *testing.T) {
	governanceFields := map[string][]string{
		"account.family-invitation/1/email":                {},
		"operations.registration-verification/1/email":     {"proof"},
		"operations.registration-notice/1/email":           {"notice"},
		"operations.annual-fees/1/email":                   {"notice"},
		"operations.booking-manager/1/email":               {"event", "resourceName", "startsAt", "endsAt", "previousStartsAt", "previousEndsAt"},
		"operations.booking-code/1/email":                  {"code"},
		"operations.booking-decision/1/email":              {"decision", "startsAt", "endsAt", "previousStartsAt", "previousEndsAt"},
		"account.email-correction-verify/1/email":          {"verifyUrl"},
		"account.email-correction-security-notice/1/email": {"actionUrl"},
		"account.email-correction-admin-review/1/email":    {"reviewUrl"},
		"account.email-correction-completed/1/email":       {"actionUrl"},
		"account.verify-email/1/email":                     {"verifyUrl"},
		"account.verify-email/2/email":                     {"verifyUrl"},
		"account.verify-email/3/email":                     {"verifyUrl"},
		"account.reset-password/1/email":                   {"resetUrl"},
		"account.reset-password/2/email":                   {"resetUrl"},
		"account.reset-password/3/email":                   {"resetUrl"},
		"account.oauth-link-confirmation/1/email":          {"confirmUrl", "provider"},
		"account.oauth-link-confirmation/2/email":          {"confirmUrl", "provider"},
		"account.oauth-link-confirmation/3/email":          {"confirmUrl", "provider"},
		"account.oauth-onboarding-code/1/email":            {"code", "provider"},
		"account.oauth-onboarding-code/2/email":            {"code", "provider"},
		"account.oauth-onboarding-code/3/email":            {"code", "provider"},
		"account.oauth-onboarding-code/4/email":            {"code", "provider", "expiresAt"},
		"engagement.newsletter/1/email":                    {"subject", "body", "actionUrl", "unsubscribeUrl"},
		"engagement.newsletter/2/email":                    {"subject", "body", "actionUrl", "unsubscribeUrl", "oneClickUnsubscribeUrl"},
		"engagement.newsletter/3/email":                    {"subject", "body", "actionUrl", "unsubscribeUrl", "oneClickUnsubscribeUrl"},
		"engagement.web-push/1/web_push":                   {"title", "body", "actionUrl"},
		"engagement.web-push/2/web_push":                   {"title", "body", "clickBehavior", "actionUrl"},
		"engagement.web-push/3/web_push":                   {"title", "body", "clickBehavior", "actionUrl"},
	}

	matched := 0
	for templateID, versions := range definitions {
		for version, definition := range versions {
			key := fmt.Sprintf("%s/%d/%s", templateID, version, definition.Channel)
			want, ok := governanceFields[key]
			require.True(t, ok, "registry entry %s is missing from governance allowlist", key)
			require.ElementsMatch(t, want, mapKeys(definition.AllowedFields), key)
			matched++
		}
	}
	require.Equal(t, len(governanceFields), matched, "governance allowlist contains unknown registry entries")
}

func mapKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	return keys
}

func TestResolveAccountTemplates(t *testing.T) {
	ttls := map[string]time.Duration{
		"account.verify-email":            24 * time.Hour,
		"account.reset-password":          time.Hour,
		"account.oauth-link-confirmation": 15 * time.Minute,
		"account.oauth-onboarding-code":   30 * time.Minute,
	}
	for templateID, ttl := range ttls {
		definition, err := Resolve(templateID, "email")
		if err != nil {
			t.Fatalf("Resolve(%q, email) error = %v", templateID, err)
		}
		wantVersion := 2
		if templateID == "account.oauth-onboarding-code" {
			wantVersion = 4
		}
		if definition.Version != wantVersion {
			t.Fatalf("Resolve(%q, email).Version = %d, want %d", templateID, definition.Version, wantVersion)
		}
		if definition.Channel != "email" {
			t.Fatalf("Resolve(%q, email).Channel = %q, want email", templateID, definition.Channel)
		}
		if definition.TTL != ttl {
			t.Fatalf("Resolve(%q, email).TTL = %s, want %s", templateID, definition.TTL, ttl)
		}
	}
}

func TestJapaneseAndKoreanTemplateVersionsRemainDormantUntilConsumersSelectThem(t *testing.T) {
	templates := map[string]string{
		"account.verify-email":            "email",
		"account.reset-password":          "email",
		"account.oauth-link-confirmation": "email",
		"account.oauth-onboarding-code":   "email",
		"engagement.newsletter":           "email",
		"engagement.web-push":             "web_push",
	}
	for templateID, channel := range templates {
		t.Run(templateID, func(t *testing.T) {
			current, err := Resolve(templateID, channel)
			if err != nil {
				t.Fatal(err)
			}
			wantVersion := 2
			if templateID == "account.oauth-onboarding-code" {
				wantVersion = 4
			}
			if current.Version != wantVersion {
				t.Fatalf("Resolve(%q).Version = %d, want %d", templateID, current.Version, wantVersion)
			}
			future, err := ResolveVersion(templateID, 3, channel)
			if err != nil {
				t.Fatal(err)
			}
			for _, locale := range []string{"zh-Hant", "zh-Hans", "en", "ja", "ko"} {
				if !future.SupportedLocale[locale] {
					t.Fatalf("v3 locale %q is unsupported", locale)
				}
			}
		})
	}
}

func TestHistoricalTemplateVersionsKeepTheirThreeLocaleContract(t *testing.T) {
	templates := map[string]string{
		"account.verify-email":            "email",
		"account.reset-password":          "email",
		"account.oauth-link-confirmation": "email",
		"account.oauth-onboarding-code":   "email",
		"engagement.newsletter":           "email",
		"engagement.web-push":             "web_push",
	}
	for templateID, channel := range templates {
		for _, version := range []int{1, 2} {
			t.Run(templateID, func(t *testing.T) {
				definition, err := ResolveVersion(templateID, version, channel)
				if err != nil {
					t.Fatal(err)
				}
				if len(definition.SupportedLocale) != 3 || !definition.SupportedLocale["zh-Hant"] || !definition.SupportedLocale["zh-Hans"] || !definition.SupportedLocale["en"] || definition.SupportedLocale["ja"] || definition.SupportedLocale["ko"] {
					t.Fatalf("historical v%d locales = %#v", version, definition.SupportedLocale)
				}
			})
		}
	}
}

func TestValidateNewsletterTemplate(t *testing.T) {
	definition, err := Resolve("engagement.newsletter", "email")
	if err != nil {
		t.Fatal(err)
	}
	request := verificationRequest(map[string]string{
		"subject": "August news", "body": "Church updates",
		"unsubscribeUrl":         "https://www.alive.org.tw/zh-Hant/newsletter/unsubscribe?token=opaque",
		"oneClickUnsubscribeUrl": "https://www.alive.org.tw/api/engagement/v1/newsletter/unsubscribe?token=opaque",
	})
	request.TemplateID = definition.ID
	if _, err := Validate(definition, "engagement-api", request); err != nil {
		t.Fatal(err)
	}
	request.Payload["subject"] = "unsafe\r\nBcc: other@example.test"
	if _, err := Validate(definition, "engagement-api", request); !errors.Is(err, ErrInvalidPayload) {
		t.Fatalf("header injection error = %v", err)
	}
	delete(request.Payload, "oneClickUnsubscribeUrl")
	if _, err := Validate(definition, "engagement-api", request); !errors.Is(err, ErrInvalidPayload) {
		t.Fatalf("missing one-click unsubscribe URL error = %v", err)
	}
}

func TestValidateWebPushTemplate(t *testing.T) {
	definition, err := Resolve("engagement.web-push", "web_push")
	if err != nil {
		t.Fatal(err)
	}
	request := contracts.SendRequest{
		TemplateID: definition.ID,
		Channel:    definition.Channel,
		Payload: map[string]string{
			"title":         "August news",
			"body":          "Church updates",
			"clickBehavior": "url",
			"actionUrl":     "https://www.alive.org.tw/zh-Hant/news",
		},
	}
	if _, err := Validate(definition, "engagement-api", request); err != nil {
		t.Fatal(err)
	}
	request.Payload["title"] = "unsafe\r\nheader"
	if _, err := Validate(definition, "engagement-api", request); !errors.Is(err, ErrInvalidPayload) {
		t.Fatalf("header injection error = %v", err)
	}
}

func TestValidateWebPushClickBehavior(t *testing.T) {
	definition, err := Resolve("engagement.web-push", "web_push")
	if err != nil {
		t.Fatal(err)
	}
	base := contracts.SendRequest{TemplateID: definition.ID, Channel: definition.Channel}
	for _, test := range []struct {
		name    string
		payload map[string]string
		valid   bool
	}{
		{name: "home", payload: map[string]string{"title": "消息", "body": "內容", "clickBehavior": "home"}, valid: true},
		{name: "dismiss", payload: map[string]string{"title": "消息", "body": "內容", "clickBehavior": "dismiss"}, valid: true},
		{name: "url", payload: map[string]string{"title": "消息", "body": "內容", "clickBehavior": "url", "actionUrl": "https://www.alive.org.tw/zh-Hant/news"}, valid: true},
		{name: "url missing target", payload: map[string]string{"title": "消息", "body": "內容", "clickBehavior": "url"}},
		{name: "dismiss with target", payload: map[string]string{"title": "消息", "body": "內容", "clickBehavior": "dismiss", "actionUrl": "https://www.alive.org.tw/zh-Hant/news"}},
		{name: "unknown", payload: map[string]string{"title": "消息", "body": "內容", "clickBehavior": "unknown"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := base
			request.Payload = test.payload
			_, err := Validate(definition, "engagement-api", request)
			if (err == nil) != test.valid {
				t.Fatalf("Validate() error = %v, valid = %v", err, test.valid)
			}
		})
	}
}

func TestValidateOAuthOnboardingCode(t *testing.T) {
	definition := mustResolve(t, "account.oauth-onboarding-code")
	request := verificationRequest(map[string]string{"code": "123456", "provider": "line"})
	request.TemplateID = definition.ID

	if _, err := Validate(definition, "account-api", request); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	for _, code := range []string{"12345", "1234567", "abcdef"} {
		request.Payload["code"] = code
		if _, err := Validate(definition, "account-api", request); !errors.Is(err, ErrInvalidPayload) {
			t.Fatalf("Validate(code=%q) error = %v, want ErrInvalidPayload", code, err)
		}
	}
}

func TestValidateOAuthLinkConfirmation(t *testing.T) {
	definition := mustResolve(t, "account.oauth-link-confirmation")
	request := verificationRequest(map[string]string{
		"confirmUrl": "https://account.alive.org.tw/oauth/link#token=opaque",
		"provider":   "google",
	})
	request.TemplateID = definition.ID

	payload, err := Validate(definition, "account-api", request)
	if err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	if payload["provider"] != "google" {
		t.Fatalf("Validate() payload = %#v", payload)
	}

	request.Payload["provider"] = "untrusted"
	if _, err := Validate(definition, "account-api", request); !errors.Is(err, ErrInvalidPayload) {
		t.Fatalf("Validate() error = %v, want ErrInvalidPayload", err)
	}
}

func TestValidateAllowsAccountAPICaller(t *testing.T) {
	definition := mustResolve(t, "account.verify-email")
	payload, err := Validate(definition, "account-api", verificationRequest(map[string]string{
		"verifyUrl": "https://account.alive.org.tw/verify-email?token=opaque",
	}))
	if err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	if payload["verifyUrl"] != "https://account.alive.org.tw/verify-email?token=opaque" {
		t.Fatalf("Validate() payload = %#v", payload)
	}
}

func TestValidateRejectsUnauthorizedCaller(t *testing.T) {
	definition := mustResolve(t, "account.verify-email")
	_, err := Validate(definition, "hhc-web-api", verificationRequest(map[string]string{
		"verifyUrl": "https://account.alive.org.tw/verify-email?token=opaque",
	}))
	if !errors.Is(err, ErrForbiddenCaller) {
		t.Fatalf("Validate() error = %v, want ErrForbiddenCaller", err)
	}
}

func TestValidateRejectsUnknownPayloadField(t *testing.T) {
	definition := mustResolve(t, "account.verify-email")
	_, err := Validate(definition, "account-api", verificationRequest(map[string]string{
		"verifyUrl": "https://account.alive.org.tw/verify-email?token=opaque",
		"subject":   "caller controlled",
	}))
	if !errors.Is(err, ErrInvalidPayload) {
		t.Fatalf("Validate() error = %v, want ErrInvalidPayload", err)
	}
}

func TestValidateRejectsMissingRequiredURL(t *testing.T) {
	definition := mustResolve(t, "account.reset-password")
	request := verificationRequest(map[string]string{})
	request.TemplateID = "account.reset-password"

	_, err := Validate(definition, "account-api", request)
	if !errors.Is(err, ErrInvalidPayload) {
		t.Fatalf("Validate() error = %v, want ErrInvalidPayload", err)
	}
}

func TestValidateRejectsUnsafeURL(t *testing.T) {
	definition := mustResolve(t, "account.verify-email")
	_, err := Validate(definition, "account-api", verificationRequest(map[string]string{
		"verifyUrl": "javascript:alert(1)",
	}))
	if !errors.Is(err, ErrInvalidPayload) {
		t.Fatalf("Validate() error = %v, want ErrInvalidPayload", err)
	}
}

func TestValidateAllowsHHCAndLocalDevelopmentOrigins(t *testing.T) {
	definition := mustResolve(t, "account.verify-email")
	for _, verifyURL := range []string{
		"https://alive.org.tw/verify-email?token=opaque",
		"https://account.alive.org.tw/verify-email?token=opaque",
		"https://account.alive.org.tw/verify-email#token=opaque",
		"http://localhost:5173/verify-email?token=opaque",
		"http://127.0.0.1:8080/verify-email?token=opaque",
		"http://[::1]:3000/verify-email?token=opaque",
	} {
		t.Run(verifyURL, func(t *testing.T) {
			if _, err := Validate(definition, "account-api", verificationRequest(map[string]string{"verifyUrl": verifyURL})); err != nil {
				t.Fatalf("Validate(%q) error = %v", verifyURL, err)
			}
		})
	}
}

func TestValidateRejectsUntrustedURLOrigins(t *testing.T) {
	definition := mustResolve(t, "account.verify-email")
	for _, verifyURL := range []string{
		"http://account.alive.org.tw/verify-email?token=opaque",
		"https://alive.org.tw.evil.test/verify-email?token=opaque",
		"https://user@account.alive.org.tw/verify-email?token=opaque",
		"https://example.test/verify-email?token=opaque",
	} {
		t.Run(verifyURL, func(t *testing.T) {
			_, err := Validate(definition, "account-api", verificationRequest(map[string]string{"verifyUrl": verifyURL}))
			if !errors.Is(err, ErrInvalidPayload) {
				t.Fatalf("Validate(%q) error = %v, want ErrInvalidPayload", verifyURL, err)
			}
		})
	}
}

func mustResolve(t *testing.T, templateID string) Definition {
	t.Helper()
	definition, err := Resolve(templateID, "email")
	if err != nil {
		t.Fatalf("Resolve(%q, email) error = %v", templateID, err)
	}
	return definition
}

func verificationRequest(payload map[string]string) contracts.SendRequest {
	return contracts.SendRequest{
		TemplateID: "account.verify-email",
		Channel:    "email",
		Target:     contracts.Target{Type: "email", Address: "user@example.test"},
		Locale:     "en",
		Payload:    payload,
		Resource:   contracts.Resource{Type: "account", ID: "user-id"},
	}
}
