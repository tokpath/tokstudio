package operations

import (
	"context"
	"testing"

	"github.com/google/uuid"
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
