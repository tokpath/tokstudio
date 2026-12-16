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
	Replace         bool              `json:"replace"`
}
type TranslationResult struct {
	ID      string   `json:"id"`
	Version uint64   `json:"version"`
	Updated []string `json:"updated_locales"`
	Skipped []string `json:"skipped_locales"`
	Review  []string `json:"review_locales"`
}

var contentLocales = []string{"zh", "en", "ja", "ru", "hi", "ms", "th"}

func validLabel(language, value string, group bool) bool {
	if !slices.Contains(contentLocales, language) || strings.TrimSpace(value) == "" {
		return false
	}
	if group {
		return utf8.RuneCountInString(value) <= 80 && strings.IndexFunc(value, unicode.IsControl) < 0
	}
	return utf8.RuneCountInString(value) <= 1000 && strings.IndexFunc(value, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' }) < 0
}

// The source revision is shared with the staff editor. Replacing an unchanged
// translation explicitly acknowledges a source change for just that language.
func (s CommerceCatalog) UpdateContent(ctx context.Context, actor string, group bool, in TranslationUpdate) (TranslationResult, error) {
	out := TranslationResult{ID: in.ID, Updated: []string{}, Skipped: []string{}, Review: []string{}}
	if !s.platform(actor) {
		return out, ErrCatalogForbidden
	}
	if len(in.Values) == 0 || in.ID == "" || in.ExpectedVersion == 0 {
		return out, ErrInvalidInput
	}
	for k, v := range in.Values {
		if !validLabel(k, v, group) {
			return out, ErrInvalidInput
		}
	}
	err := s.mutateIfChanged(ctx, func(cat CommerceCatalog) (bool, error) {
		table, column, review := "tokenhub_model_pools", "descriptions", "review_descriptions"
		var values map[string]string
		if group {
			v, e := cat.ModelGroup(ctx, in.ID)
			if e != nil {
				return false, e
			}
			values, out.Version, out.Review = v.Names, v.Version, v.ReviewNames
			table, column, review = "tokenhub_model_groups", "names", "review_names"
		} else {
			v, e := cat.ModelPool(ctx, in.ID)
			if e != nil {
				return false, e
			}
			values, out.Version, out.Review = v.Descriptions, v.Version, v.ReviewDescriptions
		}
		if out.Version != in.ExpectedVersion {
			return false, ErrCatalogVersion
		}
		if values == nil {
			values = map[string]string{}
		}
		for _, k := range contentLocales {
			v, ok := in.Values[k]
			if !ok {
				continue
			}
			v = strings.TrimSpace(v)
			if values[k] != "" && (!in.Replace || values[k] == v && !slices.Contains(out.Review, k)) {
				out.Skipped = append(out.Skipped, k)
				continue
			}
			values[k] = v
			out.Review = slices.DeleteFunc(out.Review, func(l string) bool { return l == k })
			out.Updated = append(out.Updated, k)
		}
		if len(out.Updated) == 0 {
			return false, nil
		}
		out.Version++
		raw, _ := json.Marshal(values)
		flags, _ := json.Marshal(out.Review)
		q := cat.DB.Table(table).Where("id=? AND version=?", in.ID, in.ExpectedVersion).Updates(map[string]any{column: string(raw), review: string(flags), "version": out.Version})
		if q.Error != nil {
			return false, q.Error
		}
		if q.RowsAffected != 1 {
			return false, ErrCatalogVersion
		}
		return true, nil
	})
	return out, err
}
