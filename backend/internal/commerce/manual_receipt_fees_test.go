package commerce

import (
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestPostgresManualReceiptFeeKeepsDeliveredPrincipalAndPostsOneNativeCorrection(t *testing.T) {
	f := setup(t)
	order, err := f.s.CreateTopUpOrder(f.ctx, nil, CreateTopUpInput{CustomerID: f.customer, OperatorID: f.operator,
		BusinessKey: "topup", ExpectedOwnershipVersion: 1, AmountMoney: d("100")})
	if err != nil {
		t.Fatal(err)
	}
	fact := f.fact("offline-gross", "102", "0", order.CreatedAt)
	fact.VerifiedOrderID, fact.PaymentFeeMoney = &order.ID, d("2")
	fact.FeeStatus, fact.FeeMoney, fact.NetMoney = "pending", nil, nil
	receipt, err := f.s.RecordManualReceipt(f.ctx, nil, f.owner, fact)
	if err != nil || !receipt.CanConfirmReceiptFee() || receipt.SettlementNetAmount == nil || receipt.SettlementNetAmount.Cmp(d("102")) != 0 {
		t.Fatal(receipt, err)
	}
	f.allocate(t, "fund-topup", receipt, order, "100")
	if _, err := f.s.Fulfill(f.ctx, nil, order.ID, f.owner); err != nil {
		t.Fatal(err)
	}
	before, err := f.s.GetReceipt(f.ctx, nil, f.operator, receipt.ID)
	if err != nil || before.AllocatedMoney.Cmp(d("102")) != 0 || before.PaidAt == nil {
		t.Fatal("full receipt should be allocated with the fee charged to the payer", before, err)
	}
	input := ManualReceiptFeeInput{OperatorID: f.operator, ReceiptID: receipt.ID, ActorID: f.owner,
		OriginalFeeAmount: dp("3.125"), Evidence: "Bank statement line 14"}

	var concurrent sync.WaitGroup
	ready := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		concurrent.Go(func() {
			<-ready
			_, err := f.s.ConfirmManualReceiptFee(f.ctx, nil, input)
			results <- err
		})
	}
	close(ready)
	concurrent.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}

	replayed := input
	replayed.Evidence = "Different proof must not overwrite the first"
	if _, err := f.s.ConfirmManualReceiptFee(f.ctx, nil, replayed); err != nil {
		t.Fatal(err)
	}
	replayed.OriginalFeeAmount = dp("4")
	if _, err := f.s.ConfirmManualReceiptFee(f.ctx, nil, replayed); !errors.Is(err, ErrConflict) {
		t.Fatal("different amount accepted", err)
	}
	updated, err := f.s.GetReceipt(f.ctx, nil, f.operator, receipt.ID)
	if err != nil || updated.OriginalAmount != "102" || updated.GrossMoney.Cmp(d("102")) != 0 ||
		updated.AllocatedMoney.Cmp(before.AllocatedMoney) != 0 || updated.PaymentFeeMoney.Cmp(d("2")) != 0 ||
		updated.Fingerprint != before.Fingerprint || updated.VerificationEvidence != before.VerificationEvidence ||
		updated.VerifiedBy != before.VerifiedBy || updated.PaidAt == nil || !updated.PaidAt.Equal(*before.PaidAt) {
		t.Fatal("original receipt or order funding changed", updated, err)
	}
	if updated.OriginalFeeAmount == nil || updated.OriginalFeeAmount.String() != "3.125" || updated.FeeStatus != "confirmed" ||
		updated.FeeMoney == nil || updated.FeeMoney.String() != "3.125" || updated.NetMoney == nil || updated.NetMoney.String() != "98.875" ||
		updated.OriginalNetAmount == nil || updated.OriginalNetAmount.String() != "98.875" || updated.SettlementNetAmount == nil ||
		updated.SettlementNetAmount.String() != "98.875" || updated.CanConfirmReceiptFee() {
		t.Fatal("confirmed fee did not reconcile actual net", updated)
	}
	delivered, err := f.s.GetOrder(f.ctx, nil, f.customer, order.ID)
	if err != nil || delivered.Status != "completed" || delivered.DueMoney.Cmp(d("100")) != 0 || delivered.ExternalAllocatedMoney.Cmp(d("100")) != 0 {
		t.Fatal("delivered order must retain only its principal", delivered, err)
	}
	if got := f.balance(t, "customer:money").Balance.String(); got != "100" {
		t.Fatal("confirmed fee reduced delivered principal", got)
	}
	var chargedFee ledger.Account
	if err := f.db.Where("operator_id=? AND purpose='control:payment_fees' AND unit=?", f.operator, ledger.MoneyUnit).Take(&chargedFee).Error; err != nil || chargedFee.Balance.Cmp(d("2")) != 0 {
		t.Fatal("fee charged to the payer changed", chargedFee, err)
	}
	for purpose, want := range map[string]string{"control:external_cash": "-98.875", "control:receipt_settlement": "98.875"} {
		var account ledger.Account
		if err := f.db.Where("operator_id=? AND purpose=? AND unit='USD'", f.operator, purpose).Take(&account).Error; err != nil || account.Balance.String() != want {
			t.Fatal("wrong original-currency balance", purpose, want, account, err)
		}
	}
	var sourceJournals []ledger.Journal
	if err := f.db.Where("operator_id=? AND source_id=?", f.operator, receipt.ID).Find(&sourceJournals).Error; err != nil || len(sourceJournals) != 3 {
		t.Fatal("original, native settlement and one difference expected", sourceJournals, err)
	}
	proofs, err := f.s.OperatorReceiptFeeProofs(f.ctx, nil, f.operator, []string{receipt.ID})
	if err != nil || len(proofs) != 1 || proofs[0].Evidence != input.Evidence || proofs[0].VerifiedBy != f.owner || proofs[0].VerifiedAt.IsZero() {
		t.Fatal("original fee proof lost or duplicated", proofs, err)
	}
	input.ActorID = uuid.NewString()
	if _, err := f.s.ConfirmManualReceiptFee(f.ctx, nil, input); !errors.Is(err, organization.ErrForbidden) {
		t.Fatal("unauthorized fee confirmation replay", err)
	}
}

func TestPostgresManualReceiptFeePreservesForeignCurrencyAndAcceptsZeroNet(t *testing.T) {
	f := setup(t)
	receipt, err := f.s.RecordManualReceipt(f.ctx, nil, f.owner, VerifiedReceipt{OperatorID: f.operator,
		ProviderReceiptID: "offline-eur", GrossMoney: d("102"), Currency: "EUR", OriginalAmount: "3.5", FeeStatus: "pending",
		ValuationEvidence: "Verified order settlement evidence"})
	if err != nil {
		t.Fatal(err)
	}
	input := ManualReceiptFeeInput{OperatorID: f.operator, ReceiptID: receipt.ID, ActorID: f.owner, Evidence: "EUR fee equals EUR payment"}
	input.OriginalFeeAmount = dp("3.500000000000000001")
	if _, err := f.s.ConfirmManualReceiptFee(f.ctx, nil, input); !errors.Is(err, ErrInvalidInput) {
		t.Fatal("fee exceeds original amount", err)
	}
	input.OriginalFeeAmount = dp("3.5")
	updated, err := f.s.ConfirmManualReceiptFee(f.ctx, nil, input)
	if err != nil || updated.OriginalFeeAmount == nil || updated.OriginalFeeAmount.String() != "3.5" ||
		updated.SettlementCurrency != "EUR" || updated.SettlementNetAmount == nil || !updated.SettlementNetAmount.IsZero() ||
		updated.FeeStatus != "pending" || updated.FeeMoney != nil || updated.NetMoney != nil {
		t.Fatal("foreign fee and zero actual net must stay in their original currency", updated, err)
	}
	var cash ledger.Account
	if err := f.db.Where("operator_id=? AND purpose='control:external_cash' AND unit='EUR'", f.operator).Take(&cash).Error; err != nil || !cash.Balance.IsZero() {
		t.Fatal("wrong original-currency cash", cash, err)
	}

	legacy, err := f.s.RecordReceipt(f.ctx, nil, VerifiedReceipt{OperatorID: f.operator, Provider: "manual:" + uuid.NewString(),
		ProviderReceiptID: "manual-adapter-eur", VerifiedBy: "staff:" + f.owner, GrossMoney: d("20"), Currency: "EUR", OriginalAmount: "3.5",
		FeeStatus: "pending", ValuationEvidence: "Verified order settlement evidence"})
	if err != nil || legacy.SettlementNetAmount != nil || !legacy.CanConfirmReceiptFee() {
		t.Fatal("older offline receipt lacks a fee confirmation path", legacy, err)
	}
	input.ReceiptID, input.OriginalFeeAmount, input.Evidence = legacy.ID, dp("0.5"), "EUR account statement"
	confirmed, err := f.s.ConfirmManualReceiptFee(f.ctx, nil, input)
	if err != nil || confirmed.SettlementNetAmount == nil || confirmed.SettlementNetAmount.String() != "3" || confirmed.FeeMoney != nil {
		t.Fatal("initial native settlement should record the verified net once", confirmed, err)
	}
	if err = f.db.Take(&cash, "id=?", cash.ID).Error; err != nil || cash.Balance.String() != "-3" {
		t.Fatal("initial native posting did not record actual EUR inflow", cash, err)
	}
}
