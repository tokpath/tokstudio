package portal

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

func (a *Application) billingDetails(ctx context.Context, r usage.Request, out gin.H) error {
	if len(r.Settlement) == 0 {
		return nil
	}
	var settlement usage.Settlement
	if e := json.Unmarshal(r.Settlement, &settlement); e != nil {
		return e
	}
	var quote catalog.ModelQuote
	if e := json.Unmarshal(r.PriceSnapshot, &quote); e != nil {
		return e
	}
	measurements := map[string]string{}
	units := map[string]string{}
	for _, m := range settlement.Usage.Measurements {
		measurements[m.Component] = m.Quantity
		units[m.Component] = m.Unit
	}
	labels := map[string]string{}
	if quote.Billing.Billing != nil {
		for _, component := range quote.Billing.Billing.Components(quote.Billing.Operation) {
			labels[component.Key] = component.Label
		}
	}
	components := []any{}
	displayed := ledger.Zero()
	price, e := quote.Retail.ForUsage(quote.Billing.Billing, measurements, settlement.Usage)
	if e != nil {
		return e
	}
	componentRow := func(key, label, quantity, unit string, rate catalog.ComponentRate) (gin.H, error) {
		single := price
		single.Components = []catalog.ComponentRate{rate}
		exact, e := single.Charge(map[string]string{rate.Key: quantity})
		if e != nil {
			return nil, e
		}
		amount, _ := ledger.Quantize(exact)
		displayed = displayed.Add(amount)
		description := rate.Rate + " / " + rate.Per + " " + rate.Unit
		if price.FactorNumerator != "1" || price.FactorDenominator != "1" {
			description += " × " + price.FactorNumerator + "/" + price.FactorDenominator
		}
		return gin.H{"label": label, "component": key, "quantity": quantity, "unit": unit, "price_description": description, "amount_atg": amount}, nil
	}
	nominal, fallback, e := price.CacheWriteFallbackCharges(quote.Billing.Billing, measurements, settlement.Usage.CacheWriteFallback)
	if e != nil {
		return e
	}
	for _, rate := range price.Components {
		quantity, exists := nominal[rate.Key]
		if !exists {
			continue
		}
		row, e := componentRow(rate.Key, labels[rate.Key], quantity, units[rate.Key], rate)
		if e != nil {
			return e
		}
		components = append(components, row)
	}
	for _, charge := range fallback {
		label := labels[charge.Component]
		if label == "" {
			label = "缓存写入（未匹配档位）"
			if input := labels[charge.InputComponent]; charge.InputComponent != "input" && input != "" {
				label = input + " · " + label
			}
		}
		row, e := componentRow(charge.Component, label, charge.Quantity, charge.Rate.Unit, charge.Rate)
		if e != nil {
			return e
		}
		row["price_component"], row["price_label"], row["price_basis"] = charge.Rate.Key, labels[charge.Rate.Key], charge.PriceBasis
		components = append(components, row)
	}
	difference := r.ActualATG.Sub(displayed)
	if !difference.IsZero() {
		components = append(components, gin.H{"component": "precision_carry", "quantity": "1", "unit": "adjustment", "price_description": "按账本累计精度余数结算", "amount_atg": difference})
	}
	out["components"] = components
	out["actual_atg"] = r.ActualATG
	out["merchant_shortfall_atg"] = r.MerchantShortfall
	allocations := []any{}
	for _, event := range settlement.Customer.Events {
		g, e := a.Ledger.GetGrant(ctx, nil, event.GrantID)
		if e != nil {
			return e
		}
		var sources []ledger.GrantSource
		if e = json.Unmarshal(event.Sources, &sources); e != nil {
			return e
		}
		kinds := []string{}
		parts := []any{}
		for _, source := range sources {
			kinds = append(kinds, source.Kind)
			parts = append(parts, gin.H{"kind": source.Kind, "amount_atg": source.Amount})
		}
		name := "权益来源 " + g.ID
		if g.OrderID != "" {
			name = "订单 " + g.OrderID
		}
		allocations = append(allocations, gin.H{"source_name": name, "kind": strings.Join(kinds, " + "), "amount_atg": event.Amount, "paid_basis_money": event.PaidMoney, "sources": parts})
	}
	if external := settlement.Customer.ExternalDebited; external != nil {
		allocations = append(allocations, gin.H{
			"source_name": "外部 ATG", "kind": "external_atg", "amount_atg": *external,
			"paid_basis_money": ledger.Zero(),
			"sources":          []gin.H{{"kind": "external_atg", "amount_atg": *external}},
		})
	}
	out["allocations"] = allocations
	return nil
}
