package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"sort"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

type GrantSource struct {
	Kind   string  `json:"kind"`
	Amount Decimal `json:"amount"`
}
type GrantInput struct {
	OperatorID  string        `json:"operator_id"`
	CustomerID  string        `json:"customer_id"`
	OrderID     string        `json:"order_id"`
	BusinessKey string        `json:"business_key"`
	ActorID     string        `json:"actor_id"`
	Reason      string        `json:"reason"`
	PaidMoney   Decimal       `json:"paid_money"`
	Sources     []GrantSource `json:"sources"`
	EffectiveAt time.Time     `json:"effective_at"`
	ExpiresAt   *time.Time    `json:"expires_at,omitempty"`
}
type Grant struct {
	ID                 string     `json:"id"`
	OperatorID         string     `json:"operator_id"`
	OriginalOperatorID string     `json:"original_operator_id"`
	CustomerID         string     `json:"customer_id"`
	AccountID          string     `json:"account_id"`
	OrderID            string     `json:"order_id"`
	BusinessKey        string     `json:"business_key"`
	Fingerprint        string     `json:"-"`
	PaidMoney          Decimal    `json:"paid_money"`
	Total              Decimal    `json:"total"`
	Consumed           Decimal    `json:"consumed"`
	Expired            Decimal    `json:"expired"`
	Cancelled          Decimal    `json:"cancelled"`
	ConsumedPaidMoney  Decimal    `json:"consumed_paid_money"`
	ExpiredPaidMoney   Decimal    `json:"expired_paid_money"`
	CancelledPaidMoney Decimal    `json:"cancelled_paid_money"`
	EffectiveAt        time.Time  `json:"effective_at"`
	ExpiresAt          *time.Time `json:"expires_at,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
}

func (Grant) TableName() string { return "ledger_grants" }

type grantSourceRow struct {
	GrantID   string
	Kind      string
	Quantity  Decimal
	Consumed  Decimal
	Expired   Decimal
	Cancelled Decimal
}

func (grantSourceRow) TableName() string { return "ledger_grant_sources" }

type GrantEvent struct {
	ID          string          `json:"id"`
	GrantID     string          `json:"grant_id"`
	BusinessKey string          `json:"business_key"`
	Kind        string          `json:"kind"`
	Amount      Decimal         `json:"amount"`
	PaidMoney   Decimal         `json:"paid_money"`
	Sources     json.RawMessage `json:"sources" gorm:"type:jsonb"`
	JournalID   *string         `json:"journal_id,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
}

func (GrantEvent) TableName() string { return "ledger_grant_events" }

type CreditResult struct {
	Requested       Decimal      `json:"requested"`
	Debited         Decimal      `json:"debited"`
	Shortfall       Decimal      `json:"shortfall"`
	PaidMoney       Decimal      `json:"paid_money"`
	JournalID       *string      `json:"journal_id,omitempty"`
	Events          []GrantEvent `json:"events"`
	ExternalDebited *Decimal     `json:"external_debited,omitempty"`
	ExternalEntryID *string      `json:"external_entry_id,omitempty"`
}
type creditResultRow struct {
	HoldID      string
	Fingerprint string
	Result      json.RawMessage `gorm:"type:jsonb"`
	CreatedAt   time.Time
}

func (creditResultRow) TableName() string { return "ledger_credit_results" }

func lockCustomer(t *gorm.DB, operator, customer string) error {
	return t.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", operator+":credits:"+customer).Error
}

func (s *Service) IssueGrant(ctx context.Context, tx *gorm.DB, in GrantInput) (Grant, error) {
	if in.OperatorID == "" || in.CustomerID == "" || in.BusinessKey == "" || in.ActorID == "" || in.Reason == "" || in.PaidMoney.Sign() < 0 || in.EffectiveAt.IsZero() || (in.ExpiresAt != nil && !in.ExpiresAt.After(in.EffectiveAt)) {
		return Grant{}, ErrAmount
	}
	allowed := map[string]bool{"paid": true, "package_gift": true, "merchant_gift": true, "kol_gift": true, "registration_gift": true, "manual_gift": true, "commission": true}
	quantities := map[string]Decimal{}
	total := Zero()
	for _, source := range in.Sources {
		if !allowed[source.Kind] || source.Amount.Sign() <= 0 || !source.Amount.Valid() {
			return Grant{}, ErrAmount
		}
		quantities[source.Kind] = quantities[source.Kind].Add(source.Amount)
		total = total.Add(source.Amount)
	}
	if total.Sign() <= 0 || !total.Valid() || !in.PaidMoney.Valid() || (in.PaidMoney.Sign() > 0 && quantities["paid"].Sign() <= 0) {
		return Grant{}, ErrAmount
	}
	in.Sources = nil
	for k, v := range quantities {
		in.Sources = append(in.Sources, GrantSource{k, v})
	}
	sort.Slice(in.Sources, func(i, j int) bool { return in.Sources[i].Kind < in.Sources[j].Kind })
	var result Grant
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if e := lockCustomer(t, in.OperatorID, in.CustomerID); e != nil {
			return e
		}
		e := t.Where("operator_id=? AND business_key=?", in.OperatorID, in.BusinessKey).First(&result).Error
		if e == nil {
			if result.Fingerprint != fingerprint(in) {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		g := Grant{ID: uuid.NewString(), OperatorID: in.OperatorID, OriginalOperatorID: in.OperatorID, CustomerID: in.CustomerID, OrderID: in.OrderID, BusinessKey: in.BusinessKey, Fingerprint: fingerprint(in), PaidMoney: in.PaidMoney, Total: total, EffectiveAt: in.EffectiveAt.UTC(), ExpiresAt: in.ExpiresAt, CreatedAt: time.Now().UTC()}
		a, e := s.EnsureAccount(ctx, t, Account{OperatorID: in.OperatorID, OwnerID: in.CustomerID, Purpose: "customer:atg:" + g.ID, Unit: "ATG"})
		if e != nil {
			return e
		}
		g.AccountID = a.ID
		control, e := s.EnsureAccount(ctx, t, Account{OperatorID: in.OperatorID, OwnerID: in.OperatorID, Purpose: "control:credits", Unit: "ATG", AllowNegative: true})
		if e != nil {
			return e
		}
		if e = t.Create(&g).Error; e != nil {
			return e
		}
		for _, source := range in.Sources {
			if e = t.Create(&grantSourceRow{GrantID: g.ID, Kind: source.Kind, Quantity: source.Amount}).Error; e != nil {
				return e
			}
		}
		_, e = s.Post(ctx, t, Posting{OperatorID: in.OperatorID, BusinessKey: "grant:" + in.BusinessKey, Kind: "grant", SourceID: g.ID, ActorID: in.ActorID, Reason: in.Reason, Lines: []Line{{a.ID, total}, {control.ID, total.Neg()}}})
		if e != nil {
			return e
		}
		result = g
		return nil
	})
	return result, err
}

func (s *Service) CustomerGrants(ctx context.Context, tx *gorm.DB, operator, customer string) ([]Grant, error) {
	var rows []Grant
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		return t.Where("operator_id=? AND customer_id=?", operator, customer).Order("expires_at ASC NULLS LAST,effective_at ASC,id ASC").Find(&rows).Error
	})
	return rows, err
}

// PageCustomerGrants lists one customer's credit sources newest first.
// The cursor is the created time and id of the last row already shown.
func (s *Service) PageCustomerGrants(ctx context.Context, tx *gorm.DB, operator, customer string, before *time.Time, beforeID string, limit int) ([]Grant, error) {
	if limit < 1 || limit > 100 {
		return nil, ErrAmount
	}
	var rows []Grant
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		q := t.Where("operator_id=? AND customer_id=?", operator, customer)
		if before != nil {
			q = q.Where("(created_at,id)<(?,?::uuid)", before.UTC(), beforeID)
		}
		return q.Order("created_at DESC,id DESC").Limit(limit).Find(&rows).Error
	})
	return rows, err
}

type CreditReservation struct {
	OperatorID, CustomerID, BusinessKey string
	Estimate                            Decimal
	At, ExpiresAt                       time.Time
}

// A credit source is either one site grant or the customer's permanent external account.
type creditSource struct {
	accountID string
	grant     *Grant
}

func (c creditSource) spendableAt(at time.Time) bool {
	return c.grant == nil || (!c.grant.EffectiveAt.After(at) && (c.grant.ExpiresAt == nil || c.grant.ExpiresAt.After(at)))
}

// The customer advisory lock is held by the caller. Fetch only the prefix
// needed for a debit, placing the external account before other permanent ATG.
func spendableCredits(t *gorm.DB, operator, customer string, at time.Time, required Decimal) ([]creditSource, error) {
	sources := []creditSource{}
	if required.Sign() <= 0 {
		return sources, nil
	}
	total := Zero()
	externalChecked := false
	addExternal := func() error {
		externalChecked = true
		account, err := externalAccount(t, operator, customer)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if available := account.Available(); available.Sign() > 0 {
			sources = append(sources, creditSource{accountID: account.ID})
			total = total.Add(available)
		}
		return nil
	}
	for offset := 0; ; offset += 64 {
		var page []struct {
			Grant     Grant `gorm:"embedded"`
			Available Decimal
		}
		err := t.Table("ledger_grants g").Select("g.*, (a.balance-a.held)::text AS available").Joins("JOIN ledger_accounts a ON a.id=g.account_id").Where("g.operator_id=? AND g.customer_id=? AND g.effective_at<=? AND (g.expires_at IS NULL OR g.expires_at>?) AND a.balance>a.held", operator, customer, at, at).Order("g.expires_at ASC NULLS LAST,g.effective_at ASC,g.id ASC").Limit(64).Offset(offset).Scan(&page).Error
		if err != nil {
			return nil, err
		}
		for _, v := range page {
			if v.Grant.ExpiresAt == nil && !externalChecked {
				if err := addExternal(); err != nil {
					return nil, err
				}
				if total.Cmp(required) >= 0 {
					return sources, nil
				}
			}
			sources = append(sources, creditSource{accountID: v.Grant.AccountID, grant: &v.Grant})
			total = total.Add(v.Available)
			if total.Cmp(required) >= 0 {
				return sources, nil
			}
		}
		if len(page) < 64 {
			if !externalChecked {
				if err := addExternal(); err != nil {
					return nil, err
				}
			}
			return sources, nil
		}
	}
}

func heldCreditSources(t *gorm.DB, operator, customer string, allocations []HoldAllocation) ([]creditSource, error) {
	sources := make([]creditSource, 0, len(allocations))
	if len(allocations) == 0 {
		return sources, nil
	}
	ids := make([]string, 0, len(allocations))
	for _, allocation := range allocations {
		ids = append(ids, allocation.AccountID)
	}
	var grants []Grant
	if err := t.Where("operator_id=? AND customer_id=? AND account_id IN ?", operator, customer, ids).Find(&grants).Error; err != nil {
		return nil, err
	}
	for _, grant := range grants {
		sources = append(sources, creditSource{accountID: grant.AccountID, grant: &grant})
	}
	if len(sources) < len(allocations) {
		account, err := externalAccount(t, operator, customer)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		for _, id := range ids {
			if account.ID == id {
				sources = append(sources, creditSource{accountID: id})
				break
			}
		}
	}
	if len(sources) != len(allocations) {
		return nil, ErrScope
	}
	return sources, nil
}

func sortCreditSources(sources []creditSource) {
	sort.Slice(sources, func(i, j int) bool {
		a, b := sources[i].grant, sources[j].grant
		if a == nil {
			return b != nil && b.ExpiresAt == nil
		}
		if b == nil {
			return a.ExpiresAt != nil
		}
		if a.ExpiresAt == nil && b.ExpiresAt != nil {
			return false
		}
		if a.ExpiresAt != nil && b.ExpiresAt == nil {
			return true
		}
		if a.ExpiresAt != nil && !a.ExpiresAt.Equal(*b.ExpiresAt) {
			return a.ExpiresAt.Before(*b.ExpiresAt)
		}
		if !a.EffectiveAt.Equal(b.EffectiveAt) {
			return a.EffectiveAt.Before(b.EffectiveAt)
		}
		return a.ID < b.ID
	})
}

func (s *Service) ReserveCredits(ctx context.Context, tx *gorm.DB, in CreditReservation) (Hold, error) {
	if in.Estimate.Sign() <= 0 {
		return Hold{}, ErrAmount
	}
	var result Hold
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if e := lockCustomer(t, in.OperatorID, in.CustomerID); e != nil {
			return e
		}
		var old Hold
		e := t.Where("operator_id=? AND business_key=?", in.OperatorID, in.BusinessKey).First(&old).Error
		if e == nil {
			var parts []HoldAllocation
			if e = t.Where("hold_id=? AND hold_created_at=?", old.ID, old.CreatedAt).Find(&parts).Error; e != nil {
				return e
			}
			if _, e = heldCreditSources(t, in.OperatorID, in.CustomerID, parts); e != nil {
				return e
			}
			sum := Zero()
			for _, part := range parts {
				sum = sum.Add(part.Amount)
			}
			if sum.Cmp(in.Estimate) != 0 || !old.ExpiresAt.Equal(in.ExpiresAt) {
				return ErrConflict
			}
			result = old
			return nil
		}
		if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		sources, e := spendableCredits(t, in.OperatorID, in.CustomerID, in.At, in.Estimate)
		if e != nil {
			return e
		}
		ids := []string{}
		for _, source := range sources {
			ids = append(ids, source.accountID)
		}
		accounts, e := lockAccounts(t, ids)
		if e != nil {
			return e
		}
		amounts, e := allocateCredits(sources, accounts, in.At, in.Estimate)
		if e != nil {
			return e
		}
		result, e = s.Reserve(ctx, t, Reservation{in.OperatorID, in.BusinessKey, "model", in.ExpiresAt, amounts})
		return e
	})
	return result, err
}

func allocateCredits(sources []creditSource, accounts map[string]Account, at time.Time, amount Decimal) ([]Line, error) {
	remaining := amount
	var amounts []Line
	for _, source := range sources {
		if !source.spendableAt(at) {
			continue
		}
		take := minimum(accounts[source.accountID].Available(), remaining)
		if take.Sign() > 0 {
			amounts = append(amounts, Line{source.accountID, take})
			remaining = remaining.Sub(take)
		}
		if remaining.IsZero() {
			break
		}
	}
	if remaining.Sign() > 0 {
		return nil, ErrInsufficient
	}
	return amounts, nil
}

func minimum(a, b Decimal) Decimal {
	if a.Cmp(b) < 0 {
		return a
	}
	return b
}

// SettleCredits returns the billable paid basis and merchant shortfall. It never
// borrows another request's held amount and honors expired grants only up to this hold.
func (s *Service) SettleCredits(ctx context.Context, tx *gorm.DB, operator, customer, holdID, businessKey string, actual Decimal, at time.Time) (CreditResult, error) {
	if holdID == "" {
		return CreditResult{}, ErrScope
	}
	return s.settleCredits(ctx, tx, operator, customer, holdID, businessKey, actual, at)
}

// SettleUnreservedCredits handles positive usage following a zero estimate.
// The caller must lock its request and persist the result in this transaction.
func (s *Service) SettleUnreservedCredits(ctx context.Context, tx *gorm.DB, operator, customer, businessKey string, actual Decimal, at time.Time) (CreditResult, error) {
	if tx == nil || businessKey == "" {
		return CreditResult{}, ErrScope
	}
	return s.settleCredits(ctx, tx, operator, customer, "", businessKey, actual, at)
}

func (s *Service) settleCredits(ctx context.Context, tx *gorm.DB, operator, customer, holdID, businessKey string, actual Decimal, at time.Time) (CreditResult, error) {
	if actual.Sign() < 0 || !actual.Valid() {
		return CreditResult{}, ErrAmount
	}
	var result CreditResult
	identity := struct{ Operator, Customer, Hold, Key, Actual string }{operator, customer, holdID, businessKey, actual.String()}
	fp := fingerprint(identity)
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if e := lockCustomer(t, operator, customer); e != nil {
			return e
		}
		var held []HoldAllocation
		if holdID != "" {
			var existing creditResultRow
			e := t.First(&existing, "hold_id=?", holdID).Error
			if e == nil {
				if existing.Fingerprint != fp {
					return ErrConflict
				}
				return json.Unmarshal(existing.Result, &result)
			}
			if !errors.Is(e, gorm.ErrRecordNotFound) {
				return e
			}
			var hold Hold
			if e = t.Where("id=? AND operator_id=?", holdID, operator).First(&hold).Error; e != nil {
				return e
			}
			if hold.Status != "active" {
				return ErrHoldState
			}
			if e = t.Where("hold_id=? AND hold_created_at=?", holdID, hold.CreatedAt).Find(&held).Error; e != nil {
				return e
			}
		}
		heldTotal := Zero()
		for _, h := range held {
			heldTotal = heldTotal.Add(h.Amount)
		}
		sources, e := heldCreditSources(t, operator, customer, held)
		if e != nil {
			return e
		}
		extraSources, e := spendableCredits(t, operator, customer, at, actual.Sub(heldTotal))
		if e != nil {
			return e
		}
		seen := map[string]bool{}
		for _, source := range sources {
			seen[source.accountID] = true
		}
		for _, source := range extraSources {
			if !seen[source.accountID] {
				sources = append(sources, source)
				seen[source.accountID] = true
			}
		}
		sortCreditSources(sources)
		ids := make([]string, 0, len(sources))
		for _, source := range sources {
			ids = append(ids, source.accountID)
		}
		accounts, e := lockAccounts(t, ids)
		if e != nil {
			return e
		}
		heldAmounts := map[string]Decimal{}
		for _, h := range held {
			heldAmounts[h.AccountID] = h.Amount
		}
		remaining := actual
		selected := map[string]Decimal{}
		for _, source := range sources {
			take := minimum(heldAmounts[source.accountID], remaining)
			if take.Sign() > 0 {
				selected[source.accountID] = take
				remaining = remaining.Sub(take)
			}
		}
		for _, source := range sources {
			if remaining.IsZero() {
				break
			}
			if !source.spendableAt(at) {
				continue
			}
			take := minimum(accounts[source.accountID].Available(), remaining)
			if take.Sign() > 0 {
				selected[source.accountID] = selected[source.accountID].Add(take)
				remaining = remaining.Sub(take)
			}
		}
		result = CreditResult{Requested: actual, Debited: actual.Sub(remaining), Shortfall: remaining, Events: []GrantEvent{}}
		if result.Debited.IsZero() {
			if holdID != "" {
				if _, e = s.Release(ctx, t, operator, holdID, businessKey); e != nil {
					return e
				}
			}
		} else {
			control, e := s.EnsureAccount(ctx, t, Account{OperatorID: operator, OwnerID: operator, Purpose: "control:credits", Unit: "ATG", AllowNegative: true})
			if e != nil {
				return e
			}
			p := Posting{OperatorID: operator, BusinessKey: businessKey, Kind: "usage", SourceID: holdID, ActorID: "system:metering", Reason: "confirmed model usage", Lines: []Line{{control.ID, result.Debited}}}
			extra := map[string]bool{}
			for _, source := range sources {
				if n := selected[source.accountID]; n.Sign() > 0 {
					p.Lines = append(p.Lines, Line{source.accountID, n.Neg()})
					if source.spendableAt(at) {
						extra[source.accountID] = true
					}
				}
			}
			var j Journal
			if holdID == "" {
				p.SourceID = businessKey
				j, e = s.Post(ctx, t, p)
			} else {
				j, e = s.Capture(ctx, t, holdID, p, extra)
			}
			if e != nil {
				return e
			}
			result.JournalID = &j.ID
			for _, source := range sources {
				n := selected[source.accountID]
				if n.IsZero() {
					continue
				}
				if source.grant == nil {
					result.ExternalDebited = &n
					continue
				}
				event, e := s.attributeGrant(t, *source.grant, n, "usage", businessKey, &j.ID, at)
				if e != nil {
					return e
				}
				result.Events = append(result.Events, event)
				result.PaidMoney = result.PaidMoney.Add(event.PaidMoney)
			}
		}
		if holdID == "" {
			return nil
		}
		encoded, e := json.Marshal(result)
		if e != nil {
			return e
		}
		return t.Create(&creditResultRow{HoldID: holdID, Fingerprint: fp, Result: encoded, CreatedAt: at}).Error
	})
	return result, err
}

func (s *Service) attributeGrant(t *gorm.DB, g Grant, n Decimal, kind, key string, journal *string, at time.Time) (GrantEvent, error) {
	var sources []grantSourceRow
	if e := t.Where("grant_id=?", g.ID).Order("kind ASC").Find(&sources).Error; e != nil {
		return GrantEvent{}, e
	}
	weights := []Decimal{}
	for _, source := range sources {
		weights = append(weights, source.Quantity.Sub(source.Consumed).Sub(source.Expired).Sub(source.Cancelled))
	}
	split, e := Proportional(n, weights)
	if e != nil {
		return GrantEvent{}, e
	}
	allocations := []GrantSource{}
	for i, source := range sources {
		if split[i].IsZero() {
			continue
		}
		column := "consumed"
		old := source.Consumed
		if kind == "expiry" {
			column = "expired"
			old = source.Expired
		}
		if kind == "cancellation" {
			column = "cancelled"
			old = source.Cancelled
		}
		if e = t.Model(&grantSourceRow{}).Where("grant_id=? AND kind=?", g.ID, source.Kind).Update(column, old.Add(split[i])).Error; e != nil {
			return GrantEvent{}, e
		}
		allocations = append(allocations, GrantSource{source.Kind, split[i]})
	}
	// Compute a cumulative target across both disjoint attribution classes.
	attributed := g.Consumed.Add(g.Expired).Add(g.Cancelled).Add(n)
	target, _ := Quantize(new(big.Rat).Mul(g.PaidMoney.Rat(), new(big.Rat).Quo(attributed.Rat(), g.Total.Rat())))
	paid := target.Sub(g.ConsumedPaidMoney).Sub(g.ExpiredPaidMoney).Sub(g.CancelledPaidMoney)
	updates := map[string]any{}
	if kind == "usage" {
		updates["consumed"] = g.Consumed.Add(n)
		updates["consumed_paid_money"] = g.ConsumedPaidMoney.Add(paid)
	} else if kind == "expiry" {
		updates["expired"] = g.Expired.Add(n)
		updates["expired_paid_money"] = g.ExpiredPaidMoney.Add(paid)
	} else if kind == "cancellation" {
		updates["cancelled"] = g.Cancelled.Add(n)
		updates["cancelled_paid_money"] = g.CancelledPaidMoney.Add(paid)
	} else {
		return GrantEvent{}, ErrAmount
	}
	if e = t.Model(&Grant{}).Where("id=?", g.ID).Updates(updates).Error; e != nil {
		return GrantEvent{}, e
	}
	encoded, _ := json.Marshal(allocations)
	event := GrantEvent{ID: uuid.NewString(), GrantID: g.ID, BusinessKey: key, Kind: kind, Amount: n, PaidMoney: paid, Sources: encoded, JournalID: journal, CreatedAt: at}
	e = t.Create(&event).Error
	return event, e
}

// ExpireCredits removes only unheld quantities. Reserved units are classified
// after the original request resolves; no remaining procurement balance is added.
func (s *Service) ExpireCredits(ctx context.Context, tx *gorm.DB, operator, customer string, at time.Time) ([]GrantEvent, error) {
	events := []GrantEvent{}
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if e := lockCustomer(t, operator, customer); e != nil {
			return e
		}
		var grants []Grant
		if e := t.Table("ledger_grants g").Select("g.*").Joins("JOIN ledger_accounts a ON a.id=g.account_id").Where("g.operator_id=? AND g.customer_id=? AND g.expires_at<=? AND a.balance>a.held", operator, customer, at).Order("g.expires_at ASC,g.effective_at ASC,g.id ASC").Scan(&grants).Error; e != nil {
			return e
		}
		if len(grants) == 0 {
			return nil
		}
		ids := []string{}
		for _, g := range grants {
			ids = append(ids, g.AccountID)
		}
		accounts, e := lockAccounts(t, ids)
		if e != nil {
			return e
		}
		control, e := s.EnsureAccount(ctx, t, Account{OperatorID: operator, OwnerID: operator, Purpose: "control:credits", Unit: "ATG", AllowNegative: true})
		if e != nil {
			return e
		}
		for _, g := range grants {
			if g.ExpiresAt == nil || g.ExpiresAt.After(at) {
				continue
			}
			n := accounts[g.AccountID].Available()
			if n.Sign() <= 0 {
				continue
			}
			key := "expiry:" + g.ID + ":" + g.Expired.String()
			j, e := s.Post(ctx, t, Posting{OperatorID: operator, BusinessKey: key, Kind: "expiry", SourceID: g.ID, ActorID: "system:expiry", Reason: "grant term ended", Lines: []Line{{g.AccountID, n.Neg()}, {control.ID, n}}})
			if e != nil {
				return e
			}
			event, e := s.attributeGrant(t, g, n, "expiry", key, &j.ID, at)
			if e != nil {
				return e
			}
			events = append(events, event)
		}
		return nil
	})
	return events, err
}
