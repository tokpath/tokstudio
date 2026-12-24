package portal

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

const modelPoolPageSize = 50

func validModelPoolID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}

func (a *Application) modelPools(c *gin.Context) {
	ctx := c.Request.Context()
	operator, actor := c.Param("operatorId"), subject(c).Staff.ID
	catalogPermission := operator == a.Installation.OperatorID && a.Organization.RequirePermission(ctx, nil, actor, operator, "catalog.manage") == nil
	if !catalogPermission && a.Organization.RequirePermission(ctx, nil, actor, operator, "sales.manage") != nil {
		handleError(c, organization.ErrForbidden)
		return
	}
	poolID := c.Param("poolId")
	if poolID == "" {
		poolID = c.Query("pool_id")
	}
	buyer, cursor, search := c.Query("buyer_id"), c.Query("cursor"), strings.TrimSpace(c.Query("q"))
	if poolID != "" && !validModelPoolID(poolID) || cursor != "" && !validModelPoolID(cursor) || len(search) > 200 || strings.ContainsRune(search, 0) {
		handleError(c, catalog.ErrInvalidInput)
		return
	}
	if buyer != "" {
		if !validModelPoolID(buyer) || a.Organization.RequirePermission(ctx, nil, actor, operator, "sales.manage") != nil {
			handleError(c, organization.ErrForbidden)
			return
		}
		child, err := a.Organization.GetOperator(ctx, nil, buyer)
		if err != nil || child.ParentOperatorID == nil || *child.ParentOperatorID != operator {
			handleError(c, organization.ErrForbidden)
			return
		}
	}
	items := []gin.H{}
	next := ""
	err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		cat := a.Catalog.WithDB(tx)
		cat.Operators = cooperation.CatalogDirectory{Organization: a.Organization, Tx: tx}
		if _, err := cat.LockRevision(ctx); err != nil {
			return err
		}
		rows, err := cat.ModelPoolSummaries(ctx, operator, buyer, poolID, search, cursor, modelPoolPageSize+1)
		if err != nil {
			return err
		}
		if len(rows) > modelPoolPageSize {
			rows = rows[:modelPoolPageSize]
			next = rows[len(rows)-1].ID
		}
		ids := make([]string, 0, len(rows))
		byID := make(map[string]gin.H, len(rows))
		for _, row := range rows {
			item := values(row)
			ids = append(ids, row.ID)
			byID[row.ID] = item
			items = append(items, item)
		}
		plans, err := cat.ModelPoolFlagPlans(ctx, operator, "", ids)
		if err != nil {
			return err
		}
		for _, plan := range plans {
			item := byID[plan.PoolID]
			item["listing_pending_enabled"], item["listing_effective_at"] = plan.Enabled, plan.EffectiveAt
		}
		if buyer != "" {
			plans, err = cat.ModelPoolFlagPlans(ctx, operator, buyer, ids)
			if err != nil {
				return err
			}
			for _, plan := range plans {
				item := byID[plan.PoolID]
				item["authorization_pending_enabled"], item["authorization_effective_at"] = plan.Enabled, plan.EffectiveAt
			}
		}
		return nil
	})
	if err != nil {
		handleError(c, err)
		return
	}
	if c.Param("poolId") != "" {
		if len(items) == 0 {
			handleError(c, gorm.ErrRecordNotFound)
			return
		}
		c.JSON(http.StatusOK, items[0])
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "next_cursor": next})
}

func (a *Application) saveModelPool(c *gin.Context) {
	op, _, ok := a.staffScope(c, "catalog")
	if !ok {
		return
	}
	var input struct {
		ID              string  `json:"id"`
		Name            string  `json:"name"`
		GroupName       *string `json:"group_name"`
		RenameGroup     bool    `json:"rename_group"`
		Forwarding      *string `json:"forwarding"`
		Description     *string `json:"description"`
		ExpectedVersion uint64  `json:"expected_version"`
	}
	if !body(c, &input) {
		return
	}
	if input.ID != "" && !validModelPoolID(input.ID) {
		handleError(c, catalog.ErrInvalidInput)
		return
	}
	ctx := c.Request.Context()
	raw, err := a.command(c, "save-model-pool:"+op.ID, input, func(tx *gorm.DB) (any, error) {
		cat := a.Catalog.WithDB(tx)
		pool := catalog.ModelPool{ID: input.ID, Name: input.Name}
		if input.ID != "" {
			current, err := cat.ModelPool(ctx, input.ID)
			if err != nil {
				return nil, err
			}
			pool.Description, pool.GroupName, pool.Forwarding = current.Description, current.GroupName, current.Forwarding
		}
		if input.Description != nil {
			pool.Description = *input.Description
		}
		if input.GroupName != nil {
			pool.GroupName = *input.GroupName
		}
		if input.Forwarding != nil {
			pool.Forwarding = *input.Forwarding
		}
		pool, err := cat.UpdatePool(ctx, op.ID, pool, input.ExpectedVersion, input.RenameGroup)
		if err != nil {
			return nil, err
		}
		rows, err := cat.ModelPoolSummaries(ctx, op.ID, "", pool.ID, "", "", 1)
		if err != nil || len(rows) == 0 {
			return nil, err
		}
		return rows[0], nil
	})
	jsonResponse(c, raw, err)
}

func (a *Application) editPoolContent(c *gin.Context) {
	op, _, ok := a.staffScope(c, "catalog")
	if !ok {
		return
	}
	var input struct {
		catalog.TranslationUpdate
		Kind string `json:"kind"`
	}
	if !body(c, &input) {
		return
	}
	if input.PoolNames != nil || input.Kind != "group" && input.Kind != "pool" && input.Kind != "pool_name" {
		handleError(c, catalog.ErrInvalidInput)
		return
	}
	raw, err := a.command(c, "pool-content:"+op.ID, input, func(tx *gorm.DB) (any, error) {
		update := input.TranslationUpdate
		if input.Kind == "pool_name" {
			update.PoolNames, update.Values = update.Values, nil
		}
		result, err := a.Catalog.WithDB(tx).UpdateContent(c.Request.Context(), op.ID, input.Kind == "group", update)
		if result.Names != nil {
			result.TranslationChanges = *result.Names
			result.Names = nil
		}
		return result, err
	})
	jsonResponse(c, raw, err)
}

func (a *Application) deleteModelPool(c *gin.Context) {
	op, _, ok := a.staffScope(c, "catalog")
	if !ok {
		return
	}
	var input struct {
		ExpectedVersion uint64 `json:"expected_version"`
	}
	if !body(c, &input) {
		return
	}
	poolID := c.Param("poolId")
	if !validModelPoolID(poolID) || input.ExpectedVersion == 0 {
		handleError(c, catalog.ErrInvalidInput)
		return
	}
	ctx := c.Request.Context()
	raw, err := a.command(c, "delete-model-pool:"+op.ID+":"+poolID, input, func(tx *gorm.DB) (any, error) {
		return commandResult(poolID, "deleted"), a.Catalog.WithDB(tx).DeleteModelPool(ctx, op.ID, poolID, input.ExpectedVersion)
	})
	jsonResponse(c, raw, err)
}

func (a *Application) copyModelPool(c *gin.Context) {
	op, _, ok := a.staffScope(c, "catalog")
	if !ok {
		return
	}
	var input struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if !body(c, &input) {
		return
	}
	poolID := c.Param("poolId")
	if !validModelPoolID(poolID) {
		handleError(c, catalog.ErrInvalidInput)
		return
	}
	ctx := c.Request.Context()
	raw, err := a.command(c, "copy-model-pool:"+op.ID+":"+poolID, input, func(tx *gorm.DB) (any, error) {
		return a.Catalog.WithDB(tx).CopyModelPool(ctx, op.ID, poolID, input.Name, input.Description)
	})
	jsonResponse(c, raw, err)
}

func (a *Application) modelPoolModels(c *gin.Context) {
	op, actor, ok := a.staffScope(c, "catalog")
	if !ok {
		return
	}
	c.Params = append(c.Params, gin.Param{Key: "resource", Value: "catalog"})
	a.catalogResource(c, op, actor, "catalog", page("公开模型"), "/api/v1/operators/"+op.ID+"/catalog")
}

func (a *Application) publicModelArchive(c *gin.Context, op organization.Operator, archive bool) {
	var input struct {
		ExpectedVersion *uint64 `json:"expected_version"`
	}
	if !body(c, &input) {
		return
	}
	if input.ExpectedVersion == nil {
		handleError(c, catalog.ErrInvalidInput)
		return
	}
	ctx, id := c.Request.Context(), c.Param("id")
	raw, err := a.command(c, "catalog-"+c.Param("action")+":"+op.ID+":"+id, input, func(tx *gorm.DB) (any, error) {
		cat := a.Catalog.WithDB(tx)
		if archive {
			_, err := cat.ArchivePublicModel(ctx, op.ID, id, *input.ExpectedVersion)
			return commandResult(id, "archived"), err
		}
		if _, err := cat.RestorePublicModel(ctx, op.ID, id, *input.ExpectedVersion); err != nil {
			return nil, err
		}
		return commandResult(id, "restored"), a.refreshOfficialPoolPrices(ctx, tx, true, []string{id})
	})
	jsonResponse(c, raw, err)
}

func (a *Application) catalogResourceModels(c *gin.Context, page gin.H, operator string) ([]catalog.PublicModel, error) {
	ctx := c.Request.Context()
	poolID := c.Param("poolId")
	if poolID == "" {
		poolID = c.Query("pool_id")
	}
	archivedParam := c.Query("archived")
	if archivedParam != "" && archivedParam != "true" && archivedParam != "false" || archivedParam == "true" && c.Param("resource") != "catalog" {
		return nil, catalog.ErrInvalidInput
	}
	archived := archivedParam == "true"
	if poolID == "" {
		if archived {
			return a.Catalog.AdminArchivedModels(ctx, operator)
		}
		return a.Catalog.AdminModels(ctx, operator)
	}
	search, cursor := strings.TrimSpace(c.Query("q")), c.Query("cursor")
	if !validModelPoolID(poolID) || len(search) > 200 || strings.ContainsRune(search, 0) || len(cursor) > 1024 || strings.ContainsRune(cursor, 0) {
		return nil, catalog.ErrInvalidInput
	}
	rows, err := a.Catalog.AdminModelsInPoolPage(ctx, operator, poolID, search, cursor, modelPoolPageSize+1, archived)
	if err != nil {
		return nil, err
	}
	if len(rows) > modelPoolPageSize {
		rows = rows[:modelPoolPageSize]
		page["next_cursor"] = rows[len(rows)-1].CallName
	}
	return rows, nil
}

func (a *Application) setPoolListing(c *gin.Context)       { a.setModelPoolFlag(c, false) }
func (a *Application) setPoolAuthorization(c *gin.Context) { a.setModelPoolFlag(c, true) }

func (a *Application) setModelPoolFlag(c *gin.Context, authorization bool) {
	op, _, ok := a.staffScope(c, "pricing")
	if !ok {
		return
	}
	var input struct {
		BuyerID         string    `json:"buyer_id"`
		Enabled         *bool     `json:"enabled"`
		ExpectedVersion *uint64   `json:"expected_version"`
		EffectiveAt     time.Time `json:"effective_at"`
		Evidence        string    `json:"evidence"`
	}
	if !body(c, &input) {
		return
	}
	poolID := c.Param("poolId")
	if !validModelPoolID(poolID) || input.Enabled == nil || input.ExpectedVersion == nil ||
		authorization && !validModelPoolID(input.BuyerID) || !authorization && input.BuyerID != "" {
		handleError(c, catalog.ErrInvalidInput)
		return
	}
	kind := "listing"
	if authorization {
		kind = "authorization"
	}
	ctx := c.Request.Context()
	raw, err := a.command(c, "model-pool-"+kind+":"+op.ID+":"+poolID, input, func(tx *gorm.DB) (any, error) {
		cat := a.Catalog.WithDB(tx)
		cat.Operators = cooperation.CatalogDirectory{Organization: a.Organization, Tx: tx}
		if _, err := cat.LockRevisionForWrite(ctx); err != nil {
			return nil, err
		}
		if !input.EffectiveAt.IsZero() {
			controller := *a.CatalogChanges
			controller.Catalog = cat
			var change catalog.CatalogChange
			var err error
			if authorization {
				change, err = controller.SchedulePoolAuthorization(ctx, op.ID, input.BuyerID, poolID, *input.Enabled, *input.ExpectedVersion, input.EffectiveAt, input.Evidence)
			} else {
				change, err = controller.SchedulePoolListing(ctx, op.ID, poolID, *input.Enabled, *input.ExpectedVersion, input.EffectiveAt, input.Evidence)
			}
			return commandResult(change.ID, change.State), err
		}
		if !*input.Enabled || *input.ExpectedVersion != 0 {
			return nil, catalog.ErrEffectiveTimeRequired
		}
		plans, err := cat.ModelPoolFlagPlans(ctx, op.ID, input.BuyerID, []string{poolID})
		if err != nil {
			return nil, err
		}
		if len(plans) > 0 {
			return nil, catalog.ErrEffectiveTimeRequired
		}
		if authorization {
			return commandResult(poolID, "configured"), cat.SetPoolAuthorization(ctx, op.ID, input.BuyerID, poolID, true, 0)
		}
		if err = cat.SetPoolListing(ctx, op.ID, poolID, true, 0); err != nil {
			return nil, err
		}
		return commandResult(poolID, "configured"), nil
	})
	jsonResponse(c, raw, err)
}
