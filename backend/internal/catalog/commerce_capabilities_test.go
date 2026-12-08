package catalog

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

func TestPostgresNewRouteCapabilityKeepsExistingCallsAndRequiresItsOwnPrice(t *testing.T) {
	s := newCommerceTestStore(t)
	ctx := t.Context()
	if err := s.SavePublicModel(ctx, "platform", PublicModel{ID: "model"}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveCredential(ctx, "platform", "credential", "provider", "Catalog test", "synthetic-key", true, 0); err != nil {
		t.Fatal(err)
	}
	for _, op := range []modelruntime.Operation{modelruntime.Chat, modelruntime.Image} {
		supplier := SupplierModel{ID: string(op), CredentialID: "credential", Provider: "openai", Model: "vendor-" + string(op),
			Enabled: true, Capabilities: []modelruntime.Capability{{Operation: op, Streaming: op == modelruntime.Chat}}}
		if err := s.SaveSupplierModel(ctx, "platform", supplier, 0); err != nil {
			t.Fatal(err)
		}
	}
	routes := RouteConfiguration{PublicModelID: "model", Bindings: []RouteBinding{{SupplierModelID: string(modelruntime.Chat), Enabled: true}}}
	if err := s.SaveRouteConfiguration(ctx, "platform", routes, 0); err != nil {
		t.Fatal(err)
	}
	model, err := s.PublicModel(ctx, "model")
	if err != nil || model.CapabilityMode != PublicCapabilitiesFromRoute || len(model.Capabilities) != 1 {
		t.Fatal(model, err)
	}
	if err := s.SetPublicModelEnabled(ctx, "platform", model.ID, true, model.Version); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPoolAuthorization(ctx, "platform", "oem", model.PoolID, true, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPoolListing(ctx, "oem", model.PoolID, true, 0); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	retailScope := PriceScope{Kind: "retail", SellerID: "oem"}
	supplyScope := PriceScope{Kind: "supply", SellerID: "platform", BuyerID: "oem"}
	retail := priceAt("retail-chat", retailScope, at, "10")
	supply := priceAt("supply-chat", supplyScope, at, "4")
	for _, book := range []*PriceVersion{&retail, &supply} {
		book.Rule.Components = append(book.Rule.Components,
			ComponentRate{Key: "output", Unit: "token", Per: "1000000", Rate: "1"},
			ComponentRate{Key: "cache", Unit: "token", Per: "1000000", Rate: "0"})
	}
	// A procurement rate alone cannot activate the image operation for customers.
	supply.Rule.Components = append(supply.Rule.Components, ComponentRate{Key: "output_image_images", Unit: "image", Per: "1", Rate: "1"})
	for _, book := range []PriceVersion{supply, retail} {
		if err := s.PublishPrice(ctx, book.Scope.SellerID, book, func(context.Context, *gorm.DB, PriceVersion) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	chat, err := modelruntime.DecodeProtocol("chat-request", modelruntime.Chat, []byte(`{"model":"model","messages":[{"role":"user","content":"hello"}],"max_tokens":16,"stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Quote(ctx, "oem-brand", "oem", chat, at)
	if err != nil || !first.Billing.Streaming || first.Retail.Lineage[0].VersionID != retail.ID {
		t.Fatal("the original chat price or stream was unavailable", first, err)
	}
	routes.Bindings = append(routes.Bindings, RouteBinding{SupplierModelID: string(modelruntime.Image), Enabled: true})
	if err = s.SaveRouteConfiguration(ctx, "platform", routes, 1); err != nil {
		t.Fatal(err)
	}
	added, err := s.PublicModel(ctx, model.ID)
	if err != nil || len(added.RouteCapabilities) != 2 || len(added.Capabilities) != 2 {
		t.Fatal("the route was not reflected in the model's editable scope", added, err)
	}
	listed, err := s.PublicCatalog(ctx, "oem", at, model.ID)
	if err != nil || len(listed) != 1 || listed[0].Status != "available" || len(listed[0].Capabilities) != 1 || listed[0].Capabilities[0].Operation != modelruntime.Chat {
		t.Fatal("the customer catalog hid chat or advertised unpriced images", listed, err)
	}
	current, err := s.Quote(ctx, "oem-brand", "oem", chat, at)
	if err != nil || !current.Billing.Streaming || current.Retail.Lineage[0].VersionID != first.Retail.Lineage[0].VersionID {
		t.Fatal("adding an unpriced route changed the accepted chat terms", current, err)
	}
	image, err := modelruntime.DecodeProtocol("image-request", modelruntime.Image, []byte(`{"model":"model","prompt":"hello","size":"1024x1024","n":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Quote(ctx, "oem-brand", "oem", image, at); !errors.Is(err, ErrPriceUnavailable) {
		t.Fatal("an enabled image route without retail prices should be unpriceable", err)
	}
	factor, complete, err := s.PreparedLiabilityRate(ctx, "oem", retailScope, supplyScope, at)
	if err != nil || !complete || factor.Cmp(big.NewRat(1, 1)) != 0 {
		t.Fatal("the new unpriced operation changed the known chat liability", factor, complete, err)
	}
}

func TestPostgresCompatibleProtocolsKeepTheirPricedRoute(t *testing.T) {
	for _, tc := range []struct {
		name, callName, protocol string
		client, priced, added    modelruntime.Operation
	}{
		{name: "Messages keeps Chat", callName: "claude-catalog", protocol: "anthropic", client: modelruntime.Messages, priced: modelruntime.Chat, added: modelruntime.Responses},
		{name: "Chat keeps Responses bridge", callName: "gemini-catalog", protocol: "gemini", client: modelruntime.Chat, priced: modelruntime.Responses, added: modelruntime.Chat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newCommerceTestStore(t)
			ctx := t.Context()
			unpriced := modelruntime.DefaultBilling(tc.added)
			unpriced.Output = []modelruntime.BillingItem{{Modality: "text", Template: "characters"}}
			model := PublicModel{ID: "model", PoolID: DefaultModelPoolID, CallName: tc.callName,
				Billing: map[modelruntime.Operation]modelruntime.BillingProfile{tc.added: unpriced}}
			if err := store.SavePublicModel(ctx, "platform", model, 0); err != nil {
				t.Fatal(err)
			}
			if _, err := store.SaveCredential(ctx, "platform", "credential", "provider", "Catalog test", "synthetic-key", true, 0); err != nil {
				t.Fatal(err)
			}
			for _, op := range []modelruntime.Operation{tc.priced, tc.added} {
				supplier := SupplierModel{ID: string(op), CredentialID: "credential", Provider: "openai", Model: "vendor-" + string(op),
					Enabled: true, Capabilities: []modelruntime.Capability{{Operation: op, Streaming: true}}}
				if err := store.SaveSupplierModel(ctx, "platform", supplier, 0); err != nil {
					t.Fatal(err)
				}
			}
			routes := RouteConfiguration{PublicModelID: model.ID, Bindings: []RouteBinding{{SupplierModelID: string(tc.priced), Enabled: true}}}
			if err := store.SaveRouteConfiguration(ctx, "platform", routes, 0); err != nil {
				t.Fatal(err)
			}
			model, err := store.PublicModel(ctx, model.ID)
			if err != nil || model.CapabilityMode != PublicCapabilitiesFromRoute {
				t.Fatal(model, err)
			}
			if err := store.SetPublicModelEnabled(ctx, "platform", model.ID, true, model.Version); err != nil {
				t.Fatal(err)
			}
			if err := store.SetPoolAuthorization(ctx, "platform", "oem", model.PoolID, true, 0); err != nil {
				t.Fatal(err)
			}
			if err := store.SetPoolListing(ctx, "oem", model.PoolID, true, 0); err != nil {
				t.Fatal(err)
			}
			at := time.Now().UTC().Truncate(time.Microsecond)
			retail := priceAt("retail", PriceScope{Kind: "retail", SellerID: "oem"}, at, "10")
			supply := priceAt("supply", PriceScope{Kind: "supply", SellerID: "platform", BuyerID: "oem"}, at, "4")
			for _, book := range []*PriceVersion{&retail, &supply} {
				book.Rule.Components = append(book.Rule.Components,
					ComponentRate{Key: "output", Unit: "token", Per: "1000000", Rate: "2"},
					ComponentRate{Key: "cache", Unit: "token", Per: "1000000", Rate: "0"})
			}
			// The competing operation has complete retail rates and lacks its upstream price.
			retail.Rule.Components = append(retail.Rule.Components, ComponentRate{Key: "output_text_characters", Unit: "character", Per: "1000000", Rate: "1"})
			for _, book := range []PriceVersion{supply, retail} {
				if err := store.PublishPrice(ctx, book.Scope.SellerID, book, func(context.Context, *gorm.DB, PriceVersion) error { return nil }); err != nil {
					t.Fatal(err)
				}
			}
			for _, attached := range []bool{false, true} {
				if attached {
					routes.Bindings = append(routes.Bindings, RouteBinding{SupplierModelID: string(tc.added), Enabled: true})
					if err := store.SaveRouteConfiguration(ctx, "platform", routes, 1); err != nil {
						t.Fatal(err)
					}
				}
				views, err := store.PublicCallablePageInPool(ctx, "oem", model.PoolID, at, "", 1, []string{model.ID})
				if err != nil || len(views) != 1 || len(views[0].Capabilities) != 1 || views[0].Capabilities[0].Operation != tc.priced || !slices.Contains(views[0].Capabilities[0].NativeProtocols, tc.protocol) {
					t.Fatal("the native example or underlying priced capability disappeared", attached, views, err)
				}
				for _, stream := range []bool{false, true} {
					if !slices.Contains(views[0].CallModes, PublicCallMode{Operation: tc.client, Protocol: tc.protocol, Streaming: stream}) {
						t.Fatal("the native call mode disappeared", attached, stream, views[0].CallModes)
					}
					request, err := modelruntime.DecodeProtocol("compatible-request", tc.client, []byte(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hello"}],"max_tokens":16,"stream":%t}`, tc.callName, stream)))
					if err != nil {
						t.Fatal(err)
					}
					q, err := store.QuoteModel(ctx, "oem-brand", "oem", model.ID, request, at)
					if err != nil || q.Billing.Operation != tc.priced || q.Billing.Streaming != stream || len(q.Candidates) != 1 || q.Candidates[0].SupplierModelID != string(tc.priced) || q.PreparedRequest == nil || q.PreparedRequest.ClientProtocol != tc.client || len(q.Supply) != 1 || q.Supply[0].Lineage[0].VersionID != supply.ID {
						t.Fatal("the accepted request changed its protocol or procurement price", attached, stream, q, err)
					}
					charge, err := q.Supply[0].EstimateCharge(q.Billing.Billing, q.Bounds)
					if err != nil || charge.Sign() <= 0 {
						t.Fatal("the bridge lacked a charged procurement snapshot", charge, err)
					}
				}
			}
			body := fmt.Sprintf(`{"model":%q,"input":"hello"}`, tc.callName)
			if tc.added == modelruntime.Chat {
				// The Responses bridge does not support this Chat-only parameter.
				body = fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hello"}],"seed":42}`, tc.callName)
			}
			request, err := modelruntime.DecodeProtocol("unpriced-request", tc.added, []byte(body))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = store.QuoteModel(ctx, "oem-brand", "oem", model.ID, request, at); !errors.Is(err, ErrPriceUnavailable) {
				t.Fatal("admission accepted an unpriced operation without a compatible alternative", err)
			}
		})
	}
}
