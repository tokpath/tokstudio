package catalog

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

type GroupText struct {
	GroupVersion uint64            `json:"group_version"`
	GroupNames   map[string]string `gorm:"serializer:json" json:"group_names,omitempty"`
	GroupAliases []string          `gorm:"serializer:json" json:"group_aliases,omitempty"`
	ReviewNames  []string          `gorm:"serializer:json" json:"review_names,omitempty"`
}

type ModelGroup struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Names       map[string]string `gorm:"serializer:json;->" json:"names"`
	Aliases     []string          `gorm:"serializer:json;->" json:"aliases"`
	ReviewNames []string          `gorm:"serializer:json;->" json:"review_names"`
	Version     uint64            `json:"version"`
}

func (ModelGroup) TableName() string { return "tokenhub_model_groups" }

func (s CommerceCatalog) ModelGroup(ctx context.Context, id string) (ModelGroup, error) {
	var v ModelGroup
	err := s.DB.WithContext(ctx).Take(&v, "id=?", id).Error
	return v, err
}

func (s CommerceCatalog) SaveGroup(ctx context.Context, actor, id, name string, expected uint64) (ModelGroup, error) {
	if !s.platform(actor) {
		return ModelGroup{}, ErrCatalogForbidden
	}
	name = strings.TrimSpace(name)
	if text := (ModelPool{Name: "_", GroupName: name}); name == "" || text.normalize() != nil {
		return ModelGroup{}, ErrInvalidInput
	}
	var out ModelGroup
	e := s.mutateIfChanged(ctx, func(cat CommerceCatalog) (bool, error) {
		if id == "" {
			if expected != 0 {
				return false, ErrCatalogVersion
			}
			id = uuid.NewString()
			q := cat.DB.Exec("INSERT INTO tokenhub_model_groups(id,name) VALUES(?,?) ON CONFLICT(name) DO NOTHING", id, name)
			if q.Error != nil {
				return false, q.Error
			}
			if q.RowsAffected != 1 {
				return false, ErrCatalogVersion
			}
		} else {
			current, e := cat.ModelGroup(ctx, id)
			if e != nil {
				return false, e
			}
			if current.Version != expected {
				return false, ErrCatalogVersion
			}
			if current.Name == name {
				out = current
				return false, nil
			}
			if e = cat.renameGroup(ctx, id, name, ""); e != nil {
				return false, e
			}
		}
		var e error
		out, e = cat.ModelGroup(ctx, id)
		return true, e
	})
	return out, e
}

// Old clients still send group_name. Updating every member in the same catalog
// transaction keeps those clients consistent without reassigning the group.
func (s CommerceCatalog) renameGroup(ctx context.Context, id, name, exceptPool string) error {
	tx := s.DB.WithContext(ctx)
	q := tx.Exec(`UPDATE tokenhub_model_groups SET name=?,version=version+1,
   review_names=to_jsonb(ARRAY(SELECT jsonb_object_keys(names) ORDER BY 1)),
   aliases=CASE WHEN aliases @> jsonb_build_array(name) THEN aliases ELSE aliases || jsonb_build_array(name) END
   WHERE id=? AND NOT EXISTS(SELECT 1 FROM tokenhub_model_groups g WHERE g.name=?)`, name, id, name)
	if q.Error != nil {
		return q.Error
	}
	if q.RowsAffected != 1 {
		return ErrCatalogVersion
	}
	return tx.Model(&ModelPool{}).Where("group_id=? AND id<>?", id, exceptPool).Updates(map[string]any{"group_name": name, "version": gorm.Expr("version+1")}).Error
}

type TranslationUpdate struct {
	ID              string            `json:"id"`
	ExpectedVersion uint64            `json:"expected_version"`
	Values          map[string]string `json:"values"`
	PoolNames       map[string]string `json:"pool_names,omitempty"`
	Replace         bool              `json:"replace"`
}
type TranslationChanges struct {
	Updated []string `json:"updated_locales"`
	Skipped []string `json:"skipped_locales"`
	Review  []string `json:"review_locales"`
}
type TranslationResult struct {
	ID      string `json:"id"`
	Version uint64 `json:"version"`
	TranslationChanges
	Names *TranslationChanges `json:"name_changes,omitempty"`
}

var contentLocales = []string{"zh", "en", "ja", "ru", "hi", "ms", "th"}

// Both pool fields share a revision. Only acknowledge review flags for the
// submitted field and locales, including explicit re-approval of identical text.
func mergeTranslations(changes map[string]any, column, reviewColumn string, current, patch map[string]string, review []string, replace bool, limit int) (TranslationChanges, error) {
	result := TranslationChanges{Updated: []string{}, Skipped: []string{}, Review: append([]string{}, review...)}
	for locale, value := range patch {
		if !slices.Contains(contentLocales, locale) || strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > limit ||
			strings.IndexFunc(value, func(r rune) bool {
				return unicode.IsControl(r) && (column != "descriptions" || r != '\n' && r != '\r' && r != '\t')
			}) >= 0 {
			return result, ErrInvalidInput
		}
	}
	if current == nil {
		current = map[string]string{}
	}
	for _, k := range contentLocales {
		v, ok := patch[k]
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if current[k] != "" && (!replace || current[k] == v && !slices.Contains(result.Review, k)) {
			result.Skipped = append(result.Skipped, k)
			continue
		}
		current[k] = v
		result.Review = slices.DeleteFunc(result.Review, func(lang string) bool { return lang == k })
		result.Updated = append(result.Updated, k)
	}
	if len(result.Updated) > 0 {
		values, _ := json.Marshal(current)
		flags, _ := json.Marshal(result.Review)
		changes[column], changes[reviewColumn] = string(values), string(flags)
	}
	return result, nil
}

func (s CommerceCatalog) UpdateContent(ctx context.Context, actor string, group bool, in TranslationUpdate) (TranslationResult, error) {
	out := TranslationResult{ID: in.ID}
	if !s.platform(actor) {
		return out, ErrCatalogForbidden
	}
	if len(in.Values)+len(in.PoolNames) == 0 || group && len(in.PoolNames) > 0 || in.ID == "" || in.ExpectedVersion == 0 {
		return out, ErrInvalidInput
	}
	err := s.mutateIfChanged(ctx, func(cat CommerceCatalog) (bool, error) {
		changes := map[string]any{}
		table := "tokenhub_model_pools"
		var err error
		if group {
			table = "tokenhub_model_groups"
			v, e := cat.ModelGroup(ctx, in.ID)
			if e != nil {
				return false, e
			}
			out.Version = v.Version
			out.TranslationChanges, err = mergeTranslations(changes, "names", "review_names", v.Names, in.Values, v.ReviewNames, in.Replace, 80)
		} else {
			v, e := cat.ModelPool(ctx, in.ID)
			if e != nil {
				return false, e
			}
			out.Version = v.Version
			out.TranslationChanges, err = mergeTranslations(changes, "descriptions", "review_descriptions", v.Descriptions, in.Values, v.ReviewDescriptions, in.Replace, 1000)
			if err == nil && len(in.PoolNames) > 0 {
				names, e := mergeTranslations(changes, "names", "review_pool_names", v.Names, in.PoolNames, v.ReviewPoolNames, in.Replace, 200)
				if e != nil {
					return false, e
				}
				out.Names = &names
			}
		}
		if err != nil {
			return false, err
		}
		if out.Version != in.ExpectedVersion {
			return false, ErrCatalogVersion
		}
		if len(changes) == 0 {
			return false, nil
		}
		changes["version"] = out.Version + 1
		q := cat.DB.Table(table).Where("id=? AND version=?", in.ID, in.ExpectedVersion).Updates(changes)
		if q.Error != nil {
			return false, q.Error
		}
		if q.RowsAffected != 1 {
			return false, ErrCatalogVersion
		}
		out.Version++
		return true, nil
	})
	return out, err
}
