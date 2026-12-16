package portal

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

var operationResponses = sync.OnceValue(func() map[string]*jsonschema.Schema {
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	responses := make(map[string]*jsonschema.Schema)
	for _, spec := range operationMethods {
		url := "urn:tokpath:result:" + spec.Method
		if err := compiler.AddResource(url, spec.Output); err != nil {
			panic(err)
		}
		responses[spec.Method] = compiler.MustCompile(url)
	}
	return responses
})

// Validate the real, serialized response, including nullable and exact decimal
// fields. Never print customer data or a one-time secret on contract failure.
func verifyOperationResponse(t *testing.T, method string, want int, out map[string]any) {
	t.Helper()
	if want != 200 {
		return
	}
	if operationIndex[method].Mode == "download" {
		if _, ok := out["bytes"].([]byte); !ok {
			t.Errorf("%s expected a file", method)
		}
		return
	}
	if err := operationResponses()[method].Validate(out); err != nil {
		var paths []string
		for _, item := range err.(*jsonschema.ValidationError).BasicOutput().Errors {
			paths = append(paths, item.InstanceLocation+" "+item.KeywordLocation)
		}
		t.Errorf("unexpected response fields for %s %s", method, strings.Join(paths, ", "))
	}
}

func TestOperationsHandbookFollowsPublishedContract(t *testing.T) {
	raw, err := os.ReadFile("../../../docs/product-spec/TokenHub平台运营API接入手册-v1.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	_, index, ok := strings.Cut(doc, "## 方法索引")
	if !ok {
		t.Fatal("missing method index")
	}
	index, _, _ = strings.Cut(index, "## 异常与重试")
	index = strings.Join(regexp.MustCompile(`(?m)^\|[^\n]+`).FindAllString(index, -1), "\n")
	for _, spec := range operationMethods {
		if strings.Count(index, "`"+spec.Method+"`") != 1 {
			t.Errorf("method index entry for %s", spec.Method)
		}
	}
	blocks := regexp.MustCompile("(?s)```json\\n(.*?)\\n```").FindAllStringSubmatch(doc, -1)
	var requests, responses int
	lastMethod := "system.info"
	for _, b := range blocks {
		var sample struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result map[string]any  `json:"result"`
			Error  map[string]any  `json:"error"`
		}
		if err := json.Unmarshal([]byte(b[1]), &sample); err != nil {
			t.Fatal(err)
		}
		if sample.Method == "" {
			if sample.Result != nil {
				verifyOperationResponse(t, lastMethod, 200, sample.Result)
				responses++
			} else if sample.Error == nil {
				t.Error("sample without envelope")
			}
			continue
		}
		spec := operationIndex[sample.Method]
		if spec == nil {
			t.Errorf("unknown method %s", sample.Method)
			continue
		}
		if _, err := spec.parse(sample.Params); err != nil {
			t.Errorf("invalid request sample %s: %v", sample.Method, err)
		}
		lastMethod = sample.Method
		requests++
	}
	if requests < 10 || responses < 6 {
		t.Fatal("missing walkthrough")
	}
}
