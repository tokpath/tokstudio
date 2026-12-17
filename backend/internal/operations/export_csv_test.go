package operations

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"strings"
	"testing"
)

func TestExportCSVPreservesPrecisionAndAuthoredText(t *testing.T) {
	for _, input := range []string{"=SUM(A1:A2)", " +cmd", "\t@formula", "\n=1"} {
		if !strings.HasPrefix(SafeCSVCell(input), "'") {
			t.Fatalf("unsafe spreadsheet text: %q", input)
		}
	}
	for _, input := range []string{"-0.000000000000000001", "123456789012345678.123456789012345678", "Third OEM", "1+1"} {
		if SafeCSVCell(input) != input {
			t.Fatalf("changed ordinary value: %q", input)
		}
	}
	raw := []json.RawMessage{json.RawMessage(`{"customer_name":"已完成,\nOEM","amount":"0.000000000000000001","status":"completed"}`)}
	data, err := buildExportCSV(context.Background(), nil, "", "orders", raw, func(s string) string {
		if v := map[string]string{"客户": "Customer", "应付金额": "Due", "状态": "Status", "已完成": "Completed"}[s]; v != "" {
			return v
		}
		return s
	})
	if err != nil || !bytes.HasPrefix(data, []byte("\xef\xbb\xbf")) {
		t.Fatal("missing Excel UTF-8 signature", err)
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(data), "\ufeff"))).ReadAll()
	if err != nil || len(rows) != 2 || rows[1][1] != "已完成,\nOEM" || rows[1][7] != "0.000000000000000001" || rows[1][5] != "Completed" || rows[0][1] != "Customer" {
		t.Fatal("CSV localization changed authored text or amount", rows, err)
	}
}

func TestReportExportLocalizesOnlySystemValues(t *testing.T) {
	translate := func(s string) string {
		if v := map[string]string{"供应商成本": "Cost", "未登记": "Unrecorded", "网页体验": "Playground", "供货冲正": "Reversed", "人": "Users"}[s]; v != "" {
			return v
		}
		return s
	}
	for _, tc := range [][3]string{{"metric", "供应商成本", "Cost"}, {"value", "未登记", "Unrecorded"}, {"supplier", "未登记", "未登记"}, {"source", "playground", "Playground"}, {"kind", "supply_reversal", "Reversed"}, {"unit", "人", "Users"}, {"operator_name", "网页体验", "网页体验"}, {"model_call_name", "=SUM(A1)", "'=SUM(A1)"}} {
		if got := exportCell(tc[0], tc[1], translate); got != tc[2] {
			t.Errorf("%v: got %q", tc, got)
		}
	}
}
