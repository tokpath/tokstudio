package operations

import (
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"time"
)

type CurrencyFlow struct {
	OperatorID     string         `json:"-"`
	Currency       string         `json:"currency"`
	Income         ledger.Decimal `json:"income"`
	Retail         ledger.Decimal `json:"retail"`
	Supply         ledger.Decimal `json:"supply"`
	Unmatched      ledger.Decimal `json:"unmatched"`
	Purchases      ledger.Decimal `json:"purchases"`
	Payouts        ledger.Decimal `json:"payouts"`
	Cost           ledger.Decimal `json:"cost"`
	Entries        int64          `json:"cost_entries"`
	HistoricalIn   ledger.Decimal `json:"historical_in"`
	HistoricalOut  ledger.Decimal `json:"historical_out"`
	HistoricalFees ledger.Decimal `json:"historical_fees"`
}

type CashMovement struct {
	ID           string          `json:"id,omitempty"`
	OperatorID   string          `json:"operator_id,omitempty"`
	Kind         string          `json:"kind,omitempty"`
	SourceID     string          `json:"source_id,omitempty"`
	Reference    string          `json:"reference,omitempty"`
	Currency     string          `json:"currency,omitempty"`
	Amount       ledger.Decimal  `json:"amount"`
	Quantity     *ledger.Decimal `json:"quantity,omitempty"`
	Provider     string          `json:"provider,omitempty"`
	StartsAt     *time.Time      `json:"starts_at,omitempty"`
	OccurredAt   *time.Time      `json:"occurred_at,omitempty"`
	RegisteredAt time.Time       `json:"registered_at"`
	AppliedAt    time.Time       `json:"applied_at"`
}

// One row for each party's recorded movement. No FX lookup. Unresolved
// receipts are real observations but are not recognized as retail income.
// An old payment without a confirmed timestamp retains NULL and is searchable
// by registration time. Each statement belongs to the interval containing
// the final instant of its service period [starts_at,ends_at).
const movements = `,raw_movements(operator_id,id,kind,source_id,reference,currency,amount,quantity,provider,starts_at,occurred_at,registered_at) AS NOT MATERIALIZED (
 SELECT r.operator_id,r.id::text,CASE WHEN r.exception_code='' OR r.supplied THEN 'sale' ELSE 'unmatched' END,
 coalesce(r.order_id,r.id)::text,r.reference,r.currency,r.amount,CASE WHEN o.receipt_id=r.id AND o.completed_at IS NOT NULL THEN o.quantity END,
 r.provider,NULL::timestamptz,r.paid_at,r.created_at
 FROM atg_receipts r LEFT JOIN atg_order_identities k ON k.id=r.order_id LEFT JOIN atg_orders o ON o.id=k.id AND o.created_at=k.created_at
 UNION ALL SELECT side.party,s.id::text,side.event,s.id::text,s.reference,s.currency,s.amount,s.quantity,NULL,NULL,s.received_at,s.created_at
 FROM atg_supplies s CROSS JOIN LATERAL (VALUES(s.supplier_id,'supply'),(s.buyer_id,'purchase')) side(party,event)
 UNION ALL SELECT side.party,s.id::text,side.event,s.id::text,s.reference,s.currency,-s.amount,-s.quantity,NULL,NULL,s.reversed_at,s.reversed_at
 FROM atg_supplies s CROSS JOIN LATERAL (VALUES(s.supplier_id,'supply_reversal'),(s.buyer_id,'purchase_reversal')) side(party,event)
 WHERE s.reversed_at IS NOT NULL
 UNION ALL SELECT operator_id,id::text,'payout',id::text,NULL,currency,amount,quantity,NULL,NULL,completed_at,created_at
 FROM atg_payouts WHERE status='paid'
 UNION ALL SELECT s.id,b.id,'provider_cost',b.id,NULL,b.currency,b.amount,NULL,b.provider_id,b.starts_at,b.ends_at,b.created_at
 FROM scope s CROSS JOIN model_actual_costs b WHERE s.kind='platform'
 UNION ALL SELECT operator_id,id::text,'historical_receipt',coalesce(verified_order_id,id)::text,reference,currency,amount,NULL,provider,NULL,paid_at,registered_at
 FROM history_receipts
 UNION ALL SELECT operator_id,id::text,'historical_fee',id::text,reference,currency,recipient_fee,NULL,provider,NULL,coalesce(settled_at,paid_at),registered_at
 FROM history_receipts WHERE recipient_fee IS NOT NULL
 UNION ALL SELECT operator_id,source_key,CASE WHEN kind='withdrawal' THEN 'historical_payout' ELSE 'historical_refund' END,
 coalesce(order_id::text,receipt_id::text,source_key),reference,currency,amount,NULL,NULL,NULL,occurred_at,created_at
 FROM history_events WHERE (kind='refund_payment' OR kind='withdrawal' AND status='paid') AND amount IS NOT NULL AND currency IS NOT NULL
), dated AS (
 SELECT r.*,CASE WHEN r.kind='provider_cost' THEN r.occurred_at-interval '1 microsecond' ELSE coalesce(r.occurred_at,r.registered_at) END applied_at
 FROM raw_movements r JOIN scope s ON s.id=r.operator_id WHERE (@currency = '' OR currency=@currency)
 AND (@provider = '' OR r.kind='provider_cost' AND r.provider=@provider)
), movements AS (
 SELECT * FROM dated WHERE applied_at>=@start AND applied_at<@end
) `

const currencyReport = `SELECT operator_id,currency,
 coalesce(sum(amount) FILTER (WHERE kind IN('sale','supply','supply_reversal')),0) income,
 coalesce(sum(amount) FILTER (WHERE kind='sale'),0) retail,
 coalesce(sum(amount) FILTER (WHERE kind IN('supply','supply_reversal')),0) supply,
 coalesce(sum(amount) FILTER (WHERE kind='unmatched'),0) unmatched,
 coalesce(sum(amount) FILTER (WHERE kind IN('purchase','purchase_reversal')),0) purchases,
 coalesce(sum(amount) FILTER (WHERE kind='payout'),0) payouts,
 coalesce(sum(amount) FILTER (WHERE kind='provider_cost'),0) cost,count(*) FILTER(WHERE kind='provider_cost') entries,
 coalesce(sum(amount) FILTER (WHERE kind='historical_receipt'),0) historical_in,
 coalesce(sum(amount) FILTER (WHERE kind IN('historical_payout','historical_refund')),0) historical_out,
 coalesce(sum(amount) FILTER (WHERE kind='historical_fee'),0) historical_fees
 FROM movements GROUP BY 1,2 ORDER BY 1,2`
