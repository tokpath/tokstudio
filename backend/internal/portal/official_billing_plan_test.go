package portal

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestOfficialBillingAddsOnlyPublishedCacheLifetimes(t *testing.T) {
	chat := modelruntime.DefaultBilling(modelruntime.Chat)
	chat.Input[0].CacheWrite = []string{"all"}
	model := catalog.PublicModel{ID: "model-id", CallName: "official-chat", Enabled: true, Version: 7, CapabilityMode: catalog.PublicCapabilitiesManual,
		Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}, {Operation: modelruntime.Responses}},
		Billing:      map[modelruntime.Operation]modelruntime.BillingProfile{modelruntime.Chat: chat}}
	rates := map[string]string{"input": "1", "cache": "0.2", "output": "3", "cache_write_5m": "1.25", "cache_write_1h": "2"}
	planned, err := PlanOfficialBilling(model, rates)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(planned.Billing[modelruntime.Chat].Input[0].CacheWrite, []string{"all", "5m", "1h"}) ||
		!slices.Equal(planned.Billing[modelruntime.Responses].Input[0].CacheWrite, []string{"5m", "1h"}) ||
		!slices.Equal(model.Billing[modelruntime.Chat].Input[0].CacheWrite, []string{"all"}) || len(model.Billing) != 1 {
		t.Fatalf("unexpected billing plans: original=%+v planned=%+v", model.Billing, planned.Billing)
	}
	delete(rates, "cache_write_5m")
	delete(rates, "cache_write_1h")
	rates["cache_write_30m"], rates["cache_write_12h"] = "1.2", "1.8"
	later, err := PlanOfficialBilling(model, rates)
	if err != nil || !slices.Equal(later.Billing[modelruntime.Responses].Input[0].CacheWrite, []string{"30m", "12h"}) {
		t.Fatalf("long cache TTLs were not planned: %+v %v", later.Billing, err)
	}
	planned.Billing = model.Billing
	if !reflect.DeepEqual(planned, model) {
		t.Fatalf("billing plan changed other model configuration: %+v", planned)
	}
}

func TestOfficialBillingValidatesSplitImageMeters(t *testing.T) {
	model := catalog.PublicModel{CallName: "official-image",
		Capabilities: []modelruntime.Capability{{Operation: modelruntime.Image}, {Operation: modelruntime.ImageEdit}},
		Billing:      map[modelruntime.Operation]modelruntime.BillingProfile{}}
	profile := modelruntime.BillingProfile{
		Input:  []modelruntime.BillingItem{{Modality: "image", Template: "tokens"}, {Modality: "text", Template: "tokens"}},
		Output: []modelruntime.BillingItem{{Modality: "all", Template: "tokens"}},
	}
	model.Billing[modelruntime.Image], model.Billing[modelruntime.ImageEdit] = profile, profile
	rates := map[string]string{"input_image_tokens": "8", "cache_image": "2", "input_text_tokens": "5", "cache_text": "1.25", "output": "30"}
	planned, err := PlanOfficialBilling(model, rates)
	if err != nil || !reflect.DeepEqual(model, planned) {
		t.Fatalf("split image meters were not preserved: %+v %v", planned.Billing, err)
	}
	delete(model.Billing, modelruntime.ImageEdit)
	if _, err = PlanOfficialBilling(model, rates); !errors.Is(err, catalog.ErrPriceUnavailable) {
		t.Fatalf("per-image output was accepted for a token price: %v", err)
	}
}
