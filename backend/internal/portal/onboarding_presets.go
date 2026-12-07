package portal

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

type onboardingPresetTarget struct {
	OperatorID string `json:"operator_id"`
	Name       string `json:"name,omitempty"`
	Multiplier string `json:"multiplier"`
}
type onboardingPreset struct {
	Name    string                   `json:"name"`
	Retail  string                   `json:"retail_multiplier"`
	List    bool                     `json:"list"`
	Targets []onboardingPresetTarget `json:"targets"`
	Version int64                    `json:"version"`
}

func (a *Application) onboardingPresets(c *gin.Context) {
	op, _, ok := a.staffScope(c, "catalog")
	if !ok {
		return
	}
	if op.Kind != organization.Platform {
		handleError(c, organization.ErrForbidden)
		return
	}
	if c.Request.Method == "GET" {
		var rows []struct {
			Definition json.RawMessage
			Version    int64
		}
		if err := a.DB.WithContext(c.Request.Context()).Table("portal_onboarding_presets").Where("operator_id=?", op.ID).Order("name").Find(&rows).Error; err != nil {
			handleError(c, err)
			return
		}
		items := make([]onboardingPreset, 0, len(rows))
		for _, row := range rows {
			var preset onboardingPreset
			if err := json.Unmarshal(row.Definition, &preset); err != nil {
				handleError(c, err)
				return
			}
			preset.Version = row.Version
			items = append(items, preset)
		}
		c.JSON(200, gin.H{"items": items})
		return
	}
	var preset onboardingPreset
	if !body(c, &preset) {
		return
	}
	preset.Name = strings.TrimSpace(preset.Name)
	if preset.Name == "" || utf8.RuneCountInString(preset.Name) > 80 || len(preset.Targets) > 50 || preset.Version < 0 {
		handleError(c, catalog.ErrInvalidInput)
		return
	}
	validMultiplier := func(s string) bool {
		if len(s) > 48 {
			return false
		}
		rate, err := catalog.PriceDecimal(s)
		return err == nil && rate.Sign() > 0
	}
	if !validMultiplier(preset.Retail) {
		handleError(c, catalog.ErrInvalidInput)
		return
	}
	buyers := make([]string, 0, len(preset.Targets))
	seen := map[string]bool{}
	for _, b := range preset.Targets {
		if _, e := uuid.Parse(b.OperatorID); e != nil || seen[b.OperatorID] || !validMultiplier(b.Multiplier) {
			handleError(c, catalog.ErrInvalidInput)
			return
		}
		seen[b.OperatorID] = true
		buyers = append(buyers, b.OperatorID)
	}
	raw, e := a.command(c, "onboarding-preset:"+op.ID, preset, func(tx *gorm.DB) (any, error) {
		if len(buyers) > 0 {
			var children []struct{ ID, Name string }
			if err := tx.Table("organization_operators").Select("id,name").Where("parent_operator_id=? AND id IN ?", op.ID, buyers).Find(&children).Error; err != nil {
				return nil, err
			}
			if len(children) != len(buyers) {
				return nil, organization.ErrForbidden
			}
			names := make(map[string]string, len(children))
			for _, child := range children {
				names[child.ID] = child.Name
			}
			for i, target := range preset.Targets {
				preset.Targets[i].Name = names[target.OperatorID]
			}
		}
		data, e := json.Marshal(preset)
		if e != nil {
			return nil, e
		}
		var version int64
		var out *gorm.DB
		if preset.Version == 0 {
			out = tx.Raw("INSERT INTO portal_onboarding_presets(operator_id,name,definition) VALUES(?,?,?::jsonb) ON CONFLICT DO NOTHING RETURNING version", op.ID, preset.Name, string(data)).Scan(&version)
		} else {
			out = tx.Raw("UPDATE portal_onboarding_presets SET definition=?::jsonb,version=version+1 WHERE operator_id=? AND name=? AND version=? RETURNING version", string(data), op.ID, preset.Name, preset.Version).Scan(&version)
		}
		if out.Error != nil {
			return nil, out.Error
		}
		if out.RowsAffected != 1 {
			return nil, catalog.ErrCatalogVersion
		}
		preset.Version = version
		return preset, nil
	})
	jsonResponse(c, raw, e)
}
