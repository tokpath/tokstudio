package portal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

type partnerWalletSelector struct {
	CustomerID     string `json:"customer_id"`
	ExternalUserID string `json:"external_user_id"`
}

type partnerWalletChangeParams struct {
	partnerWalletSelector
	TransactionID string `json:"transaction_id"`
	AmountATG     string `json:"amount_atg"`
}

type partnerWalletListParams struct {
	partnerWalletSelector
	From   *string `json:"from"`
	To     *string `json:"to"`
	Limit  *int    `json:"limit"`
	Cursor string  `json:"cursor"`
}

func validWalletTransactionID(id string) bool {
	length := utf8.RuneCountInString(id)
	return length >= 1 && length <= 128 && !strings.ContainsRune(id, 0)
}

func (a *Application) partnerWallet(ctx context.Context, operator, actor, method string, raw json.RawMessage, resolve func(context.Context, *gorm.DB, string, string) (string, error)) (any, error) {
	switch method {
	case "wallet.getBalance":
		var params partnerWalletSelector
		if err := decodePartnerParams(raw, &params); err != nil {
			return nil, err
		}
		customer, err := resolve(ctx, nil, params.CustomerID, params.ExternalUserID)
		if err != nil {
			return nil, err
		}
		balance, err := a.Ledger.ExternalWalletBalance(ctx, nil, operator, customer)
		if err != nil {
			return nil, err
		}
		return struct {
			CustomerID string `json:"customer_id"`
			ledger.ExternalWalletAmounts
		}{customer, balance}, nil
	case "wallet.credit", "wallet.debit":
		return a.changePartnerWallet(ctx, operator, actor, method, raw, resolve)
	case "wallet.getTransaction":
		var params struct {
			TransactionID string `json:"transaction_id"`
			EntryID       string `json:"entry_id"`
		}
		if err := decodePartnerParams(raw, &params); err != nil {
			return nil, err
		}
		if (params.TransactionID == "") == (params.EntryID == "") {
			return nil, partnerInvalid("请提供 transaction_id 或 entry_id 其中之一")
		}
		if params.EntryID != "" {
			id, err := uuid.Parse(params.EntryID)
			if err != nil || id == uuid.Nil {
				return nil, partnerInvalid("entry_id 必须为 UUID")
			}
			params.EntryID = id.String()
		} else if !validWalletTransactionID(params.TransactionID) {
			return nil, partnerInvalid("transaction_id 须为 1–128 字符")
		}
		return a.Ledger.GetExternalWalletEntry(ctx, operator, params.TransactionID, params.EntryID)
	case "wallet.listTransactions":
		var params partnerWalletListParams
		if err := decodePartnerParams(raw, &params); err != nil {
			return nil, err
		}
		customer, err := resolve(ctx, nil, params.CustomerID, params.ExternalUserID)
		if err != nil {
			return nil, err
		}
		return a.listPartnerWallet(ctx, operator, customer, params)
	default:
		return nil, partnerInvalid("钱包方法不存在")
	}
}

func (a *Application) changePartnerWallet(ctx context.Context, operator, actor, method string, raw json.RawMessage, resolve func(context.Context, *gorm.DB, string, string) (string, error)) (ledger.ExternalWalletEntry, error) {
	var result ledger.ExternalWalletEntry
	var params partnerWalletChangeParams
	if err := decodePartnerParams(raw, &params); err != nil {
		return result, err
	}
	if !validWalletTransactionID(params.TransactionID) {
		return result, partnerInvalid("transaction_id 须为 1–128 字符")
	}
	if (params.CustomerID == "") == (params.ExternalUserID == "") {
		return result, partnerInvalid("请提供 customer_id 或 external_user_id 其中之一")
	}
	amount, err := ledger.ParseDecimal(params.AmountATG)
	if err != nil || amount.Sign() <= 0 {
		return result, partnerInvalid("amount_atg 须为大于零的 ATG 十进制字符串")
	}
	command, err := json.Marshal(struct {
		Method string
		Params partnerWalletChangeParams
	}{method, params})
	if err != nil {
		return result, err
	}
	sum := sha256.Sum256(command)
	fingerprint := hex.EncodeToString(sum[:])
	err = a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		entry, found, err := a.Ledger.ReplayExternalWallet(ctx, tx, operator, params.TransactionID, fingerprint)
		if errors.Is(err, ledger.ErrConflict) {
			return partnerIdempotencyConflict()
		}
		if err != nil || found {
			result = entry
			return err
		}
		customer, err := resolve(ctx, tx, params.CustomerID, params.ExternalUserID)
		if err != nil {
			return err
		}
		own, err := a.Organization.CurrentOwnership(ctx, tx, customer)
		if err != nil {
			return err
		}
		if _, err = a.Organization.LockOwnership(ctx, tx, customer, operator, own.Version); err != nil {
			if errors.Is(err, organization.ErrStaleOwnership) {
				return partnerNotFound()
			}
			return err
		}
		if err = a.Organization.RequirePartnerBusiness(ctx, tx, operator, organization.NewPurchase); err != nil {
			return err
		}
		if err = a.Organization.RequireUnfrozen(ctx, tx, own.BrandID, operator, customer, string(organization.NewPurchase)); err != nil {
			return err
		}
		var status string
		if err = tx.Raw("SELECT status FROM organization_customers WHERE id=? FOR SHARE", customer).Row().Scan(&status); err != nil {
			return err
		}
		credit := method == "wallet.credit"
		if status != "active" && status != "stopped" && (credit || status != "closing") {
			return &partnerError{Status: 409, Code: "state_conflict", Message: "当前客户状态不允许本次操作"}
		}
		if err = a.Cooperation.Lock(ctx, tx, operator); err != nil {
			return err
		}
		var at time.Time
		if err = tx.Raw("SELECT clock_timestamp()").Row().Scan(&at); err != nil {
			return err
		}
		delta := amount.Neg()
		if credit {
			fits, err := a.Cooperation.SaleFits(ctx, tx, operator, at, amount)
			if err != nil {
				return err
			}
			if !fits {
				return cooperation.ErrCoverage
			}
			delta = amount
		}
		result, err = a.Ledger.ChangeExternalWallet(ctx, tx, ledger.ExternalWalletChange{
			OperatorID: operator, CustomerID: customer, ActorID: actor, TransactionID: params.TransactionID,
			Fingerprint: fingerprint, Delta: delta, At: at,
		})
		var insufficient *ledger.ExternalWalletInsufficient
		if errors.As(err, &insufficient) {
			return &partnerError{
				Status: 409, Code: "insufficient_external_atg", Message: "外部可用额度不足，本次未扣减",
				Details: struct {
					AvailableATG ledger.Decimal `json:"available_atg"`
				}{insufficient.AvailableATG},
			}
		}
		return err
	})
	return result, err
}

func openAPIUTCTime(value string) (time.Time, error) {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, err
	}
	_, offset := at.Zone()
	if offset != 0 {
		return time.Time{}, errors.New("time must be UTC")
	}
	return at.UTC(), nil
}

func (a *Application) listPartnerWallet(ctx context.Context, operator, customer string, params partnerWalletListParams) (any, error) {
	limit, err := (openAPIPage{Limit: params.Limit}).size()
	if err != nil {
		return nil, err
	}
	cursor := params.Cursor
	params.Cursor = ""
	scope := a.temporaryFingerprint("external-wallet-list", struct {
		Operator, Customer string
		Params             partnerWalletListParams
	}{operator, customer, params})
	position, err := a.openAPICursor(cursor, scope)
	if err != nil {
		return nil, err
	}
	var now time.Time
	if err = a.DB.WithContext(ctx).Raw("SELECT clock_timestamp()").Row().Scan(&now); err != nil {
		return nil, err
	}
	asOf := now.UTC()
	if position.ID != "" {
		if id, err := uuid.Parse(position.ID); err != nil || id == uuid.Nil || position.AsOf.IsZero() || position.AsOf.After(now) || position.At.IsZero() {
			return nil, openAPIInvalidCursor()
		}
		asOf = position.AsOf
	}
	to := asOf
	if params.To != nil {
		to, err = openAPIUTCTime(*params.To)
		if err != nil {
			return nil, partnerInvalid("to 须为 UTC RFC 3339 时间")
		}
	}
	from := to.Add(-30 * 24 * time.Hour)
	if params.From != nil {
		from, err = openAPIUTCTime(*params.From)
		if err != nil {
			return nil, partnerInvalid("from 须为 UTC RFC 3339 时间")
		}
	}
	if !from.Before(to) || to.Sub(from) > 31*24*time.Hour {
		return nil, partnerInvalid("钱包流水查询区间须大于零且最多 31 天")
	}
	rows, err := a.Ledger.ListExternalWalletEntries(ctx, operator, customer, from, to, position.At, position.ID, limit+1)
	if err != nil {
		return nil, err
	}
	var next *string
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		token := a.openAPINext(scope, openAPIPosition{AsOf: asOf, At: last.CreatedAt, ID: last.EntryID})
		next = &token
	}
	return struct {
		Items      []ledger.ExternalWalletEntry `json:"items"`
		NextCursor *string                      `json:"next_cursor"`
	}{rows, next}, nil
}
