package operations

import (
	"bytes"
	"encoding/csv"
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
	var raw bytes.Buffer
	w := csv.NewWriter(&raw)
	_ = w.WriteAll([][]string{{"客户", "应付 USD", "状态"}, {"已完成,\nOEM", "0.000000000000000001", "已完成"}})
	data, err := LocalizeExportCSV(raw.Bytes(), func(s string) string {
		return map[string]string{"客户": "Customer", "应付 USD": "Due USD", "状态": "Status", "已完成": "Completed"}[s]
	})
	if err != nil || !bytes.HasPrefix(data, []byte("\xef\xbb\xbf")) {
		t.Fatal("missing Excel UTF-8 signature", err)
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(data), "\ufeff"))).ReadAll()
	if err != nil || rows[1][0] != "已完成,\nOEM" || rows[1][1] != "0.000000000000000001" || rows[1][2] != "Completed" || rows[0][0] != "Customer" {
		t.Fatal("CSV localization changed authored text or amount", rows, err)
	}
}

func TestReportExportLocalizesOnlySystemValues(t *testing.T) {
	raw := []byte("项目,数值,供应商,单位,来源,收款类型\n供应商成本,未登记,未登记,USD,网页体验,供货冲正\n调用客户,1,网页体验,人,API,零售收款\n")
	got, err := LocalizeExportCSV(raw, func(s string) string {
		if v := map[string]string{"项目": "Metric", "供应商成本": "Cost", "未登记": "Unrecorded", "网页体验": "Playground", "供货冲正": "Reversed", "调用客户": "Users", "人": "Users", "零售收款": "Sale"}[s]; v != "" {
			return v
		}
		return s
	})
	if err != nil || !strings.Contains(string(got), "Cost,Unrecorded,未登记,USD,Playground,Reversed\nUsers,1,网页体验,Users,API,Sale") {
		t.Fatal(err, string(got))
	}
}
