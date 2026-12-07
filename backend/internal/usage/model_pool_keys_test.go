package usage

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

func TestPostgresKeyModelPoolsResolveSameNameAndPreserveLegacyKeys(t *testing.T) {
	f := setup(t, "20", nil)
	ctx := t.Context()
	pool, err := f.cat.SaveModelPool(ctx, f.operator, catalog.ModelPool{Name: "Second pool", Description: "Synthetic test"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	keySettings := KeyInput{Name: "Second application", PoolID: pool.ID, Period: ledger.Month, Timezone: "UTC"}
	if _, err = f.s.CreateKey(ctx, f.customer, uuid.NewString(), keySettings); !errors.Is(err, ErrModelNotAllowed) {
		t.Fatal("created a key in an unlisted pool", err)
	}
	if err = f.cat.SetPoolListing(ctx, f.operator, pool.ID, true, 0); err != nil {
		t.Fatal(err)
	}
	model, err := f.cat.PublicModel(ctx, "public-model")
	if err != nil {
		t.Fatal(err)
	}
	model.ID, model.PoolID, model.Identity, model.Version, model.Enabled = uuid.NewString(), pool.ID, "second-provider-identity", 0, false
	if err = f.cat.SavePublicModel(ctx, f.operator, model, 0); err != nil {
		t.Fatal(err)
	}
	upstream := catalog.UpstreamModel{ID: uuid.NewString(), PublicModelID: model.ID, Identity: model.Identity, ProviderID: "provider",
		Provider: "openai", Model: "second-upstream", CredentialID: "credential", Capabilities: model.Capabilities, Enabled: true, Healthy: true}
	if err = f.cat.SaveUpstream(ctx, f.operator, upstream, 0); err != nil {
		t.Fatal(err)
	}
	if err = f.cat.SetPublicModelEnabled(ctx, f.operator, model.ID, true, 1); err != nil {
		t.Fatal(err)
	}
	price := catalog.PriceVersion{ID: uuid.NewString(), Scope: catalog.PriceScope{Kind: "retail", SellerID: f.operator}, ModelID: model.ID,
		Layer: "regular", EffectiveAt: time.Now().Add(-time.Minute), Published: true, Rule: catalog.PriceRule{Mode: "manual", Components: []catalog.ComponentRate{
			{Key: "input", Unit: "token", Per: "1", Rate: "0.002"}, {Key: "output", Unit: "token", Per: "1", Rate: "0.002"}, {Key: "cache", Unit: "token", Per: "1", Rate: "0.002"},
		}}}
	if err = f.cat.PublishPrice(ctx, f.operator, price, func(ctx context.Context, tx *gorm.DB, _ catalog.PriceVersion) error {
		_, err := f.coop.Coverage(ctx, tx, f.operator, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	keySettings.ModelIDs = []string{model.CallName}
	second, err := f.s.CreateKey(ctx, f.customer, uuid.NewString(), keySettings)
	if err != nil || second.Key.ModelPoolID() != pool.ID || f.key.Key.ModelPoolID() != catalog.DefaultModelPoolID {
		t.Fatal("incorrect key scope", second.Key.PoolID, f.key.Key.PoolID, err)
	}
	for _, tc := range []struct {
		key         Key
		model, line string
	}{
		{f.key.Key, "public-model", "upstream"}, {second.Key, model.ID, upstream.ID},
	} {
		row, created, err := f.s.Admit(ctx, tc.key, uuid.NewString(), request(t, false))
		var candidates []catalog.UpstreamModel
		if err != nil || !created || row.ModelID != tc.model || row.CallName() != model.CallName ||
			json.Unmarshal(row.Candidates, &candidates) != nil || len(candidates) != 1 || candidates[0].ID != tc.line {
			t.Fatal("admission crossed a model pool", row.ModelID, row.CallName(), candidates, err)
		}
	}
	keySettings.ModelIDs = []string{model.ID}
	if _, err = f.s.CreateKey(ctx, f.customer, uuid.NewString(), keySettings); !errors.Is(err, ErrModelNotAllowed) {
		t.Fatal("accepted an internal model identifier in a customer whitelist", err)
	}
	keySettings.ModelIDs = []string{}
	empty, err := f.s.CreateKey(ctx, f.customer, uuid.NewString(), keySettings)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = f.s.Admit(ctx, empty.Key, uuid.NewString(), request(t, false)); !errors.Is(err, ErrModelNotAllowed) {
		t.Fatal("an empty whitelist was treated as unrestricted", err)
	}
	keySettings.PoolID = catalog.DefaultModelPoolID
	if _, err = f.s.UpdateKey(ctx, f.customer, second.Key.ID, second.Key.Version, keySettings); !errors.Is(err, ErrKey) {
		t.Fatal("updated the bound model pool of an existing key", err)
	}
	if err = f.db.Transaction(func(tx *gorm.DB) error {
		listed, err := f.s.ListPartnerKeys(ctx, tx, f.customer, time.Time{}, "", 100)
		if err != nil {
			return err
		}
		if len(listed) != 1 || listed[0].ID != f.key.Key.ID {
			t.Fatal("partner list included a key from another pool")
		}
		if _, err = f.s.SetPartnerKeyState(ctx, tx, f.customer, second.Key.ID, "disabled"); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatal("partner modified a key from another pool", err)
		}
		if _, err = f.s.RotatePartnerKey(ctx, tx, f.customer, second.Key.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatal("partner rotated a key from another pool", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = f.cat.SetPublicModelEnabled(ctx, f.operator, model.ID, false, 2); err != nil {
		t.Fatal(err)
	}
	if _, _, err = f.s.Admit(ctx, second.Key, uuid.NewString(), request(t, false)); !errors.Is(err, catalog.ErrModelNotVisible) {
		t.Fatal("a disabled member fell back to the same name in another pool", err)
	}
}
