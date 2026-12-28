package portal

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/usage"
	"gorm.io/gorm"
)

func (a *Application) customerRoutes(r *gin.RouterGroup) {
	a.customerATGRoutes(r)
	for _, resource := range []string{"invoices", "account", "credit-sources"} {
		resource := resource
		r.GET("/"+resource+"/workspace", func(c *gin.Context) {
			c.Params = append(c.Params, gin.Param{Key: "resource", Value: resource})
			a.customerWorkspace(c)
		})
	}

	r.GET("/notifications/unread-count", a.unreadNotifications)
	r.GET("/notifications", a.notifications)
	r.POST("/notifications/read-all", a.readAllNotifications)
	r.POST("/notifications/:id/read", a.readNotification)

	r.GET("/references/:reference", a.references)
	r.GET("/invoices/:id/files", a.invoiceFiles)
	r.GET("/invoices/:id/files/:fileID", a.downloadInvoiceFile)
	r.POST("/invoices/:id/replacement", a.replaceInvoice)
	r.POST("/invoices", a.requestInvoice)

	r.POST("/account/email-changes", a.emailChange)
	r.POST("/account/waive-credits", a.waiveClosingCredits)
	r.POST("/account/lifecycle/:action", a.customerLifecycle)
	r.GET("/account/closure", a.closureStatus)
	r.GET("/credits", a.credits)
	r.GET("/models", a.models)
	r.GET("/model-pools", a.publishedModelPools)
	r.GET("/keys", a.listKeys)
	r.GET("/keys/:id/secret", a.keySecret)
	r.POST("/keys", a.createKey)
	r.PATCH("/keys/:id", a.updateKey)
	r.POST("/keys/:id/reset", a.resetKey)
	r.POST("/keys/:id/enable", a.setKeyState("active"))
	r.POST("/keys/:id/disable", a.setKeyState("disabled"))
	r.DELETE("/keys/:id", a.setKeyState("deleted"))
	r.GET("/requests", a.requests)
	r.GET("/requests/:id", a.requestDetail)
	r.GET("/requests/:id/result", a.requestResult)
	r.POST("/playground", a.playground)
	r.GET("/playground/request", a.playgroundRequest)
	r.GET("/statement", a.customerStatement)
	r.GET("/referrals", a.referrals)

	r.GET("/:resource/workspace", a.customerWorkspace)

}
func (a *Application) publicOperator(c *gin.Context) (organization.Operator, error) {
	if id := subject(c); id != nil && id.Session.Kind == "customer" {
		return a.Organization.GetOperator(c.Request.Context(), nil, id.Customer.Ownership.OperatorID)
	}
	if code := strings.TrimSpace(inviteCode(c)); code != "" {
		at, e := a.Organization.ResolveRegistrationIntent(c.Request.Context(), nil, brand(c).ID, code)
		if e != nil {
			return organization.Operator{}, e
		}
		return at.Operator, nil
	}
	return a.Organization.GetOperator(c.Request.Context(), nil, brand(c).OwnerOperatorID)
}
func (a *Application) publicContext(c *gin.Context) {
	ctx := c.Request.Context()
	b := brand(c)
	if a.internalHostname(bareHost(a.requestHost(c))) {
		c.JSON(200, gin.H{"internal": true, "brand": a.brandDTO(ctx, b), "availability": []any{}, "google_sign_in": false, "casdoor": a.Config.Casdoor.enabled(), "emergency_login": a.emergencyAllowed(c),
			"casdoor_staff_linking": a.Config.Casdoor.enabled() && a.staffCredentialHost(c)})
		return
	}
	op, e := a.Organization.GetOperator(ctx, nil, b.OwnerOperatorID)
	if e != nil {
		handleError(c, e)
		return
	}
	brandOperator := op
	if id := subject(c); id != nil && id.Session.Kind == "customer" && inviteCode(c) == "" {
		op, e = a.Organization.GetOperator(ctx, nil, id.Customer.Ownership.OperatorID)
		if e != nil {
			handleError(c, e)
			return
		}
	}
	var invitation any
	if code := strings.TrimSpace(inviteCode(c)); code != "" {
		at, err := a.Organization.ResolveRegistrationIntent(ctx, nil, b.ID, code)
		if err != nil {
			invitation = gin.H{"code": code, "status": "invalid", "message": "邀请码无效、已停用或不属于当前品牌，请修改或明确移除"}
		} else {
			op = at.Operator
			t := "channel"
			if at.InviterID != nil {
				t = "user"
			}
			invitation = gin.H{"code": code, "status": "valid", "type": t, "operator": a.operatorDTO(ctx, op)}
			if at.InviterID != nil {
				person, err := a.Organization.GetCustomer(ctx, nil, *at.InviterID)
				if err == nil {
					invitation.(gin.H)["inviter_display_name"] = person.DisplayName
				}
			}
		}
	}
	theme, e := a.Branding.ResolveTheme(ctx, nil, b.ID, channelThemeID(op))
	if e != nil {
		handleError(c, e)
		return
	}
	status, e := a.Organization.EffectiveBusinessStatus(ctx, nil, op)
	if e != nil {
		handleError(c, e)
		return
	}
	available := []gin.H{{"capability": "registration", "enabled": status.Registration && a.Mail.AvailableForBrand(op.BrandID)}, {"capability": "new_purchase", "enabled": status.NewPurchase}, {"capability": "model_usage", "enabled": status.ModelUsage}, {"capability": "activity", "enabled": status.Activity}, {"capability": "settlement", "enabled": status.Settlement}}
	for _, entry := range available {
		if !entry["enabled"].(bool) {
			entry["reason"] = "当前经营方尚未开放或配置未完成"
		}
	}
	_, googleErr := a.openGoogleCredential(ctx, b.ID, a.googleRedirectURI(c), false)
	result := gin.H{"internal": a.internalHostname(bareHost(a.requestHost(c))), "brand": a.brandDTO(ctx, b), "operator": a.operatorDTO(ctx, op), "theme": theme.Theme, "availability": available, "google_sign_in": googleErr == nil}
	result["casdoor"] = a.Config.Casdoor.enabled()
	result["emergency_login"] = a.emergencyAllowed(c)
	if a.Config.Casdoor.enabled() {
		result["google_sign_in"] = false
		result["casdoor_account_linking"] = a.casdoorLinkAllowed(c)
		result["casdoor_staff_linking"] = a.staffCredentialHost(c)
	} else if !a.recoveryHost(b.ID) {
		if endpoint := a.brandAPIEndpoint(ctx, a.Installation.BrandID); endpoint != "" {
			result["staff_recovery_url"] = strings.TrimSuffix(endpoint, "/v1") + "/forgot-password"
		}
	}
	if op.ID != brandOperator.ID {
		result["brand_operator"] = operatorIdentityDTO(brandOperator)
	}
	if invitation != nil {
		result["invitation"] = invitation
	}
	c.JSON(200, result)
}
func (a *Application) publishedModelPools(c *gin.Context) {
	op, err := a.publicOperator(c)
	if err != nil {
		handleError(c, err)
		return
	}
	pools, err := a.Catalog.PublishedPools(c.Request.Context(), op.ID)
	if err != nil {
		handleError(c, err)
		return
	}
	c.JSON(200, gin.H{"items": pools})
}

func (a *Application) modelComparison(c *gin.Context) {
	op, e := a.publicOperator(c)
	if e != nil {
		handleError(c, e)
		return
	}
	name := strings.TrimSpace(c.Query("model"))
	if name == "" || len(name) > 512 || strings.ContainsRune(name, 0) {
		handleError(c, catalog.ErrInvalidInput)
		return
	}
	models, err := a.Catalog.ComparePublicModel(c.Request.Context(), op.ID, name, time.Now().UTC())
	if err == nil {
		err = a.catalogBusinessStatus(c.Request.Context(), op, models)
	}
	if err != nil {
		handleError(c, err)
		return
	}
	writeCustomerModels(c, models)
}

func (a *Application) models(c *gin.Context) {
	op, e := a.publicOperator(c)
	if e != nil {
		handleError(c, e)
		return
	}
	ctx := c.Request.Context()
	poolID, keyID := c.Query("pool_id"), c.Query("key_id")
	if poolID != "" && !validModelPoolID(poolID) || keyID != "" && poolID != "" {
		handleError(c, catalog.ErrInvalidInput)
		return
	}
	if poolID == "" {
		poolID = catalog.DefaultModelPoolID
	}
	var allowed []string
	if keyID != "" {
		identity := subject(c)
		if c.FullPath() != "/v1/me/models" || identity.Session.Kind != "customer" || !validModelPoolID(keyID) {
			handleError(c, catalog.ErrInvalidInput)
			return
		}
		key, err := a.Usage.GetKey(ctx, identity.Customer.Customer.ID, keyID)
		if err != nil {
			handleError(c, err)
			return
		}
		if key.Status != "active" || key.BrandID != op.BrandID {
			handleError(c, gorm.ErrRecordNotFound)
			return
		}
		poolID = key.ModelPoolID()
		allowed, err = a.allowedKeyModelIDs(ctx, key)
		if err != nil {
			handleError(c, err)
			return
		}
	}
	models, e := a.callableCatalogInPool(ctx, op, poolID, keyID == "" && c.Query("featured") == "1", allowed)
	if e != nil {
		handleError(c, e)
		return
	}
	writeCustomerModels(c, models)
}
func writeCustomerModels(c *gin.Context, models []catalog.PublicCatalogModel) {
	items := []any{}
	for _, m := range models {
		caps := []string{}
		protocols := map[string][]string{}
		seen := map[string]bool{}
		for _, cap := range m.Capabilities {
			operation := string(cap.Operation)
			if operation == "image_generation" {
				operation = "image"
			}
			if operation == "video_generation" {
				operation = "video"
			}
			if !seen[operation] {
				caps = append(caps, operation)
				seen[operation] = true
			}
			if len(cap.NativeProtocols) > 0 {
				protocols[operation] = cap.NativeProtocols
			}
		}
		prices := []any{}
		for _, p := range m.Prices {
			price := gin.H{"component": p.Component, "label": p.Label, "amount_atg": p.AmountATG, "per": p.Per, "unit": p.Unit}
			if len(p.ContextTiers) > 0 {
				price["context_tiers"] = p.ContextTiers
			}
			if len(p.WorkdayWindows) > 0 {
				price["workday_windows"] = p.WorkdayWindows
			}
			prices = append(prices, price)
		}
		status := "active"
		if m.Status != "available" {
			status = m.Status
		}
		item := gin.H{"pool_id": m.PoolID, "id": m.ID, "name": m.Name, "status": status, "capabilities": caps, "native_protocols": protocols, "prices": prices, "upcoming_changes": m.UpcomingChanges}
		if reason := modelUnavailableReason[status]; reason != "" {
			item["unavailable_reason"] = reason
		}
		items = append(items, item)
	}
	c.JSON(200, gin.H{"items": items})
}

var modelUnavailableReason = map[string]string{
	"business_closed":     "当前经营方尚未开放模型调用。",
	"route_unavailable":   "当前没有符合条件的可用模型路由。",
	"pricing_unavailable": "模型的零售或供货价格尚未齐全。",
}

func (a *Application) allowedKeyModelIDs(ctx context.Context, key usage.Key) ([]string, error) {
	names, err := key.AllowedModelNames()
	if err != nil {
		return nil, err
	}
	return a.Catalog.ResolvePoolModelIDs(ctx, key.ModelPoolID(), names)
}

func (a *Application) callableCatalogInPool(ctx context.Context, op organization.Operator, poolID string, featured bool, allowed []string) ([]catalog.PublicCatalogModel, error) {
	var models []catalog.PublicCatalogModel
	var err error
	at := time.Now().UTC()
	if featured {
		models, err = a.Catalog.PublicCatalogPreviewInPool(ctx, op.ID, poolID, at)
	} else {
		models, err = a.Catalog.PublicCatalogInPool(ctx, op.ID, poolID, at, allowed...)
	}
	if err != nil {
		return nil, err
	}
	return models, a.catalogBusinessStatus(ctx, op, models)
}
func (a *Application) catalogBusinessStatus(ctx context.Context, op organization.Operator, models []catalog.PublicCatalogModel) error {
	blocked := ""
	if err := a.Organization.RequireBusiness(ctx, nil, op.ID, organization.ModelUsage); businessUnavailable(err) {
		blocked = "business_closed"
	} else if err != nil {
		return err
	}
	if blocked != "" {
		for i := range models {
			if models[i].Status == "available" {
				models[i].Status = blocked
			}
		}
	}
	return nil
}

func (a *Application) keyDTO(ctx context.Context, k usage.Key) (gin.H, error) {
	return a.keyDTOIn(ctx, nil, k)
}
func (a *Application) keyDTOIn(ctx context.Context, tx *gorm.DB, k usage.Key) (gin.H, error) {
	budget, e := a.Usage.KeyBudget(ctx, tx, k, time.Time{})
	if e != nil {
		return nil, e
	}
	cat := a.Catalog
	if tx != nil {
		cat = cat.WithDB(tx)
	}
	pool, err := cat.ModelPool(ctx, k.ModelPoolID())
	if err != nil {
		return nil, err
	}
	return customerKeyDTO(k, budget, pool), nil
}

func keyDTO(k usage.Key, budget usage.Budget) gin.H {
	var models []string
	_ = json.Unmarshal(k.ModelIDs, &models)
	return gin.H{"id": k.ID, "name": k.Name, "prefix": k.Prefix, "status": k.Status, "model_ids": models, "budget": budget, "rate_limit_rpm": k.RateLimitRPM, "concurrency_limit": k.ConcurrencyLimit, "version": k.Version, "created_at": k.CreatedAt}
}

func customerKeyDTO(k usage.Key, budget usage.Budget, pool catalog.ModelPool) gin.H {
	view := keyDTO(k, budget)
	view["pool_id"], view["pool_name"] = k.ModelPoolID(), pool.Name
	if len(pool.Names) > 0 {
		view["pool_names"] = pool.Names
	}
	return view
}
func (a *Application) keySecret(c *gin.Context) {
	customer := subject(c).Customer.Customer.ID
	var k usage.Key
	err := a.DB.WithContext(c.Request.Context()).First(&k, "id=? AND customer_id=? AND kind='api' AND status<>'deleted'", c.Param("id"), customer).Error
	if err != nil {
		handleError(c, err)
		return
	}
	secret, err := a.Usage.OpenKeySecret(k)
	if err != nil {
		handleError(c, err)
		return
	}
	if secret == "" {
		fail(c, 404, "secret_not_stored", "这是更早创建的 Key，完整密钥未保存。重置后可以随时复制。", false)
		return
	}
	c.JSON(200, gin.H{"secret": secret})
}
func (a *Application) listKeys(c *gin.Context) {
	rows, e := a.Usage.ListKeys(c.Request.Context(), subject(c).Customer.Customer.ID)
	if e != nil {
		handleError(c, e)
		return
	}
	budgets, e := a.Usage.KeyBudgets(c.Request.Context(), nil, rows, time.Time{})
	if e != nil {
		handleError(c, e)
		return
	}
	items := make([]any, 0, len(rows))
	poolIDs := make([]string, 0, len(rows))
	seen := map[string]bool{}
	for _, row := range rows {
		id := row.ModelPoolID()
		if !seen[id] {
			poolIDs = append(poolIDs, id)
			seen[id] = true
		}
	}
	pools, err := a.Catalog.ModelPoolsByID(c.Request.Context(), poolIDs)
	if err != nil {
		handleError(c, err)
		return
	}
	byID := make(map[string]catalog.ModelPool, len(pools))
	for _, pool := range pools {
		byID[pool.ID] = pool
	}
	for _, k := range rows {
		items = append(items, customerKeyDTO(k, budgets[k.ID], byID[k.ModelPoolID()]))
	}
	c.JSON(200, gin.H{"items": items})
}

type keyInput struct {
	Name     string   `json:"name"`
	PoolID   string   `json:"pool_id"`
	ModelIDs []string `json:"model_ids"`
	Budget   struct {
		LimitATG *ledger.Decimal `json:"limit_atg"`
		Period   ledger.Period   `json:"period"`
		Timezone string          `json:"timezone"`
	} `json:"budget"`
	RateLimitRPM     *int64 `json:"rate_limit_rpm"`
	ConcurrencyLimit *int64 `json:"concurrency_limit"`
	Version          int64  `json:"version"`
}

func (in keyInput) domain() usage.KeyInput {
	return usage.KeyInput{Name: in.Name, PoolID: in.PoolID, ModelIDs: in.ModelIDs, BudgetLimit: in.Budget.LimitATG, Period: in.Budget.Period, Timezone: in.Budget.Timezone, RateLimitRPM: in.RateLimitRPM, ConcurrencyLimit: in.ConcurrencyLimit}
}
func (a *Application) createKey(c *gin.Context) {
	var in keyInput
	if !body(c, &in) {
		return
	}
	k, _ := key(c)
	out, e := a.Usage.CreateKey(c.Request.Context(), subject(c).Customer.Customer.ID, k, in.domain())
	if e != nil {
		handleError(c, e)
		return
	}
	dto, e := a.keyDTO(c.Request.Context(), out.Key)
	if e != nil {
		handleError(c, e)
		return
	}
	c.JSON(200, gin.H{"key": dto, "secret": out.Secret})
}
func (a *Application) updateKey(c *gin.Context) {
	var in keyInput
	if !body(c, &in) {
		return
	}
	customer := subject(c).Customer.Customer.ID
	ctx := c.Request.Context()
	raw, e := a.command(c, "key-config:"+customer+":"+c.Param("id"), in, func(tx *gorm.DB) (any, error) {
		svc := *a.Usage
		svc.DB = tx
		out, e := svc.UpdateKey(ctx, customer, c.Param("id"), in.Version, in.domain())
		if e != nil {
			return nil, e
		}
		return a.keyDTOIn(ctx, tx, out)
	})
	jsonResponse(c, raw, e)
}
func (a *Application) resetKey(c *gin.Context) {
	var in struct{ Version int64 }
	if !body(c, &in) {
		return
	}
	k, _ := key(c)
	out, e := a.Usage.ResetKey(c.Request.Context(), subject(c).Customer.Customer.ID, c.Param("id"), k, in.Version)
	if e != nil {
		handleError(c, e)
		return
	}
	dto, e := a.keyDTO(c.Request.Context(), out.Key)
	if e != nil {
		handleError(c, e)
		return
	}
	c.JSON(200, gin.H{"key": dto, "secret": out.Secret})
}
func (a *Application) setKeyState(state string) gin.HandlerFunc {
	return func(c *gin.Context) {
		var in struct{ Version int64 }
		if !body(c, &in) {
			return
		}
		customer := subject(c).Customer.Customer.ID
		raw, e := a.command(c, "key-state:"+customer+":"+c.Param("id")+":"+state, in, func(tx *gorm.DB) (any, error) {
			svc := *a.Usage
			svc.DB = tx
			out, e := svc.SetKeyState(c.Request.Context(), customer, c.Param("id"), state, in.Version)
			return gin.H{"id": out.ID, "status": out.Status, "version": out.Version}, e
		})
		jsonResponse(c, raw, e)
	}
}
func inviteCode(c *gin.Context) string {
	if v := c.Query("invite_code"); v != "" {
		return v
	}
	return c.Query("invite")
}
