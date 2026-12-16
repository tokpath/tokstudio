package catalog

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
)

// Pool books and official snapshots are published as versioned facts before
// computing their impact. The existing notice outbox delivers the saved impact
// only to affected customers.
func (c ChangeController) recordDerivedPriceChange(ctx context.Context, store CommerceCatalog, version PriceVersion) error {
	if c.Audience == nil {
		return ErrChangeNotice
	}
	operator := version.Scope.SellerID
	operators, err := c.Audience.CatalogNotificationOperators(ctx, store.DB, operator)
	if err != nil {
		return err
	}
	now := c.now()
	raw, err := json.Marshal(version)
	if err != nil {
		return err
	}
	change := CatalogChange{OperationGuard: changeGuard(ctx),
		ID: uuid.NewString(), OperatorID: operator, Kind: "price", ResourceID: version.ModelID,
		Payload: raw, Fingerprint: changeFingerprint("price", version.ModelID, raw), EffectiveAt: version.EffectiveAt,
		State: "applied", Evidence: "system:pool-pricing", CreatedAt: now, AnnouncedAt: &now, AppliedAt: &now,
	}
	saved := false
	for _, audienceOperator := range operators {
		retailModels, err := store.priceNoticeModels(ctx, audienceOperator, version.ModelID, version.PoolID)
		if err != nil {
			return err
		}
		retail, err := store.priceNoticeImpacts(ctx, audienceOperator, version, retailModels)
		if err != nil {
			return err
		}
		if len(retail) == 0 {
			continue
		}
		if !saved {
			if err := store.DB.WithContext(ctx).Create(&change).Error; err != nil {
				return err
			}
			saved = true
		}
		retailModelJSON, _ := json.Marshal(retailModels)
		retailJSON, _ := json.Marshal(retail)
		if err := store.DB.WithContext(ctx).Table("tokenhub_catalog_change_audiences").Create(map[string]any{
			"change_id": change.ID, "operator_id": audienceOperator, "retail_models": string(retailModelJSON),
			"retail_impacts": string(retailJSON),
		}).Error; err != nil {
			return err
		}
	}
	return nil
}
