package ledger

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const ExternalATGAccountPurpose = "customer:atg:external"

type ExternalWalletAmounts struct {
	BalanceATG   Decimal `json:"balance_atg"`
	HeldATG      Decimal `json:"held_atg"`
	AvailableATG Decimal `json:"available_atg"`
}

type ExternalWalletEntry struct {
	EntryID        string                `json:"entry_id"`
	OperatorID     string                `json:"-"`
	CustomerID     string                `json:"customer_id"`
	TransactionID  *string               `json:"transaction_id"`
	Type           string                `json:"type"`
	Source         string                `json:"source" gorm:"-"`
	Reason         *string               `json:"reason" gorm:"-"`
	AmountATG      Decimal               `json:"amount_atg"`
	ModelRequestID *string               `json:"model_request_id"`
	JournalID      string                `json:"-"`
	CreatedAt      time.Time             `json:"created_at"`
	After          ExternalWalletAmounts `json:"after" gorm:"embedded;embeddedPrefix:after_"`
}

func (ExternalWalletEntry) TableName() string { return "ledger_external_wallet_entries" }

func (e *ExternalWalletEntry) describe() {
	e.CreatedAt = e.CreatedAt.UTC()
	e.Source = "model_settlement"
	if e.Type != "credit" && e.Type != "debit" {
		return
	}
	e.Source = "partner_api"
	reason := "经营方管理 API 发放"
	if e.Type == "debit" {
		reason = "经营方管理 API 扣减"
	}
	e.Reason = &reason
}

type externalWalletIdentity struct {
	EntryID         string
	OperatorID      string
	TransactionID   *string
	BusinessKey     string
	Fingerprint     string
	OriginalEntryID *string
	CreatedAt       time.Time
}

func (externalWalletIdentity) TableName() string { return "ledger_external_wallet_identities" }

type ExternalWalletInsufficient struct {
	AvailableATG Decimal
}

func (e *ExternalWalletInsufficient) Error() string { return "insufficient external ATG" }

func externalAmounts(account Account) ExternalWalletAmounts {
	return ExternalWalletAmounts{account.Balance, account.Held, account.Available()}
}

func externalAccount(t *gorm.DB, operator, customer string) (Account, error) {
	var account Account
	err := t.Where("operator_id=? AND owner_id=? AND purpose=? AND unit='ATG'", operator, customer, ExternalATGAccountPurpose).Take(&account).Error
	return account, err
}

func (s *Service) ExternalWalletBalance(ctx context.Context, tx *gorm.DB, operator, customer string) (ExternalWalletAmounts, error) {
	var result ExternalWalletAmounts
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		account, err := externalAccount(t, operator, customer)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		result = externalAmounts(account)
		return err
	})
	return result, err
}

func entryAt(t *gorm.DB, identity externalWalletIdentity) (ExternalWalletEntry, error) {
	var entry ExternalWalletEntry
	err := t.Take(&entry, "entry_id=? AND created_at=? AND operator_id=?", identity.EntryID, identity.CreatedAt, identity.OperatorID).Error
	entry.describe()
	return entry, err
}

// ReplayExternalWallet holds the operator's transaction ID until the caller
// commits. An insufficient-balance or coverage failure leaves it available.
func (s *Service) ReplayExternalWallet(ctx context.Context, tx *gorm.DB, operator, transaction, fingerprint string) (ExternalWalletEntry, bool, error) {
	if tx == nil {
		return ExternalWalletEntry{}, false, ErrScope
	}
	t := tx.WithContext(ctx)
	if err := t.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", "external-wallet:"+operator+":"+transaction).Error; err != nil {
		return ExternalWalletEntry{}, false, err
	}
	var identity externalWalletIdentity
	err := t.Take(&identity, "operator_id=? AND transaction_id=?", operator, transaction).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ExternalWalletEntry{}, false, nil
	}
	if err != nil {
		return ExternalWalletEntry{}, false, err
	}
	if identity.Fingerprint != fingerprint {
		return ExternalWalletEntry{}, false, ErrConflict
	}
	entry, err := entryAt(t, identity)
	return entry, true, err
}

type ExternalWalletChange struct {
	OperatorID, CustomerID, ActorID, TransactionID, Fingerprint string
	Delta                                                       Decimal
	At                                                          time.Time
}

// ChangeExternalWallet posts a command whose caller has already locked its
// transaction ID and checked the current operator, customer and sales scope.
func (s *Service) ChangeExternalWallet(ctx context.Context, tx *gorm.DB, in ExternalWalletChange) (ExternalWalletEntry, error) {
	if tx == nil || in.TransactionID == "" || in.Fingerprint == "" || in.ActorID == "" || !in.Delta.Valid() || in.Delta.IsZero() || in.At.IsZero() {
		return ExternalWalletEntry{}, ErrAmount
	}
	t := tx.WithContext(ctx)
	if err := lockCustomer(t, in.OperatorID, in.CustomerID); err != nil {
		return ExternalWalletEntry{}, err
	}
	account, err := externalAccount(t, in.OperatorID, in.CustomerID)
	if errors.Is(err, gorm.ErrRecordNotFound) && in.Delta.Sign() > 0 {
		account, err = s.EnsureAccount(ctx, t, Account{OperatorID: in.OperatorID, OwnerID: in.CustomerID, Purpose: ExternalATGAccountPurpose, Unit: "ATG"})
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return ExternalWalletEntry{}, err
	}
	if in.Delta.Sign() < 0 && account.Available().Cmp(in.Delta.Neg()) < 0 {
		return ExternalWalletEntry{}, &ExternalWalletInsufficient{AvailableATG: account.Available()}
	}
	kind := "credit"
	if in.Delta.Sign() < 0 {
		kind = "debit"
	}
	entry := ExternalWalletEntry{
		EntryID: uuid.NewString(), OperatorID: in.OperatorID, CustomerID: in.CustomerID, TransactionID: &in.TransactionID,
		Type: kind, AmountATG: in.Delta, CreatedAt: in.At,
	}
	entry.describe()
	control, err := s.EnsureAccount(ctx, t, Account{OperatorID: in.OperatorID, OwnerID: in.OperatorID, Purpose: "control:external_atg", Unit: "ATG", AllowNegative: true})
	if err != nil {
		return ExternalWalletEntry{}, err
	}
	journal, err := s.Post(ctx, t, Posting{
		OperatorID: in.OperatorID, BusinessKey: "external-wallet:" + entry.EntryID, Kind: "external_wallet_" + kind,
		SourceID: entry.EntryID, ActorID: in.ActorID, Reason: *entry.Reason,
		Lines: []Line{{AccountID: account.ID, Amount: in.Delta}, {AccountID: control.ID, Amount: in.Delta.Neg()}},
	})
	if err != nil {
		return ExternalWalletEntry{}, err
	}
	entry.JournalID = journal.ID
	return s.saveExternalWalletEntry(ctx, t, entry, "partner:"+in.TransactionID, in.Fingerprint, nil)
}

func (s *Service) saveExternalWalletEntry(ctx context.Context, t *gorm.DB, entry ExternalWalletEntry, key, fingerprint string, original *string) (ExternalWalletEntry, error) {
	after, err := s.ExternalWalletBalance(ctx, t, entry.OperatorID, entry.CustomerID)
	if err != nil {
		return ExternalWalletEntry{}, err
	}
	entry.CreatedAt = entry.CreatedAt.UTC().Truncate(time.Microsecond)
	entry.After = after
	identity := externalWalletIdentity{
		EntryID: entry.EntryID, OperatorID: entry.OperatorID, TransactionID: entry.TransactionID,
		BusinessKey: key, Fingerprint: fingerprint, OriginalEntryID: original, CreatedAt: entry.CreatedAt,
	}
	if err := t.Exec("SELECT ledger_ensure_external_wallet_month(?)", entry.CreatedAt).Error; err != nil {
		return ExternalWalletEntry{}, err
	}
	if err := t.Create(&identity).Error; err != nil {
		return ExternalWalletEntry{}, err
	}
	return entry, t.Create(&entry).Error
}

func (s *Service) RecordExternalModelUsage(ctx context.Context, tx *gorm.DB, operator, customer, request, journal string, amount Decimal, at time.Time) (ExternalWalletEntry, error) {
	if tx == nil || amount.Sign() <= 0 {
		return ExternalWalletEntry{}, ErrAmount
	}
	entry := ExternalWalletEntry{
		EntryID: uuid.NewString(), OperatorID: operator, CustomerID: customer, Type: "model_usage",
		AmountATG: amount.Neg(), ModelRequestID: &request, JournalID: journal, CreatedAt: at,
	}
	entry.describe()
	return s.saveExternalWalletEntry(ctx, tx.WithContext(ctx), entry, "usage:"+request, "", nil)
}

func (s *Service) ExternalUsageReversible(ctx context.Context, tx *gorm.DB, original, customer, request string) (Decimal, error) {
	var remaining Decimal
	if tx == nil {
		return remaining, ErrScope
	}
	err := tx.WithContext(ctx).Raw(`SELECT (-old.amount_atg-COALESCE((
 SELECT sum(e.amount_atg) FROM ledger_external_wallet_identities i
 JOIN ledger_external_wallet_entries e ON (e.entry_id,e.created_at)=(i.entry_id,i.created_at)
 WHERE i.original_entry_id=old.entry_id
),0))::text
FROM ledger_external_wallet_identities o
JOIN ledger_external_wallet_entries old ON (old.entry_id,old.created_at)=(o.entry_id,o.created_at)
WHERE o.entry_id=? AND old.type='model_usage' AND old.customer_id=? AND old.model_request_id=?`, original, customer, request).Row().Scan(&remaining)
	return remaining, err
}

func (s *Service) ReverseExternalUsage(ctx context.Context, tx *gorm.DB, operator, customer, request, original, correction, actor, reason string, amount Decimal, at time.Time) (ExternalWalletEntry, error) {
	if tx == nil || amount.Sign() <= 0 || !amount.Valid() {
		return ExternalWalletEntry{}, ErrAmount
	}
	t := tx.WithContext(ctx)
	if err := lockCustomer(t, operator, customer); err != nil {
		return ExternalWalletEntry{}, err
	}
	reversible, err := s.ExternalUsageReversible(ctx, t, original, customer, request)
	if err != nil {
		return ExternalWalletEntry{}, err
	}
	if amount.Cmp(reversible) > 0 {
		return ExternalWalletEntry{}, ErrAmount
	}
	account, err := externalAccount(t, operator, customer)
	if err != nil {
		return ExternalWalletEntry{}, err
	}
	control, err := s.EnsureAccount(ctx, t, Account{OperatorID: operator, OwnerID: operator, Purpose: "control:credits", Unit: "ATG", AllowNegative: true})
	if err != nil {
		return ExternalWalletEntry{}, err
	}
	entry := ExternalWalletEntry{
		EntryID: uuid.NewString(), OperatorID: operator, CustomerID: customer, Type: "correction",
		AmountATG: amount, ModelRequestID: &request, CreatedAt: at,
	}
	entry.describe()
	key := "external-usage-reversal:" + correction
	journal, err := s.Post(ctx, t, Posting{
		OperatorID: operator, BusinessKey: key, Kind: "external_usage_reversal",
		SourceID: original, ActorID: actor, Reason: reason,
		Lines: []Line{{AccountID: account.ID, Amount: amount}, {AccountID: control.ID, Amount: amount.Neg()}},
	})
	if err != nil {
		return ExternalWalletEntry{}, err
	}
	entry.JournalID = journal.ID
	return s.saveExternalWalletEntry(ctx, t, entry, key, "", &original)
}

func (s *Service) GetExternalWalletEntry(ctx context.Context, operator, transaction, entryID string) (ExternalWalletEntry, error) {
	t := s.db.WithContext(ctx)
	var identity externalWalletIdentity
	q := t.Where("operator_id=?", operator)
	if entryID != "" {
		q = q.Where("entry_id=?", entryID)
	} else {
		q = q.Where("transaction_id=?", transaction)
	}
	if err := q.Take(&identity).Error; err != nil {
		return ExternalWalletEntry{}, err
	}
	return entryAt(t, identity)
}

func (s *Service) ListExternalWalletEntries(ctx context.Context, operator, customer string, from, to time.Time, beforeAt time.Time, beforeID string, limit int) ([]ExternalWalletEntry, error) {
	entries := []ExternalWalletEntry{}
	q := s.db.WithContext(ctx).Where("operator_id=? AND customer_id=? AND created_at>=? AND created_at<?", operator, customer, from, to)
	if !beforeAt.IsZero() {
		q = q.Where("(created_at,entry_id)<(?,?)", beforeAt, beforeID)
	}
	err := q.Order("created_at DESC,entry_id DESC").Limit(limit).Find(&entries).Error
	for i := range entries {
		entries[i].describe()
	}
	return entries, err
}
