package cooperation

import (
	"context"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

type CatalogDirectory struct {
	Organization *organization.Service
	Tx           *gorm.DB
}

func (d CatalogDirectory) CatalogOperator(ctx context.Context, id string) (catalog.CatalogOperator, error) {
	o, e := d.Organization.GetOperator(ctx, d.Tx, id)
	if e != nil {
		return catalog.CatalogOperator{}, e
	}
	parent := ""
	if o.ParentOperatorID != nil {
		parent = *o.ParentOperatorID
	}
	return catalog.CatalogOperator{ID: o.ID, BrandID: o.BrandID, ParentID: parent, Kind: string(o.Kind)}, nil
}
