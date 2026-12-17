package portal

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

// This same catalog feeds the human permission selector, discovery, runtime
// validation and OpenAPI. The path is a business policy name, never a URL to call.
//
//go:embed adminspec/*.json
var operationContracts embed.FS

type operationMethod struct {
	ID            string          `json:"id"`
	Method        string          `json:"method"`
	Mode          string          `json:"mode"`
	Scope         string          `json:"scope"`
	Permission    string          `json:"permission"`
	Path          string          `json:"path"`
	Summary       string          `json:"summary"`
	Errors        []string        `json:"errors"`
	VersionSource string          `json:"version_source,omitempty"`
	Shared        bool            `json:"shared,omitempty"`
	Remote        bool            `json:"remote,omitempty"`
	Paid          bool            `json:"paid"`
	Input         map[string]any  `json:"input"`
	Output        map[string]any  `json:"output"`
	Example       partnerEnvelope `json:"example"`
	schema        *jsonschema.Schema
}

func (m *operationMethod) writes() bool {
	switch m.Mode {
	case "read", "quote", "download", "sensitive":
		return false
	}
	return true
}

func (m *operationMethod) card() gin.H {
	return gin.H{"id": m.ID, "method": m.Method, "scope": m.Scope, "permission": m.Permission, "mode": m.Mode, "dry_run": m.Mode == "preview", "idempotency": m.writes(), "paid": m.Paid, "external": m.Remote || m.Mode == "external", "summary": m.Summary}
}

func (m *operationMethod) description() gin.H {
	d := m.card()
	d["input"], d["output"], d["example"] = m.Input, m.Output, m.Example
	d["errors"] = m.Errors
	if m.VersionSource != "" {
		d["version_source"] = m.VersionSource
	}
	d["retry"] = "retry_if_retryable"
	if m.writes() {
		d["retry"] = "reuse_idempotency_key_and_identical_parameters"
	}
	if m.Mode == "download" {
		d["response"] = "binary"
		if m.Method == "export.download" {
			d["content_type"] = "text/csv; charset=utf-8"
		}
	}
	if m.Mode == "upload" {
		d["content_type"] = "multipart/form-data"
	}
	return d
}

var operationMethods, operationIndex = loadOperationMethods()

func loadOperationMethods() ([]*operationMethod, map[string]*operationMethod) {
	files, err := operationContracts.ReadDir("adminspec")
	if err != nil {
		panic(err)
	}
	all := []*operationMethod{}
	index := map[string]*operationMethod{}
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	for _, file := range files {
		data, err := operationContracts.ReadFile("adminspec/" + file.Name())
		if err != nil {
			panic(err)
		}
		var ms []*operationMethod
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err = dec.Decode(&ms); err != nil {
			panic(err)
		}
		for _, m := range ms {
			if m.Method == "" || index[m.Method] != nil || m.Permission == "" || m.Path == "" || m.Mode == "" || len(m.Errors) == 0 {
				panic("invalid operation descriptor " + m.Method)
			}
			url := "urn:tokpath:operation:" + m.Method
			if err := compiler.AddResource(url, m.Input); err != nil {
				panic(err)
			}
			m.schema = compiler.MustCompile(url)
			index[m.Method] = m
			all = append(all, m)
		}
	}
	slices.SortFunc(all, func(a, b *operationMethod) int { return strings.Compare(a.Method, b.Method) })
	return all, index
}

var operationLocales = []string{"zh", "en", "ja", "ru", "hi", "ms", "th"}

// Decode exactly one JSON value. Disallow duplicate members at every depth,
// including inside arrays. Keep monetary strings and integer versions exact.
func strictOperationJSON(raw []byte, dst any) error {
	if !utf8.Valid(raw) {
		return organization.ErrInvalidInput
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var walk func(int) bool
	walk = func(depth int) bool {
		if depth > 32 {
			return false
		}
		token, e := d.Token()
		if e != nil {
			return false
		}
		switch token {
		case json.Delim('{'):
			seen := map[string]bool{}
			for d.More() {
				k, e := d.Token()
				s, ok := k.(string)
				if e != nil || !ok || seen[s] || strings.ContainsRune(s, 0) {
					return false
				}
				seen[s] = true
				if !walk(depth + 1) {
					return false
				}
			}
		case json.Delim('['):
			for d.More() {
				if !walk(depth + 1) {
					return false
				}
			}
		default:
			if v, ok := token.(string); ok && strings.ContainsRune(v, 0) {
				return false
			}
			return true
		}
		_, e = d.Token()
		return e == nil
	}
	if !walk(0) || d.Decode(new(any)) != io.EOF {
		return partnerInvalid("请求内容格式错误")
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil {
		return partnerInvalid("请求内容格式错误")
	}
	return nil
}

type opParams map[string]any

func (p opParams) str(k string) string { s, _ := p[k].(string); return s }
func (p opParams) flag(k string) bool  { b, _ := p[k].(bool); return b }
func (p opParams) num(k string) int64  { v, _ := p[k].(json.Number); n, _ := v.Int64(); return n }
func (p opParams) when(k string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, p.str(k))
	return t.UTC()
}

func (p opParams) strings(k string) []string {
	var out []string
	a, _ := p[k].([]any)
	for _, v := range a {
		out = append(out, v.(string))
	}
	return out
}

func (p opParams) items(k string) []opParams {
	var out []opParams
	a, _ := p[k].([]any)
	for _, v := range a {
		out = append(out, opParams(v.(map[string]any)))
	}
	return out
}

func (p opParams) has(k string) bool { _, ok := p[k]; return ok }
func (p opParams) selectFields(keys ...string) opParams {
	out := opParams{}
	for _, k := range keys {
		if v, ok := p[k]; ok {
			out[k] = v
		}
	}
	return out
}

func (p opParams) decode(dst any) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err = json.Unmarshal(data, dst); err != nil {
		return organization.ErrInvalidInput
	}
	return nil
}

func (p opParams) business() opParams {
	out := opParams{}
	for k, v := range p {
		switch k {
		case "task_ref", "dry_run", "allowed_affected_operator_ids", "limit", "cursor":
			continue
		}
		out[k] = v
	}
	return out
}

// Failure projections contain stable IDs or indices only. Names supplied by
// the caller (including possible pasted credentials) are never echoed here.
func opFailedItems(items []opParams, key string, index int, why string) []gin.H {
	out := make([]gin.H, len(items))
	for i, row := range items {
		item := gin.H{"index": i, "status": "not_applied"}
		if key != "" {
			item[key] = row.str(key)
		}
		if i == index {
			item["status"] = why
		}
		out[i] = item
	}
	return out
}

func opInvalid(field string) error {
	return &partnerError{Status: 400, Code: "invalid_params", Message: "请求参数格式错误或超出限制", Details: gin.H{"field": field}}
}

func opConflict(want, have int64) error {
	return &partnerError{Status: 409, Code: "version_conflict", Message: "记录已变更，请刷新后核对。", Details: gin.H{"expected_version": want, "current_version": have}}
}

func checkOpVersion(p opParams, current int64) error {
	if p.num("expected_version") != current {
		return opConflict(p.num("expected_version"), current)
	}
	return nil
}

func (m *operationMethod) parse(raw json.RawMessage) (opParams, error) {
	var params map[string]any
	if e := strictOperationJSON(raw, &params); e != nil || params == nil {
		return nil, opInvalid("params")
	}
	if _, ok := params["operator_id"]; ok {
		return nil, opInvalid("operator_id")
	}
	if e := m.schema.Validate(params); e != nil {
		var v *jsonschema.ValidationError
		if errors.As(e, &v) {
			for len(v.Causes) > 0 {
				v = v.Causes[0]
			}
			field := strings.Join(v.InstanceLocation, ".")
			if field == "" {
				field = "params"
			}
			return nil, opInvalid(field)
		}
		return nil, opInvalid("params")
	}
	if err := canonicalParams(params, m.Input); err != nil {
		return nil, err
	}
	p := opParams(params)
	if p.has("from") && p.has("to") && !p.when("to").After(p.when("from")) {
		return nil, opInvalid("to")
	}
	return p, nil
}

// Normalize equivalent timestamps and UUIDs before computing a command
// fingerprint. Do not trim or case-fold upstream model names or opaque text.
func canonicalParams(obj map[string]any, schema map[string]any) error {
	fields, _ := schema["properties"].(map[string]any)
	for k, v := range obj {
		f, _ := fields[k].(map[string]any)
		if f == nil {
			continue
		}
		values := []any{v}
		list, ok := v.([]any)
		if ok {
			values = list
			f, _ = f["items"].(map[string]any)
		}
		for i, val := range values {
			switch s := val.(type) {
			case map[string]any:
				if e := canonicalParams(s, f); e != nil {
					return e
				}
			case string:
				switch f["format"] {
				case "date-time":
					t, e := time.Parse(time.RFC3339Nano, s)
					if e != nil {
						return opInvalid(k)
					}
					values[i] = t.UTC().Format(time.RFC3339Nano)
				case "uuid":
					id, e := uuid.Parse(s)
					if e != nil || id == uuid.Nil {
						return opInvalid(k)
					}
					values[i] = id.String()
				}
			case json.Number:
				if _, e := s.Int64(); e != nil {
					return opInvalid(k)
				}
			default:
				if s == nil {
					return opInvalid(k)
				}
			}
		}
		if !ok {
			obj[k] = values[0]
		}
	}
	return nil
}

func opJSON(v any) json.RawMessage {
	raw, e := json.Marshal(v)
	if e != nil {
		panic(fmt.Errorf("cannot encode operation response: %w", e))
	}
	return raw
}
