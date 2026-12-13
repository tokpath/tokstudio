package portal

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func TestPostgresPartnerWalletWritesWithOneConnectionAndClosedStorefront(t *testing.T) {
	f := setupPortal(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	operator, actor, brand := createPartnerChannel(t, f), f.a.Installation.OwnerStaffID, f.a.Installation.BrandID
	status, err := f.a.Organization.GetBusinessStatus(ctx, nil, operator)
	if err != nil || status.NewPurchase {
		t.Fatalf("fixture storefront must be closed: %+v, %v", status, err)
	}
	var registered organization.RegistrationResult
	if err := f.a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		registered, err = f.a.Organization.CreatePartnerCustomer(ctx, tx, operator, actor, uuid.NewString(), "Wallet fixture", nil, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	db, err := f.a.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	caller := partnerCaller{ID: actor, OperatorID: operator, BrandID: brand}
	resolve := func(ctx context.Context, tx *gorm.DB, id, external string) (string, error) {
		customer, _, err := f.a.resolvePartnerCustomer(ctx, tx, caller, partnerCustomerSelector{CustomerID: id, ExternalUserID: external})
		return customer.ID, err
	}
	params := func(values map[string]string) json.RawMessage {
		t.Helper()
		payload, err := json.Marshal(values)
		if err != nil {
			t.Fatal(err)
		}
		return payload
	}
	account := registered.Customer.ID
	credit := params(map[string]string{"customer_id": account, "transaction_id": "credit-1", "amount_atg": "25.5"})
	if _, e := f.a.partnerWallet(ctx, operator, actor, "wallet.credit", credit, resolve); e == nil {
		t.Fatal("issued from empty inventory")
	}
	if err := f.a.DB.Transaction(func(tx *gorm.DB) error {
		_, err := f.a.Ledger.MoveStock(ctx, tx, operator, actor, "supply", "supply", uuid.NewString(), "", ledger.MustDecimal("50"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	out, err := f.a.partnerWallet(ctx, operator, actor, "wallet.credit", credit, resolve)
	if err != nil {
		t.Fatal(err)
	}
	entry := out.(ledger.ExternalWalletEntry)
	if entry.After.AvailableATG.String() != "25.5" || entry.Type != "credit" || entry.Source != "partner_api" {
		t.Fatalf("credit: %+v", entry)
	}
	debit := params(map[string]string{"customer_id": account, "transaction_id": "debit-1", "amount_atg": "30"})
	if _, err := f.a.partnerWallet(ctx, operator, actor, "wallet.debit", debit, resolve); partnerFailure(err).Code != "insufficient_external_atg" {
		t.Fatalf("unexpected insufficient balance error: %v", err)
	}
	extra := params(map[string]string{"customer_id": account, "transaction_id": "credit-2", "amount_atg": "5"})
	if _, err := f.a.partnerWallet(ctx, operator, actor, "wallet.credit", extra, resolve); err != nil {
		t.Fatal(err)
	}
	out, err = f.a.partnerWallet(ctx, operator, actor, "wallet.debit", debit, resolve)
	if err != nil {
		t.Fatal(err)
	}
	if entry := out.(ledger.ExternalWalletEntry); entry.After.AvailableATG.String() != "0.5" || entry.AmountATG.String() != "-30" {
		t.Fatalf("debit retry: %+v", entry)
	}
	out, err = f.a.partnerWallet(ctx, operator, actor, "wallet.credit", credit, resolve)
	if err != nil || out.(ledger.ExternalWalletEntry).EntryID != entry.EntryID || out.(ledger.ExternalWalletEntry).After.AvailableATG.String() != "25.5" {
		t.Fatalf("credit replay changed its historical snapshot: %+v, %v", out, err)
	}
	stock, e := f.a.ATG.Stock(ctx, nil, operator)
	if e != nil || stock.Available.String() != "49.5" {
		t.Fatalf("stock not returned on debit or credited twice: %v, %v", stock, e)
	}
	get := params(map[string]string{"entry_id": entry.EntryID})
	if _, err := f.a.partnerWallet(ctx, uuid.NewString(), actor, "wallet.getTransaction", get, resolve); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("cross-operator wallet entry read: %v", err)
	}
}
