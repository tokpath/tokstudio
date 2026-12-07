package portal

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

type openAPIModelEntry struct {
	Capability modelruntime.Operation `json:"capability"`
	Protocol   string                 `json:"protocol"`
	Method     string                 `json:"method"`
	Path       string                 `json:"path"`
	Transports []string               `json:"transports"`
	AuthHeader string                 `json:"auth_header"`
	AuthScheme string                 `json:"auth_scheme"`
	Headers    map[string]string      `json:"headers"`
	Query      map[string]string      `json:"query"`
}

type openAPICatalogView struct {
	AsOf       time.Time
	Origin     *string
	Status     string
	Models     []catalog.PublicCatalogModel
	NextCursor *string
}

func openAPIModelEntries(model catalog.PublicCatalogModel, imageTasks bool) []openAPIModelEntry {
	modes := make(map[catalog.PublicCallMode]bool, len(model.CallModes))
	for _, mode := range model.CallModes {
		modes[mode] = true
	}
	supported := func(operation modelruntime.Operation, protocol string, streaming bool) bool {
		return modes[catalog.PublicCallMode{Operation: operation, Protocol: protocol, Streaming: streaming}]
	}
	var entries []openAPIModelEntry
	appendEntry := func(operation modelruntime.Operation, protocol, method, path, header, scheme string, transports []string, headers, query map[string]string) {
		if len(transports) == 0 {
			return
		}
		if headers == nil {
			headers = map[string]string{}
		}
		if query == nil {
			query = map[string]string{}
		}
		entries = append(entries, openAPIModelEntry{
			Capability: operation, Protocol: protocol, Method: method, Path: path, Transports: transports,
			AuthHeader: header, AuthScheme: scheme, Headers: headers, Query: query,
		})
	}
	ordinaryTransports := func(operation modelruntime.Operation, protocol string) []string {
		var transports []string
		if supported(operation, protocol, false) {
			transports = append(transports, "sync")
		}
		if supported(operation, protocol, true) {
			transports = append(transports, "sse")
		}
		return transports
	}
	routes := []struct {
		operation modelruntime.Operation
		path      string
	}{
		{modelruntime.Chat, "/v1/chat/completions"},
		{modelruntime.Responses, "/v1/responses"},
		{modelruntime.Embedding, "/v1/embeddings"},
		{modelruntime.Image, "/v1/images/generations"},
		{modelruntime.ImageEdit, "/v1/images/edits"},
		{modelruntime.Speech, "/v1/audio/speech"},
		{modelruntime.Transcription, "/v1/audio/transcriptions"},
	}
	for _, route := range routes {
		appendEntry(route.operation, "openai", http.MethodPost, route.path, "Authorization", "bearer", ordinaryTransports(route.operation, "openai"), nil, nil)
		if route.operation == modelruntime.Responses && supported(route.operation, "openai", true) {
			appendEntry(route.operation, "openai", http.MethodGet, route.path, "Authorization", "bearer", []string{"ws"}, nil, nil)
		}
		if imageTasks && route.operation.IsImage() && supported(route.operation, "openai", false) {
			appendEntry(route.operation, "openai", http.MethodPost, route.path+"/async", "Authorization", "bearer", []string{"async"}, nil, nil)
			appendEntry(route.operation, "openai", http.MethodPost, "/v1/images/batches", "Authorization", "bearer", []string{"batch"}, nil, nil)
		}
	}
	if supported(modelruntime.Video, "openai", false) {
		for _, path := range []string{"/v1/videos", "/v1/videos/generations"} {
			appendEntry(modelruntime.Video, "openai", http.MethodPost, path, "Authorization", "bearer", []string{"sync", "async"}, nil, nil)
		}
	}
	appendEntry(modelruntime.Messages, "anthropic", http.MethodPost, "/v1/messages", "x-api-key", "raw",
		ordinaryTransports(modelruntime.Messages, "anthropic"), map[string]string{"anthropic-version": "2023-06-01"}, nil)
	if supported(modelruntime.Chat, "gemini", false) {
		appendEntry(modelruntime.Chat, "gemini", http.MethodPost, "/v1beta/models/{model}:generateContent", "x-goog-api-key", "raw", []string{"sync"}, nil, nil)
	}
	if supported(modelruntime.Chat, "gemini", true) {
		appendEntry(modelruntime.Chat, "gemini", http.MethodPost, "/v1beta/models/{model}:streamGenerateContent", "x-goog-api-key", "raw", []string{"sse"}, nil, map[string]string{"alt": "sse"})
	}
	if supported(modelruntime.Speech, "elevenlabs", false) {
		appendEntry(modelruntime.Speech, "elevenlabs", http.MethodPost, "/v1/text-to-speech/{voice_id}", "xi-api-key", "raw", []string{"sync"}, nil, nil)
	}
	return entries
}

func (a *Application) openAPICatalog(ctx context.Context, operator organization.Operator, keyID, poolID string, allowed []string, page openAPIPage) (result openAPICatalogView, err error) {
	limit, err := page.size()
	if err != nil {
		return result, err
	}
	scope := a.temporaryFingerprint("open-api-model-directory", struct {
		OperatorID, KeyID string
		Limit             int
	}{operator.ID, keyID, limit})
	position, err := a.openAPICursor(page.Cursor, scope)
	if err != nil {
		return result, err
	}
	if err = a.DB.WithContext(ctx).Raw("SELECT clock_timestamp()").Row().Scan(&result.AsOf); err != nil {
		return result, err
	}
	result.AsOf = result.AsOf.UTC()
	result.Status = "ready"
	result.Models = []catalog.PublicCatalogModel{}
	origin := strings.TrimSuffix(a.brandAPIEndpoint(ctx, operator.BrandID), "/v1")
	if origin != "" {
		result.Origin = &origin
	}
	if err = a.Organization.RequireBusiness(ctx, nil, operator.ID, organization.ModelUsage); businessUnavailable(err) {
		result.Status = "business_closed"
		return result, nil
	} else if err != nil {
		return result, err
	}
	if result.Origin == nil {
		result.Status = "endpoint_unavailable"
		return result, nil
	}
	hasStock, err := a.hasProcurementStock(ctx, nil, operator)
	if err != nil {
		return result, err
	}
	if !hasStock {
		result.Status = "procurement_empty"
		return result, nil
	}
	result.Models, err = a.Catalog.PublicCallablePageInPool(ctx, operator.ID, poolID, result.AsOf, position.ID, limit+1, allowed)
	if err != nil {
		return result, err
	}
	if len(result.Models) > limit {
		result.Models = result.Models[:limit]
		next := a.openAPINext(scope, openAPIPosition{ID: result.Models[limit-1].ID})
		result.NextCursor = &next
	}
	return result, nil
}

func (a *Application) apiModelDetails(c *gin.Context) {
	key, ok := a.apiKey(c)
	if !ok {
		return
	}
	query, err := openAPIQuery(c, "view", "limit", "cursor")
	if err != nil {
		openAPIReadError(c, err)
		return
	}
	if query.Get("view") != "detail" {
		openAPIReadError(c, partnerInvalid("view 须为 detail"))
		return
	}
	page, err := openAPIQueryPage(query)
	if err != nil {
		openAPIReadError(c, err)
		return
	}
	ctx := c.Request.Context()
	result, err := a.modelDetailsForKey(ctx, key, page)
	if err != nil {
		openAPIReadError(c, err)
		return
	}
	data := make([]gin.H, 0, len(result.Models))
	imageTasks := a.Usage.Runtime != nil && a.Usage.ResultStore != nil
	for _, model := range result.Models {
		data = append(data, gin.H{
			"id": model.ID, "object": "model", "owned_by": brand(c).Name, "name": model.Name,
			"capabilities": openAPIModelEntries(model, imageTasks), "prices": model.Prices,
		})
	}
	c.JSON(http.StatusOK, gin.H{"object": "list", "data": data, "as_of": result.AsOf, "next_cursor": result.NextCursor})
}

func (a *Application) modelDetailsForKey(ctx context.Context, key usage.Key, page openAPIPage) (openAPICatalogView, error) {
	allowed, err := a.allowedKeyModelIDs(ctx, key)
	if err != nil {
		return openAPICatalogView{}, err
	}
	ownership, err := a.Organization.CurrentOwnership(ctx, nil, key.CustomerID)
	if err != nil {
		return openAPICatalogView{}, err
	}
	operator, err := a.Organization.GetOperator(ctx, nil, ownership.OperatorID)
	if err != nil {
		return openAPICatalogView{}, err
	}
	if operator.BrandID != key.BrandID {
		return openAPICatalogView{}, organization.ErrForbidden
	}
	return a.openAPICatalog(ctx, operator, key.ID, key.ModelPoolID(), allowed, page)
}

func (a *Application) partnerModelList(ctx context.Context, operatorID string, raw json.RawMessage) (any, error) {
	var page openAPIPage
	if err := decodePartnerParams(raw, &page); err != nil {
		return nil, err
	}
	operator, err := a.Organization.GetOperator(ctx, nil, operatorID)
	if err != nil {
		return nil, err
	}
	result, err := a.openAPICatalog(ctx, operator, "", catalog.DefaultModelPoolID, nil, page)
	if err != nil {
		return nil, err
	}
	items := make([]gin.H, 0, len(result.Models))
	imageTasks := a.Usage.Runtime != nil && a.Usage.ResultStore != nil
	for _, model := range result.Models {
		items = append(items, gin.H{"model_id": model.ID, "name": model.Name, "capabilities": openAPIModelEntries(model, imageTasks)})
	}
	return gin.H{
		"api_origin": result.Origin, "as_of": result.AsOf, "catalog_status": result.Status,
		"items": items, "next_cursor": result.NextCursor,
	}, nil
}
