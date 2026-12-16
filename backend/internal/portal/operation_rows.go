package portal

import (
	"mime"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

// Use only with DB column names supplied by the caller, never wire keys.
func (o *operationCall) filter(q *gorm.DB, fields ...string) *gorm.DB {
	for _, f := range fields {
		if v, ok := o.p[f]; ok {
			q = q.Where(f+"=?", v)
		}
	}
	return q
}

func (o *operationCall) before(q *gorm.DB, at, id string) *gorm.DB {
	if o.position.ID != "" {
		q = q.Where("("+at+","+id+") < (?,?)", o.position.At, o.position.ID)
	}
	return q.Where(at+"<=?", o.asOf).Order(at + " DESC," + id + " DESC").Limit(o.limit + 1)
}

// Common case: descending (created_at, id). Convert an explicit projection
// only after filtering, so private fields never reach receipts or tools.
func opRows[T any](o *operationCall, q *gorm.DB, view func(T) gin.H) (gin.H, error) {
	var rows []T
	if err := o.before(q, "created_at", "id").Find(&rows).Error; err != nil {
		return nil, err
	}
	return pageViews(o, rows, view)
}

func pageViews[T any](o *operationCall, rows []T, view func(T) gin.H) (gin.H, error) {
	items := make([]gin.H, 0, len(rows))
	for _, row := range rows {
		if view != nil {
			items = append(items, view(row))
		} else {
			items = append(items, opObject(row))
		}
	}
	var id string
	var at time.Time
	if len(items) > o.limit {
		items = items[:o.limit]
		last := items[len(items)-1]
		id, _ = last["id"].(string)
		switch ts := last["created_at"].(type) {
		case string:
			at, _ = time.Parse(time.RFC3339Nano, ts)
		case time.Time:
			at = ts
		}
		if id == "" || at.IsZero() {
			return nil, errTemporaryUnavailable
		}
	}
	return o.page(items, id, at), nil
}

func (o *operationCall) file(name, media string, data []byte) (gin.H, error) {
	if len(data) == 0 {
		return nil, organization.ErrNotFound
	}
	o.download = func() {
		c := o.c
		c.Header("Cache-Control", "private, no-store")
		c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		c.Header("Content-Security-Policy", "default-src 'none'; sandbox")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Data(200, media, data)
	}
	return nil, nil
}

func (o *operationCall) customerOwned(customer string) error {
	own, e := o.a.Organization.CurrentOwnership(o.ctx, o.tx, customer)
	if e != nil {
		return e
	}
	if own.OperatorID != o.op.ID {
		return organization.ErrNotFound
	}
	return nil
}
