package portal

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestPostgresOnboardingPresetKeepsBuyerNamesAndRejectsStaleRevisions(t *testing.T) {
	f := setupPortal(t)
	ctx, op := t.Context(), f.a.Installation.OperatorID
	child, err := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{
		ActorStaffID: f.a.Installation.OwnerStaffID, ParentOperatorID: op, Kind: organization.Channel,
		Name: "Trial channel", LegalName: "Trial company",
	})
	if err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	path := "/v1/operators/" + op + "/onboarding/presets"
	preset := onboardingPreset{
		Name: "default", Retail: "0.75", List: true,
		Targets: []onboardingPresetTarget{{OperatorID: child.Operator.ID, Multiplier: "0.65"}},
	}
	save := func(want int) {
		t.Helper()
		status, out, _ := f.call(t, http.MethodPost, path, preset, uuid.NewString())
		if status != want {
			t.Fatalf("save got %d, want %d: %v", status, want, out)
		}
	}
	save(200)
	save(409)
	preset.Version = 1
	preset.Retail = "0.7"
	save(200)
	status, out, _ := f.call(t, http.MethodGet, path, nil, "")
	if status != 200 {
		t.Fatalf("list: %d %v", status, out)
	}
	rows := out["items"].([]any)
	got := rows[0].(map[string]any)
	target := got["targets"].([]any)[0].(map[string]any)
	if len(rows) != 1 || got["retail_multiplier"] != "0.7" || got["version"] != float64(2) || target["name"] != "Trial channel" {
		t.Fatalf("preset: %v", out)
	}
	preset.Targets[0].OperatorID = op
	save(403)
}
