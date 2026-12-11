package catalog

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

func TestPostgresSupplierConnectionDeletionKeepsHistoryAndAlternateRoutes(t *testing.T) {
	store := newCommerceTestStore(t)
	seedCommerceModel(t, store)
	ctx := t.Context()
	const actor, key, alternateKey = "platform", "credential", "alternate-key"
	const targetRoute, legacyRoute, alternateRoute = "upstream", "legacy-route", "alternate-route"
	const targetSupplier, alternateSupplier = "target-supplier", "alternate-supplier"
	if _, err := store.SaveCredential(ctx, actor, alternateKey, "provider", "Alternate", "alternate-fixture-secret", true, 0); err != nil {
		t.Fatal(err)
	}
	capabilities := []modelruntime.Capability{commerceTestCapability()}
	for _, supplier := range []SupplierModel{
		{ID: targetSupplier, Model: "target-model", CredentialID: key, Provider: "openai", Enabled: true, Capabilities: capabilities},
		{ID: alternateSupplier, Model: "alternate-model", CredentialID: alternateKey, Provider: "openai", Enabled: true, Capabilities: capabilities},
	} {
		if err := store.SaveSupplierModel(ctx, actor, supplier, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveRouteConfiguration(ctx, actor, RouteConfiguration{PublicModelID: "model", Bindings: []RouteBinding{
		{ID: targetRoute, SupplierModelID: targetSupplier, Enabled: true},
		{ID: alternateRoute, SupplierModelID: alternateSupplier, Enabled: true},
	}}, 0); err != nil {
		t.Fatal(err)
	}
	const exclusiveModel, identity = "legacy-public-model", "legacy-public-model@revision"
	if err := store.SavePublicModel(ctx, actor, PublicModel{ID: exclusiveModel, Identity: identity, Capabilities: capabilities}, 0); err != nil {
		t.Fatal(err)
	}
	legacy := UpstreamModel{ID: legacyRoute, PublicModelID: exclusiveModel, Identity: identity, ProviderID: "provider",
		Provider: "openai", CredentialID: key, Model: "legacy-model", Enabled: true, Healthy: true, Capabilities: capabilities}
	if err := store.SaveUpstream(ctx, actor, legacy, 0); err != nil {
		t.Fatal(err)
	}
	preview, err := store.PreviewSupplierConnectionDeletion(ctx, actor, key)
	if err != nil {
		t.Fatal(err)
	}
	if preview.SupplierModelCount != 1 || preview.RouteCount != 2 || preview.PublicModelCount != 2 || preview.PendingRequestCount != 0 ||
		preview.PublicModels[0].ID != exclusiveModel || preview.PublicModels[0].RemainingRoutes != 0 ||
		preview.PublicModels[1].ID != "model" || preview.PublicModels[1].RemainingEnabledRoutes != 1 {
		t.Fatalf("unexpected preview: %+v", preview)
	}

	// Claim a dispatch in an open transaction so deletion has to wait for
	// that lease to become visible before deciding whether it can continue.
	claimCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	const attempt, request = "existing-attempt", "existing-request"
	claimed, release := make(chan struct{}), make(chan struct{})
	claimDone := make(chan error, 1)
	go func() {
		claimDone <- store.DB.WithContext(claimCtx).Transaction(func(tx *gorm.DB) error {
			if err := store.WithDB(tx).ClaimRoute(claimCtx, targetRoute, attempt, request, time.Now().Add(time.Minute)); err != nil {
				return err
			}
			close(claimed)
			select {
			case <-release:
				return nil
			case <-claimCtx.Done():
				return claimCtx.Err()
			}
		})
	}()
	select {
	case <-claimed:
	case err := <-claimDone:
		t.Fatal(err)
	case <-claimCtx.Done():
		t.Fatal(claimCtx.Err())
	}
	deletionDone := make(chan error, 1)
	go func() {
		_, err := store.DeleteSupplierConnection(claimCtx, actor, key, preview.ConfirmationToken)
		deletionDone <- err
	}()
	select {
	case err := <-deletionDone:
		t.Fatalf("deletion passed the active dispatch transaction: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-claimDone; err != nil {
		t.Fatal(err)
	}
	if err := <-deletionDone; !errors.Is(err, ErrSupplierConnectionInUse) {
		t.Fatalf("deletion should be blocked by the committed lease: %v", err)
	}
	blocked, err := store.PreviewSupplierConnectionDeletion(ctx, actor, key)
	if err != nil || blocked.PendingRequestCount != 1 || blocked.ConfirmationToken != preview.ConfirmationToken {
		t.Fatalf("dispatch should block an otherwise current confirmation: %+v %v", blocked, err)
	}
	if err := store.ObserveRoute(ctx, attempt, modelruntime.Result{State: "completed"}); err != nil {
		t.Fatal(err)
	}
	before, err := store.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeleteSupplierConnection(ctx, actor, key, preview.ConfirmationToken); err != nil {
		t.Fatal(err)
	}
	if after, err := store.Revision(ctx); err != nil || after != before+1 {
		t.Fatalf("deletion did not advance the catalog exactly once: %d %d %v", before, after, err)
	}
	if _, err := store.SupplierConnection(ctx, actor, key); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("deleted key remains visible: %v", err)
	}
	if _, err := store.SupplierModel(ctx, targetSupplier); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("deleted supplier model remains visible: %v", err)
	}
	if credential, err := store.ResolveCredential(ctx, alternateRoute, alternateKey); err != nil || credential.ID != alternateKey {
		t.Fatalf("alternate credential cannot resolve: %s %v", credential.ID, err)
	}
	for _, id := range []string{targetRoute, legacyRoute} {
		if err := store.ClaimRoute(ctx, id, "new-attempt", "new-request", time.Now().Add(time.Minute)); !errors.Is(err, ErrRouteUnavailable) {
			t.Fatalf("old admission could not skip removed route %s: %v", id, err)
		}
	}
	var lease routeLease
	if err := store.DB.Take(&lease, "attempt_id=?", attempt).Error; err != nil || lease.FinishedAt == nil {
		t.Fatalf("historical lease did not survive deletion: %+v %v", lease, err)
	}
	var retained []UpstreamModel
	retained, err = store.upstreams(ctx, "model")
	if err != nil || len(retained) != 2 || retained[1].ID != targetRoute || !retained[1].Detached || retained[1].CredentialID != "" || retained[1].SupplierModelID != "" {
		t.Fatalf("referenced route did not lose its live binding: %+v %v", retained, err)
	}
	if removed, err := store.upstreams(ctx, exclusiveModel); err != nil || len(removed) != 0 {
		t.Fatalf("unreferenced legacy route was retained: %+v %v", removed, err)
	}
	if model, err := store.PublicModel(ctx, exclusiveModel); err != nil || model.ID != exclusiveModel {
		t.Fatalf("public model record was removed: %+v %v", model, err)
	}
	if view, err := store.AdminRouting(ctx, actor, "model"); err != nil || len(view.Health) != 0 || view.Policy.Version != 2 {
		t.Fatalf("routing view still includes retired health or has an obsolete edit version: %+v %v", view, err)
	}
	if err := store.SaveUpstream(ctx, actor, legacy, 0); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("a route was recreated with the deleted key: %v", err)
	}
}

func TestPostgresSupplierConnectionDeletionRejectsConfirmationForRecreatedLegacyKey(t *testing.T) {
	store := newCommerceTestStore(t)
	ctx := t.Context()
	const actor, id = "platform", "legacy-key"
	create := func() {
		t.Helper()
		if _, err := store.SaveCredential(ctx, actor, id, "provider", "Legacy", "fixture-secret", true, 0); err != nil {
			t.Fatal(err)
		}
	}
	create()
	preview, err := store.PreviewSupplierConnectionDeletion(ctx, actor, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeleteSupplierConnection(ctx, actor, id, preview.ConfirmationToken); err != nil {
		t.Fatal(err)
	}
	create()
	if _, err := store.DeleteSupplierConnection(ctx, actor, id, preview.ConfirmationToken); !errors.Is(err, ErrCatalogVersion) {
		t.Fatalf("old confirmation applied to a new credential: %v", err)
	}
}

func TestPostgresRouteConfigurationCanDetachLegacyMissingCredential(t *testing.T) {
	store := newCommerceTestStore(t)
	seedCommerceModel(t, store)
	ctx := t.Context()
	if err := store.DB.Exec("DELETE FROM tokenhub_provider_credentials WHERE id='credential'").Error; err != nil {
		t.Fatal(err)
	}
	if err := store.SaveRouteConfiguration(ctx, "platform", RouteConfiguration{PublicModelID: "model"}, 0); err != nil {
		t.Fatalf("could not detach an existing route with a missing credential: %v", err)
	}
	if routes, err := store.AdminUpstreams(ctx, "platform", "model"); err != nil || len(routes) != 0 {
		t.Fatalf("orphaned route remains attached: %+v %v", routes, err)
	}
}

func TestPostgresSupplierConnectionDeletionRejectsChangedLegacyDirectory(t *testing.T) {
	store := newCommerceTestStore(t)
	seedCommerceModel(t, store)
	ctx := t.Context()
	const actor, id = "platform", "credential"
	row := SupplierConnectionModel{Adapter: "openai", Model: "manual-model", SourceModel: "manual-model", Source: "manual", CapabilitySource: "manual",
		Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
	if err := store.AddSupplierConnectionModels(ctx, actor, id, []SupplierConnectionModel{row}); err != nil {
		t.Fatal(err)
	}
	before, err := store.PreviewSupplierConnectionDeletion(ctx, actor, id)
	if err != nil || before.DirectoryModelCount != 1 {
		t.Fatalf("legacy preview omitted the directory entry: %+v %v", before, err)
	}
	row.Capabilities[0].Operation = modelruntime.Responses
	if err := store.AddSupplierConnectionModels(ctx, actor, id, []SupplierConnectionModel{row}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeleteSupplierConnection(ctx, actor, id, before.ConfirmationToken); !errors.Is(err, ErrCatalogVersion) {
		t.Fatalf("updated legacy directory accepted an old confirmation: %v", err)
	}
	after, err := store.PreviewSupplierConnectionDeletion(ctx, actor, id)
	if err != nil || after.DirectoryModelCount != before.DirectoryModelCount || after.ConfirmationToken == before.ConfirmationToken {
		t.Fatalf("same-size directory edit should change the confirmation: %+v %v", after, err)
	}
}
