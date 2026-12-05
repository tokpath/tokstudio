package operations

import (
	"context"
	"sort"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/usage"
	"gorm.io/gorm"
)

// OriginalCurrencyTotal preserves distinct bases. Income and expense are actual
// external transfers, not recognized revenue or inferred settlement equivalents.
type OriginalCurrencyTotal struct {
	Currency                string         `json:"currency"`
	Income                  ledger.Decimal `json:"income"`
	Expense                 ledger.Decimal `json:"expense"`
	ReceiptFees             ledger.Decimal `json:"receipt_fees"`
	NetReceipts             ledger.Decimal `json:"net_receipts"`
	PendingReceiptFees      int64          `json:"pending_receipt_fees"`
	SupplierReportedCost    ledger.Decimal `json:"supplier_reported_cost"`
	SupplierReferenceCost   ledger.Decimal `json:"supplier_reference_cost"`
	SupplierActualCost      ledger.Decimal `json:"supplier_actual_cost"`
	SubscriptionActualCost  ledger.Decimal `json:"subscription_actual_cost"`
	SupplierReportedCount   int64          `json:"supplier_reported_count"`
	SupplierReferenceCount  int64          `json:"supplier_reference_count"`
	SupplierActualCount     int64          `json:"supplier_actual_count"`
	SubscriptionActualCount int64          `json:"subscription_actual_count"`
}

type SupplierCostMonth struct {
	Month         time.Time               `json:"month"`
	AcceptedMonth *time.Time              `json:"accepted_month,omitempty"`
	Totals        []OriginalCurrencyTotal `json:"totals"`
}

// A posted receipt supersedes its provider observation. Before posting, a
// confirmed provider net still represents cash in its original currency.
const recordedReceiptInflows = `
 SELECT settlement_currency AS currency,settlement_net_amount AS amount,COALESCE(paid_at,observed_at) AS paid_at
 FROM commerce_receipts WHERE operator_id=? AND settlement_net_amount IS NOT NULL
 UNION ALL
 SELECT f.fact->'merchant_net'->>'currency',(f.fact->'merchant_net'->>'amount')::numeric,
   COALESCE((f.fact->>'occurred_at')::timestamptz,f.observed_at)
 FROM payments_verified_facts f WHERE f.operator_id=? AND f.kind='receipt'
  AND f.fact->'merchant_net'->>'currency' IS NOT NULL
  AND NOT EXISTS(SELECT 1 FROM commerce_receipts r WHERE r.id::text=f.receipt_id)`

func settlementCurrencyReceiptCash(ctx context.Context, tx *gorm.DB, op, currency string, from, to time.Time) (received, closing ledger.Decimal, err error) {
	err = tx.WithContext(ctx).Raw(`SELECT COALESCE(sum(amount) FILTER(WHERE paid_at>=?),0)::text,COALESCE(sum(amount),0)::text
 FROM (`+recordedReceiptInflows+`) receipts WHERE currency=? AND paid_at<?`, from, op, op, currency, to).Row().Scan(&received, &closing)
	return
}

// Offline fee confirmations adjust native cash. Only same-currency evidence
// also belongs in settlement-currency costs, alongside legacy MONEY postings.
func settlementCurrencyManualReceiptFees(ctx context.Context, tx *gorm.DB, op, currency string, from, to time.Time) (amount ledger.Decimal, err error) {
	err = tx.WithContext(ctx).Raw(`SELECT COALESCE(sum(r.original_fee_amount),0)::text
 FROM commerce_receipts r JOIN commerce_events e ON e.operator_id=r.operator_id AND e.aggregate_id=r.id
 WHERE r.operator_id=? AND r.currency=? AND e.kind='receipt.manual_fee_confirmed'
 AND COALESCE(r.paid_at,r.observed_at)>=? AND COALESCE(r.paid_at,r.observed_at)<?`, op, currency, from, to).Row().Scan(&amount)
	return
}

func originalCurrencyFacts(ctx context.Context, tx *gorm.DB, op string, from, to time.Time, supplierTotals []OriginalCurrencyTotal) ([]OriginalCurrencyTotal, error) {
	totals := map[string]OriginalCurrencyTotal{}
	type transfer struct {
		Currency        string
		Income, Expense ledger.Decimal
	}
	rows := []transfer{}
	// A misdirected refund records an expense for the sender alone. Unknown
	// payment times use the initial observation time during accounting recovery.
	err := tx.WithContext(ctx).Raw(`SELECT currency,sum(income)::text AS income,sum(expense)::text AS expense FROM (
 SELECT currency,amount AS income,0::numeric AS expense FROM (`+recordedReceiptInflows+`) receipts WHERE paid_at>=? AND paid_at<?
 UNION ALL SELECT p.currency,0::numeric,p.amount::numeric FROM remediation_payment_observations p JOIN remediation_refund_legs l ON l.id=p.leg_id WHERE l.operator_id=? AND p.occurred_at>=? AND p.occurred_at<?
 UNION ALL SELECT p.currency,p.amount::numeric,0::numeric FROM remediation_payment_observations p JOIN remediation_refund_legs l ON l.id=p.leg_id JOIN remediation_cases c ON c.id=l.case_id JOIN cooperation_purchase_orders o ON o.id=c.order_id WHERE c.kind='procurement_nondelivery' AND o.buyer_id=? AND p.occurred_at>=? AND p.occurred_at<? AND NOT EXISTS(SELECT 1 FROM remediation_external_refund_observations x WHERE x.observation_id=p.id AND lower(x.address)<>lower(x.recipient_address))
 UNION ALL SELECT fact->'money'->>'currency',0::numeric,(fact->'money'->>'amount')::numeric FROM payments_verified_facts f WHERE f.operator_id=? AND f.kind='refund' AND COALESCE((fact->>'occurred_at')::timestamptz,f.observed_at)>=? AND COALESCE((fact->>'occurred_at')::timestamptz,f.observed_at)<? AND NOT EXISTS(SELECT 1 FROM remediation_payment_observations o WHERE o.business_key='provider:'||f.id)
 UNION ALL SELECT payload->'proof'->>'currency',0::numeric,(payload->'proof'->>'original_amount')::numeric FROM incentives_events WHERE operator_id=? AND kind='withdrawal.payment_verified' AND (payload->'proof'->>'paid_at')::timestamptz>=? AND (payload->'proof'->>'paid_at')::timestamptz<?
 UNION ALL SELECT r.currency,0::numeric,r.original_amount::numeric FROM commerce_receipts r JOIN (SELECT a.receipt_id,min(o.buyer_id::text) AS buyer_id FROM cooperation_purchase_allocations a JOIN cooperation_purchase_orders o ON o.id=a.order_id GROUP BY a.receipt_id HAVING count(DISTINCT o.buyer_id)=1) own ON own.receipt_id=r.id WHERE own.buyer_id=? AND COALESCE(r.paid_at,r.observed_at)>=? AND COALESCE(r.paid_at,r.observed_at)<? AND (SELECT sum(a.amount_money) FROM cooperation_purchase_allocations a WHERE a.receipt_id=r.id)=r.gross_money-r.payment_fee_money AND NOT EXISTS(SELECT 1 FROM commerce_receipt_allocations a WHERE a.receipt_id=r.id)
 ) transfers GROUP BY currency ORDER BY currency`, op, op, from, to, op, from, to, op, from, to, op, from, to, op, from, to, op, from, to).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		totals[r.Currency] = OriginalCurrencyTotal{Currency: r.Currency, Income: r.Income, Expense: r.Expense}
	}
	var feeRows []struct {
		Currency                 string
		ReceiptFees, NetReceipts ledger.Decimal
		PendingReceiptFees       int64
	}
	err = tx.WithContext(ctx).Raw(`SELECT currency,COALESCE(sum(fee),0)::text AS receipt_fees,COALESCE(sum(net),0)::text AS net_receipts,count(*) FILTER(WHERE fee IS NULL) AS pending_receipt_fees FROM (
 SELECT COALESCE(NULLIF(r.settlement_currency,''),r.currency) AS currency,CASE WHEN f.fact->'merchant_fee'->>'currency'=r.settlement_currency THEN (f.fact->'merchant_fee'->>'amount')::numeric WHEN r.settlement_currency=r.currency THEN r.original_fee_amount ELSE NULL END AS fee,r.settlement_net_amount AS net FROM commerce_receipts r LEFT JOIN payments_verified_facts f ON f.receipt_id=r.id::text AND f.kind='receipt' WHERE r.operator_id=? AND COALESCE(r.paid_at,r.observed_at)>=? AND COALESCE(r.paid_at,r.observed_at)<?
 UNION ALL SELECT COALESCE(fact->'merchant_net'->>'currency',fact->'money'->>'currency'),CASE WHEN fact->'merchant_fee'->>'currency'=COALESCE(fact->'merchant_net'->>'currency',fact->'money'->>'currency') THEN (fact->'merchant_fee'->>'amount')::numeric ELSE NULL END,(fact->'merchant_net'->>'amount')::numeric FROM payments_verified_facts f WHERE f.operator_id=? AND f.kind='receipt' AND COALESCE((fact->>'occurred_at')::timestamptz,f.observed_at)>=? AND COALESCE((fact->>'occurred_at')::timestamptz,f.observed_at)<? AND NOT EXISTS(SELECT 1 FROM commerce_receipts r WHERE r.id::text=f.receipt_id)
 ) receipts GROUP BY currency`, op, from, to, op, from, to).Scan(&feeRows).Error
	if err != nil {
		return nil, err
	}
	for _, f := range feeRows {
		r := totals[f.Currency]
		r.Currency = f.Currency
		r.ReceiptFees = f.ReceiptFees
		r.NetReceipts = f.NetReceipts
		r.PendingReceiptFees = f.PendingReceiptFees
		// Income is already the actual net received; do not deduct fees again.
		totals[f.Currency] = r
	}
	for _, c := range supplierTotals {
		r := totals[c.Currency]
		r.Currency = c.Currency
		r.SupplierReferenceCost, r.SupplierReferenceCount = c.SupplierReferenceCost, c.SupplierReferenceCount
		r.SupplierReportedCost, r.SupplierReportedCount = c.SupplierReportedCost, c.SupplierReportedCount
		r.SupplierActualCost, r.SupplierActualCount = c.SupplierActualCost, c.SupplierActualCount
		r.SubscriptionActualCost, r.SubscriptionActualCount = c.SubscriptionActualCost, c.SubscriptionActualCount
		totals[c.Currency] = r
	}
	return sortCurrencyTotals(totals), nil
}

func sortCurrencyTotals(totals map[string]OriginalCurrencyTotal) []OriginalCurrencyTotal {
	out := make([]OriginalCurrencyTotal, 0, len(totals))
	for _, r := range totals {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Currency < out[j].Currency })
	return out
}

func supplierCostFacts(ctx context.Context, tx *gorm.DB, from, to time.Time, u usage.FinancialSnapshot) ([]OriginalCurrencyTotal, []SupplierCostMonth, error) {
	var actuals []struct {
		Currency          string
		Month             *time.Time
		Amount            ledger.Decimal
		Subscription      ledger.Decimal
		AmountCount       int64
		SubscriptionCount int64
	}
	err := tx.WithContext(ctx).Raw(`SELECT currency,month,
 COALESCE(sum(amount) FILTER(WHERE subscription_kind=''),0)::text AS amount,
 COALESCE(sum(amount) FILTER(WHERE subscription_kind<>''),0)::text AS subscription,
 count(*) FILTER(WHERE subscription_kind='') AS amount_count,
 count(*) FILTER(WHERE subscription_kind<>'') AS subscription_count
 FROM (SELECT currency,date_trunc('month',created_at,'UTC') AS month,amount,subscription_kind FROM model_actual_costs WHERE created_at>=? AND created_at<?) bills
 GROUP BY GROUPING SETS ((currency),(month,currency))`, from, to).Scan(&actuals).Error
	if err != nil {
		return nil, nil, err
	}
	type period struct{ month, acceptedMonth time.Time }
	totals := map[period]map[string]OriginalCurrencyTotal{}
	currencies := func(month, acceptedMonth *time.Time) map[string]OriginalCurrencyTotal {
		key := period{}
		if month != nil {
			key.month = month.UTC()
		}
		if acceptedMonth != nil {
			key.acceptedMonth = acceptedMonth.UTC()
		}
		if totals[key] == nil {
			totals[key] = map[string]OriginalCurrencyTotal{}
		}
		return totals[key]
	}
	for _, costs := range [][]usage.SupplierCurrencyCosts{u.SupplierCosts, u.SupplierCostMonths} {
		for _, c := range costs {
			rows := currencies(c.Month, c.AcceptedMonth)
			r := rows[c.Currency]
			r.Currency = c.Currency
			r.SupplierReferenceCost, r.SupplierReferenceCount = c.ReferenceCost, c.ReferenceCount
			r.SupplierReportedCost, r.SupplierReportedCount = c.ReportedCost, c.ReportedCount
			rows[c.Currency] = r
		}
	}
	for _, bill := range actuals {
		rows := currencies(bill.Month, nil)
		r := rows[bill.Currency]
		r.Currency = bill.Currency
		r.SupplierActualCost, r.SupplierActualCount = bill.Amount, bill.AmountCount
		r.SubscriptionActualCost, r.SubscriptionActualCount = bill.Subscription, bill.SubscriptionCount
		rows[bill.Currency] = r
	}
	months := []SupplierCostMonth{}
	for period, rows := range totals {
		if !period.month.IsZero() {
			item := SupplierCostMonth{Month: period.month, Totals: sortCurrencyTotals(rows)}
			if !period.acceptedMonth.IsZero() {
				item.AcceptedMonth = &period.acceptedMonth
			}
			months = append(months, item)
		}
	}
	sort.Slice(months, func(i, j int) bool {
		a, b := months[i], months[j]
		if !a.Month.Equal(b.Month) {
			return a.Month.After(b.Month)
		}
		if a.AcceptedMonth == nil || b.AcceptedMonth == nil {
			return a.AcceptedMonth != nil
		}
		return a.AcceptedMonth.After(*b.AcceptedMonth)
	})
	return sortCurrencyTotals(totals[period{}]), months, nil
}
