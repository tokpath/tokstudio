package portal

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

type supplierModelPosition struct {
	Value string `json:"value"`
	ID    string `json:"id"`
}

type supplierModelPageCursor struct {
	Filter string                `json:"filter"`
	After  supplierModelPosition `json:"after"`
}

// Provider credentials have their own list. Only the supplier-model table is
// ordered and paged here, after the authorized resource filters are applied.
func (a *Application) pageSupplierModels(c *gin.Context, page gin.H) error {
	key, direction := c.DefaultQuery("sort", "name"), c.DefaultQuery("direction", "asc")
	switch key {
	case "name", "supplier_name", "provider", "model":
	default:
		return organization.ErrInvalidInput
	}
	if direction != "asc" && direction != "desc" {
		return organization.ErrInvalidInput
	}
	filter := a.temporaryFingerprint("supplier-model-page", []string{c.Param("operatorId"), key, direction,
		strings.ToLower(strings.TrimSpace(c.Query("q"))), strings.TrimSpace(c.Query("status"))})
	var cursor supplierModelPageCursor
	if raw := c.Query("cursor"); raw != "" {
		if len(raw) > 4096 {
			return organization.ErrInvalidInput
		}
		data, err := base64.RawURLEncoding.DecodeString(raw)
		if err != nil || json.Unmarshal(data, &cursor) != nil || cursor.Filter != filter || cursor.After.ID == "" {
			return organization.ErrInvalidInput
		}
	}
	compare := func(a, b supplierModelPosition) int {
		if order := strings.Compare(a.Value, b.Value); order != 0 {
			if direction == "desc" {
				return -order
			}
			return order
		}
		return strings.Compare(a.ID, b.ID)
	}
	rows, _ := page["items"].([]any)
	items := make([]any, 0, len(rows))
	type modelRow struct {
		position supplierModelPosition
		item     gin.H
	}
	models := make([]modelRow, 0, len(rows))
	for _, item := range rows {
		row, _ := item.(gin.H)
		values, _ := row["values"].(gin.H)
		if values["record_kind"] != "supplier_model" {
			items = append(items, item)
			continue
		}
		value, _ := values[key].(string)
		if key == "name" {
			if presentation, ok := row["presentation"].(humanPresentation); ok && presentation.Title != "" {
				value = presentation.Title
			}
		}
		id, _ := row["id"].(string)
		position := supplierModelPosition{Value: strings.ToLower(strings.TrimSpace(value)), ID: id}
		if cursor.After.ID == "" || compare(position, cursor.After) > 0 {
			models = append(models, modelRow{position: position, item: row})
		}
	}
	slices.SortFunc(models, func(a, b modelRow) int { return compare(a.position, b.position) })
	if len(models) > workspacePageSize {
		models = models[:workspacePageSize]
		data, err := json.Marshal(supplierModelPageCursor{Filter: filter, After: models[len(models)-1].position})
		if err != nil {
			return err
		}
		page["next_cursor"] = base64.RawURLEncoding.EncodeToString(data)
	}
	for _, model := range models {
		items = append(items, model.item)
	}
	page["items"] = items
	return nil
}
