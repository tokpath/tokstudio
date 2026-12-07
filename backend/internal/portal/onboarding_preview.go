package portal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/gorm"
)

type onboardingCatalogState struct {
	Public             *catalog.PublicModel
	Routing            catalog.RoutingPolicy
	Routes             []catalog.UpstreamModel
	ConnectionRoutes   []catalog.UpstreamModel
	Suppliers          []catalog.SupplierModel
	Listing            modelFlagState
	Children           []onboardingChildState
	Books              map[string]onboardingBookState
	PendingModelChange []string
}

type onboardingChildState struct {
	ID            string
	Name          string
	Direct        bool
	Authorization modelFlagState
	Listing       modelFlagState
}

func (a *Application) prepareOnboarding(ctx context.Context, operator, actor string, in onboardingPreviewInput) (onboardingPreviewResult, error) {
	if err := in.validate(); err != nil {
		return onboardingPreviewResult{}, err
	}
	// Check the selected workspace before fetching foreign exchange data.
	if _, err := a.Catalog.SupplierConnection(ctx, operator, in.ConnectionID); err != nil {
		return onboardingPreviewResult{}, err
	}
	monetary, err := ledger.RequireMonetary(ctx, a.DB)
	if err != nil && !errors.Is(err, ledger.ErrMonetaryNotReady) {
		return onboardingPreviewResult{}, err
	}
	result := onboardingPreviewResult{ConnectionID: in.ConnectionID, Audit: in.Audit, Rows: []onboardingRowReview{}}
	if err == nil {
		snapshot := monetary.Snapshot()
		result.Monetary = &snapshot
		quote, err := a.Payments.ReferenceFX(ctx, "USD", monetary.Currency)
		if err == nil {
			result.FXQuote = &quote
		} else if errors.Is(err, payments.ErrQuoteUnavailable) {
			result.setFXIssue("fx_unavailable", "当前无法取得 USD 到清算币种的有效参考汇率。支持逐项填写 ATG 单价。")
		} else {
			return onboardingPreviewResult{}, err
		}
	} else {
		result.setFXIssue("monetary_not_ready", "清算币种与 ATG 基础比例尚未生效。支持逐项填写 ATG 单价。")
	}
	result.ReviewedAt = time.Now().UTC().Truncate(time.Microsecond)
	result.ExpiresAt = result.ReviewedAt.Add(onboardingPreviewTTL)
	if result.FXQuote != nil && result.FXQuote.ExpiresAt != nil && result.FXQuote.ExpiresAt.Before(result.ExpiresAt) {
		result.ExpiresAt = *result.FXQuote.ExpiresAt
	}
	plan := onboardingPreviewSnapshot{Result: result, ActorID: actor, OperatorID: operator, Plans: map[string]onboardingRowPlan{}}
	err = a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		cat := a.Catalog.WithDB(tx)
		connection, err := cat.SupplierConnection(ctx, operator, in.ConnectionID)
		if err != nil {
			return err
		}
		plan.ConnectionVersion, plan.CredentialVersion = connection.Version, connection.CredentialVersion
		models, err := cat.SupplierConnectionModels(ctx, operator, connection.ID)
		if err != nil {
			return err
		}
		rows := in.Rows
		if in.Audit && len(rows) == 0 {
			for _, model := range models {
				if model.PublicModelID != "" || model.SupplierModelID != "" {
					rows = append(rows, onboardingRowInput{ModelID: model.ID})
					if len(rows) == maxOnboardingRows {
						break
					}
				}
			}
		}
		official := *a.ModelPricing
		official.DB = tx
		byPublic := make(map[string]int, len(rows))
		for _, input := range rows {
			input = input.inherit(in.Defaults)
			model := selectOnboardingModel(models, input.ModelID)
			review, rowPlan, err := a.planOnboardingRow(ctx, cat, &official, operator, result, connection, model, input)
			if err != nil {
				return err
			}
			if previous, duplicate := byPublic[review.PublicModelID]; duplicate && review.PublicModelID != "" {
				message := "此批次有多行使用同一公开模型标识，请核对。"
				review.issue(message)
				review.Status = "needs_review"
				prior := &plan.Result.Rows[previous]
				if !slices.Contains(prior.Issues, message) {
					prior.issue(message)
					prior.Status = "needs_review"
					delete(plan.Plans, prior.ModelID)
				}
			} else {
				byPublic[review.PublicModelID] = len(plan.Result.Rows)
			}
			plan.Result.Rows = append(plan.Result.Rows, review)
			if review.Status == "ready" {
				plan.Plans[input.ModelID] = rowPlan
			}
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil || len(plan.Plans) == 0 {
		return plan.Result, err
	}
	plan.Result.ID = uuid.NewString()
	saved, err := a.writeTemporary(ctx, onboardingPreviewKey(a, operator, actor, plan.Result.ID), plan, plan.Result.ExpiresAt)
	if err == nil && !saved {
		err = errTemporaryUnavailable
	}
	return plan.Result, err
}

func selectOnboardingModel(models []catalog.SupplierConnectionModel, id string) *catalog.SupplierConnectionModel {
	for _, model := range models {
		if model.ID == id {
			return &model
		}
	}
	var found *catalog.SupplierConnectionModel
	for _, model := range models {
		if model.Model == id || model.SourceModel == id {
			if found != nil {
				return nil
			}
			found = &model
		}
	}
	return found
}

func lookupOnboardingReference(ctx context.Context, service *modelpricing.Service, conn catalog.SupplierConnection, model catalog.SupplierConnectionModel, input onboardingRowInput) (*modelpricing.DirectoryModel, error) {
	provider, modelID := input.ReferenceProvider, input.ReferenceModel
	if provider == "" && modelID == "" {
		provider, modelID = model.ReferenceProvider, model.ReferenceModel
	}
	var ref modelpricing.DirectoryModel
	var err error
	switch {
	case provider != "":
		if modelID == "" {
			modelID = model.SourceModel
		}
		ref, err = service.DirectoryModel(ctx, provider, modelID)
	case modelID != "":
		ref, err = service.MatchDirectoryModel(ctx, conn.BaseURL, modelID)
	default:
		ref, err = service.MatchDirectoryModel(ctx, conn.BaseURL, model.SourceModel, model.Model)
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ref, nil
}

func (a *Application) planOnboardingRow(ctx context.Context, cat catalog.CommerceCatalog, pricing *modelpricing.Service, operator string, preview onboardingPreviewResult, conn catalog.SupplierConnection, item *catalog.SupplierConnectionModel, input onboardingRowInput) (onboardingRowReview, onboardingRowPlan, error) {
	review := onboardingRowReview{ModelID: input.ModelID, Status: "blocked", Operations: []modelruntime.Operation{}, Issues: []string{}, Differences: []string{}, Prices: []onboardingPriceReview{}, Targets: []onboardingTargetResult{}}
	var plan onboardingRowPlan
	if item == nil {
		review.issue("当前连接没有唯一对应的供应商模型。请重新同步或选定准确的模型。")
		return review, plan, nil
	}
	review.SourceModelID, review.UpstreamModelID = item.SourceModel, item.Model
	plan.ConnectionModelID, plan.ConnectionModelVersion = item.ID, item.Version
	if !input.EffectiveAt.IsZero() {
		review.EffectiveAt = &input.EffectiveAt
	}
	ref, err := lookupOnboardingReference(ctx, pricing, conn, *item, input)
	if errors.Is(err, modelpricing.ErrDirectoryMatchAmbiguous) {
		review.issue("匹配到多个官方模型，请明确选择价目来源。")
	} else if err != nil {
		return review, plan, err
	}
	review.Official = ref
	review.ReferenceProvider, review.ReferenceModel = item.ReferenceProvider, item.ReferenceModel
	if ref != nil {
		review.ReferenceProvider, review.ReferenceModel = ref.Provider, ref.ID
		if len(ref.Pricing.Tiers) > 0 {
			review.difference("建议价使用官方短上下文基准价。使用较长上下文时，上游可能另计费用。")
		}
	} else {
		review.difference("未命中唯一的官方价目。仍可审核现有配置或填写 ATG 单价。")
		if input.ReferenceProvider != "" || input.ReferenceModel != "" {
			review.issue("所选官方模型无法匹配，请核对供应商和模型名称。")
		}
	}

	suppliers, routes, err := cat.ConnectionModelBindings(ctx, operator, conn.CredentialID, item.Model)
	if err != nil {
		return review, plan, err
	}
	activeRoutes := slices.DeleteFunc(slices.Clone(routes), func(route catalog.UpstreamModel) bool { return route.Detached })
	review.PublicModelID = onboardingPublicID(*item, input, activeRoutes)
	buyers := make([]string, len(input.Targets))
	for i, target := range input.Targets {
		buyers[i] = target.OperatorID
	}
	state, err := a.onboardingCatalogState(ctx, cat, operator, review.PublicModelID, buyers, preview.ReviewedAt, suppliers, routes)
	if err != nil {
		return review, plan, err
	}
	plan.CatalogFingerprint = a.temporaryFingerprint("onboarding-catalog", state)
	public, route, supplier := state.Public, matchingOnboardingRoute(activeRoutes, review.PublicModelID), matchingOnboardingSupplier(state.Suppliers, *item)
	if public != nil {
		review.Existing = &onboardingExisting{PublicModelVersion: public.Version, Enabled: public.Enabled, RouteIDs: []string{}, RoutingStrategy: state.Routing.Strategy, Listed: state.Listing.Enabled}
		for _, route := range state.Routes {
			review.Existing.RouteIDs = append(review.Existing.RouteIDs, route.ID)
		}
		review.difference("命中已有公开模型，保留其计量模板与路由策略。")
	} else if preview.Audit {
		review.issue("当前目录行尚未绑定公开模型。")
		return review, plan, nil
	}
	if input.PublicModelID == "" && item.PublicModelID == "" && differentOnboardingPublicIDs(activeRoutes) {
		review.issue("同一供应商模型已关联多个公开标识，请选择要复核的公开模型。")
	}
	if input.PublicModelID != "" && item.PublicModelID != "" && input.PublicModelID != item.PublicModelID {
		review.issue("此供应商模型已保存另一个公开标识，请在现有模型中处理重绑定。")
	}
	if !validOnboardingID(review.PublicModelID) {
		review.issue("请填写有效的公开模型标识。")
	}
	if public != nil && route == nil && item.PublicModelID != public.ID && input.PublicModelID != public.ID &&
		(ref == nil || public.Identity != onboardingPublicIdentity(public.ID, ref)) {
		review.issue("公开模型标识已存在，请明确选择已有模型或填写新的标识。")
	}
	if !conn.Enabled || conn.BaseURL == "" || conn.Adapter == "" {
		review.issue("供应商连接未启用或协议未确定。")
	}
	if conn.Adapter != "" && item.Adapter != "" && conn.Adapter != item.Adapter {
		review.issue("供应商目录使用了不同的协议，请重新同步。")
	}

	capabilities := onboardingCapabilities(&review, conn, *item, input.Operations, ref, route)
	for _, capability := range capabilities {
		if !slices.Contains(review.Operations, capability.Operation) {
			review.Operations = append(review.Operations, capability.Operation)
		}
	}
	if public == nil {
		model := catalog.PublicModel{ID: review.PublicModelID, Identity: onboardingPublicIdentity(review.PublicModelID, ref), Capabilities: capabilities, Billing: map[modelruntime.Operation]modelruntime.BillingProfile{}}
		for _, operation := range review.Operations {
			profile := modelruntime.DefaultBilling(operation)
			if ref != nil {
				if _, hasWritePrice := ref.Pricing.Base["cache_write"]; hasWritePrice && len(profile.Input) > 0 && profile.Input[0].Template == "tokens" {
					profile.Input[0].CacheWrite = []string{"all"}
				}
			}
			model.Billing[operation] = profile
		}
		plan.NewPublic, public = &model, &model
		review.difference("拟建立公开模型及计量模板。")
	}
	if route != nil {
		plan.SupplierModelID = route.SupplierModelID
		if !route.Enabled {
			review.difference("当前连接线路已停用，保留此状态。")
		}
	} else {
		plan.AppendRoute = true
		review.difference("拟追加供应商线路。")
		if slices.ContainsFunc(routes, func(route catalog.UpstreamModel) bool { return route.PublicModelID == public.ID && route.Detached }) {
			review.issue("此连接的线路曾被移除，请在路由配置中处理重新启用。")
		}
		if supplier == nil && len(state.Suppliers) > 0 {
			review.issue("连接内有多个已有供应商模型配置，请先核对。")
		}
		if supplier != nil {
			plan.SupplierModelID = supplier.ID
			if !supplier.Enabled || !catalog.SupplierSupportsModel(*supplier, *public) {
				review.issue("已有供应商模型停用或与公开能力不兼容，请审核现有配置。")
			}
		} else {
			plan.SupplierModelID = uuid.NewSHA1(uuid.NameSpaceOID, []byte("onboarding:"+conn.ID+":"+item.ID)).String()
			plan.NewSupplier = &catalog.SupplierModel{ID: plan.SupplierModelID, ProviderID: conn.ProviderID, CredentialID: conn.CredentialID, BaseURL: conn.BaseURL, Provider: conn.Adapter, Model: item.Model, Capabilities: capabilities, Enabled: true}
			if len(capabilities) > 0 && !catalog.SupplierSupportsModel(*plan.NewSupplier, *public) {
				review.issue("供应商线路能力与已有公开模型不兼容。")
			}
		}
	}
	plan.RememberAlias = item.PublicModelID != public.ID || item.SupplierModelID != plan.SupplierModelID ||
		ref != nil && (item.ReferenceProvider != ref.Provider || item.ReferenceModel != ref.ID)
	if preview.Audit {
		plan.RememberAlias = false
	}
	if len(state.PendingModelChange) > 0 {
		review.issue("该模型有未生效的计量或公开配置，请先核对计划。")
	}
	planOnboardingAvailability(&review, &plan, state, input)
	meters := public.BillingComponents()
	media, err := onboardingMediaRates(ctx, pricing, conn, *item, *public, ref)
	if err != nil {
		return review, plan, err
	}
	if len(media) > 0 {
		review.difference("媒体建议价采用 Bifrost 价目中可明确匹配的计量单位。")
	}
	books := []onboardingBookInput{{Scope: catalog.PriceScope{Kind: "retail", SellerID: operator}, Multiplier: input.RetailMultiplier, Overrides: input.Overrides}}
	for i, target := range input.Targets {
		if state.Children[i].Direct {
			books = append(books, onboardingBookInput{Scope: catalog.PriceScope{Kind: "supply", SellerID: operator, BuyerID: target.OperatorID}, Multiplier: target.Multiplier, Overrides: target.Overrides})
		}
	}
	for _, book := range books {
		if p := planOnboardingBook(&review, preview, meters, book, state.Books[book.Scope.Key()], media, input.UpdateExisting); p != nil {
			plan.Prices = append(plan.Prices, *p)
			if p.Notice && input.EffectiveAt.IsZero() {
				review.issue("已有价本的改价需要填写生效时间。")
			}
		}
	}
	if !input.EffectiveAt.IsZero() && !input.EffectiveAt.After(preview.ReviewedAt) {
		review.issue("生效时间需要晚于预览时间。")
	}
	changed := plan.NewPublic != nil || plan.AppendRoute || plan.RememberAlias || plan.Listing != nil || len(plan.Authorizations) > 0 || len(plan.Prices) > 0
	switch {
	case len(review.Issues) > 0:
		review.Status = "needs_review"
	case changed && preview.Audit:
		review.Status = "can_complete"
	case changed:
		review.Status = "ready"
	default:
		review.Status = "existing"
	}
	return review, plan, nil
}

func onboardingPublicIdentity(publicID string, ref *modelpricing.DirectoryModel) string {
	if ref != nil {
		return "official:" + ref.Provider + "/" + ref.ID
	}
	return publicID
}

func onboardingPublicID(item catalog.SupplierConnectionModel, input onboardingRowInput, routes []catalog.UpstreamModel) string {
	if input.PublicModelID != "" {
		return input.PublicModelID
	}
	if item.PublicModelID != "" {
		return item.PublicModelID
	}
	if len(routes) > 0 && !differentOnboardingPublicIDs(routes) {
		return routes[0].PublicModelID
	}
	return item.Model
}

func differentOnboardingPublicIDs(routes []catalog.UpstreamModel) bool {
	return len(routes) > 1 && slices.ContainsFunc(routes[1:], func(route catalog.UpstreamModel) bool { return route.PublicModelID != routes[0].PublicModelID })
}

func matchingOnboardingRoute(routes []catalog.UpstreamModel, modelID string) *catalog.UpstreamModel {
	for _, route := range routes {
		if route.PublicModelID == modelID {
			return &route
		}
	}
	return nil
}

func matchingOnboardingSupplier(models []catalog.SupplierModel, item catalog.SupplierConnectionModel) *catalog.SupplierModel {
	for _, model := range models {
		if model.ID == item.SupplierModelID {
			return &model
		}
	}
	if len(models) == 1 {
		return &models[0]
	}
	return nil
}

func onboardingCapabilities(review *onboardingRowReview, conn catalog.SupplierConnection, item catalog.SupplierConnectionModel, chosen []modelruntime.Operation, ref *modelpricing.DirectoryModel, existing *catalog.UpstreamModel) []modelruntime.Capability {
	review.CapabilityEvidence = map[modelruntime.Operation]string{}
	if chosen != nil && len(chosen) == 0 {
		review.issue("目录资料不足以确认调用能力，请选择协议能力或运行能力验证。")
		return nil
	}
	suggestions := map[modelruntime.Operation]modelruntime.Capability{}
	var supported []modelruntime.Operation
	input := item.Capabilities
	if existing != nil && chosen == nil {
		input = existing.Capabilities
	}
	for _, capability := range input {
		if earlier, ok := suggestions[capability.Operation]; ok {
			capability.Streaming = capability.Streaming || earlier.Streaming
		} else {
			supported = append(supported, capability.Operation)
		}
		suggestions[capability.Operation] = capability
	}
	operations := chosen
	if operations == nil {
		operations = supported
		if existing == nil {
			for _, proof := range item.Verifications {
				if proof.Status == "verified" && !slices.Contains(operations, proof.Operation) {
					operations = append(operations, proof.Operation)
				}
			}
		}
	}
	seen := make(map[modelruntime.Operation]bool, len(operations))
	var out []modelruntime.Capability
	for _, op := range operations {
		if !onboardingAdapterSupports(conn.Adapter, op) || seen[op] {
			review.issue("请选择此协议支持且互不重复的公开调用能力。")
			return out
		}
		seen[op] = true
		capability := suggestions[op]
		probe := onboardingOperationProbe(item, op)
		reason := onboardingCapabilityEvidence(conn, item, op, ref, existing != nil, len(chosen) > 0, probe.Status == "verified")
		if reason == "" {
			continue
		}
		if probe.Status == "failed" {
			switch probe.Code {
			case "invalid_credential", "permission_denied", "invalid_model", "unsupported":
				review.issue("调用能力 {operation} 的验证明确失败，请修正连接或重新验证。", "operation", string(op))
				review.CapabilityEvidence[op] = "probe_failed"
				// Continue showing the affected capability and its rates so
				// operators can diagnose the row. The issue blocks publication.
			default:
				review.difference("调用能力 {operation} 的最近验证未完成，请检查验证结果。", "operation", string(op))
			}
		}
		if review.CapabilityEvidence[op] == "" {
			review.CapabilityEvidence[op] = reason
		}
		capability.Operation = op
		capability.Streaming = capability.Streaming && (item.CapabilitySource == "supplier" || item.CapabilitySource == "configured" || item.CapabilitySource == "manual" || existing != nil)
		out = append(out, capability)
	}
	if len(out) == 0 {
		review.issue("目录资料不足以确认调用能力，请选择协议能力或运行能力验证。")
	}
	return out
}

func onboardingOperationProbe(item catalog.SupplierConnectionModel, op modelruntime.Operation) catalog.SupplierConnectionVerification {
	var selected catalog.SupplierConnectionVerification
	for _, proof := range item.Verifications {
		if (proof.Operation == op || proof.Status == "failed" && proof.Code == "invalid_credential") && proof.CheckedAt.After(selected.CheckedAt) {
			selected = proof
		}
	}
	if selected.Operation != "" {
		return selected
	}
	if item.VerifiedOperation == op {
		return catalog.SupplierConnectionVerification{Operation: op, Status: item.VerificationStatus, Code: item.VerificationCode}
	}
	return catalog.SupplierConnectionVerification{}
}

func onboardingCapabilityEvidence(conn catalog.SupplierConnection, item catalog.SupplierConnectionModel, op modelruntime.Operation, ref *modelpricing.DirectoryModel, existing, explicit, probed bool) string {
	switch {
	case probed:
		return "probe"
	case explicit || item.CapabilitySource == "manual":
		return "manual"
	case existing || item.CapabilitySource == "configured":
		return "configured"
	case ref != nil && onboardingMetadataOffers(ref, op) && item.CapabilitySource == "supplier":
		return "supplier_and_official"
	case ref != nil && item.Source == "directory" && onboardingTypicalOperation(ref, op):
		if standardOnboardingEndpoint(conn) {
			return "official"
		}
		return "catalog_suggestion"
	default:
		return ""
	}
}

func onboardingTypicalOperation(ref *modelpricing.DirectoryModel, op modelruntime.Operation) bool {
	if !onboardingMetadataOffers(ref, op) {
		return false
	}
	switch op {
	case modelruntime.Chat:
		return len(ref.OutputModalities) == 1 && slices.Contains(ref.InputModalities, "text")
	case modelruntime.Embedding, modelruntime.Image, modelruntime.Speech, modelruntime.Video:
		return len(ref.OutputModalities) == 1
	case modelruntime.Transcription:
		return len(ref.InputModalities) == 1
	default:
		return false
	}
}

func onboardingAdapterSupports(adapter string, op modelruntime.Operation) bool {
	switch adapter {
	case "anthropic":
		return op == modelruntime.Chat || op == modelruntime.Responses
	case "gemini":
		return op == modelruntime.Chat || op == modelruntime.Embedding || op == modelruntime.Image || op == modelruntime.Video || op == modelruntime.Speech
	case "openrouter":
		return op == modelruntime.Chat || op == modelruntime.Responses || op == modelruntime.Embedding
	case "elevenlabs":
		return op == modelruntime.Speech || op == modelruntime.Transcription
	case "openai":
		return modelruntime.DefaultBilling(op).Valid(op)
	}
	return false
}

func standardOnboardingEndpoint(conn catalog.SupplierConnection) bool {
	_, adapter, err := catalog.NormalizeSupplierConnectionURL(conn.BaseURL, "")
	return err == nil && adapter == conn.Adapter
}

func onboardingMetadataOffers(ref *modelpricing.DirectoryModel, op modelruntime.Operation) bool {
	hasOutput := func(modality string) bool { return slices.Contains(ref.OutputModalities, modality) }
	switch op {
	case modelruntime.Chat, modelruntime.Responses:
		return hasOutput("text")
	case modelruntime.Embedding:
		return hasOutput("embedding") || !hasOutput("text") && strings.Contains(ref.ID, "embedding")
	case modelruntime.Image, modelruntime.ImageEdit:
		return hasOutput("image")
	case modelruntime.Speech:
		return hasOutput("audio") && slices.Contains(ref.InputModalities, "text")
	case modelruntime.Transcription:
		return hasOutput("text") && slices.Contains(ref.InputModalities, "audio")
	case modelruntime.Video:
		return hasOutput("video")
	}
	return false
}

func planOnboardingAvailability(review *onboardingRowReview, plan *onboardingRowPlan, state onboardingCatalogState, input onboardingRowInput) {
	if input.List != nil && *input.List {
		plan.Listing = planOnboardingFlag(review, "", "ATG", state.Listing, input.EffectiveAt)
	}
	for _, child := range state.Children {
		target := onboardingTargetResult{OperatorID: child.ID, Name: child.Name, Authorization: "unavailable", Listing: "unlisted"}
		if child.Direct {
			flag := planOnboardingFlag(review, child.ID, child.Name, child.Authorization, input.EffectiveAt)
			if flag != nil {
				plan.Authorizations = append(plan.Authorizations, *flag)
				target.Authorization = "proposed"
			} else if child.Authorization.Enabled {
				target.Authorization = "authorized"
			} else if child.Authorization.Plan != nil && child.Authorization.Plan.Enabled {
				target.Authorization = "scheduled"
			} else {
				target.Authorization = "needs_review"
			}
			switch {
			case child.Listing.Enabled:
				target.Listing = "listed"
			case child.Listing.Plan != nil && child.Listing.Plan.Enabled:
				target.Listing = "scheduled"
			}
		} else {
			review.issue("所选经营方 {operator} 不在直属下级范围内。", "operator", child.ID)
		}
		review.Targets = append(review.Targets, target)
	}
	if state.Public != nil && !state.Public.Enabled && (plan.Listing != nil || len(plan.Authorizations) > 0) {
		review.issue("已有公开模型处于全局停用状态，请先在公开模型中核对。")
	}
}

func planOnboardingFlag(review *onboardingRowReview, buyer, label string, state modelFlagState, effective time.Time) *onboardingFlagPlan {
	if state.Plan != nil {
		if !state.Plan.Enabled || state.Plan.ExpectedVersion != state.Version || !effective.IsZero() && !effective.Equal(state.Plan.EffectiveAt) {
			review.issue("{target} 已有不同的上架或授权计划，请先核对。", "target", label)
		}
		return nil
	}
	if state.Enabled {
		return nil
	}
	if state.Version > 0 && effective.IsZero() {
		review.issue("{target} 曾经调整上架或授权，需要填写生效时间。", "target", label)
	}
	if buyer == "" {
		review.difference("拟为本经营方上架模型。")
	} else {
		review.difference("拟为 {target} 开通模型授权。", "target", label)
	}
	return &onboardingFlagPlan{Version: state.Version, BuyerID: buyer}
}

func (a *Application) onboardingCatalogState(ctx context.Context, cat catalog.CommerceCatalog, operator, modelID string, buyers []string, reviewedAt time.Time, suppliers []catalog.SupplierModel, routes []catalog.UpstreamModel) (onboardingCatalogState, error) {
	state := onboardingCatalogState{Suppliers: suppliers, ConnectionRoutes: routes}
	db := cat.DB.WithContext(ctx)
	model, err := cat.PublicModel(ctx, modelID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return state, err
	}
	if err == nil {
		state.Public = &model
		if state.Routes, err = cat.AdminUpstreams(ctx, operator, modelID); err != nil {
			return state, err
		}
		if state.Routing, err = cat.RoutingPolicy(ctx, modelID); err != nil {
			return state, err
		}
		if err = db.Model(&catalog.CatalogChange{}).Where("operator_id=? AND resource_id=? AND kind IN ? AND state IN ('announcing','announced')", operator, modelID, []string{"model", catalog.ModelPricingChangeKind}).Order("id").Pluck("fingerprint", &state.PendingModelChange).Error; err != nil {
			return state, err
		}
	}
	flags, err := (modelFlagScope{operator: operator}).states(db, []string{modelID})
	if err != nil {
		return state, err
	}
	state.Listing = flags[modelFlagKey{ModelID: modelID}]
	scopes := []string{(catalog.PriceScope{Kind: "retail", SellerID: operator}).Key()}
	if len(buyers) > 0 {
		allowed, err := modelFlagBuyers(db, operator, buyers)
		if err != nil {
			return state, err
		}
		auths, err := (modelFlagScope{operator: operator, buyers: buyers}).states(db, []string{modelID})
		if err != nil {
			return state, err
		}
		for _, buyer := range buyers {
			child := onboardingChildState{ID: buyer, Direct: allowed[buyer], Authorization: auths[modelFlagKey{ModelID: modelID, BuyerID: buyer}]}
			if child.Direct {
				row, err := a.Organization.GetOperator(ctx, db, buyer)
				if err != nil && !errors.Is(err, organization.ErrNotFound) {
					return state, err
				}
				child.Name = row.Name
				listings, err := (modelFlagScope{operator: buyer}).states(db, []string{modelID})
				if err != nil {
					return state, err
				}
				child.Listing = listings[modelFlagKey{ModelID: modelID}]
				scopes = append(scopes, (catalog.PriceScope{Kind: "supply", SellerID: operator, BuyerID: buyer}).Key())
			}
			state.Children = append(state.Children, child)
		}
	}
	state.Books, err = readOnboardingBooks(db, scopes, modelID, reviewedAt)
	return state, err
}

func readOnboardingBooks(db *gorm.DB, scopes []string, modelID string, reviewedAt time.Time) (map[string]onboardingBookState, error) {
	var rows []struct{ Definition json.RawMessage }
	err := db.Raw(`
SELECT definition FROM tokenhub_model_price_versions
WHERE scope_key IN ? AND public_model_id IN ? AND
 (effective_at>? OR id IN (
   SELECT DISTINCT ON (scope_key,public_model_id,layer) id FROM tokenhub_model_price_versions
   WHERE scope_key IN ? AND public_model_id IN ? AND effective_at<=?
   ORDER BY scope_key,public_model_id,layer,effective_at DESC,id DESC
 ))
ORDER BY public_model_id='*',effective_at DESC,id DESC`, scopes, []string{modelID, "*"}, reviewedAt, scopes, []string{modelID, "*"}, reviewedAt).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	states := make(map[string]onboardingBookState, len(scopes))
	for _, row := range rows {
		var price catalog.PriceVersion
		if err = json.Unmarshal(row.Definition, &price); err != nil {
			return nil, err
		}
		book := states[price.Scope.Key()]
		book.Versions = append(book.Versions, price)
		states[price.Scope.Key()] = book
	}
	for key, book := range states {
		if current := book.current(reviewedAt); current != nil {
			if book.Automatic, err = onboardingPriceOrigins(db, current.ID); err != nil {
				return nil, err
			}
			states[key] = book
		}
	}
	return states, nil
}
