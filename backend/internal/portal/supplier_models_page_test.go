package portal

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestPostgresSupplierModelListSortsWholeFilteredScopeBeforePaging(t *testing.T) {
	f := setupPortal(t)
	ctx, cat := t.Context(), f.a.Catalog
	operator := f.a.Installation.OperatorID
	protocols := []string{"openai", "anthropic", "gemini"}
	names := []string{"Zebra supplier", "Delta supplier", "Alpha supplier"}
	credentials := make([]string, len(names))
	for i, name := range names {
		credentials[i] = uuid.NewString()
		if _, err := cat.SaveCredential(ctx, operator, credentials[i], uuid.NewString(), name, "synthetic-secret", true, 0); err != nil {
			t.Fatal(err)
		}
	}
	type fixture struct{ ID, Model, Supplier, Protocol string }
	rows := make([]fixture, 0, workspacePageSize+5)
	for i := workspacePageSize + 4; i >= 0; i-- {
		index := i % len(names)
		// Repeated labels straddle the page boundary for both supplier and
		// protocol order. A duplicate model also needs the stable ID tie-breaker.
		row := fixture{uuid.NewString(), fmt.Sprintf("sortmodel-%02d", i/2), names[index], protocols[index]}
		if err := cat.SaveSupplierModel(ctx, operator, catalog.SupplierModel{
			ID: row.ID, CredentialID: credentials[index], Provider: row.Protocol, Model: row.Model, Enabled: true,
			Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}},
		}, 0); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	path := "/v1/operators/" + operator + "/providers"
	filters := url.Values{"q": {"sortmodel-"}}
	read := func(t *testing.T, params url.Values) ([]string, string) {
		t.Helper()
		status, page, _ := f.call(t, http.MethodGet, path+"?"+params.Encode(), nil, "")
		mustOK(t, status, page)
		ids := []string{}
		for _, raw := range page["items"].([]any) {
			item := raw.(map[string]any)
			vals := item["values"].(map[string]any)
			if vals["record_kind"] == "supplier_model" {
				ids = append(ids, item["id"].(string))
			}
		}
		next, _ := page["next_cursor"].(string)
		return ids, next
	}
	for _, key := range []string{"name", "supplier_name", "provider", "model"} {
		for _, direction := range []string{"asc", "desc"} {
			t.Run(key+"-"+direction, func(t *testing.T) {
				query := url.Values{"q": filters["q"]}
				// The first case exercises the default API ordering too.
				if key != "name" || direction != "asc" {
					query.Set("sort", key)
					query.Set("direction", direction)
				}
				first, next := read(t, query)
				if len(first) != workspacePageSize || next == "" {
					t.Fatalf("first page has %d records, cursor %q", len(first), next)
				}
				query.Set("cursor", next)
				last, final := read(t, query)
				if len(last) != len(rows)-workspacePageSize || final != "" {
					t.Fatalf("last page has %d records, cursor %q", len(last), final)
				}
				want := slices.Clone(rows)
				value := func(row fixture) string {
					switch key {
					case "supplier_name":
						return row.Supplier
					case "provider":
						return row.Protocol
					default:
						return row.Model
					}
				}
				slices.SortFunc(want, func(a, b fixture) int {
					order := strings.Compare(value(a), value(b))
					if order == 0 {
						return strings.Compare(a.ID, b.ID)
					}
					if direction == "desc" {
						return -order
					}
					return order
				})
				for i, id := range append(first, last...) {
					if id != want[i].ID {
						t.Fatalf("record %d got %s, want %s", i, id, want[i].ID)
					}
				}
				query.Set("q", "another search")
				if status, _, _ := f.call(t, http.MethodGet, path+"?"+query.Encode(), nil, ""); status != http.StatusBadRequest {
					t.Fatalf("cursor accepted for a different filter: %d", status)
				}
			})
		}
	}
}
