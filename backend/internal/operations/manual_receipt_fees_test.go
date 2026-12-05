package operations_test

import (
	"testing"

	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
)

func TestFinancialReportUsesConfirmedManualReceiptFeesInTheirOwnCurrency(t *testing.T) {
	f := newNativeFinancialFixture(t, "USD")
	for _, entry := range []struct{ currency, gross, originalFee, originalAmount string }{
		{"USD", "102", "3.5", "102"}, {"EUR", "100", "0.5", "12.5"},
	} {
		receipt, err := f.commerce.RecordManualReceipt(f.ctx, nil, f.owner, commerce.VerifiedReceipt{
			OperatorID: f.operator, ProviderReceiptID: "offline-" + entry.currency,
			Currency: entry.currency, GrossMoney: ledger.MustDecimal(entry.gross), OriginalAmount: entry.originalAmount,
			FeeStatus: "pending", ValuationEvidence: "independently verified order amount",
		})
		if err != nil {
			t.Fatal(err)
		}
		fee := ledger.MustDecimal(entry.originalFee)
		if _, err = f.commerce.ConfirmManualReceiptFee(f.ctx, nil, commerce.ManualReceiptFeeInput{
			OperatorID: f.operator, ReceiptID: receipt.ID, ActorID: f.owner, OriginalFeeAmount: &fee, Evidence: "original bank fee statement",
		}); err != nil {
			t.Fatal(err)
		}
	}
	report := f.report(t, f.operator)
	usd := nativeTotal(t, report, "USD")
	eur := nativeTotal(t, report, "EUR")
	if usd.ReceiptFees.String() != "3.5" || usd.NetReceipts.String() != "98.5" || usd.Income.String() != "98.5" || usd.PendingReceiptFees != 0 ||
		eur.ReceiptFees.String() != "0.5" || eur.NetReceipts.String() != "12" || eur.Income.String() != "12" || eur.PendingReceiptFees != 0 {
		t.Fatal("fee report double-counted cash or lost original-currency fees", report.OriginalCurrencyTotals)
	}
	if report.Costs.PaymentFeesMoney.String() != "3.5" || report.Costs.TotalMoney.String() != "3.5" || !report.Revenue.TotalMoney.IsZero() ||
		report.Cash.RecordedInMoney.String() != "98.5" || report.Cash.ClosingRecordedNetMoney.String() != "98.5" {
		t.Fatal("settlement-currency totals mixed original currencies or revenue", report)
	}
}
