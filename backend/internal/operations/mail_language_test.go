package operations

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/platform/httpx"
	"github.com/tokpath/tokstudio/backend/internal/platform/mail"
)

type languageMailBox struct{ messages []mail.Message }

func (b *languageMailBox) Send(_ context.Context, m mail.Message) error {
	b.messages = append(b.messages, m)
	return nil
}

func TestMailLanguageMigrationPreservesExistingPreferences(t *testing.T) {
	db := operationsDBBefore(t, "0013_add_mail_languages.sql")
	operator, recipient := uuid.NewString(), uuid.NewString()
	if err := db.Exec(`INSERT INTO operations_preferences(operator_id,recipient_id,marketing,usage_email,language,updated_at) VALUES(?,?,true,false,'ru',clock_timestamp())`, operator, recipient).Error; err != nil {
		t.Fatal(err)
	}
	migration, err := migrations.ReadFile("migrate/0013_add_mail_languages.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(string(migration)).Error; err != nil {
		t.Fatal(err)
	}
	var preference Preference
	if err := db.First(&preference).Error; err != nil || preference.Language != "ru" || !preference.Marketing || preference.UsageEmail {
		t.Fatal("migration changed existing language or consent", preference, err)
	}
	for _, language := range []string{"hi", "ms", "th"} {
		if err := db.Exec(`UPDATE operations_preferences SET language=?`, language).Error; err != nil {
			t.Fatal(language, err)
		}
	}
	if err := db.Exec(`UPDATE operations_preferences SET language='xx'`).Error; err == nil {
		t.Fatal("migration removed language validation")
	}
}

func TestNotificationMailLanguagePreservesConsentScopeAndAuthoredContent(t *testing.T) {
	s, _, _, operator, customer := opsFixture(t)
	ctx := t.Context()
	box := &languageMailBox{}
	s.Mail = box
	if _, err := s.SetPreferences(ctx, customer, operator, true, false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMailLanguage(ctx, customer, uuid.NewString(), "en"); err == nil {
		t.Fatal("other operator accepted")
	}
	if err := s.SetMailLanguage(ctx, customer, operator, "xx"); err == nil {
		t.Fatal("invalid language accepted")
	}
	for _, locale := range []string{"zh", "en", "ja", "ru", "hi", "ms", "th"} {
		if err := s.SetMailLanguage(ctx, customer, operator, locale); err != nil {
			t.Fatal(err)
		}
		pref, err := s.Preferences(ctx, customer, operator)
		if err != nil || !pref.Marketing || pref.UsageEmail || pref.Language != locale {
			t.Fatal("language changed consent", pref, err)
		}
		subscription := upcomingFundingFixture(operator, customer)
		if err := s.NotifyAdvanceRenewalShortfall(ctx, nil, subscription); err != nil {
			t.Fatal(err)
		}
		var notice Notification
		if err := s.DB.First(&notice, "reference=?", "subscription:"+subscription.ID).Error; err != nil {
			t.Fatal(err)
		}
		if notice.Title != "续费资金不足提醒" {
			t.Fatal("stored notification source changed", notice.Title)
		}
		if deliveries, err := s.RunNotifications(ctx, 1); err != nil || len(deliveries) != 1 || deliveries[0].State != "accepted" {
			t.Fatal(deliveries, err)
		}
		got := box.messages[len(box.messages)-1]
		if got.Subject != httpx.LocalizedText(locale, notice.Title) || got.Text != httpx.LocalizedText(locale, notice.Body) {
			t.Fatal(locale, got)
		}
	}
	// Updating subscriptions must preserve the language selected in the UI.
	if _, err := s.SetPreferences(ctx, customer, operator, false, true); err != nil {
		t.Fatal(err)
	}
	pref, err := s.Preferences(ctx, customer, operator)
	if err != nil || pref.Language != "th" {
		t.Fatal(pref, err)
	}
	authored := "付款已完成。This is operator-authored text."
	notice, err := s.Emit(ctx, nil, Notification{OperatorID: operator, RecipientID: customer, BusinessKey: "notice:authored", Category: "mandatory", Severity: "info", Title: "付款已完成", Body: authored})
	if err != nil {
		t.Fatal(err)
	}
	if notice.Title != "付款已完成" || notice.Body != authored {
		t.Fatal("authored content translated", notice)
	}
	if deliveries, err := s.RunNotifications(ctx, 1); err != nil || len(deliveries) != 0 {
		t.Fatal("authored notice sent by email", deliveries, err)
	}
}
