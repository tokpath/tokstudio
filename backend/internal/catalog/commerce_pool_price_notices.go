package catalog

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
)

// Pool books and official snapshots are published as versioned facts before
// computing their impact. The existing notice outbox delivers the saved impact
// only to affected customer and procurement recipients.
func (c ChangeController) recordDerivedPriceChange(ctx context.Context, store CommerceCatalog, version PriceVersion, official bool) error {
	if c.Audience == nil {
		return ErrChangeNotice
	}
	operator := version.Scope.SellerID
	operators := []string{operator}
	if official || version.Scope.Kind == "supply" {
		start := operator
		if !official {
			start = version.Scope.BuyerID
		}
		var err error
		operators, err = c.Audience.CatalogNotificationOperators(ctx, store.DB, start)
		if err != nil {
			return err
		}
	}
	now := c.now()
	raw, err := json.Marshal(version)
	if err != nil {
		return err
	}
	change := CatalogChange{
		ID: uuid.NewString(), OperatorID: operator, Kind: "price", ResourceID: version.ModelID,
		Payload: raw, Fingerprint: changeFingerprint("price", version.ModelID, raw), EffectiveAt: version.EffectiveAt,
		State: "applied", Evidence: "system:pool-pricing", CreatedAt: now, AnnouncedAt: &now, AppliedAt: &now,
	}
	saved := false
	for _, audienceOperator := range operators {
		wholesale := version.Scope.Kind == "supply" || official && audienceOperator != operator
		retailModels, supplyModels, err := store.priceNoticeModels(ctx, audienceOperator, version.ModelID, wholesale, version.PoolID)
		if err != nil {
			return err
		}
		retail, supply, err := store.priceNoticeImpacts(ctx, audienceOperator, version, retailModels, supplyModels)
		if err != nil {
			return err
		}
		if len(retail) == 0 && len(supply) == 0 {
			continue
		}
		if !saved {
			if err := store.DB.WithContext(ctx).Create(&change).Error; err != nil {
				return err
			}
			saved = true
		}
		retailModelJSON, _ := json.Marshal(retailModels)
		supplyModelJSON, _ := json.Marshal(supplyModels)
		retailJSON, _ := json.Marshal(retail)
		supplyJSON, _ := json.Marshal(supply)
		if err := store.DB.WithContext(ctx).Table("tokenhub_catalog_change_audiences").Create(map[string]any{
			"change_id": change.ID, "operator_id": audienceOperator, "retail_models": string(retailModelJSON),
			"supply_models": string(supplyModelJSON), "retail_impacts": string(retailJSON), "supply_impacts": string(supplyJSON),
		}).Error; err != nil {
			return err
		}
	}
	return nil
}
