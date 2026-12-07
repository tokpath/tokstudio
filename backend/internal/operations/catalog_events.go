package operations

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"gorm.io/gorm"
)

func (s *Service) RecordCatalogNotice(ctx context.Context, tx *gorm.DB, c catalog.CatalogChange, operator, recipient string, price *catalog.CatalogPriceNotice) error {
	title := "模型与计价计划变更"
	change := c.Kind
	if c.Kind == catalog.ModelPricingChangeKind {
		change = "计费与价格"
	}
	body := "公开模型 " + c.ResourceID + " 的 " + change + " 变更计划于 " + c.EffectiveAt.UTC().Format(time.RFC3339) + " 生效。请在模型目录或合作报价中查看具体条件；已受理请求继续按原快照结算。"
	if c.Kind == "listing" || c.Kind == "authorization" {
		var flag struct {
			PoolID string `json:"pool_id"`
		}
		if json.Unmarshal(c.Payload, &flag) == nil && flag.PoolID != "" {
			var pool catalog.ModelPool
			if err := tx.WithContext(ctx).Take(&pool, "id=?", flag.PoolID).Error; err != nil {
				return err
			}
			change = "上架状态"
			if c.Kind == "authorization" {
				change = "授权状态"
			}
			body = "模型池 " + pool.Name + " 的" + change + "变更计划于 " + c.EffectiveAt.UTC().Format(time.RFC3339) + " 生效。"
		}
	}
	businessKey := "catalog:" + c.ID
	if price != nil {
		var changed []string
		for _, impact := range price.Impacts[:min(len(price.Impacts), 8)] {
			changed = append(changed, impact.ModelID+" "+impact.EffectiveAt.UTC().Format(time.RFC3339))
		}
		if price.Retail {
			businessKey += ":retail"
			body = "以下已上架模型的调用价格发生变更。请在模型目录查看适用价格与生效时间。已受理请求继续按原快照结算。\n{models}"
		} else {
			businessKey += ":supply"
			body = "以下模型的供货价格发生变更。请在采购与合作页面查看适用价格与生效时间。已受理请求继续按原快照结算。\n{models}"
		}
		if len(price.Impacts) > len(changed) {
			changed = append(changed, "…")
		}
		body = strings.Replace(body, "{models}", strings.Join(changed, "\n"), 1)
	}
	severity := "info"
	if c.Kind == "emergency_model_disable" {
		title = "模型紧急停用"
		body = "公开模型 " + c.ResourceID + " 已紧急停止受理新请求。已受理请求按原规则处理；可在模型目录查看状态。"
		severity = "critical"
	}
	_, e := s.Emit(ctx, tx, Notification{OperatorID: operator, RecipientID: recipient, BusinessKey: businessKey, Category: "mandatory", Severity: severity, Title: title, Body: body, Reference: "catalog-change:" + c.ID})
	if errors.Is(e, ErrForbidden) || errors.Is(e, gorm.ErrRecordNotFound) {
		// The recipient can lose their membership or account while this page is pending.
		return nil
	}
	return e
}
