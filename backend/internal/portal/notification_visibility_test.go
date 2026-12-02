package portal

import (
	"encoding/json"
	"io/fs"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestPostgresHistoricalNoticeVisibilityRequiresEvidence(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	ctx := t.Context()
	a := f.a
	operator, owner := a.Installation.OperatorID, a.Installation.OwnerStaffID
	challenge, err := a.Organization.BeginRegistration(ctx, nil, organization.RegistrationIntentRequest{BrandID: a.Installation.BrandID, Email: "notice-history@example.test", Password: "notice-history-password"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Organization.VerifyEmail(ctx, nil, challenge.Intent.ID, challenge.VerificationToken); err != nil {
		t.Fatal(err)
	}
	reg, err := a.Organization.CompleteRegistration(ctx, nil, organization.CompleteRegistrationInput{IntentID: challenge.Intent.ID, VerificationToken: challenge.VerificationToken})
	if err != nil {
		t.Fatal(err)
	}
	customer := reg.Customer.ID
	now := time.Now().UTC()
	created := now.Add(-2 * time.Hour)
	pricePayload, _ := json.Marshal(catalog.PriceVersion{Scope: catalog.PriceScope{Kind: "retail", SellerID: operator}})
	price := func(model string) catalog.CatalogChange {
		id := uuid.NewString()
		change := catalog.CatalogChange{ID: id, OperatorID: operator, Kind: "price", ResourceID: model, Payload: pricePayload, Fingerprint: id, EffectiveAt: created.Add(time.Minute), CreatedAt: created, State: "applied"}
		if err := a.DB.Create(&change).Error; err != nil {
			t.Fatal(err)
		}
		if err := a.DB.Table("tokenhub_catalog_change_notices").Create(map[string]any{"change_id": id, "operator_id": operator, "recipient_id": customer}).Error; err != nil {
			t.Fatal(err)
		}
		return change
	}
	mistaken, uncertain := price("unlisted-then-enabled"), price("unknown-listing-history")
	listedAt := created.Add(time.Hour)
	listing := catalog.CatalogChange{ID: uuid.NewString(), OperatorID: operator, Kind: "listing", ResourceID: mistaken.ResourceID, Payload: json.RawMessage(`{"enabled":true}`), Fingerprint: "first-listing", EffectiveAt: listedAt, CreatedAt: created, AppliedAt: &listedAt, State: "applied"}
	if err = a.DB.Create(&listing).Error; err != nil {
		t.Fatal(err)
	}
	receipt := commerce.Event{ID: uuid.NewString(), OperatorID: operator, AggregateID: uuid.NewString(), Kind: "order.created", Payload: json.RawMessage(`{}`), CreatedAt: created}
	if err = a.DB.Create(&receipt).Error; err != nil {
		t.Fatal(err)
	}
	for _, sample := range []struct{ key, recipient string }{
		{"catalog:" + mistaken.ID, customer},
		{"catalog:" + uncertain.ID, customer},
		{"catalog:" + mistaken.ID, owner},
		{"commerce:" + receipt.ID, customer},
		{"manual-customer-notice", customer},
	} {
		if _, err = a.Operations.Emit(ctx, nil, operations.Notification{OperatorID: operator, RecipientID: sample.recipient, BusinessKey: sample.key, Category: "mandatory", Severity: "info", Title: "Historical notice", Body: "Historical notice fixture"}); err != nil {
			t.Fatal(err)
		}
	}
	_, source := Migrations()
	sql, err := fs.ReadFile(source, "0015_hide_redundant_notifications.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err = a.DB.Exec(string(sql)).Error; err != nil {
		t.Fatal(err)
	}
	visible, _, err := a.Operations.ListNotificationsPage(ctx, customer, operator, "", "", 20)
	if err != nil || len(visible) != 2 {
		t.Fatal("customer inbox did not retain exactly the two unproven or manual notices", visible, err)
	}
	for _, notice := range visible {
		if notice.BusinessKey != "catalog:"+uncertain.ID && notice.BusinessKey != "manual-customer-notice" {
			t.Fatal("known redundant notice appeared in customer inbox", notice)
		}
	}
	unread, err := a.Operations.UnreadNotificationCount(ctx, customer, operator)
	if err != nil || unread != 2 {
		t.Fatal("unread count did not exclude hidden notices", unread, err)
	}
	personal, groups, _, err := a.Operations.ListNotificationGroups(ctx, owner, operator, "", "", "", 20)
	if err != nil || personal.TotalCount != 0 || len(groups) != 2 {
		t.Fatal("operator inbox and managing groups did not exclude hidden notices", personal, groups, err)
	}
	var hidden, receipts int64
	if err = a.DB.Table("operations_notifications").Where("operator_id=? AND hidden_at IS NOT NULL", operator).Count(&hidden).Error; err != nil || hidden != 3 {
		t.Fatal("migration did not preserve all hidden records", hidden, err)
	}
	if err = a.DB.Model(&commerce.Event{}).Where("id=?", receipt.ID).Count(&receipts).Error; err != nil || receipts != 1 {
		t.Fatal("original commerce event was lost", receipts, err)
	}
}
