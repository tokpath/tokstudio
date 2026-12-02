package commerce

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"gorm.io/gorm"
)

// PaymentOrderCustomer is a trusted settlement projection. Current and original
// responsibility must match; the caller never accepts a customer from a webhook.
func (s *Service) PaymentOrderCustomer(ctx context.Context, tx *gorm.DB, sourceOperator, orderID string) (string, error) {
	if tx == nil || !validID(sourceOperator) || !validID(orderID) {
		return "", ErrInvalidInput
	}
	var r orderRow
	if e := tx.WithContext(ctx).Select("customer_id").Where("id=? AND (original_operator_id=? OR operator_id=?)", orderID, sourceOperator, sourceOperator).Take(&r).Error; e != nil {
		return "", e
	}
	return r.CustomerID, nil
}

type OrderCursor struct {
	At time.Time `json:"at"`
	ID string    `json:"id"`
}

func NextOrderCursor(order Order) string {
	body, _ := json.Marshal(OrderCursor{order.CreatedAt, order.ID})
	return base64.RawURLEncoding.EncodeToString(body)
}
func cursorQuery(q *gorm.DB, cursor string) (*gorm.DB, error) {
	if cursor == "" {
		return q, nil
	}
	body, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return nil, ErrInvalidInput
	}
	var value OrderCursor
	if json.Unmarshal(body, &value) != nil || !validID(value.ID) || value.At.IsZero() {
		return nil, ErrInvalidInput
	}
	return q.Where("(created_at,id)<(?,?)", value.At, value.ID), nil
}
func (s *Service) ListCustomerOrdersPage(ctx context.Context, tx *gorm.DB, customer, cursor, query string, limit int) ([]Order, error) {
	if !validID(customer) || limit < 1 || limit > 100 {
		return nil, ErrInvalidInput
	}
	return orderPage(s.dbFor(ctx, tx).Where("customer_id=?", customer), cursor, query, limit)
}

// ListCustomerPurchaseOrdersPage is the customer's purchase history. Balance
// top-ups are wallet funding, not package purchases, and stay on the top-up page.
func (s *Service) ListCustomerPurchaseOrdersPage(ctx context.Context, tx *gorm.DB, customer, cursor, query string, limit int) ([]Order, error) {
	if !validID(customer) || limit < 1 || limit > 100 {
		return nil, ErrInvalidInput
	}
	return orderPage(s.dbFor(ctx, tx).Where("customer_id=? AND kind<>?", customer, "topup"), cursor, query, limit)
}

// ListOperatorOrders never includes a child's retail orders. The application's
// staff permission check must authorize this exact operator before calling it.
func (s *Service) ListOperatorOrders(ctx context.Context, tx *gorm.DB, operator, cursor, query string, limit int, status ...string) ([]Order, error) {
	if !validID(operator) || limit < 1 || limit > 100 {
		return nil, ErrInvalidInput
	}
	q := s.dbFor(ctx, tx).Where("operator_id=?", operator)
	if len(status) > 0 && strings.TrimSpace(status[0]) != "" {
		q = q.Where("status=?", strings.TrimSpace(status[0]))
	}
	if strings.TrimSpace(query) != "" {
		term := "%" + strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(strings.TrimSpace(query)) + "%"
		q = q.Where(`(id::text ILIKE ? OR kind ILIKE ? OR status ILIKE ? OR customer_id IN (SELECT c.id FROM organization_customers c LEFT JOIN organization_customer_identities i ON i.customer_id=c.id AND i.is_current=true WHERE c.display_name ILIKE ? OR i.email_normalized ILIKE ?))`, term, term, term, term, term)
	}
	return orderPage(q, cursor, "", limit)
}
func orderPage(q *gorm.DB, cursor, query string, limit int) ([]Order, error) {
	q, err := cursorQuery(q, cursor)
	if err != nil {
		return nil, err
	}
	if query != "" {
		q = q.Where("(id::text ILIKE ? OR kind ILIKE ? OR status ILIKE ?)", "%"+query+"%", "%"+query+"%", "%"+query+"%")
	}
	var rows []orderRow
	if err := q.Order("created_at DESC,id DESC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	result := make([]Order, len(rows))
	for i, row := range rows {
		result[i] = Order(row)
	}
	return result, nil
}

type DeliveredPackage struct {
	Order                   Order
	Delivery                Delivery
	Subscription            *Subscription
	Name                    string
	RenewalManagedElsewhere bool
}

// ListCustomerDeliveries includes packages without auto-renewal. A subscription
// is managed from its latest delivered cycle, wherever that cycle is paginated.
func (s *Service) ListCustomerDeliveries(ctx context.Context, tx *gorm.DB, customer, cursor string, limit int) ([]DeliveredPackage, error) {
	if !validID(customer) || limit < 1 || limit > 100 {
		return nil, ErrInvalidInput
	}
	gdb := s.dbFor(ctx, tx)
	page, err := cursorQuery(gdb.Where("customer_id=? AND kind IN ('package','renewal') AND status='completed'", customer), cursor)
	if err != nil {
		return nil, err
	}
	var orders []orderRow
	if err := page.Order("created_at DESC,id DESC").Limit(limit).Find(&orders).Error; err != nil {
		return nil, err
	}
	result := make([]DeliveredPackage, 0, len(orders))
	if len(orders) == 0 {
		return result, nil
	}
	orderIDs := make([]string, 0, len(orders))
	subscriptionIDs := []string{}
	packageIDs := []string{}
	var quotes []quoteRow
	quoteIDs := []string{}
	for _, order := range orders {
		orderIDs = append(orderIDs, order.ID)
		if order.SubscriptionID != nil {
			subscriptionIDs = append(subscriptionIDs, *order.SubscriptionID)
		}
		if order.QuoteID != nil {
			quoteIDs = append(quoteIDs, *order.QuoteID)
		}
	}
	if err := gdb.Where("id IN ?", quoteIDs).Find(&quotes).Error; err != nil {
		return nil, err
	}
	quotePackages := map[string]string{}
	for _, quote := range quotes {
		quotePackages[quote.ID] = quote.PackageID
		packageIDs = append(packageIDs, quote.PackageID)
	}
	var packages []packageRow
	if err := gdb.Where("id IN ?", packageIDs).Find(&packages).Error; err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, pkg := range packages {
		names[pkg.ID] = pkg.Name
	}
	var deliveries []deliveryRow
	if err := gdb.Where("order_id IN ?", orderIDs).Find(&deliveries).Error; err != nil {
		return nil, err
	}
	byOrder := map[string]Delivery{}
	for _, delivery := range deliveries {
		byOrder[delivery.OrderID] = Delivery(delivery)
	}
	var subscriptions []subscriptionRow
	if err := gdb.Where("customer_id=? AND (source_order_id IN ? OR id IN ?)", customer, orderIDs, subscriptionIDs).Find(&subscriptions).Error; err != nil {
		return nil, err
	}
	bySubscription := map[string]Subscription{}
	bySource := map[string]string{}
	latestOrder := map[string]string{}
	ids := make([]string, 0, len(subscriptions))
	for _, subscription := range subscriptions {
		bySubscription[subscription.ID] = Subscription(subscription)
		bySource[subscription.SourceOrderID] = subscription.ID
		latestOrder[subscription.ID] = subscription.SourceOrderID
		ids = append(ids, subscription.ID)
	}
	if len(ids) > 0 {
		var latest []struct{ SubscriptionID, ID string }
		err := gdb.Raw(`SELECT DISTINCT ON (subscription_id) subscription_id,id FROM commerce_orders
 WHERE subscription_id IN ? AND customer_id=? AND kind='renewal' AND status='completed'
 ORDER BY subscription_id,created_at DESC,id DESC`, ids, customer).Scan(&latest).Error
		if err != nil {
			return nil, err
		}
		for _, cycle := range latest {
			latestOrder[cycle.SubscriptionID] = cycle.ID
		}
	}
	for _, row := range orders {
		item := DeliveredPackage{Order: Order(row), Delivery: byOrder[row.ID]}
		if row.QuoteID != nil {
			item.Name = names[quotePackages[*row.QuoteID]]
		}
		subscriptionID := bySource[row.ID]
		if row.SubscriptionID != nil {
			subscriptionID = *row.SubscriptionID
		}
		if subscription, ok := bySubscription[subscriptionID]; ok {
			if latestOrder[subscription.ID] == row.ID {
				copy := subscription
				item.Subscription = &copy
			} else {
				item.RenewalManagedElsewhere = true
			}
		}
		result = append(result, item)
	}
	return result, nil
}
func (s *Service) OperatorReceipts(ctx context.Context, tx *gorm.DB, operator, cursor string, limit int, filters ...string) ([]Receipt, error) {
	if !validID(operator) || limit < 1 || limit > 100 || (cursor != "" && !validID(cursor)) {
		return nil, ErrInvalidInput
	}
	q := s.dbFor(ctx, tx).Where("operator_id=?", operator).Order("id").Limit(limit)
	if len(filters) > 0 && strings.TrimSpace(filters[0]) != "" {
		search := strings.TrimSpace(filters[0])
		term := "%" + strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(search) + "%"
		var order *string
		if validID(search) {
			order = &search
		}
		q = q.Where("(verified_order_id=? OR id::text ILIKE ? OR provider ILIKE ? OR provider_receipt_id ILIKE ? OR payer_reference ILIKE ? OR recipient_reference ILIKE ? OR verification_evidence ILIKE ?)", order, term, term, term, term, term, term)
	}
	if len(filters) > 1 && strings.TrimSpace(filters[1]) != "" {
		q = q.Where("fee_status=?", strings.TrimSpace(filters[1]))
	}
	if cursor != "" {
		q = q.Where("id>?", cursor)
	}
	var rows []receiptRow
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	result := make([]Receipt, len(rows))
	for i, row := range rows {
		result[i] = Receipt(row)
	}
	return result, nil
}

// CustomerInvoiceReceiptReferences returns only original receipts actually
// allocated to this customer's orders in the authenticated current scope.
func (s *Service) CustomerInvoiceReceiptReferences(ctx context.Context, tx *gorm.DB, operator, customer, q, cursor string, limit int) ([]Receipt, error) {
	if !validID(operator) || !validID(customer) || limit < 1 || limit > 50 || len(q) > 200 {
		return nil, ErrInvalidInput
	}
	rows := []Receipt{}
	query := s.dbFor(ctx, tx).Table("commerce_receipts r").Select("DISTINCT r.*").Joins("JOIN commerce_receipt_allocations allocation ON allocation.receipt_id=r.id").Joins("JOIN commerce_orders o ON o.id=allocation.order_id").Where("o.customer_id=? AND o.operator_id=?", customer, operator)
	if cursor != "" {
		if !validID(cursor) {
			return nil, ErrInvalidInput
		}
		query = query.Where("r.id::text>?", cursor)
	}
	if q != "" {
		pattern := "%" + q + "%"
		query = query.Where("(r.id::text ILIKE ? OR r.provider_receipt_id ILIKE ?)", pattern, pattern)
	}
	e := query.Order("r.id").Limit(limit).Scan(&rows).Error
	return rows, e
}

// InvoicePurchase proves the original seller/customer relationship without
// tracing wallet payments back to individual top-ups.
func (s *Service) InvoicePurchase(ctx context.Context, tx *gorm.DB, operator, customer, order string) (Order, error) {
	var row orderRow
	if !validID(operator) || !validID(customer) || !validID(order) {
		return Order{}, ErrInvalidInput
	}
	e := s.dbFor(ctx, tx).Where("id=? AND original_operator_id=? AND customer_id=? AND kind IN ?", order, operator, customer, []string{"package", "renewal"}).Take(&row).Error
	return Order(row), e
}

// CustomerHistoricalReceiptReferences returns only original receipts actually
// allocated to the authenticated stable customer identity, including original issuers.
func (s *Service) CustomerHistoricalReceiptReferences(ctx context.Context, tx *gorm.DB, customer, q, cursor string, limit int) ([]Receipt, error) {
	if !validID(customer) || limit < 1 || limit > 50 || len(q) > 200 {
		return nil, ErrInvalidInput
	}
	rows := []Receipt{}
	query := s.dbFor(ctx, tx).Table("commerce_receipts r").Select("DISTINCT r.*").Joins("JOIN commerce_receipt_allocations allocation ON allocation.receipt_id=r.id").Joins("JOIN commerce_orders o ON o.id=allocation.order_id").Where("o.customer_id=?", customer)
	if cursor != "" {
		if !validID(cursor) {
			return nil, ErrInvalidInput
		}
		query = query.Where("r.id::text>?", cursor)
	}
	if q != "" {
		pattern := "%" + q + "%"
		query = query.Where("(r.id::text ILIKE ? OR r.provider_receipt_id ILIKE ?)", pattern, pattern)
	}
	e := query.Order("r.id").Limit(limit).Scan(&rows).Error
	return rows, e
}
func (s *Service) SearchOperatorReceipts(ctx context.Context, tx *gorm.DB, operator, q, cursor string, limit int, wholeReceipt ...bool) ([]Receipt, error) {
	if !validID(operator) || limit < 1 || limit > 50 || len(q) > 200 {
		return nil, ErrInvalidInput
	}
	rows := []Receipt{}
	query := s.dbFor(ctx, tx).Table("commerce_receipts").Where("operator_id=?", operator)
	if len(wholeReceipt) > 0 && wholeReceipt[0] {
		query = query.Where("allocated_money=0")
	}
	if cursor != "" {
		if !validID(cursor) {
			return nil, ErrInvalidInput
		}
		query = query.Where("id::text>?", cursor)
	}
	if q != "" {
		pattern := "%" + q + "%"
		query = query.Where("(id::text ILIKE ? OR provider_receipt_id ILIKE ? OR payer_reference ILIKE ?)", pattern, pattern, pattern)
	}
	e := query.Order("id").Limit(limit).Scan(&rows).Error
	return rows, e
}
