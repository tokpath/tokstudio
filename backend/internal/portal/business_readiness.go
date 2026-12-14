package portal

import (
	"context"
	"errors"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func (a *Application) Check(ctx context.Context, tx *gorm.DB, op organization.Operator, feature organization.BusinessFeature) ([]organization.Requirement, error) {
	requirements := []organization.Requirement{}
	add := func(code, description, missing string, ready bool) {
		if !ready {
			description = missing
		}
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
		add("verification_mail", "可发送验证邮件", "验证邮件服务未就绪", a.Mail.AvailableForBrand(op.BrandID))
		reward := policy.InviteeATG.Add(policy.InviterATG)
		if reward.Sign() > 0 {
			stock, err := a.ATG.Stock(ctx, tx, op.ID)
			if err != nil {
				return nil, err
			}
			add("reward_coverage", "可售库存足以发放注册奖励", "可售库存不足以发放注册奖励", stock.Available.Cmp(reward) >= 0)
		}
		return requirements, nil
	}

	switch feature {
	case organization.NewPurchase:
		terms, err := a.ATG.Settings(ctx, tx, op.ID)
		if err != nil {
			return nil, err
		}
		add("payment", "已启用至少一种收款方式", "没有可用的收款方式", len(a.ATG.EnabledMethods(terms)) > 0)
		st, err := a.ATG.Stock(ctx, tx, op.ID)
		if err != nil {
			return nil, err
		}
		add("inventory", "有可售 ATG 库存", "可售 ATG 库存不足", st.Available.Sign() > 0)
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
		add("catalog_pricing", "公开模型、完整价格及经过验证的上游能力", "暂无可调用模型，请核对授权、上架、价格及路由", ready)
	}
	return requirements, nil
}
func businessUnavailable(err error) bool {
	return errors.Is(err, organization.ErrBusinessClosed) || errors.Is(err, organization.ErrFrozen)
}
