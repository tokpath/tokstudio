package catalog

import (
	"context"
	"math/big"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

const (
	PublicCapabilitiesFromRoute = "route"
	PublicCapabilitiesManual    = "manual"
)

// A routing policy is structural. A transient circuit break or unavailable
// subscription account does not delete a capability from the model editor.
func (s CommerceCatalog) publicModelRows(ctx context.Context) *gorm.DB {
	return s.DB.WithContext(ctx).Table("tokenhub_public_models m").Select(`m.*,
 COALESCE((SELECT jsonb_agg(DISTINCT c->>'operation' ORDER BY c->>'operation')
  FROM tokenhub_upstreams u CROSS JOIN LATERAL jsonb_array_elements(
   CASE WHEN jsonb_typeof(u.definition->'capabilities')='array' THEN u.definition->'capabilities' ELSE '[]'::jsonb END
  ) c
  WHERE u.public_model_id=m.id AND u.definition->>'identity'=m.definition->>'identity'
  AND u.definition->>'enabled'='true' AND COALESCE(u.definition->>'route_detached','false')='false'
  AND c->>'operation' IS NOT NULL), '[]'::jsonb) AS route_operations`)
}

func (m PublicModel) capabilityMode() string {
	if m.CapabilityMode != "" {
		return m.CapabilityMode
	}
	if len(m.Capabilities) > 0 {
		return PublicCapabilitiesManual
	}
	return PublicCapabilitiesFromRoute
}

// Keep existing manual selections on ordinary edits. A model already set to
// follow routes cannot become manual merely by echoing its displayed features.
func preparePublicCapabilities(in *PublicModel, old *PublicModel) error {
	if in.CapabilityMode == "" {
		if old == nil {
			in.CapabilityMode = in.capabilityMode()
		} else {
			in.CapabilityMode = old.capabilityMode()
			if in.Capabilities == nil {
				in.Capabilities = old.Capabilities
			}
		}
	}
	switch in.CapabilityMode {
	case PublicCapabilitiesFromRoute:
		in.Capabilities = nil
		if old != nil {
			in.Capabilities = old.RouteCapabilities
		}
	case PublicCapabilitiesManual:
		if len(in.Capabilities) == 0 {
			return ErrPublicCapability
		}
	default:
		return ErrInvalidInput
	}
	if !validPublicCapabilities(in.Capabilities) {
		return ErrInvalidInput
	}
	in.Capabilities = publicCapabilityRecords(in.Capabilities)
	return nil
}

func recordRouteOperations(operations []modelruntime.Operation) []modelruntime.Capability {
	result := make([]modelruntime.Capability, 0, len(operations))
	for _, operation := range operations {
		if publicOperation(operation) {
			result = append(result, modelruntime.Capability{Operation: operation})
		}
	}
	return result
}

// CoversAnyRoutedOperation is for price previews that can show an existing
// book while a newly attached capability awaits its own rates.
func (p ResolvedPrice) CoversAnyRoutedOperation(model PublicModel) bool {
	if model.CapabilityMode != PublicCapabilitiesFromRoute {
		return false
	}
	for _, item := range model.Capabilities {
		capability := model.billingProfile(item.Operation).Capability(item.Operation, false)
		if capabilityPriced(capability, p, nil) {
			return true
		}
	}
	return false
}

func routedLiabilityFactor(model PublicModel, retail, procurement ResolvedPrice) (*big.Rat, error) {
	var max *big.Rat
	for _, item := range model.Capabilities {
		capability := model.billingProfile(item.Operation).Capability(item.Operation, false)
		if !capabilityPriced(capability, retail, []ResolvedPrice{procurement}) {
			continue
		}
		lower, upper := activePrice(retail, capability.BillableBounds), activePrice(procurement, capability.BillableBounds)
		factor, err := billingCoverageFactor(lower, upper, capability.Billing)
		if err != nil {
			return nil, err
		}
		if max == nil || factor.Cmp(max) > 0 {
			max = factor
		}
	}
	if max == nil {
		return nil, ErrPriceUnavailable
	}
	return max, nil
}
