package portal

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func (a *Application) Check(ctx context.Context, tx *gorm.DB, op organization.Operator, feature organization.BusinessFeature) ([]organization.Requirement, error) {
	requirements := []organization.Requirement{}
	add := func(code, description string, ready bool) {
		requirements = append(requirements, organization.Requirement{Code: code, Description: description, Ready: ready})
	}
	connection := tx
	if connection == nil {
		connection = a.DB
	}
	if feature == organization.Settlement {
		return requirements, nil
	}
	if op.Kind == organization.Platform && feature != organization.ModelUsage && a.Retail.BrandID != "" {
		return nil, organization.ErrForbidden
	}
	at := time.Now().UTC()
	if feature == organization.Registration {
		policy, err := a.Incentives.CurrentPolicy(ctx, tx, op.ID)
		if err != nil {
			return nil, err
		}
		add("verification_mail", "可发送验证邮件", a.Mail.AvailableForBrand(op.BrandID))
		reward := policy.InviteeATG.Add(policy.InviterATG)
		if reward.Sign() > 0 {
			stock, err := a.ATG.Stock(ctx, tx, op.ID)
			if err != nil {
				return nil, err
			}
			add("reward_coverage", "可售库存足以发放注册奖励", stock.Available.Cmp(reward) >= 0)
		}
		return requirements, nil
	}

	switch feature {
	case organization.NewPurchase:
		terms, err := a.ATG.Settings(ctx, tx, op.ID)
		if err != nil {
			return nil, err
		}
		add("payment", "已设置收款币种和线下付款说明", strings.TrimSpace(terms.Instructions) != "" && len(terms.Currencies) > 0)
		st, err := a.ATG.Stock(ctx, tx, op.ID)
		if err != nil {
			return nil, err
		}
		add("inventory", "有可售 ATG 库存", st.Available.Sign() > 0)
	case organization.ModelUsage:
		directory := a.Catalog.WithDB(connection)
		directory.Operators = cooperation.CatalogDirectory{Organization: a.Organization, Tx: tx}
		models, err := directory.PublicCatalog(ctx, op.ID, at)
		if err != nil {
			return nil, err
		}
		ready := false
		for _, m := range models {
			ready = ready || m.Status == "available"
		}
		add("catalog_pricing", "公开模型、完整价格及经过验证的上游能力", ready)
	}
	return requirements, nil
}
func businessUnavailable(err error) bool {
	return errors.Is(err, organization.ErrBusinessClosed) || errors.Is(err, organization.ErrFrozen) || errors.Is(err, ledger.ErrMonetaryNotReady)
}
