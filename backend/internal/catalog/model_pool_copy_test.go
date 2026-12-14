package catalog

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

func TestPostgresCopyModelPoolCopiesOnlyCurrentTechnicalConfiguration(t *testing.T) {
	store := newCommerceTestStore(t)
	ctx, actor := t.Context(), "platform"
	seedCommerceModel(t, store)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	input := PublicModel{
		ID: "routed", CapabilityMode: PublicCapabilitiesFromRoute,
		OfficialProvider: "openai", OfficialModel: "gpt-example",
		Billing: map[modelruntime.Operation]modelruntime.BillingProfile{
			modelruntime.Chat:      modelruntime.DefaultBilling(modelruntime.Chat),
			modelruntime.Responses: {Input: []modelruntime.BillingItem{{Modality: "text", Template: "characters"}}},
		},
	}
	must(store.SavePublicModel(ctx, actor, input, 0))
	for _, id := range []string{"active", "disabled", "removed"} {
		must(store.SaveSupplierModel(ctx, actor, SupplierModel{
			ID: id, CredentialID: "credential", Provider: "openai", Model: "upstream-" + id, Enabled: true,
			Capabilities:      []modelruntime.Capability{{Operation: modelruntime.Chat, Streaming: true}, {Operation: modelruntime.Responses}},
			ReferenceProvider: "openai", ReferenceModel: "gpt-example",
		}, 0))
	}
	config := RouteConfiguration{PublicModelID: input.ID, Strategy: "lowest_latency", Bindings: []RouteBinding{
		{SupplierModelID: "active", Enabled: true}, {SupplierModelID: "disabled"}, {SupplierModelID: "removed"},
	}}
	must(store.SaveRouteConfiguration(ctx, actor, config, 0))
	config.Bindings = config.Bindings[:2]
	must(store.SaveRouteConfiguration(ctx, actor, config, 1))
	routes, err := store.AdminUpstreams(ctx, actor, input.ID)
	must(err)
	must(store.DB.Create(&RouteHealth{UpstreamID: routes[0].ID, Circuit: "open", Epoch: 5}).Error)
	must(store.SavePublicModel(ctx, actor, PublicModel{ID: "archived"}, 0))
	_, err = store.ArchivePublicModel(ctx, actor, "archived", 0)
	must(err)
	must(store.SavePublicModel(ctx, actor, PublicModel{ID: "future-official-price"}, 0))

	must(store.SetPoolListing(ctx, actor, DefaultModelPoolID, true, 0))
	must(store.SetPoolAuthorization(ctx, actor, "oem", DefaultModelPoolID, true, 0))
	now := time.Now().UTC().Truncate(time.Microsecond)
	scope := PriceScope{Kind: "retail", SellerID: actor}
	base := PriceRule{Mode: "manual", Components: []ComponentRate{{Key: "input", Rate: "2", Per: "1", Unit: "token"}}}
	for _, period := range []struct {
		id, provider, source string
		at                   time.Time
	}{
		{"old", "alibaba-cn", VerifiedFirstPartyPricePrefix + "approved-mainland", now.Add(-2 * time.Hour)},
		{"current", "alibaba-cn", "current-directory-rate", now.Add(-time.Hour)},
		{"future", "alibaba", VerifiedFirstPartyPricePrefix + "scheduled-international", now.Add(time.Hour)},
	} {
		must(store.insertOfficialModelPrice(ctx, OfficialModelPrice{
			ID: period.id, ModelID: "model", Provider: period.provider, OfficialModel: "qwen-example", SourceVersion: period.source,
			EffectiveAt: period.at, Rule: base, FactorNumerator: "3", FactorDenominator: "2",
		}))
	}
	must(store.insertOfficialModelPrice(ctx, OfficialModelPrice{
		ID: "only-future", ModelID: "future-official-price", Provider: "alibaba-cn", OfficialModel: "qwen-scheduled",
		SourceVersion: VerifiedFirstPartyPricePrefix + "only-future", EffectiveAt: now.Add(time.Hour), Rule: base, FactorNumerator: "1", FactorDenominator: "1",
	}))
	must(store.insertPriceVersion(ctx, PriceVersion{
		ID: "source-exception", ModelID: "model", Scope: scope, Layer: "regular", EffectiveAt: now.Add(-time.Hour), Published: true, Rule: base,
	}))
	must(store.insertPoolPriceRule(ctx, PriceVersion{
		ID: "source-pool-multiplier", ModelID: "*", PoolID: DefaultModelPoolID, Scope: scope, Layer: "regular",
		EffectiveAt: now.Add(-time.Hour), Published: true, Rule: PriceRule{Multiplier: "1.5"},
	}, 1))
	must(store.DB.Create(&CatalogChange{
		ID: "source-plan", OperatorID: actor, Kind: "listing", ResourceID: DefaultModelPoolID,
		Payload:     []byte(`{"pool_id":"00000000-0000-0000-0000-000000000001","enabled":false}`),
		Fingerprint: "source", EffectiveAt: now.Add(time.Hour), LeadSeconds: 60, ExpectedVersion: 1, State: "announced",
	}).Error)

	if _, err := store.CopyModelPool(ctx, "oem", DefaultModelPoolID, "Forbidden", ""); !errors.Is(err, ErrCatalogForbidden) {
		t.Fatalf("a non-platform operator copied a pool: %v", err)
	}
	pool, err := store.CopyModelPool(ctx, actor, DefaultModelPoolID, " European pool ", "  Technical copy  ")
	must(err)
	if pool.ID == DefaultModelPoolID || pool.Name != "European pool" || pool.Description != "Technical copy" ||
		pool.Version != 1 || pool.ModelCount != 3 || pool.ListingEnabled || pool.ListingVersion != 0 ||
		pool.AuthorizationEnabled || pool.AuthorizationVersion != 0 {
		t.Fatalf("unexpected copy summary: %+v", pool)
	}
	assertCount := func(want int64, table, where string, args ...any) {
		t.Helper()
		var count int64
		must(store.DB.Table(table).Where(where, args...).Count(&count).Error)
		if count != want {
			t.Fatalf("%s count = %d, want %d", table, count, want)
		}
	}
	assertCount(1, "tokenhub_provider_credentials", "1 = 1")
	assertCount(0, poolListingTable, "pool_id = ?", pool.ID)
	assertCount(0, poolAuthorizationTable, "pool_id = ?", pool.ID)
	assertCount(1, "tokenhub_catalog_changes", "kind = 'listing'")
	assertCount(0, "tokenhub_model_price_versions", "pool_id = ?", pool.ID)

	for _, callName := range []string{"model", input.ID} {
		original, err := store.ResolvePoolModel(ctx, DefaultModelPoolID, callName)
		must(err)
		clone, err := store.ResolvePoolModel(ctx, pool.ID, callName)
		must(err)
		if clone.ID == original.ID || clone.PoolID != pool.ID || clone.Version != 1 || clone.ArchiveVersion != 0 {
			t.Fatalf("copied model did not get fresh records: %+v", clone)
		}
		expected := original
		expected.ID, expected.PoolID, expected.Version = clone.ID, clone.PoolID, 1
		if callName == "model" {
			expected.OfficialProvider, expected.OfficialModel = "alibaba-cn", "qwen-example"
		}
		if !reflect.DeepEqual(clone, expected) {
			t.Fatalf("model did not preserve technical configuration: got %+v, want %+v", clone, expected)
		}
		assertCount(0, "tokenhub_model_price_versions", "public_model_id = ?", clone.ID)
		if callName == "model" {
			price, err := store.officialModelPrice(ctx, clone.ID, time.Now().Add(time.Minute), "")
			must(err)
			if price.SourceVersion != "current-directory-rate" || price.ID == "current" || price.ModelID != clone.ID ||
				price.FactorNumerator != "3" || price.FactorDenominator != "2" || !reflect.DeepEqual(price.Rule, base) {
				t.Fatalf("the current official price was not preserved: %+v", price)
			}
			assertCount(1, "tokenhub_official_model_prices", "public_model_id = ?", clone.ID)
			continue
		}
		clonedRoutes, err := store.AdminUpstreams(ctx, actor, clone.ID)
		must(err)
		assertCount(2, "tokenhub_upstreams", "public_model_id = ?", clone.ID)
		assertCount(0, "tokenhub_route_health", "upstream_id IN ?", []string{clonedRoutes[0].ID, clonedRoutes[1].ID})
		for i, actual := range clonedRoutes {
			original := routes[i]
			if actual.ID == original.ID || actual.Version != 1 || actual.PublicModelID != clone.ID {
				t.Fatalf("route reused its source record: %+v", actual)
			}
			original.ID, original.PublicModelID, original.Version = actual.ID, clone.ID, 1
			if !reflect.DeepEqual(actual, original) {
				t.Fatalf("binding lost configuration: got %+v, want %+v", actual, original)
			}
		}
		policy, err := store.RoutingPolicy(ctx, clone.ID)
		must(err)
		if policy.Strategy != config.Strategy || policy.Version != 1 {
			t.Fatalf("unexpected copied policy: %+v", policy)
		}
		policy.Strategy = "priority"
		must(store.SaveRoutingPolicy(ctx, actor, policy, 1))
		originalPolicy, err := store.RoutingPolicy(ctx, input.ID)
		must(err)
		if originalPolicy.Strategy != config.Strategy || originalPolicy.Version != 2 {
			t.Fatalf("changing the copy changed the source: %+v", originalPolicy)
		}
	}
	if _, err := store.ResolvePoolModel(ctx, pool.ID, "archived"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("archived model was copied: %v", err)
	}
	futureOnly, err := store.ResolvePoolModel(ctx, pool.ID, "future-official-price")
	must(err)
	if futureOnly.OfficialProvider != "" || futureOnly.OfficialModel != "" {
		t.Fatalf("the copy used a future official identity: %+v", futureOnly)
	}
	assertCount(0, "tokenhub_official_model_prices", "public_model_id = ?", futureOnly.ID)
}

func TestForwardingOnResolvedPoolRoutes(t *testing.T) {
	store := newCommerceTestStore(t)
	ctx, actor := t.Context(), "platform"
	seedCommerceModel(t, store)
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	fresh, e := store.SaveModelPool(ctx, actor, ModelPool{Name: "New"}, 0)
	must(e)
	if fresh.Forwarding != ForwardStandard {
		t.Fatalf("new pool defaults to %q", fresh.Forwarding)
	}
	update := func(id, mode string) {
		t.Helper()
		p, e := store.ModelPool(ctx, id)
		must(e)
		p.Forwarding = mode
		_, e = store.SaveModelPool(ctx, actor, p, p.Version)
		must(e)
	}
	controller, now, _ := testController(t, store, actor)
	override := func(id, mode string) {
		t.Helper()
		model, e := store.ResolvePoolModel(ctx, id, "model")
		must(e)
		prior := model.Forwarding
		model.Forwarding = mode
		effective := now.Add(2 * time.Minute).Truncate(time.Microsecond)
		_, e = controller.SchedulePublicModel(ctx, actor, model, model.Version, effective, "test model forwarding")
		must(e)
		pending, e := store.ResolvePoolModel(ctx, id, "model")
		must(e)
		if pending.Forwarding != prior {
			t.Fatal("model override applied early")
		}
		*now = effective
		_, e = controller.Run(ctx, 20)
		must(e)
	}
	check := func(id string, direct bool) string {
		t.Helper()
		model, e := store.ResolvePoolModel(ctx, id, "model")
		must(e)
		routes, e := store.eligibleUpstreams(ctx, model, false)
		must(e)
		if len(routes) != 1 || routes[0].Direct != direct || routes[0].PublicModelID != model.ID {
			t.Fatalf("wrong effective mode for %s, model override %q, want direct=%v; got %d routes", id, model.Forwarding, direct, len(routes))
		}
		return routes[0].ID
	}
	update(DefaultModelPoolID, ForwardDirect)
	original := check(DefaultModelPoolID, true)
	override(DefaultModelPoolID, ForwardStandard)
	check(DefaultModelPoolID, false)
	clone, e := store.CopyModelPool(ctx, actor, DefaultModelPoolID, "Clone", "")
	must(e)
	if clone.Forwarding != ForwardDirect || check(clone.ID, false) == original {
		t.Fatal("technical copy lost the pool default or shared a route")
	}
	override(clone.ID, ForwardInherit)
	check(clone.ID, true)
	check(DefaultModelPoolID, false)
	update(clone.ID, ForwardStandard)
	check(clone.ID, false)
	override(clone.ID, ForwardDirect)
	check(clone.ID, true)
	override(DefaultModelPoolID, ForwardInherit)
	if check(DefaultModelPoolID, true) != original {
		t.Fatal("changed route identity")
	}
	t.Log("new=standard; direct pool overridden to standard; clone inherited independently; direct model over standard; original ID preserved")
}

func TestPoolGroupsFilterAndRenameWithoutChangingAccess(t *testing.T) {
	s, ctx := newCommerceTestStore(t), t.Context()
	newPool := func(group, name string) ModelPool {
		t.Helper()
		p, err := s.SaveModelPool(ctx, "platform", ModelPool{Name: name, GroupName: group, Description: "Sample " + name}, 0)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	b, a := newPool("Fast", "Bravo"), newPool("Fast", "Alpha")
	newPool("Other", "Zulu")
	if err := s.SetPoolAuthorization(ctx, "platform", "oem", b.ID, true, 0); err != nil {
		t.Fatal(err)
	}
	page := func(operator, query, cursor string, n int) []ModelPoolSummary {
		t.Helper()
		items, err := s.ModelPoolSummaries(ctx, operator, "", "", query, cursor, n)
		if err != nil {
			t.Fatal(err)
		}
		return items
	}
	first, next := page("platform", "FAST", "", 1), page("platform", "fast", a.ID, 1)
	if len(first) != 1 || len(next) != 1 || first[0].ID != a.ID || next[0].ID != b.ID {
		t.Fatal("wrong group order", first, next)
	}
	a.GroupName = "Other"
	if _, err := s.UpdatePool(ctx, "platform", a, a.Version, true); !errors.Is(err, ErrCatalogVersion) {
		t.Fatal("unexpected merge", err)
	}
	a.GroupName = "Renamed"
	if _, err := s.UpdatePool(ctx, "platform", a, a.Version, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveModelPool(ctx, "platform", b, b.Version); !errors.Is(err, ErrCatalogVersion) {
		t.Fatal("stale write replaced group", err)
	}
	visible := page("oem", "renamed", "", 10)
	if len(page("platform", "Fast", "", 10)) != 0 || len(page("platform", "renamed", "", 10)) != 2 || len(visible) != 1 || visible[0].ID != b.ID || visible[0].Description != b.Description {
		t.Fatal("classification changed access or metadata", visible)
	}
}
