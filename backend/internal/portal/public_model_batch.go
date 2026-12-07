package portal

import (
	"strings"
	"unicode"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"gorm.io/gorm"
)

func (a *Application) createPublicModelBatch(c *gin.Context) {
	op, _, ok := a.staffScope(c, "catalog")
	if !ok {
		return
	}
	var in struct {
		ModelIDs []string `json:"model_ids"`
	}
	if !body(c, &in) {
		return
	}
	if len(in.ModelIDs) == 0 || len(in.ModelIDs) > 200 {
		handleError(c, catalog.ErrInvalidInput)
		return
	}
	ids := make([]string, 0, len(in.ModelIDs))
	seen := make(map[string]bool)
	for _, raw := range in.ModelIDs {
		id := strings.TrimSpace(raw)
		if !validPublicModelID(id) {
			handleError(c, catalog.ErrInvalidInput)
			return
		}
		if !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}

	ctx := c.Request.Context()
	raw, err := a.command(c, "public-model-batch:"+op.ID, ids, func(tx *gorm.DB) (any, error) {
		cat := a.Catalog.WithDB(tx)
		created, err := cat.CreatePublicModelDrafts(ctx, op.ID, ids)
		if err != nil {
			return nil, err
		}
		items := make([]gin.H, 0, len(ids))
		for _, id := range ids {
			status := "existing"
			if created[id] {
				status = "created"
			}
			items = append(items, gin.H{"id": id, "status": status})
		}
		return gin.H{"items": items}, nil
	})
	jsonResponse(c, raw, err)
}

func validPublicModelID(value string) bool {
	return value != "" && value != "*" && len(value) <= 255 && strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) < 0
}
