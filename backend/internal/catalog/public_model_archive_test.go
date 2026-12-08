package catalog

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestPostgresModelArchiveKeepsNameConfigurationAndAcceptedRoutes(t *testing.T) {
	store := newCommerceTestStore(t)
	seedCommerceModel(t, store)
	ctx := t.Context()
	const actor, id = "platform", "model"
	if err := store.SetListing(ctx, actor, id, true, 0); err != nil {
		t.Fatal(err)
	}
	controller, now, _ := testController(t, store, actor)
	scope := PriceScope{Kind: "retail", SellerID: actor}
	price := priceAt("archived-history", scope, now.Add(-time.Hour), "1")
	if err := store.PublishPrice(ctx, actor, price, controller.ValidateCoverage); err != nil {
		t.Fatal(err)
	}
	r, err := modelruntime.DecodeProtocol(uuid.NewString(), modelruntime.Chat, []byte(`{"model":"model","messages":[{"role":"user","content":"hi"}],"max_tokens":10}`))
	if err != nil {
		t.Fatal(err)
	}
	routes, err := store.Routes(ctx, "official", actor, r)
	if err != nil || len(routes) != 1 {
		t.Fatalf("expected the original candidate before archiving: %v, %v", routes, err)
	}
	before, err := store.PublicModel(ctx, id)
	if err != nil || !before.Enabled || before.ArchiveVersion != 0 {
		t.Fatalf("invalid original model: %+v, %v", before, err)
	}
	if _, err = store.ArchivePublicModel(ctx, "oem", id, 0); !errors.Is(err, ErrCatalogForbidden) {
		t.Fatalf("non-platform archive returned %v", err)
	}
	if _, err = store.RestorePublicModel(ctx, actor, id, 0); !errors.Is(err, ErrCatalogVersion) {
		t.Fatalf("restoring a model that was never archived returned %v", err)
	}

	archived, err := store.ArchivePublicModel(ctx, actor, id, 0)
	if err != nil || archived.ArchivedAt == nil || archived.ArchiveVersion != 1 || archived.Version != before.Version {
		t.Fatalf("archive lost the original technical version: %+v, %v", archived, err)
	}
	if _, err = store.Routes(ctx, "official", actor, r); !errors.Is(err, ErrModelNotVisible) {
		t.Fatalf("an archived name accepted a new request: %v", err)
	}
	if err = store.ClaimRoute(ctx, routes[0].ID, uuid.NewString(), r.ID, now.Add(time.Minute)); err != nil {
		t.Fatalf("an already selected candidate could not be claimed: %v", err)
	}
	quote, err := (PriceResolver{Source: store}).Resolve(ctx, scope, id, *now)
	if err != nil || len(quote.Lineage) == 0 || quote.Lineage[0].VersionID != price.ID {
		t.Fatalf("historical price unavailable: %+v, %v", quote, err)
	}
	active, err := store.AdminModels(ctx, actor)
	if err != nil || len(active) != 0 {
		t.Fatalf("archive leaked into the ordinary admin list: %v, %v", active, err)
	}
	found, err := store.AdminModelsInPoolPage(ctx, actor, DefaultModelPoolID, "model", "", 2, true)
	if err != nil || len(found) != 1 || found[0].ID != id || found[0].ArchivedAt == nil {
		t.Fatalf("archive missing from the selected pool: %+v, %v", found, err)
	}
	public, err := store.PublicCatalog(ctx, actor, *now)
	if err != nil || len(public) != 0 {
		t.Fatalf("archive leaked into the customer catalog: %v, %v", public, err)
	}
	activePrices, err := store.PricingModelsPage(ctx, actor, DefaultModelPoolID, "", "", "", 1)
	if err != nil || len(activePrices) != 0 {
		t.Fatalf("archive leaked into the pricing workspace: %v, %v", activePrices, err)
	}
	summaries, err := store.ModelPoolSummaries(ctx, actor, "", DefaultModelPoolID, "", "", 1)
	if err != nil || len(summaries) != 1 || summaries[0].ModelCount != 0 {
		t.Fatalf("archive counted as an active model: %v, %v", summaries, err)
	}
	names, err := store.ResolvePoolModelIDs(ctx, DefaultModelPoolID, []string{id})
	if err != nil || len(names) != 1 || names[0] != id {
		t.Fatalf("saved Key name reference lost its identity: %v, %v", names, err)
	}
	existing, err := store.CreatePublicModelDrafts(ctx, actor, DefaultModelPoolID, []string{id})
	if err != nil || len(existing) != 1 || existing[0].ID != id || existing[0].Status != "archived" {
		t.Fatalf("batch did not recognize the archived call name: %v, %v", existing, err)
	}
	second, err := store.SaveModelPool(ctx, actor, ModelPool{Name: "Another pool"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	created, err := store.CreatePublicModelDrafts(ctx, actor, second.ID, []string{id})
	if err != nil || len(created) != 1 || created[0].ID == id || created[0].Status != "created" {
		t.Fatalf("archive reserved a name in another pool: %v, %v", created, err)
	}
	if err = store.SetPublicModelEnabled(ctx, actor, id, true, before.Version); !errors.Is(err, ErrPublicModelArchived) {
		t.Fatalf("an archived model accepted the availability command: %v", err)
	}
	if err = store.SavePublicModel(ctx, actor, before, before.Version); !errors.Is(err, ErrPublicModelArchived) {
		t.Fatalf("an archived model accepted a configuration edit: %v", err)
	}
	if _, err = controller.SchedulePrice(ctx, actor, priceAt("after-archive", scope, now.Add(time.Minute), "2"), ""); !errors.Is(err, ErrPublicModelArchived) {
		t.Fatalf("an archived model accepted a new price plan: %v", err)
	}
	if _, err = store.RestorePublicModel(ctx, actor, id, 0); !errors.Is(err, ErrCatalogVersion) {
		t.Fatalf("stale lifecycle version accepted: %v", err)
	}

	restored, err := store.RestorePublicModel(ctx, actor, id, archived.ArchiveVersion)
	if err != nil || restored.ArchivedAt != nil || restored.Enabled ||
		restored.ID != before.ID || restored.CallName != before.CallName || restored.PoolID != before.PoolID ||
		restored.ArchiveVersion != 2 || restored.Version != before.Version+1 ||
		!reflect.DeepEqual(restored.Capabilities, before.Capabilities) || !reflect.DeepEqual(restored.Billing, before.Billing) {
		t.Fatalf("restore changed the recorded model or reopened it: %+v, %v", restored, err)
	}
	if err = store.SetPublicModelEnabled(ctx, actor, id, true, before.Version); !errors.Is(err, ErrCatalogVersion) {
		t.Fatalf("a pre-archive confirmation reopened the model: %v", err)
	}
	if err = store.SetPublicModelEnabled(ctx, actor, id, true, restored.Version); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Routes(ctx, "official", actor, r)
	if err != nil || len(reopened) != 1 || reopened[0].ID != routes[0].ID {
		t.Fatalf("explicit reopening did not use the original route: %v, %v", reopened, err)
	}
}

func TestPostgresModelArchiveKeepsScheduledChanges(t *testing.T) {
	for _, scenario := range []struct {
		name, kind    string
		restoreBefore bool
	}{
		{"apply while archived", "model", false},
		{"model change after restore", "model", true},
		{"billing and price after restore", ModelPricingChangeKind, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			store := newCommerceTestStore(t)
			seedCommerceModel(t, store)
			ctx := t.Context()
			const actor, id = "platform", "model"
			controller, now, _ := testController(t, store, actor)
			model, err := store.PublicModel(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			at := now.Add(10 * time.Minute).Truncate(time.Microsecond)
			var plan CatalogChange
			switch scenario.kind {
			case "model":
				model.OfficialProvider, model.OfficialModel = "openai", "example-model"
				plan, err = controller.SchedulePublicModel(ctx, actor, model, model.Version, at, "scheduled before archive")
			case ModelPricingChangeKind:
				book := combinedRateBook("scheduled-before-archive", "input", "2", at)
				book.Rule.Components = append(book.Rule.Components, ComponentRate{Key: "cache", Unit: "token", Per: "1000000", Rate: "1"})
				plan, err = controller.PublishModelPricing(ctx, actor, ModelPricingPublication{
					ModelID: id, ExpectedVersion: model.Version, Operations: []modelruntime.Operation{modelruntime.Chat}, EffectiveAt: at,
					Billing: modelruntime.DefaultBilling(modelruntime.Chat),
					Prices:  []PriceVersion{book},
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			archived, err := store.ArchivePublicModel(ctx, actor, id, 0)
			if err != nil {
				t.Fatal(err)
			}
			version := archived.Version
			if scenario.restoreBefore {
				restored, err := store.RestorePublicModel(ctx, actor, id, archived.ArchiveVersion)
				if err != nil {
					t.Fatal(err)
				}
				version = restored.Version
			}
			var queued CatalogChange
			if err = store.DB.WithContext(ctx).Take(&queued, "id=?", plan.ID).Error; err != nil {
				t.Fatal(err)
			}
			if queued.State != plan.State || queued.Fingerprint != plan.Fingerprint || !queued.EffectiveAt.Equal(plan.EffectiveAt) || queued.ExpectedVersion != version {
				t.Fatalf("archive cycle replaced or invalidated the scheduled terms: %+v", queued)
			}

			*now = at
			if _, err = controller.Run(ctx, 20); err != nil {
				t.Fatal(err)
			}
			applied, err := store.PublicModel(ctx, id)
			if err != nil || applied.Version != version+1 || (applied.ArchivedAt == nil) != scenario.restoreBefore || scenario.restoreBefore && applied.Enabled {
				t.Fatalf("scheduled configuration did not preserve lifecycle state: %+v, %v", applied, err)
			}
			if err = store.DB.WithContext(ctx).Take(&queued, "id=?", plan.ID).Error; err != nil || queued.State != "applied" {
				t.Fatalf("expected the scheduled change to complete: %+v, %v", queued, err)
			}
			if scenario.kind == "model" && (applied.OfficialProvider != "openai" || applied.OfficialModel != "example-model") {
				t.Fatalf("pending metadata was not applied: %+v", applied)
			}
			if scenario.kind == ModelPricingChangeKind {
				price, err := (PriceResolver{Source: store}).Resolve(ctx, PriceScope{Kind: "retail", SellerID: actor}, id, at)
				if err != nil || len(price.Lineage) == 0 || price.Lineage[0].VersionID != "scheduled-before-archive" {
					t.Fatalf("pending price was not applied: %+v, %v", price, err)
				}
			}
		})
	}
}

func TestPostgresBillingEditRespectsModelRestore(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		scheduled bool
	}{
		{"save immediately", false},
		{"schedule again", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			store := newCommerceTestStore(t)
			seedCommerceModel(t, store)
			ctx := t.Context()
			const actor, id = "platform", "model"
			controller, now, _ := testController(t, store, actor)
			original, err := store.PublicModel(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			original.OfficialProvider, original.OfficialModel = "openai", "planned-reference"
			at := now.Add(time.Minute).Truncate(time.Microsecond)
			plan, err := controller.SchedulePublicModel(ctx, actor, original, original.Version, at, "scheduled before archive")
			if err != nil {
				t.Fatal(err)
			}

			archived, err := store.ArchivePublicModel(ctx, actor, id, original.ArchiveVersion)
			if err != nil {
				t.Fatal(err)
			}
			archivedBilling, err := store.PreparedBillingModel(ctx, archived)
			if err != nil || archivedBilling.ArchiveVersion != archived.ArchiveVersion || archivedBilling.ArchivedAt == nil ||
				!archivedBilling.ArchivedAt.Equal(*archived.ArchivedAt) {
				t.Fatalf("preparing archived billing lost its lifecycle state: %+v, %v", archivedBilling, err)
			}

			restored, err := store.RestorePublicModel(ctx, actor, id, archived.ArchiveVersion)
			if err != nil {
				t.Fatal(err)
			}
			edited, err := store.PreparedBillingModel(ctx, restored)
			if err != nil || edited.Enabled || edited.ArchiveVersion != restored.ArchiveVersion || edited.ArchivedAt != nil ||
				edited.OfficialModel != original.OfficialModel {
				t.Fatalf("preparing restored billing changed lifecycle or lost planned metadata: %+v, %v", edited, err)
			}
			var queued CatalogChange
			if err = store.DB.WithContext(ctx).Take(&queued, "id=?", plan.ID).Error; err != nil {
				t.Fatal(err)
			}
			if queued.Fingerprint != plan.Fingerprint || !queued.EffectiveAt.Equal(plan.EffectiveAt) {
				t.Fatalf("preparing billing changed an existing plan: %+v", queued)
			}

			profile := modelruntime.DefaultBilling(modelruntime.Chat)
			profile.Input[0].Modality = "text"
			if err = ApplyModelPricingProfile(&edited, []modelruntime.Operation{modelruntime.Chat}, profile); err != nil {
				t.Fatal(err)
			}
			if scenario.scheduled {
				next, err := controller.SchedulePublicModel(ctx, actor, edited, restored.Version, at, "")
				if err != nil || !next.EffectiveAt.Equal(plan.EffectiveAt) {
					t.Fatalf("billing edit was not scheduled at the selected date: %+v, %v", next, err)
				}
				*now = at
				if _, err = controller.Run(ctx, 20); err != nil {
					t.Fatal(err)
				}
			} else if err = store.SavePublicModel(ctx, actor, edited, restored.Version); err != nil {
				t.Fatal(err)
			}
			current, err := store.PublicModel(ctx, id)
			if err != nil || current.Enabled || current.ArchivedAt != nil || current.ArchiveVersion != restored.ArchiveVersion ||
				current.OfficialModel != original.OfficialModel || !reflect.DeepEqual(current.Billing[modelruntime.Chat], profile) {
				t.Fatalf("billing edit reopened the model or lost planned settings: %+v, %v", current, err)
			}
		})
	}
}
