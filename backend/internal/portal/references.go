package portal

import (
	"context"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

type referenceChoice struct {
	Value    string `json:"value"`
	Label    string `json:"label"`
	Defaults gin.H  `json:"defaults,omitempty"`
}

func (a *Application) references(c *gin.Context) {
	ctx := c.Request.Context()
	monetary, monetaryErr := ledger.GetMonetary(ctx, a.DB)
	if monetaryErr != nil {
		handleError(c, monetaryErr)
		return
	}
	kind := c.Param("reference")
	id := subject(c)
	customer := id.Session.Kind == "customer"
	operator := c.Param("operatorId")
	actor := id.Session.SubjectID
	if customer {
		operator = id.Customer.Ownership.OperatorID
	}
	items := []referenceChoice{}
	query := strings.ToLower(strings.TrimSpace(c.Query("q")))
	next := ""
	if len(query) > 200 {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	require := func(actions ...string) bool {
		if customer {
			return true
		}
		for _, action := range actions {
			if a.Organization.RequirePermission(ctx, nil, actor, operator, action) == nil {
				return true
			}
		}
		handleError(c, organization.ErrForbidden)
		return false
	}
	add := func(value, label string, defaults gin.H) {
		if contains([]string{"customers", "orders", "receipts"}, kind) || query == "" || strings.Contains(strings.ToLower(label+value), query) {
			items = append(items, referenceChoice{value, label, defaults})
		}
	}
	switch kind {
	case "official-models":
		if customer || operator != a.Installation.OperatorID {
			handleError(c, organization.ErrForbidden)
			return
		}
		if !require("catalog.manage") {
			return
		}
		rows, e := a.ModelPricing.SearchDirectory(ctx, query, c.Query("provider"))
		if e != nil {
			handleError(c, e)
			return
		}
		for _, row := range rows {
			items = append(items, referenceChoice{
				Value: row.Provider + "/" + row.ID,
				Label: humanJoin(row.Name, row.ProviderName, row.ID),
				Defaults: gin.H{
					"provider": row.Provider, "model": row.ID, "official_model": row,
				},
			})
		}
	case "cost-suppliers":
		if customer || operator != a.Installation.OperatorID || !require("platform.manage") {
			return
		}
		rows, e := a.Catalog.AdminCredentials(ctx, operator)
		if e != nil {
			handleError(c, e)
			return
		}
		seen := map[string]bool{}
		for _, r := range rows {
			if !seen[r.ProviderID] {
				add(r.ProviderID, r.Name, gin.H{})
				seen[r.ProviderID] = true
			}
		}
	case "branding-brands":
		if customer || !require("organization.read") {
			return
		}
		op, err := a.Organization.GetOperator(ctx, nil, operator)
		if err != nil {
			handleError(c, err)
			return
		}
		targets, err := a.appearanceTargets(c, op, false)
		if err != nil {
			handleError(c, err)
			return
		}
		for _, target := range targets {
			if target.Kind != organization.Channel && a.Organization.RequireBrandBranding(ctx, nil, actor, target.BrandID) == nil {
				add(target.ID, target.Name, nil)
			}
		}
	case "recipients":
		if customer || !require("operations.manage") {
			return
		}
		mayEmail := a.Organization.RequirePermission(ctx, nil, actor, operator, "customers.read") == nil
		customerLabel := "c.display_name || ' · 客户'"
		if mayEmail {
			customerLabel = "concat_ws(' · ',NULLIF(c.display_name,''),NULLIF(e.email_normalized,''),'客户')"
		}
		var rows []humanLabelRow
		sql := `SELECT id,label FROM (
            SELECT s.id::text AS id,concat_ws(' · ',NULLIF(s.display_name,''),s.email,'经营人员') AS label FROM portal_staff s
            WHERE s.status='active' AND EXISTS (SELECT 1 FROM organization_staff_memberships m WHERE m.staff_id=s.id AND m.operator_id=? AND m.status='active')
            UNION ALL SELECT c.id::text AS id,` + customerLabel + ` AS label FROM organization_customers c
            LEFT JOIN organization_customer_identities e ON e.customer_id=c.id AND e.is_current=true
            WHERE EXISTS(SELECT 1 FROM organization_service_ownerships own WHERE own.customer_id=c.id AND own.operator_id=? AND own.ended_at IS NULL)
        ) recipients WHERE id>? AND (label ILIKE ? OR id ILIKE ?) ORDER BY id LIMIT 51`
		if e := a.DB.WithContext(ctx).Raw(sql, operator, operator, c.Query("cursor"), "%"+query+"%", "%"+query+"%").Scan(&rows).Error; e != nil {
			handleError(c, e)
			return
		}
		if len(rows) > 50 {
			rows = rows[:50]
			next = rows[49].ID
		}
		for _, r := range rows {
			items = append(items, referenceChoice{Value: r.ID, Label: r.Label})
		}
	case "contracts":
		if customer || !require("cooperation.manage", "organization.create") {
			return
		}
		rows, e := a.listOwnedCooperationContracts(ctx, operator)
		if e != nil {
			handleError(c, e)
			return
		}
		for _, r := range rows {
			add(r.ID, r.Filename, nil)
		}
	case "routes":
		if customer || !require("catalog.manage", "sales.manage") {
			return
		}
		if operator != a.Installation.OperatorID {
			handleError(c, organization.ErrForbidden)
			return
		}
		var rows []struct{ ID, ProviderID, Provider, Model, PublicModelID string }
		if e := a.DB.WithContext(ctx).Table("tokenhub_upstreams").Select("id,provider_id,public_model_id,definition->>'provider' AS provider,definition->>'model' AS model").
			Where("COALESCE(definition->>'route_detached','false')='false'").Order("id").Scan(&rows).Error; e != nil {
			handleError(c, e)
			return
		}
		for _, r := range rows {
			add(r.ID, humanJoin(r.Model, r.Provider, r.PublicModelID), gin.H{"provider_id": r.ProviderID})
		}
	case "models":
		if customer {
			handleError(c, organization.ErrForbidden)
			return
		}
		purpose := c.Query("purpose")
		switch purpose {
		case "billing":
			if !a.canEditBillingTemplates(ctx, nil, actor, operator) {
				handleError(c, organization.ErrForbidden)
				return
			}
			if !require(permissionFor("pricing")) {
				return
			}
		case "routing":
			if operator != a.Installation.OperatorID {
				handleError(c, organization.ErrForbidden)
				return
			}
			if !require("catalog.manage") {
				return
			}
			poolID := c.Query("pool_id")
			if poolID != "" && !validModelPoolID(poolID) {
				handleError(c, catalog.ErrInvalidInput)
				return
			}
			modelID := c.Query("model_id")
			if modelID == "" {
				modelID = c.Query("id")
			}
			if modelID != "" {
				model, err := a.Catalog.PublicModel(ctx, modelID)
				if err != nil {
					handleError(c, err)
					return
				}
				if model.ArchivedAt != nil || poolID != "" && model.PoolID != poolID {
					handleError(c, gorm.ErrRecordNotFound)
					return
				}
				defaults := gin.H{"public_model_id": model.ID, "pool_id": model.PoolID, "call_name": model.CallName}
				if err = a.loadRoutingReferenceDefaults(ctx, operator, model.ID, defaults); err != nil {
					handleError(c, err)
					return
				}
				items = append(items, referenceChoice{Value: model.ID, Label: model.CallName, Defaults: defaults})
				c.JSON(200, gin.H{"items": items, "next_cursor": ""})
				return
			}
			if poolID != "" {
				page := gin.H{"next_cursor": ""}
				models, err := a.catalogResourceModels(c, page, operator)
				if err != nil {
					handleError(c, err)
					return
				}
				for _, model := range models {
					defaults := gin.H{"public_model_id": model.ID, "pool_id": model.PoolID, "call_name": model.CallName}
					if err = a.loadRoutingReferenceDefaults(ctx, operator, model.ID, defaults); err != nil {
						handleError(c, err)
						return
					}
					items = append(items, referenceChoice{Value: model.ID, Label: model.CallName, Defaults: defaults})
				}
				c.JSON(200, gin.H{"items": items, "next_cursor": page["next_cursor"]})
				return
			}
		default:
			if !require("catalog.manage", "sales.manage") {
				return
			}
		}
		if purpose == "listing" {
			items, next, err := a.modelFlagReferencePage(ctx, operator, c.QueryArray("buyer_id"), c.QueryArray("model_id"), query, c.Query("cursor"))
			if err != nil {
				handleError(c, err)
				return
			}
			c.JSON(200, gin.H{"items": items, "next_cursor": next})
			return
		}
		var models []catalog.PublicModel
		var err error
		if operator == a.Installation.OperatorID {
			models, err = a.Catalog.AdminModels(ctx, operator)
		} else {
			models, err = a.Catalog.PricingModels(ctx, operator)
		}
		if err != nil {
			handleError(c, err)
			return
		}
		buyer := c.Query("buyer_id")
		if buyer != "" {
			child, e := a.Organization.GetOperator(ctx, nil, buyer)
			if e != nil || child.ParentOperatorID == nil || *child.ParentOperatorID != operator {
				handleError(c, organization.ErrForbidden)
				return
			}
		}
		type modelFlag struct {
			PublicModelID string
			Enabled       bool
			Version       uint64
		}
		var listings []modelFlag
		if err = (modelFlagScope{operator: operator}).flags(a.DB.WithContext(ctx)).Scan(&listings).Error; err != nil {
			handleError(c, err)
			return
		}
		listingByModel := make(map[string]modelFlag, len(listings))
		for _, row := range listings {
			listingByModel[row.PublicModelID] = row
		}
		authorizationByModel := map[string]modelFlag{}
		if buyer != "" {
			var rows []modelFlag
			if err = (modelFlagScope{operator: operator, buyers: []string{buyer}}).flags(a.DB.WithContext(ctx)).Scan(&rows).Error; err != nil {
				handleError(c, err)
				return
			}
			for _, row := range rows {
				authorizationByModel[row.PublicModelID] = row
			}
		}
		var billingEffectiveAtRequired map[string]bool
		if purpose == "billing" {
			billingEffectiveAtRequired, err = a.Catalog.ModelChangeNoticeRequirements(ctx, models)
			if err != nil {
				handleError(c, err)
				return
			}
		}
		for _, model := range models {
			listing, authorization := listingByModel[model.ID], authorizationByModel[model.ID]
			defaults := gin.H{"public_model_id": model.ID, "pool_id": model.PoolID, "call_name": model.CallName,
				"identity": model.Identity, "listing_version": listing.Version, "expected_version": model.Version}
			if buyer != "" {
				defaults["authorization_version"] = authorization.Version
			}
			prepared, err := a.preparedPricingModel(ctx, model)
			if err != nil {
				handleError(c, err)
				return
			}
			defaults["billing"], defaults["pricing_components"] = prepared.Billing, prepared.BillingComponents()
			if billingEffectiveAtRequired != nil {
				defaults["billing_effective_at_required"] = billingEffectiveAtRequired[model.ID]
			}
			if purpose == "routing" {
				if err = a.loadRoutingReferenceDefaults(ctx, operator, model.ID, defaults); err != nil {
					handleError(c, err)
					return
				}
			}
			add(model.ID, model.CallName, defaults)
		}
	case "scope-subjects":
		if customer || !require("security.manage") {
			return
		}
		op, e := a.Organization.GetOperator(ctx, nil, operator)
		if e != nil {
			handleError(c, e)
			return
		}
		add(op.ID, "本经营方 · "+op.Name, gin.H{"scope_kind": "operator"})
		if op.Kind != organization.Channel {
			add(op.BrandID, "本品牌", gin.H{"scope_kind": "brand"})
		}
		rows, cursor, e := a.Organization.ReferenceCustomers(ctx, nil, actor, operator, query, c.Query("cursor"), 48)
		if e != nil {
			handleError(c, e)
			return
		}
		next = cursor
		for _, r := range rows {
			items = append(items, referenceChoice{Value: r.ID, Label: humanJoin(r.DisplayName, r.Email, "客户"), Defaults: gin.H{"scope_kind": "customer"}})
		}
	case "customers":
		if customer {
			handleError(c, organization.ErrForbidden)
			return
		}
		rows, cursor, e := a.Organization.ReferenceCustomers(ctx, nil, actor, operator, query, c.Query("cursor"), 50)
		if e != nil {
			handleError(c, e)
			return
		}
		next = cursor
		for _, r := range rows {
			add(r.ID, humanJoin(r.DisplayName, r.Email), gin.H{"customer_id": r.ID})
		}
	case "invoice-orders":
		if !customer {
			if _, _, ok := a.staffScope(c, "procurement-invoices"); !ok {
				return
			}
		}
		a.invoiceOrderChoices(c, customer, actor, operator, query, monetary.Currency)
		return
	case "supplier-models", "cost-models":
		permission := "catalog.manage"
		if kind == "cost-models" {
			permission = "platform.manage"
		}
		if customer || !require(permission) {
			return
		}
		if operator != a.Installation.OperatorID {
			handleError(c, organization.ErrForbidden)
			return
		}
		models, e := a.Catalog.AdminSupplierModels(ctx, operator)
		if e != nil {
			handleError(c, e)
			return
		}
		credentials, e := a.Catalog.AdminCredentials(ctx, operator)
		if e != nil {
			handleError(c, e)
			return
		}
		labels := supplierLabels(credentials)
		if modelID := c.Query("public_model_id"); modelID != "" && kind == "supplier-models" {
			selected, err := a.Catalog.PublicModel(ctx, modelID)
			if err != nil {
				handleError(c, err)
				return
			}
			if selected.ArchivedAt != nil {
				handleError(c, gorm.ErrRecordNotFound)
				return
			}
		}
		for _, model := range models {
			if provider := c.Query("provider_id"); provider != "" && model.ProviderID != provider {
				continue
			}
			if !model.Enabled && kind != "cost-models" {
				continue
			}
			add(model.ID, humanJoin(model.Model, labels[model.CredentialID], model.Provider), gin.H{"provider_id": model.ProviderID, "credential_id": model.CredentialID})
		}
	case "credentials":
		if customer || !require("catalog.manage") {
			return
		}
		if operator != a.Installation.OperatorID {
			handleError(c, organization.ErrForbidden)
			return
		}
		rows, e := a.Catalog.AdminCredentials(ctx, operator)
		if e != nil {
			handleError(c, e)
			return
		}
		for _, r := range rows {
			label := credentialChoiceLabel(r.Name, r.ProviderID, r.Fingerprint)
			defaults := gin.H{"id": r.ID, "name": r.Name, "provider_id": r.ProviderID, "enabled": r.Enabled, "expected_version": r.Version}
			add(r.ID, label, defaults)
		}
	case "buyers", "suppliers":
		if customer {
			handleError(c, organization.ErrForbidden)
			return
		}
		if !require("cooperation.manage", "organization.create", "organization.read", "sales.manage", "payments.manage") {
			return
		}
		if kind == "buyers" {
			items, next, e := a.buyerReferencePage(ctx, operator, query, c.Query("cursor"), c.Query("for_supply") == "true")
			if e != nil {
				handleError(c, e)
				return
			}
			c.JSON(200, gin.H{"items": items, "next_cursor": next})
			return
		} else {
			edge, e := a.Organization.GetSupplyAgreement(ctx, nil, operator)
			if e != nil {
				handleError(c, e)
				return
			}
			supplier, e := a.Organization.GetOperator(ctx, nil, edge.SupplierID)
			if e != nil {
				handleError(c, e)
				return
			}
			add(supplier.ID, supplier.Name+" · "+supplier.LegalName, nil)
		}
	default:
		handleError(c, organization.ErrInvalidInput)
		return
	}
	if !contains([]string{"customers", "scope-subjects", "orders", "receipts", "recipients"}, kind) {
		start := 0
		if cursor := c.Query("cursor"); cursor != "" {
			for i, item := range items {
				if item.Value == cursor {
					start = i + 1
					break
				}
			}
		}
		if start > 0 {
			items = items[start:]
		}
		if len(items) > 50 {
			items = items[:50]
			next = items[49].Value
		}
	}
	c.JSON(200, gin.H{"items": items, "next_cursor": next})
}

func (a *Application) loadRoutingReferenceDefaults(ctx context.Context, operator, modelID string, defaults gin.H) error {
	policy, err := a.Catalog.RoutingPolicy(ctx, modelID)
	if err != nil {
		return err
	}
	upstreams, err := a.Catalog.AdminUpstreams(ctx, operator, modelID)
	if err != nil {
		return err
	}
	bindings := []gin.H{}
	for _, upstream := range upstreams {
		if upstream.SupplierModelID != "" {
			bindings = append(bindings, gin.H{"id": upstream.ID, "supplier_model_id": upstream.SupplierModelID, "enabled": upstream.Enabled})
		}
	}
	defaults["routing_version"] = policy.Version
	defaults["route_strategy"] = policy.Strategy
	defaults["route_bindings"] = bindings
	return nil
}
