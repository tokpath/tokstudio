package portal

import (
	"encoding/csv"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestOriginalCurrencyAndModelReport(t *testing.T) {
	f, customer, orders := pooledInvoiceFixture(t)
	a, ctx := f.a, t.Context()
	op, retail, actor := a.Installation.OperatorID, orders[0].OperatorID, a.Installation.OwnerStaffID
	a.Operations.ExportStore = &modelTaskTestStore{}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	execute := func(query string, params ...any) { t.Helper(); must(a.DB.Exec(query, params...).Error) }
	day := time.Now().UTC().Truncate(24 * time.Hour).Add(-48 * time.Hour)
	end := day.Add(24 * time.Hour)
	number := ledger.MustDecimal
	// Populate real negotiated supplies in two currencies, outside the fixture's
	// initial transfer window. No conversion or rate credential is needed.
	supply := func(reference, currency, amount string, hour int) {
		t.Helper()
		_, err := a.ATG.Supply(ctx, nil, op, actor, atg.SupplyInput{BuyerID: retail, Amount: number(amount), Currency: currency, Quantity: number("10000"), Reference: reference, ReceivedAt: day.Add(time.Duration(hour) * time.Hour)})
		must(err)
	}
	supply("report-usd", "USD", "100", 1)
	supply("report-cny", "CNY", "720", 2)
	execute(`INSERT INTO tokenhub_provider_credentials(id,provider_id,ciphertext,fingerprint,enabled,version) VALUES('test-report','test-provider','fake','fake',true,1)`)
	must(a.ModelPricing.SaveActual(ctx, modelpricing.ActualCost{ProviderID: "test-provider", StartsAt: day.Add(-24 * time.Hour), EndsAt: end, Currency: "USD", Amount: number("20")}, 0))
	must(a.ModelPricing.SaveActual(ctx, modelpricing.ActualCost{ProviderID: "test-provider", StartsAt: end, EndsAt: end.Add(4 * time.Hour), Currency: "CNY", Amount: number("0")}, 0))
	for i, want := range []string{"", "USD", "CNY"} {
		start := day.AddDate(0, 0, i-1)
		actuals, err := a.ModelPricing.ActualsPage(ctx, modelpricing.ActualCostFilter{ServicePeriod: true, Supplier: "test-provider", From: start, To: start.Add(24 * time.Hour), Limit: 10})
		must(err)
		if want == "" && len(actuals) != 0 || want != "" && (len(actuals) != 1 || actuals[0].Currency != want) {
			t.Fatalf("service period %v: expected %q, got %+v", start, want, actuals)
		}
	}
	for i, pool := range []string{"alpha", "beta"} {
		key := uuid.NewString()
		execute("INSERT INTO tokenhub_model_pools(id,name,version) VALUES (?,?,1)", pool, pool)
		execute(`INSERT INTO usage_keys(id,customer_id,brand_id,name,prefix,token_hash,status,period,timezone,version,created_at,updated_at,pool_id)
  VALUES(?,?,?,'sample','sample',?,'active','lifetime','UTC',1,now(),now(),?)`, key, customer, a.Retail.BrandID, key, pool)
		add := func(status, charge, reason string) {
			t.Helper()
			id, at := uuid.NewString(), day.Add(3*time.Hour)
			execute(`INSERT INTO usage_requests(id,customer_id,operator_id,brand_id,ownership_version,key_id,business_key,fingerprint,model_id,model_call_name,operation,streaming,status,accepted_at,usage_deadline,window_start,estimate_atg,charged_atg,price_snapshot,candidates,completed_at,reason) VALUES(?,?,?,?,1,?,?,'fixture',?,'same','chat',false,?,?,?,?,1,?,'{}','[]',?,?)`,
				id, customer, retail, a.Retail.BrandID, key, id, "name-"+pool, status, at, at.Add(time.Minute), at, charge, at, reason)
			if status == "failed" {
				execute(`UPDATE usage_requests SET settlement='{"usage":{"omitted":["output_tokens"]}}' WHERE id=? AND accepted_at=?`, id, at)
			}
			for range 2 {
				execute(`INSERT INTO usage_attempts(id,request_id,upstream_id,provider_id,definition,state,started_at,request_accepted_at)
    VALUES(gen_random_uuid(),?,'sample','test','{}','failed',?,?)`, id, at, at)
			}
		}
		add("completed", "1", "")
		if i == 0 {
			add("failed", "0.2", "upstream_error")
		}
	}
	for _, filter := range []string{"metering_exception", "partial_usage", "billed_failure", "failed"} {
		rows, err := a.Usage.OperationalRequestPage(ctx, op, day, end, 10, "", filter, "SaMe", nil)
		if err != nil || len(rows) != 1 || rows[0].Status != "failed" || rows[0].Metering != "partial_usage" || rows[0].CallName != "same" || rows[0].NetChargedATG.String() != "0.2" {
			t.Fatal(filter, err, rows)
		}
	}
	rows, err := a.Usage.OperationalRequestPage(ctx, op, day, end, 10, "", "failed", "not-this-model", nil)
	if err != nil || len(rows) > 0 {
		t.Fatal(err, rows)
	}
	filter := operations.ReportFilter{}
	report := func(id string, from, to time.Time) operations.FinancialReport {
		t.Helper()
		r, e := a.Operations.FinancialReport(ctx, actor, id, from, to, filter, 0)
		must(e)
		return r
	}
	r := report(op, day, end)
	p := r.Self
	if p.SuccessRate != nil || p.SuppliedATG.String() != "20000" || len(p.Money) != 2 || p.Money[0].Currency != "CNY" || p.Money[0].Income.String() != "720" || p.Money[0].Entries != 0 || p.Money[1].Currency != "USD" || p.Money[1].Income.String() != "100" || p.Money[1].Cost.String() != "20" || len(r.Movements) != 5 {
		t.Fatalf("wrong platform report: %+v / %+v", p, r.Movements)
	}
	if len(r.Operators) != 1 {
		t.Fatal(r.Operators)
	}
	o := r.Operators[0]
	if o.PurchasedATG.String() != "20000" || o.SuppliedATG.String() != "0" || !o.Money[0].Income.IsZero() || o.ActiveCustomers != 1 || o.SuccessfulCustomers != 1 || o.Requests != 3 || o.Successful != 2 || o.Errors != 1 || o.BilledFailures != 1 || o.Partial != 1 || o.ChargedATG.String() != "2.2" || o.SuccessRate == nil || *o.SuccessRate != 2.0/3.0 {
		t.Fatalf("wrong OEM measures: %+v", o)
	}
	if len(r.Models) != 2 || r.Models[0].ModelName != r.Models[1].ModelName || r.Models[0].PoolID == r.Models[1].PoolID {
		t.Fatal(r.Models)
	}
	r = report(op, end, end.Add(24*time.Hour))
	if len(r.Self.Money) != 1 || r.Self.Money[0].Entries != 1 || r.Self.Money[0].Currency != "CNY" || !r.Self.Money[0].Cost.IsZero() {
		t.Fatal("zero cost and absent or cross-period cost conflated", r.Self)
	}
	filter.PoolID = "alpha"
	r = report(retail, day, end)
	if len(r.Movements) != 2 || len(r.Models) != 1 || r.Self.ChargedATG.String() != "1.2" || len(r.Operators) != 0 {
		t.Fatal("scope or filter", r)
	}
	filter = operations.ReportFilter{SubjectID: op}
	if _, err := a.Operations.FinancialReport(ctx, actor, retail, day, end, filter, 0); !errors.Is(err, operations.ErrForbidden) {
		t.Fatal("parent report exposed", err)
	}
	query := operations.ExportQuery{Kind: "financial", From: day, To: end, Filter: filter}
	if _, err := a.Operations.RequestExport(ctx, actor, retail, query); !errors.Is(err, operations.ErrForbidden) {
		t.Fatal("parent export allowed", err)
	}
	query.Filter.Currency = "USD"
	job, err := a.Operations.RequestExport(ctx, actor, op, query)
	must(err)
	finished, err := a.Operations.RunExports(ctx, 2)
	must(err)
	if len(finished) != 1 || finished[0].State != "ready" {
		t.Fatalf("filtered export not ready: %+v", finished)
	}
	content, err := a.Operations.DownloadExport(ctx, actor, op, job.ID)
	must(err)
	csvReader := csv.NewReader(strings.NewReader(string(content)))
	lines, err := csvReader.ReadAll()
	must(err)
	details := 0
	for _, line := range lines {
		if line[0] == "原币明细" {
			details++
			if line[5] != "USD" || line[12] == "" || line[13] == "" || line[14] == "" {
				t.Fatal(line)
			}
		}
	}
	if details != 2 || strings.Contains(string(content), "CNY") || !strings.Contains(string(content), "report-usd") || !strings.Contains(string(content), "test-provider") {
		t.Fatalf("wrong export details: %d", details)
	}
	// A correction today must not erase the original receipt in an earlier
	// interval. Verify both the buyer and seller, and the separate CSV.
	var supplyID string
	must(a.DB.Raw("select id from atg_supplies where reference='report-usd'").Scan(&supplyID).Error)
	reversal, err := a.ATG.ReverseSupply(ctx, nil, op, actor, supplyID, "duplicate transfer")
	must(err)
	filter = operations.ReportFilter{Currency: "USD"}
	if r = report(op, day, end); r.Self.SuppliedATG.String() != "20000" || r.Operators[0].PurchasedATG.String() != "20000" || r.Self.Money[0].Supply.String() != "100" {
		t.Fatal("reversal moved to original date", r.Self)
	}
	from := *reversal.ReversedAt
	if r = report(op, from, from.Add(time.Minute)); r.Self.SuppliedATG.String() != "-10000" || r.Operators[0].PurchasedATG.String() != "-10000" || r.Self.Money[0].Supply.String() != "-100" || r.Operators[0].Money[0].Purchases.String() != "-100" {
		t.Fatal("reversal missing", r)
	}
	for _, q := range []struct {
		begin, until time.Time
		want         string
	}{{day, end, "supply"}, {from, from.Add(time.Minute), "supply_reversal"}} {
		lines, err := a.Operations.Source.Export(ctx, a.DB, op, operations.ExportQuery{Kind: "payments", From: q.begin, To: q.until})
		must(err)
		found := false
		for _, line := range lines {
			if strings.Contains(string(line), "report-usd") && strings.Contains(string(line), `"kind":"`+q.want+`"`) {
				found = true
			}
		}
		if !found {
			t.Fatal(q.want, lines)
		}
	}
	t.Log("100 USD and 720 CNY, one USD 20 period bill, distinct unregistered/zero, CSV restricted to 2 USD details; 3 calls / 6 attempts / 1 customer / 2 successes / 1 billed failure / 2.2 ATG")
}

func TestReportsFollowActualHierarchyEvenWithOverlappingStaff(t *testing.T) {
	f := setupPortal(t)
	ids := riskOperators(t, f)
	platform, oem, channel, direct := ids[organization.Platform], ids[organization.OEM], ids[organization.Channel], createPartnerChannel(t, f)
	invoiceProcurementOrder(t, f, platform, oem, 50)
	invoiceProcurementOrder(t, f, platform, direct, 20)
	invoiceProcurementOrder(t, f, oem, channel, 10)
	service, ctx, owner := f.a.Operations, t.Context(), f.a.Installation.OwnerStaffID
	from, to := time.Now().Add(-time.Hour), time.Now().Add(time.Minute)
	// Each supply creates one receipt and one procurement entry. The same staff
	// member owns all spaces; access still follows the selected space only.
	for _, tc := range []struct {
		id, excluded string
		scope, lines int
		sold, bought string
	}{
		{platform, "", 4, 6, "7000", "0"},
		{oem, direct, 2, 3, "1000", "5000"},
		{channel, oem, 1, 1, "0", "1000"},
		{direct, channel, 1, 1, "0", "2000"},
	} {
		report, e := service.FinancialReport(ctx, owner, tc.id, from, to, operations.ReportFilter{}, 0)
		if e != nil || len(report.Subjects) != tc.scope || len(report.Operators) != tc.scope-1 || len(report.Movements) != tc.lines {
			t.Fatal("scope, details", tc.scope, len(report.Subjects), len(report.Movements), e)
		}
		p := report.Self
		if p.SuppliedATG.String() != tc.sold || p.PurchasedATG.String() != tc.bought || !p.SoldATG.IsZero() || len(p.Money) != 1 || !p.Money[0].Retail.IsZero() {
			t.Fatal("supply counted as retail", p)
		}
		if tc.excluded == "" {
			continue
		}
		query := operations.ReportFilter{SubjectID: tc.excluded}
		if _, e := service.FinancialReport(ctx, owner, tc.id, from, to, query, 0); !errors.Is(e, operations.ErrForbidden) {
			t.Fatal("read outside selected space", e)
		}
		if _, e := service.RequestExport(ctx, owner, tc.id, operations.ExportQuery{Kind: "financial", From: from, To: to, Filter: query}); !errors.Is(e, operations.ErrForbidden) {
			t.Fatal("export outside selected space", e)
		}
	}
	t.Log("platform 4 subjects / 6 entries, OEM 2 / 3, both channels 1 / 1, transfers not counted as retail")
}
