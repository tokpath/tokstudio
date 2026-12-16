package portal

import (
	"database/sql"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/atg"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func (o *operationCall) customers() (gin.H, error) {
	p, op, ctx := o.p, o.op, o.ctx
	switch o.spec.Method {
	case "partnerKey.list":
		q := o.tx.Omit("token_hash").Where("operator_id=? AND brand_id=?", op.ID, op.BrandID)
		page, e := opRows(o, q, func(c partnerCredential) gin.H { c.present(); return opObject(c) })
		if e != nil {
			return nil, e
		}
		page["api_origin"] = strings.TrimSuffix(o.a.brandAPIEndpoint(ctx, op.BrandID), "/v1")
		return page, nil
	case "partnerKey.create", "partnerKey.rotate", "partnerKey.revoke":
		in := partnerKeyCommand{Action: strings.TrimPrefix(o.spec.Method, "partnerKey."), KeyID: p.str("key_id"), Name: strings.TrimSpace(p.str("name"))}
		if in.Action == "create" && in.Name == "" {
			return nil, opInvalid("name")
		}
		var secret *string
		key, e := o.a.managePartnerKey(ctx, o.tx, op, o.actor, in, &secret)
		if e != nil {
			return nil, e
		}
		if secret != nil {
			o.secret = gin.H{"secret": *secret}
		}
		o.target = key.ID
		return gin.H{"key": key}, nil
	case "customer.invitation":
		return o.a.channelInviteInfo(ctx, op, o.actor)
	case "customer.list":
		status := p.str("status")
		if status == "closed" {
			status = "anonymized"
		}
		if status == "stopped" {
			status = "suspended"
		}
		rows, next, e := o.a.customerDirectory(ctx, o.actor, op.ID, p.str("query"), status, o.position.ID, o.limit, false, p)
		if e != nil {
			return nil, e
		}
		items := make([]partnerCustomer, 0, len(rows))
		for _, v := range rows {
			item := partnerCustomer{CustomerID: v.ID, DisplayName: v.DisplayName, CreatedAt: v.RegisteredAt, Status: v.Status, EmailVerified: v.EmailVerified}
			switch item.Status {
			case "anonymized":
				item.Status = "closed"
			case "suspended":
				item.Status = "stopped"
			}
			if v.Email != "" {
				item.Email = &v.Email
			}
			if v.ExternalUserID != "" {
				item.ExternalUserID = &v.ExternalUserID
			}
			items = append(items, item)
		}
		return o.page(items, next, time.Time{}), nil
	case "customer.get":
		var result gin.H
		e := o.tx.Transaction(func(t *gorm.DB) error {
			id := p.str("customer_id")
			own, e := o.a.Organization.CurrentOwnership(ctx, t, id)
			if e != nil {
				return e
			}
			if own.OperatorID != op.ID {
				return organization.ErrNotFound
			}
			customer, e := o.a.Organization.GetCustomer(ctx, t, id)
			if e != nil {
				return e
			}
			profile, e := o.a.partnerCustomerDTO(ctx, t, op.ID, customer)
			if e != nil {
				return e
			}
			result, e = o.customerSection(t, id)
			if e != nil {
				return e
			}
			result["customer"], result["ownership_version"] = profile, own.Version
			return nil
		}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		return result, e
	}
	return nil, organization.ErrForbidden
}

// The profile grant is not a general-purpose way to read a customer's
// transactions. A section needs the same method as its standalone listing.
func (o *operationCall) customerSection(tx *gorm.DB, id string) (gin.H, error) {
	section := o.p.str("section")
	if section == "" || section == "profile" {
		return o.page([]gin.H{}, "", time.Time{}), nil
	}
	grant := map[string]string{"orders": "order.list", "assets": "ledger.accounts", "promotion": "commission.list", "invoices": "invoice.list", "payouts": "payout.list", "requests": "request.list"}[section]
	if e := o.require(grant); e != nil {
		return nil, e
	}
	q := tx.Where("operator_id=? AND customer_id=?", o.op.ID, id)
	switch section {
	case "orders":
		return opRows(o, q, func(row atg.Order) gin.H {
			view := purchaseView(row)
			delete(view, "instructions")
			return view
		})
	case "assets":
		return opRows(o, tx.Scopes(ledger.BusinessAccountScope).Where("operator_id=? AND owner_id=? AND unit='ATG'", o.op.ID, id), func(row ledger.Account) gin.H { v := opObject(row); v["available"] = row.Available(); return v })
	case "requests":
		return o.requestPage(tx)
	case "promotion":
		out, e := opRows[atg.Commission](o, q, nil)
		if e != nil {
			return nil, e
		}
		var qual incentives.Qualification
		if e = tx.Table("incentives_qualification_accounts").Where("operator_id=? AND customer_id=?", o.op.ID, id).Find(&qual).Error; e != nil {
			return nil, e
		}
		out["qualification"] = gin.H{"paid_atg": qual.PaidATG, "acquired_at": qual.AcquiredAt, "source": qual.AcquisitionSource}
		return out, nil
	case "invoices":
		return opRows(o, q, func(v operations.Invoice) gin.H {
			return gin.H{"id": v.ID, "created_at": v.CreatedAt, "amount_money": v.AmountMoney, "currency": v.Currency, "state": v.State, "invoice_reference": v.InvoiceReference}
		})
	case "payouts":
		return opRows[atg.Payout](o, q, nil)
	}
	return nil, opInvalid("section")
}
