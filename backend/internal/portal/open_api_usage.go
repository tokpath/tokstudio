package portal

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

type openAPIUsageParams struct {
	openAPIPage
	From *string `json:"from,omitempty"`
	To   *string `json:"to,omitempty"`
}

type partnerUsageParams struct {
	openAPIUsageParams
	CustomerID     string `json:"customer_id,omitempty"`
	ExternalUserID string `json:"external_user_id,omitempty"`
	KeyID          string `json:"key_id,omitempty"`
}

type openAPIUsageRow struct {
	ID, CustomerID, KeyID, ModelID, Operation, Status string
	AcceptedAt                                        time.Time
	CompletedAt                                       *time.Time
	ChargedATG, CorrectedChargedATG                   ledger.Decimal
	Measurements                                      *string
}

type openAPIUsageMeasure struct {
	Component string  `json:"component"`
	Unit      string  `json:"unit"`
	Quantity  *string `json:"quantity"`
}

func openAPIUsageOutput(row openAPIUsageRow, partner bool) gin.H {
	var measurements []openAPIUsageMeasure
	if row.Measurements != nil && json.Unmarshal([]byte(*row.Measurements), &measurements) != nil {
		measurements = nil
	}
	verified := measurements[:0]
	for _, measurement := range measurements {
		switch measurement.Unit {
		case "token", "image", "megapixel", "character", "second":
		default:
			continue
		}
		if measurement.Component == "" {
			continue
		}
		if measurement.Quantity != nil {
			if _, err := catalog.PriceDecimal(*measurement.Quantity); err != nil {
				measurement.Quantity = nil
			}
		}
		verified = append(verified, measurement)
	}
	if len(verified) == 0 {
		verified = nil
	}
	var completed *time.Time
	if row.CompletedAt != nil {
		at := row.CompletedAt.UTC()
		completed = &at
	}
	var charged, corrected, net *ledger.Decimal
	switch row.Status {
	case "completed", "failed", "free", "cancelled":
		charged, corrected = &row.ChargedATG, &row.CorrectedChargedATG
		value := row.ChargedATG.Sub(row.CorrectedChargedATG)
		net = &value
	}
	item := gin.H{
		"model_request_id": row.ID, "model_id": row.ModelID, "operation": row.Operation,
		"status": row.Status, "accepted_at": row.AcceptedAt.UTC(), "completed_at": completed,
		"charged_atg": charged, "corrected_charged_atg": corrected, "net_charged_atg": net, "measurements": verified,
	}
	if partner {
		item["customer_id"], item["key_id"] = row.CustomerID, row.KeyID
	}
	return item
}

type openAPIUsageScope struct {
	BrandID, OperatorID, CustomerID, KeyID string
	Selector                               string
}

func openAPIOptionalQuery(query url.Values, name string) *string {
	if !query.Has(name) {
		return nil
	}
	value := query.Get(name)
	return &value
}

func (a *Application) apiKeyUsage(c *gin.Context) {
	key, ok := a.apiKey(c)
	if !ok {
		return
	}
	query, err := openAPIQuery(c, "from", "to", "limit", "cursor")
	if err != nil {
		openAPIReadError(c, err)
		return
	}
	page, err := openAPIQueryPage(query)
	if err != nil {
		openAPIReadError(c, err)
		return
	}
	params := openAPIUsageParams{openAPIPage: page, From: openAPIOptionalQuery(query, "from"), To: openAPIOptionalQuery(query, "to")}
	result, err := a.openAPIUsage(c.Request.Context(), openAPIUsageScope{BrandID: key.BrandID, CustomerID: key.CustomerID, KeyID: key.ID}, params)
	if err != nil {
		openAPIReadError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (a *Application) partnerUsageList(ctx context.Context, operatorID string, raw json.RawMessage, resolve func(context.Context, string, string) (string, error)) (any, error) {
	var params partnerUsageParams
	if err := decodePartnerParams(raw, &params); err != nil {
		return nil, err
	}
	if params.KeyID != "" {
		id, err := uuid.Parse(params.KeyID)
		if err != nil || id == uuid.Nil {
			return nil, partnerInvalid("key_id 须为模型 Key UUID")
		}
		params.KeyID = id.String()
	}
	customer, err := resolve(ctx, params.CustomerID, params.ExternalUserID)
	if err != nil {
		return nil, err
	}
	return a.openAPIUsage(ctx, openAPIUsageScope{
		OperatorID: operatorID, CustomerID: customer, KeyID: params.KeyID,
		Selector: a.temporaryFingerprint("usage-customer-selector", []string{params.CustomerID, params.ExternalUserID}),
	}, params.openAPIUsageParams)
}

func (a *Application) openAPIUsage(ctx context.Context, filter openAPIUsageScope, params openAPIUsageParams) (gin.H, error) {
	limit, err := params.size()
	if err != nil {
		return nil, err
	}
	scope := a.temporaryFingerprint("open-api-usage", struct {
		Filter   openAPIUsageScope
		From, To *string
		Limit    int
	}{filter, params.From, params.To, limit})
	position, err := a.openAPICursor(params.Cursor, scope)
	if err != nil {
		return nil, err
	}
	var now time.Time
	if err = a.DB.WithContext(ctx).Raw("SELECT clock_timestamp()").Row().Scan(&now); err != nil {
		return nil, err
	}
	asOf := now.UTC()
	if position.ID != "" {
		id, err := uuid.Parse(position.ID)
		if err != nil || id == uuid.Nil || position.AsOf.IsZero() || position.AsOf.After(now) || position.At.IsZero() {
			return nil, openAPIInvalidCursor()
		}
		asOf = position.AsOf
	}
	earliest := usage.ReviewWindowStart(asOf)
	from, to := earliest, asOf
	if params.From != nil {
		if from, err = openAPIUTCTime(*params.From); err != nil {
			return nil, partnerInvalid("from 须为 UTC RFC 3339 时间")
		}
	}
	if params.To != nil {
		if to, err = openAPIUTCTime(*params.To); err != nil {
			return nil, partnerInvalid("to 须为 UTC RFC 3339 时间")
		}
	}
	if !from.Before(to) || from.Before(earliest) || to.After(asOf) {
		return nil, partnerInvalid("用量查询区间须在最近一个 UTC 日历月内，且起点早于截止")
	}
	q := a.DB.WithContext(ctx).Table("usage_requests r").Select(`r.id, r.customer_id, r.key_id,
 COALESCE(NULLIF(r.model_call_name,''),r.model_id) AS model_id, r.operation, r.status, r.accepted_at, r.completed_at, r.charged_atg, r.corrected_charged_atg,
 (CASE WHEN r.settlement->'usage'->>'reliable' = 'true'
   AND jsonb_typeof(r.settlement->'usage'->'measurements')='array' THEN (
     SELECT jsonb_agg(jsonb_build_object(
       'component', m.fact->>'component', 'unit', m.fact->>'unit', 'quantity', m.fact->>'quantity'
     ) ORDER BY m.position)
     FROM jsonb_array_elements(r.settlement->'usage'->'measurements') WITH ORDINALITY m(fact, position)
 ) END)::text AS measurements`).
		Where("r.customer_id=? AND r.accepted_at>=? AND r.accepted_at<? AND r.source IN ?", filter.CustomerID, from, to, []usage.RequestSource{usage.SourceAPI, usage.SourcePlayground})
	partner := filter.OperatorID != ""
	if partner {
		q = q.Where(`r.operator_id=? AND EXISTS (
 SELECT 1 FROM organization_service_ownerships own
 WHERE own.customer_id=r.customer_id AND own.operator_id=? AND own.brand_id=r.brand_id AND own.ended_at IS NULL)
 AND EXISTS (SELECT 1 FROM usage_keys k WHERE k.id=r.key_id AND k.customer_id=r.customer_id AND k.pool_id=?)`, filter.OperatorID, filter.OperatorID, catalog.DefaultModelPoolID)
		if filter.KeyID != "" {
			q = q.Where("r.key_id=?", filter.KeyID)
		}
	} else {
		q = q.Scopes(usage.KeyHistory(filter.BrandID, filter.CustomerID, filter.KeyID))
	}
	if position.ID != "" {
		q = q.Where("(r.accepted_at,r.id)<(?,?)", position.At, position.ID)
	}
	var rows []openAPIUsageRow
	if err := q.Order("r.accepted_at DESC,r.id DESC").Limit(limit + 1).Scan(&rows).Error; err != nil {
		return nil, err
	}
	var next *string
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		value := a.openAPINext(scope, openAPIPosition{AsOf: asOf, At: last.AcceptedAt.UTC(), ID: last.ID})
		next = &value
	}
	items := make([]gin.H, 0, len(rows))
	for _, row := range rows {
		items = append(items, openAPIUsageOutput(row, partner))
	}
	return gin.H{"items": items, "next_cursor": next}, nil
}
