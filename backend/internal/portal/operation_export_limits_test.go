package portal

import (
	"bytes"
	"encoding/csv"
	"io"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/operations"
)

func TestPostgresOperationsExportLimitsAndUTC(t *testing.T) {
	f, p, a := opsRetail(t)
	// One row per second spanning midnight UTC, with an inclusive lower and
	// exclusive upper bound. The last row tests exactly one beyond the limit.
	anchor := time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC)
	const n = operations.MaxExportRows
	f.opsSQL(t, `INSERT INTO atg_supplies(id,supplier_id,buyer_id,amount,currency,quantity,reference,received_at,staff_id,created_at)
 SELECT gen_random_uuid(),?,?,1,CASE WHEN i=1 THEN 'CNY' ELSE 'USD' END,100,'external-'||i,
 ?::timestamptz + i * interval '1s',?,?::timestamptz + i * interval '1s' FROM generate_series(0,?) i`, p.space, a.space, anchor, f.a.Installation.OwnerStaffID, anchor, n)
	rangeFor := func(kind string, count int) gin.H {
		return gin.H{"kind": kind, "from": anchor.In(time.FixedZone("UTC+8", 8*3600)).Format(time.RFC3339), "to": anchor.Add(time.Duration(count) * time.Second).In(time.FixedZone("UTC-5", -5*3600)).Format(time.RFC3339)}
	}
	empty := rangeFor("procurement", 1)
	empty["from"] = anchor.Add(-time.Hour)
	empty["to"] = anchor
	if v := p.ok(t, "export.preview", empty); v["can_export"] != false || v["record_count"] != float64(0) {
		t.Fatal(v)
	}
	for _, kind := range []string{"procurement", "payments"} {
		for _, count := range []int{1, 1286, n, n + 1} {
			q := rangeFor(kind, count)
			got := p.ok(t, "export.preview", q)
			code, browser, _ := f.call(t, "POST", "/v1/operators/"+p.space+"/exports/preview", q, "")
			mustOK(t, code, browser)
			if got["can_export"] != (count <= n) || got["record_count"] != float64(count) || got["row_count"] != float64(count) || got["over_limit"] != (count > n) || !bytes.Equal(opJSON(got), opJSON(browser)) {
				t.Fatal(kind, count, got, browser)
			}
			t.Logf("%s rows=%d, can_export=%v, browser=tool", kind, count, got["can_export"])
		}
		if out := p.call(t, "export.create", rangeFor(kind, n+1), 400); out["code"] != "range_too_large" {
			t.Fatal(out)
		}
	}
	if len(p.ok(t, "export.list", nil)["items"].([]any)) != 0 {
		t.Fatal("preview created jobs")
	}
	one := rangeFor("financial", 2)
	one["filter"] = gin.H{"subject_id": p.space}
	v := p.ok(t, "export.preview", one)
	if v["movement_count"] != float64(2) || v["request_count"] != float64(0) || v["row_count"].(float64) <= 2 {
		t.Fatal(v)
	}
	for _, currency := range []string{"CNY", "USD"} {
		one["filter"] = gin.H{"subject_id": p.space, "currency": currency}
		v = p.ok(t, "export.preview", one)
		if v["record_count"] != float64(1) {
			t.Fatal(v)
		}
	}
	// The customer-facing counter measures decoded records, not line breaks.
	for _, size := range []int{1286, n} {
		if size == 1286 {
			f.opsSQL(t, "UPDATE organization_operators SET name=? WHERE id=?", "Buyer\nCompany", a.space)
		} else {
			f.opsSQL(t, "UPDATE organization_operators SET name='Buyer' WHERE id=?", a.space)
		}
		job := p.ok(t, "export.create", rangeFor("procurement", size))
		finished, e := f.a.Operations.RunExports(t.Context(), 1)
		opsCheck(t, e)
		if len(finished) != 1 || finished[0].State != "ready" || finished[0].RowCount != size {
			t.Fatal(finished)
		}
		data := p.ok(t, "export.download", gin.H{"export_id": job["export_id"]})["bytes"].([]byte)
		reader := csv.NewReader(bytes.NewReader(data))
		reader.ReuseRecord = true
		rows := -1
		for {
			_, err := reader.Read()
			if err == io.EOF {
				break
			}
			opsCheck(t, err)
			rows++
		}
		if rows != size || size == 1286 && bytes.Count(data, []byte("\n")) <= rows+1 {
			t.Fatalf("%d exported rows", rows)
		}
		t.Logf("verified %d CSV rows excluding header, %d bytes", rows, len(data))
	}
}

// Compare an actual business workflow against both HTTP projections and the
// CSV, independently of the bounded SQL counter and the worker's row_count.
func (c opsClient) checkCSV(t *testing.T, kinds ...string) {
	t.Helper()
	now := time.Now().UTC()
	for _, kind := range kinds {
		q := gin.H{"kind": kind, "from": now.Add(-time.Hour), "to": now.Add(time.Hour)}
		preview := c.ok(t, "export.preview", q)
		code, manual, _ := c.f.call(t, "POST", "/v1/operators/"+c.space+"/exports/preview", q, "")
		mustOK(t, code, manual)
		if !bytes.Equal(opJSON(preview), opJSON(manual)) || preview["can_export"] != true {
			t.Fatal("export preview", kind, preview, manual)
		}
		saved := c.ok(t, "export.create", q)
		filter := gin.H{"export_id": saved["export_id"]}
		jobs, err := c.f.a.Operations.RunExports(t.Context(), 1)
		opsCheck(t, err)
		if len(jobs) != 1 || jobs[0].ID != saved["export_id"] || jobs[0].State != "ready" {
			t.Fatal("worker", kind, jobs)
		}
		task := c.ok(t, "export.get", filter)
		data := c.ok(t, "export.download", filter)["bytes"].([]byte)
		csvRows, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
		opsCheck(t, err)
		n := len(csvRows) - 1
		if n < 1 || float64(n) != preview["row_count"] || n != jobs[0].RowCount || task["row_count"] != float64(n) || kind != "financial" && preview["record_count"] != float64(n) {
			t.Fatal("CSV count mismatch", kind, preview, jobs[0].RowCount, n)
		}
		if bytes.Contains(data, []byte("private-payout-synthetic")) {
			t.Fatal("sensitive payout data leaked")
		}
		t.Logf("%s: console=tool=worker=history=CSV: %d rows", kind, n)
	}
}
