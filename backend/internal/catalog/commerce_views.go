package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math/big"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

type PublicCapability struct {
	Operation       modelruntime.Operation `json:"operation"`
	NativeProtocols []string               `json:"native_protocols,omitempty"`
}
type PublicPriceComponent struct {
	Component      string                   `json:"component"`
	Label          string                   `json:"label,omitempty"`
	AmountATG      string                   `json:"amount_atg"`
	Per            string                   `json:"per"`
	Unit           string                   `json:"unit"`
	ContextTiers   []PublicContextPriceTier `json:"context_tiers,omitempty"`
	WorkdayWindows []PublicWorkdayWindow    `json:"workday_windows,omitempty"`
}
type PublicContextPriceTier struct {
	AboveInputTokens int64  `json:"above_input_tokens"`
	AmountATG        string `json:"amount_atg"`
}
type PublicCatalogModel struct {
	ID              string                 `json:"id"`
	Name            string                 `json:"name"`
	InternalID      string                 `json:"-"`
	PoolID          string                 `json:"-"`
	Status          string                 `json:"status"`
	Capabilities    []PublicCapability     `json:"capabilities"`
	Prices          []PublicPriceComponent `json:"prices"`
	UpcomingChanges []PublicCatalogChange  `json:"upcoming_changes,omitempty"`
	CallModes       []PublicCallMode       `json:"-"`
}

// PublicCallMode is an actual, priced customer protocol and stream mode.
type PublicCallMode struct {
	Operation modelruntime.Operation
	Protocol  string
	Streaming bool
}

// PublicCatalog contains retail prices and public limits only. Provider routes,
// keys, supplier costs and verification evidence are never included.
func (s CommerceCatalog) PublicCatalog(ctx context.Context, operator string, at time.Time, modelIDs ...string) ([]PublicCatalogModel, error) {
	return s.publicCatalog(ctx, operator, "", at, 0, modelIDs)
}

func (s CommerceCatalog) PublicCatalogPreviewInPool(ctx context.Context, operator, poolID string, at time.Time) ([]PublicCatalogModel, error) {
	if poolID == "" {
		return nil, ErrInvalidInput
	}
	return s.publicCatalog(ctx, operator, poolID, at, 3, nil)
}

func (s CommerceCatalog) PublicCatalogInPool(ctx context.Context, operator, poolID string, at time.Time, modelIDs ...string) ([]PublicCatalogModel, error) {
	if poolID == "" {
		return nil, ErrInvalidInput
	}
	if modelIDs != nil && len(modelIDs) == 0 {
		return []PublicCatalogModel{}, nil
	}
	return s.publicCatalog(ctx, operator, poolID, at, 0, modelIDs)
}

func (s CommerceCatalog) publicCatalog(ctx context.Context, operator, poolID string, at time.Time, limit int, modelIDs []string) ([]PublicCatalogModel, error) {
	models, e := s.publicDirectoryInPool(ctx, operator, poolID, modelIDs, limit, "")
	if e != nil {
		return nil, e
	}
	views, err := s.publicCatalogViews(ctx, operator, at, models, false)
	if poolID != "" {
		useModelCallNames(views)
	}
	return views, err
}

// PublicCallablePageInPool seeks by call name before checking prices and routes.
// The whitelist contains internal IDs.
func (s CommerceCatalog) PublicCallablePageInPool(ctx context.Context, operator, poolID string, at time.Time, after string, limit int, modelIDs []string) ([]PublicCatalogModel, error) {
	if poolID == "" {
		return nil, ErrInvalidInput
	}
	out := []PublicCatalogModel{}
	if limit <= 0 || modelIDs != nil && len(modelIDs) == 0 {
		return out, nil
	}
	for len(out) < limit {
		batch := min(limit-len(out), 32)
		models, err := s.publicDirectoryInPool(ctx, operator, poolID, modelIDs, batch, after)
		if err != nil {
			return nil, err
		}
		if len(models) == 0 {
			break
		}
		views, err := s.publicCatalogViews(ctx, operator, at, models, true)
		if err != nil {
			return nil, err
		}
		for _, view := range views {
			if view.Status == "available" && len(view.CallModes) > 0 {
				out = append(out, view)
			}
		}
		if len(models) < batch {
			break
		}
		after = models[len(models)-1].CallName
	}
	useModelCallNames(out)
	return out, nil
}

func useModelCallNames(models []PublicCatalogModel) {
	for i := range models {
		models[i].ID = models[i].Name
		for j := range models[i].UpcomingChanges {
			models[i].UpcomingChanges[j].ModelID = models[i].Name
		}
	}
}

func (s CommerceCatalog) publicCatalogViews(ctx context.Context, operator string, at time.Time, models []PublicModel, detail bool) ([]PublicCatalogModel, error) {
	out := []PublicCatalogModel{}
	for _, m := range models {
		view := PublicCatalogModel{ID: m.ID, InternalID: m.ID, Name: m.CallName, PoolID: m.PoolID, Status: "available", Capabilities: []PublicCapability{}, Prices: []PublicPriceComponent{}}
		if !m.Enabled {
			view.Status = "disabled"
		}
		if !detail {
			changes, err := s.publicChanges(ctx, operator, m, at)
			if err != nil {
				return nil, err
			}
			view.UpcomingChanges = changes
		}
		seen := map[modelruntime.Operation]bool{}
		for _, c := range m.Capabilities {
			if !publicOperation(c.Operation) || seen[c.Operation] {
				continue
			}
			seen[c.Operation] = true
			view.Capabilities = append(view.Capabilities, PublicCapability{Operation: c.Operation})
		}
		price, e := (PriceResolver{Source: s}).Resolve(ctx, PriceScope{Kind: "retail", SellerID: s.PlatformOperatorID}, m.ID, at)
		if e != nil {
			if !errors.Is(e, ErrPriceUnavailable) {
				return nil, e
			}
			if m.Enabled {
				view.Status = "pricing_unavailable"
				if m.CapabilityMode == PublicCapabilitiesFromRoute {
					view.Capabilities = []PublicCapability{}
				}
			}
			out = append(out, view)
			continue
		}
		if m.Enabled {
			var modes *[]PublicCallMode
			if detail {
				modes = &view.CallModes
			}
			capabilities, status, e := s.callableOperations(ctx, m, view.Capabilities, price, at, modes)
			if e != nil {
				return nil, e
			}
			view.Status = status
			if len(capabilities) > 0 {
				view.Capabilities = capabilities
			} else if m.CapabilityMode == PublicCapabilitiesFromRoute {
				view.Capabilities = []PublicCapability{}
			}
		}
		view.Prices, e = publicPriceComponents(m, price)
		if e != nil {
			return nil, e
		}
		out = append(out, view)
	}
	return out, nil
}

func (s CommerceCatalog) callableOperations(ctx context.Context, m PublicModel, offered []PublicCapability, retail ResolvedPrice, at time.Time, modes *[]PublicCallMode) ([]PublicCapability, string, error) {
	upstreams, e := s.eligibleUpstreams(ctx, m, false)
	if e != nil {
		return nil, "", e
	}
	if len(upstreams) == 0 {
		return nil, "route_unavailable", nil
	}
	priced, configured := pricedPublicRoutes(m, upstreams, retail)
	if len(priced) == 0 {
		if configured {
			return nil, "pricing_unavailable", nil
		}
		return nil, "route_unavailable", nil
	}
	if modes != nil {
		*modes = publicCallModes(m, priced)
	}
	var callable []PublicCapability
	messagesOp := messagesOperation(m, priced, false)
	directChat := geminiUsesChat(priced, false)
	for _, operation := range offered {
		available := false
		for _, u := range priced {
			for _, cap := range u.Capabilities {
				if cap.Operation != operation.Operation {
					continue
				}
				available = true
				if cap.Streaming {
					continue
				}
				for _, protocol := range nativeExampleProtocols(m, u, cap.Operation, messagesOp, directChat) {
					if !slices.Contains(operation.NativeProtocols, protocol) {
						operation.NativeProtocols = append(operation.NativeProtocols, protocol)
					}
				}
			}
		}
		if available {
			slices.Sort(operation.NativeProtocols)
			callable = append(callable, operation)
		}
	}
	return callable, "available", nil
}

func pricedPublicRoutes(model PublicModel, upstreams []UpstreamModel, retail ResolvedPrice) ([]UpstreamModel, bool) {
	var priced []UpstreamModel
	configured := false
	for _, upstream := range upstreams {
		var modes []modelruntime.Capability
		for _, cap := range upstream.Capabilities {
			if !publicOperation(cap.Operation) || !upstreamOffers(model.Capabilities, cap.Operation) {
				continue
			}
			configured = true
			if cap.Verified() && capabilityPriced(cap, retail) {
				modes = append(modes, cap)
			}
		}
		if len(modes) > 0 {
			upstream.Capabilities = modes
			priced = append(priced, upstream)
		}
	}
	return priced, configured
}

func publicCallModes(model PublicModel, priced []UpstreamModel) []PublicCallMode {
	messagesFor := map[bool]modelruntime.Operation{
		false: messagesOperation(model, priced, false),
		true:  messagesOperation(model, priced, true),
	}
	directChat := map[bool]bool{
		false: geminiUsesChat(priced, false),
		true:  geminiUsesChat(priced, true),
	}
	seen := map[PublicCallMode]bool{}
	var out []PublicCallMode
	add := func(operation modelruntime.Operation, protocol string, streaming bool) {
		mode := PublicCallMode{Operation: operation, Protocol: protocol, Streaming: streaming}
		if !seen[mode] {
			seen[mode] = true
			out = append(out, mode)
		}
	}
	for _, upstream := range priced {
		for _, cap := range upstream.Capabilities {
			if cap.Streaming && (cap.Operation == modelruntime.Embedding || cap.Operation == modelruntime.Video) {
				continue
			}
			add(cap.Operation, "openai", cap.Streaming)
			for _, protocol := range nativeExampleProtocols(model, upstream, cap.Operation, messagesFor[cap.Streaming], directChat[cap.Streaming]) {
				switch protocol {
				case "anthropic":
					add(modelruntime.Messages, "anthropic", cap.Streaming)
				case "gemini":
					if cap.Operation.IsImage() {
						add(cap.Operation, "gemini", false)
					} else {
						add(modelruntime.Chat, "gemini", cap.Streaming)
					}
				case "elevenlabs":
					if !cap.Streaming {
						add(modelruntime.Speech, "elevenlabs", false)
					}
				}
			}
		}
	}
	return out
}

// A compatible gateway can support several endpoints behind one credential.
func nativeExampleProtocols(m PublicModel, u UpstreamModel, op, messagesOp modelruntime.Operation, chat bool) []string {
	var result []string
	if base := nativeExampleProtocol(m, u, op, messagesOp, chat); base != "" {
		result = append(result, base)
	}
	if op == messagesOp && acceptsTextWire(u, modelruntime.ProtocolAnthropicMessages) && !slices.Contains(result, "anthropic") {
		result = append(result, "anthropic")
	}
	if (op == modelruntime.Chat && chat || op == modelruntime.Responses && !chat) && acceptsTextWire(u, modelruntime.ProtocolGeminiGenerateContent) && !slices.Contains(result, "gemini") {
		result = append(result, "gemini")
	}
	return result
}

// A branded alias may hide the model family; conversely, a Claude or Gemini
// model can be supplied over an OpenAI-compatible connection. Publish only
// the customer protocol, never the supplier identity or endpoint.
func nativeExampleProtocol(m PublicModel, u UpstreamModel, op, messagesOp modelruntime.Operation, directChat bool) string {
	family := modelProtocolFamily(m.CallName, u)
	switch family {
	case "anthropic":
		// Messages uses the existing Responses price when the model offers
		// it, otherwise the Chat price. Advertise that same capability.
		if op == messagesOp {
			return family
		}
	case "gemini":
		if u.Provider == "gemini" && op.IsImage() && !upstreamOffers(m.Capabilities, modelruntime.Chat) && !upstreamOffers(m.Capabilities, modelruntime.Responses) {
			for _, c := range u.Capabilities {
				if c.Operation == op && c.GeminiImageCount() {
					return family
				}
			}
		}
		if op == modelruntime.Chat && directChat || (op == modelruntime.Responses && !directChat) {
			return family
		}
	case "elevenlabs":
		if op == modelruntime.Speech {
			return family
		}
	}
	return ""
}

func modelProtocolFamily(publicID string, u UpstreamModel) string {
	for _, id := range []string{publicID, u.Model} {
		name := strings.ToLower(id[strings.LastIndexByte(id, '/')+1:])
		switch {
		case strings.HasPrefix(name, "claude-"):
			return "anthropic"
		case strings.HasPrefix(name, "gemini-"):
			return "gemini"
		case strings.HasPrefix(name, "eleven_"), strings.HasPrefix(name, "scribe_v"):
			return "elevenlabs"
		}
	}
	return u.Provider
}

func acceptsTextWire(route UpstreamModel, protocol modelruntime.NativeProtocol) bool {
	return protocol == modelruntime.ProtocolAnthropicMessages && route.Provider == "anthropic" ||
		protocol == modelruntime.ProtocolGeminiGenerateContent && route.Provider == "gemini" ||
		slices.Contains(route.NativeProtocols, protocol)
}

func nativeTextOperation(routes []UpstreamModel, protocol modelruntime.NativeProtocol, stream bool) modelruntime.Operation {
	if protocol != modelruntime.ProtocolAnthropicMessages && protocol != modelruntime.ProtocolGeminiGenerateContent {
		return ""
	}
	first, second := modelruntime.Responses, modelruntime.Chat
	if protocol == modelruntime.ProtocolGeminiGenerateContent {
		first, second = second, first
	}
	var fallback modelruntime.Operation
	for _, route := range routes {
		if !acceptsTextWire(route, protocol) {
			continue
		}
		for _, cap := range route.Capabilities {
			if cap.Streaming != stream {
				continue
			}
			if cap.Operation == first {
				return first
			}
			if cap.Operation == second {
				fallback = second
			}
		}
	}
	return fallback
}

func geminiUsesChat(priced []UpstreamModel, stream bool) bool {
	if op := nativeTextOperation(priced, modelruntime.ProtocolGeminiGenerateContent, stream); op != "" {
		return op == modelruntime.Chat
	}
	return hasPublicCall(priced, modelruntime.Chat, stream)
}

// Prefer a native endpoint. Among equivalent choices, Messages uses Responses.
func messagesOperation(model PublicModel, priced []UpstreamModel, stream bool) modelruntime.Operation {
	if op := nativeTextOperation(priced, modelruntime.ProtocolAnthropicMessages, stream); op != "" {
		return op
	}
	for _, route := range priced {
		for _, cap := range route.Capabilities {
			if cap.Operation == modelruntime.Responses && cap.Streaming == stream && supportsResponsesBridge(model.CallName, route, modelruntime.Messages) {
				return modelruntime.Responses
			}
		}
	}
	if hasPublicCall(priced, modelruntime.Chat, stream) {
		return modelruntime.Chat
	}
	return ""
}

func hasPublicCall(priced []UpstreamModel, op modelruntime.Operation, stream bool) bool {
	for _, route := range priced {
		for _, cap := range route.Capabilities {
			if cap.Operation == op && cap.Streaming == stream {
				return true
			}
		}
	}
	return false
}

func capabilityPriced(cap modelruntime.Capability, retail ResolvedPrice) bool {
	retail = activePrice(retail, cap.BillableBounds)
	if checkMeterPrices(retail, cap) != nil {
		return false
	}
	if _, e := retail.EstimateCharge(cap.Billing, cap.BillableBounds); e != nil {
		return false
	}
	return true
}

func (s CommerceCatalog) publicDirectory(ctx context.Context, operator string, modelIDs []string, limit int, after string) ([]PublicModel, error) {
	return s.publicDirectoryInPool(ctx, operator, "", modelIDs, limit, after)
}

func (s CommerceCatalog) publicDirectoryInPool(ctx context.Context, operator, poolID string, modelIDs []string, limit int, after string) ([]PublicModel, error) {
	return s.publicDirectoryQuery(ctx, operator, poolID, modelIDs, limit, after, "")
}

// ComparePublicModel applies the same listing, authorization and visibility
// checks as a single pool. Never expose internal model IDs as call names.
func (s CommerceCatalog) ComparePublicModel(ctx context.Context, operator, callName string, at time.Time) ([]PublicCatalogModel, error) {
	if callName == "" {
		return nil, ErrInvalidInput
	}
	models, err := s.publicDirectoryQuery(ctx, operator, "", nil, 0, "", callName)
	if err != nil {
		return nil, err
	}
	views, err := s.publicCatalogViews(ctx, operator, at, models, false)
	useModelCallNames(views)
	return views, err
}

func (s CommerceCatalog) publicDirectoryQuery(ctx context.Context, operator, poolID string, modelIDs []string, limit int, after, callName string) ([]PublicModel, error) {
	q, err := s.withPoolAuthorization(ctx, s.publicModelRows(ctx), operator, "m.pool_id")
	if err != nil {
		return nil, err
	}
	q = q.Joins("JOIN tokenhub_model_pool_listings l ON l.pool_id=m.pool_id AND l.operator_id=? AND l.enabled", operator).
		Where("m.archived_at IS NULL")
	order := "m.id"
	if callName != "" {
		q = q.Where("m.call_name=? AND m.definition->>'enabled'='true'", callName)
	}
	if poolID != "" {
		q = q.Where("m.pool_id=? AND m.definition->>'enabled'='true'", poolID)
		order = "m.call_name"
	}
	if len(modelIDs) > 0 {
		q = q.Where("m.id IN ?", modelIDs)
	}
	if limit > 0 {
		q = q.Where(order+">?", after).Limit(limit)
	}
	var rows []catalogJSONRow
	if err := q.Order(order).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]PublicModel, 0, len(rows))
	for _, row := range rows {
		model, err := row.publicModel()
		if err != nil {
			return nil, err
		}
		out = append(out, model)
	}
	return out, nil
}
func exactPublicDecimal(value *big.Rat) (string, error) {
	den := new(big.Int).Set(value.Denom())
	two, five := big.NewInt(2), big.NewInt(5)
	twos, fives := 0, 0
	for new(big.Int).Mod(den, two).Sign() == 0 {
		den.Quo(den, two)
		twos++
	}
	for new(big.Int).Mod(den, five).Sign() == 0 {
		den.Quo(den, five)
		fives++
	}
	if den.Cmp(big.NewInt(1)) != 0 {
		return "", ErrInvalidInput
	}
	digits := twos
	if fives > digits {
		digits = fives
	}
	if digits > 512 {
		return "", ErrInvalidInput
	}
	text := value.FloatString(digits)
	if strings.Contains(text, ".") {
		text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	}
	return text, nil
}
func (s CommerceCatalog) AdminModels(ctx context.Context, actor string) ([]PublicModel, error) {
	return s.adminModels(ctx, actor, false)
}

func (s CommerceCatalog) AdminArchivedModels(ctx context.Context, actor string) ([]PublicModel, error) {
	return s.adminModels(ctx, actor, true)
}

func (s CommerceCatalog) adminModels(ctx context.Context, actor string, archived bool) ([]PublicModel, error) {
	if !s.platform(actor) {
		return nil, ErrCatalogForbidden
	}
	query := s.publicModelRows(ctx)
	if archived {
		query = query.Where("m.archived_at IS NOT NULL")
	} else {
		query = query.Where("m.archived_at IS NULL")
	}
	var rows []catalogJSONRow
	if e := query.Order("m.id").Find(&rows).Error; e != nil {
		return nil, e
	}
	out := []PublicModel{}
	for _, row := range rows {
		m, e := row.publicModel()
		if e != nil {
			return nil, e
		}
		out = append(out, m)
	}
	return out, nil
}
func (s CommerceCatalog) AdminUpstreams(ctx context.Context, actor, model string) ([]UpstreamModel, error) {
	if !s.platform(actor) {
		return nil, ErrCatalogForbidden
	}
	rows, err := s.upstreams(ctx, model)
	kept := rows[:0]
	for _, row := range rows {
		if !row.Detached {
			kept = append(kept, row)
		}
	}
	rows = kept
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Priority < rows[j].Priority })
	return rows, err
}

type AuthorizationView struct {
	SellerID      string `json:"seller_id"`
	BuyerID       string `json:"buyer_id"`
	PublicModelID string `json:"public_model_id"`
	Enabled       bool   `json:"enabled"`
	Version       uint64 `json:"version"`
}

func (s CommerceCatalog) Authorizations(ctx context.Context, actor, operator string) ([]AuthorizationView, error) {
	if actor != operator {
		if s.Operators == nil {
			return nil, ErrCatalogForbidden
		}
		child, e := s.Operators.CatalogOperator(ctx, operator)
		if e != nil || child.ParentID != actor {
			return nil, ErrCatalogForbidden
		}
	}
	out := []AuthorizationView{}
	e := s.DB.WithContext(ctx).Table("tokenhub_model_pool_authorizations g").
		Select("g.seller_id,g.buyer_id,m.id AS public_model_id,g.enabled,g.version").
		Joins("JOIN tokenhub_public_models m ON m.pool_id=g.pool_id").
		Where("g.seller_id=? OR g.buyer_id=?", operator, operator).Order("g.seller_id,g.buyer_id,m.id").Scan(&out).Error
	return out, e
}

const credentialViewColumns = "c.id,c.name,c.provider_id,c.fingerprint,c.enabled,c.version"

func (s CommerceCatalog) AdminCredentials(ctx context.Context, platformActor string) ([]CredentialView, error) {
	if platformActor != s.PlatformOperatorID {
		return nil, ErrCatalogForbidden
	}
	out := []CredentialView{}
	e := s.DB.WithContext(ctx).Table("tokenhub_provider_credentials c").Select(credentialViewColumns).Order("c.name,c.provider_id,c.id").Scan(&out).Error
	return out, e
}

type PublicCatalogChange struct {
	ID          string                 `json:"id"`
	Kind        string                 `json:"kind"`
	ModelID     string                 `json:"model_id"`
	EffectiveAt time.Time              `json:"effective_at"`
	Status      string                 `json:"status"`
	Prices      []PublicPriceComponent `json:"prices,omitempty"`
}
type plannedPriceSource struct {
	Base  PriceVersionSource
	Plans []PriceVersion
}

func (p plannedPriceSource) EffectivePriceVersions(ctx context.Context, scope PriceScope, model string, at time.Time) ([]PriceVersion, error) {
	rows, e := p.Base.EffectivePriceVersions(ctx, scope, model, at)
	if e != nil {
		return nil, e
	}
	for _, price := range p.Plans {
		if price.Scope == scope && (price.ModelID == model || price.ModelID == "*") &&
			!slices.ContainsFunc(rows, func(v PriceVersion) bool { return v.ID == price.ID }) {
			rows = append(rows, price)
		}
	}
	return rows, nil
}
func publicPriceComponents(model PublicModel, price ResolvedPrice) ([]PublicPriceComponent, error) {
	out := []PublicPriceComponent{}
	factor, e := price.Factor()
	if e != nil {
		return nil, e
	}
	labels := map[string]string{}
	for _, component := range model.BillingComponents() {
		labels[component.Key] = component.Label
	}
	thresholds := contextPriceThresholds(price.ContextTiers)
	for _, c := range price.Components {
		label, active := labels[c.Key]
		if !active {
			continue
		}
		rate, e := PriceDecimal(c.Rate)
		if e != nil {
			return nil, e
		}
		amount, e := exactPublicDecimal(new(big.Rat).Mul(rate, factor))
		if e != nil {
			return nil, e
		}
		public := PublicPriceComponent{Label: label, Component: c.Key, AmountATG: amount, Per: c.Per, Unit: c.Unit}
		if slices.ContainsFunc(price.ContextTiers, func(tier ContextPriceTier) bool { return tier.Rates[c.Key] != "" }) {
			for _, threshold := range thresholds {
				tierAmount := amount
				if raw, exists := contextRatesAbove(price.ContextTiers, threshold)[c.Key]; exists {
					rate, e := PriceDecimal(raw)
					if e != nil {
						return nil, e
					}
					tierAmount, e = exactPublicDecimal(rate.Mul(rate, factor))
					if e != nil {
						return nil, e
					}
				}
				public.ContextTiers = append(public.ContextTiers, PublicContextPriceTier{AboveInputTokens: threshold, AmountATG: tierAmount})
			}
		}
		for _, win := range price.WorkdayWindows {
			value := amount
			if raw, ok := win.Rates[c.Key]; ok {
				rate, err := PriceDecimal(raw)
				if err != nil {
					return nil, err
				}
				value, err = exactPublicDecimal(rate.Mul(rate, factor))
				if err != nil {
					return nil, err
				}
			}
			public.WorkdayWindows = append(public.WorkdayWindows, PublicWorkdayWindow{Start: win.Start, End: win.End, AmountATG: value, Multiplier: win.Multiplier})
		}
		out = append(out, public)
	}
	return out, nil
}

// PublicChanges exposes effective retail terms only. Supply rates, routing,
// provider identities and technical evidence never enter the customer preview.
func (s CommerceCatalog) PublicChanges(ctx context.Context, operator, model string, at time.Time) ([]PublicCatalogChange, error) {
	models, e := s.publicDirectory(ctx, operator, []string{model}, 0, "")
	if e != nil {
		return nil, e
	}
	if len(models) == 0 {
		return []PublicCatalogChange{}, nil
	}
	return s.publicChanges(ctx, operator, models[0], at)
}

func (s CommerceCatalog) publicChanges(ctx context.Context, operator string, model PublicModel, at time.Time) ([]PublicCatalogChange, error) {
	retail := PriceScope{Kind: "retail", SellerID: s.PlatformOperatorID}
	scopeKeys := []string{retail.Key()}
	var rows []CatalogChange
	// An active regular price can still be hidden by a promotion. Include
	// current versions so their later retail impact can be previewed.
	e := s.DB.WithContext(ctx).Table("tokenhub_catalog_changes c").Select("c.*").
		Joins("JOIN tokenhub_catalog_change_audiences a ON a.change_id=c.id AND a.operator_id=?", operator).
		Where("(c.resource_id IN ? OR c.kind IN ('listing','authorization') AND c.resource_id=? AND c.payload->>'pool_id'=?) AND c.state IN ('announcing','announced','applied')",
			[]string{model.ID, "*"}, model.PoolID, model.PoolID).
		Where("c.kind<>'price' OR ? AND (a.retail_models IS NULL OR a.retail_models @> jsonb_build_array(?::text))", model.Enabled, model.ID).
		Where(`c.effective_at>? OR c.kind='emergency_model_disable' AND c.created_at>? OR
	 c.kind='price' AND c.payload->>'id' IN (SELECT DISTINCT ON (p.scope_key,p.public_model_id,p.layer) p.id
	 FROM tokenhub_model_price_versions p WHERE p.scope_key IN ? AND (p.public_model_id=? OR p.pool_id=?) AND p.effective_at<=?
 AND (p.ends_at IS NULL OR p.ends_at>?) AND p.definition->>'published'='true'
	 ORDER BY p.scope_key,p.public_model_id,p.layer,p.effective_at DESC) OR c.kind='price' AND c.payload->>'official'='true'
	 AND c.payload->>'id'=(SELECT id FROM tokenhub_official_model_prices WHERE public_model_id=? AND effective_at<=? ORDER BY effective_at DESC LIMIT 1)`,
			at, at.Add(-24*time.Hour), scopeKeys, model.ID, model.PoolID, at, at, model.ID, at).
		Order("c.effective_at,c.id").Limit(100).Find(&rows).Error
	if e != nil {
		return nil, e
	}
	out := []PublicCatalogChange{}
	for _, c := range rows {
		v := PublicCatalogChange{ID: c.ID, Kind: c.Kind, ModelID: model.ID, EffectiveAt: c.EffectiveAt, Status: c.State}
		if c.Kind == "price" {
			var price PriceVersion
			if json.Unmarshal(c.Payload, &price) != nil {
				return nil, ErrInvalidInput
			}
			price.Published = true
			impact, e := s.priceImpact(ctx, model, retail, price)
			if e != nil {
				return nil, e
			}
			if impact.ModelID == "" || !impact.EffectiveAt.After(at) {
				continue
			}
			v.EffectiveAt = impact.EffectiveAt
			v.Prices = impact.Prices
		} else if c.Kind == ModelPricingChangeKind {
			if c.ExpectedVersion != model.Version {
				continue
			}
			if model.Enabled {
				v.Prices, e = s.previewModelPricing(ctx, model, retail, c)
				if e != nil {
					return nil, e
				}
			}
		}
		if c.State == "applied" && v.EffectiveAt.After(at) {
			v.Status = "scheduled"
		}
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].EffectiveAt.Before(out[j].EffectiveAt) })
	return out, nil
}

func (s CommerceCatalog) previewModelPricing(ctx context.Context, current PublicModel, retail PriceScope, change CatalogChange) ([]PublicPriceComponent, error) {
	terms, err := change.modelPricingTerms()
	if err != nil {
		return nil, err
	}
	for i := range terms.Prices {
		price := &terms.Prices[i]
		price.EffectiveAt = change.EffectiveAt
		if err = s.validateModelPricingPriceID(ctx, *price); errors.Is(err, ErrCatalogVersion) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
		if err = s.validatePromotionWindow(ctx, *price); errors.Is(err, errPromotionOverlap) {
			// Keep the model notice visible if the plan later needs review.
			return nil, nil
		} else if err != nil {
			return nil, err
		}
	}
	planned := PriceResolver{Source: plannedPriceSource{Base: s, Plans: terms.Prices}}
	if terms.OfficialPrice != nil {
		planned.Source = s.plannedOfficialPriceSource(change, terms)
	}
	after, err := planned.Resolve(ctx, retail, current.ID, change.EffectiveAt)
	if errors.Is(err, ErrPriceUnavailable) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	nextPrices, err := publicPriceComponents(terms.Model, after)
	if err != nil {
		return nil, err
	}
	resolver := PriceResolver{Source: s}
	before, err := resolver.Resolve(ctx, retail, current.ID, change.EffectiveAt)
	if errors.Is(err, ErrPriceUnavailable) {
		return nextPrices, nil
	}
	if err != nil {
		return nil, err
	}
	currentPrices, err := publicPriceComponents(current, before)
	if err != nil {
		return nil, err
	}
	currentTerms, err := priceTerms(current, before, currentPrices)
	if err != nil {
		return nil, err
	}
	nextTerms, err := priceTerms(terms.Model, after, nextPrices)
	if err != nil || maps.Equal(currentTerms, nextTerms) {
		return nil, err
	}
	return nextPrices, nil
}
