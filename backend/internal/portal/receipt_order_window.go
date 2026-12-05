package portal

type receiptOrderWindow struct {
	ID                string
	ReservationClosed bool
}

const receiptOrderWindowsSQL = `
 SELECT id,operator_id,expires_at AS payment_expires_at,created_at+interval '1 hour' AS hold_expires_at,closed_at,
 ` + customerOrderClosedForExpirySQL + ` AS reservation_closed,
 (status='pending' AND external_allocated_money=0 AND due_money>internal_money+commission_money) AS allocation_open,
 due_money-internal_money-commission_money-external_allocated_money AS external_due_money
 FROM commerce_orders
 UNION ALL
 SELECT id,supplier_id,expires_at,hold_expires_at,closed_at,
 (status='closed' AND closure_reason IN ('reservation_expired','provider_closed')),
 (status='awaiting_payment' AND allocated_money=0), due_money-allocated_money
 FROM cooperation_purchase_orders`
