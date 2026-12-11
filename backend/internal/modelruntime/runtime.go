// Package modelruntime executes one explicitly selected upstream attempt. It
// never authenticates customers, retries, selects a different model, or writes
// customer balances. Those decisions belong to the request coordinator.
package modelruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

type Operation string

const (
	Chat          Operation = "chat"
	Responses     Operation = "responses"
	Messages      Operation = "messages"
	Embedding     Operation = "embedding"
	Image         Operation = "image_generation"
	ImageEdit     Operation = "image_edit"
	Speech        Operation = "speech"
	Transcription Operation = "transcription"
	Video         Operation = "video_generation"
	VideoRetrieve Operation = "video_retrieve"
	VideoDownload Operation = "video_download"
)

var (
	ErrUnsupported    = errors.New("unverified or unsupported capability")
	ErrUsageUnknown   = errors.New("reliable usage unavailable")
	ErrBoundExceeded  = errors.New("verified usage exceeds admitted bound")
	ErrInvalidRequest = errors.New("invalid model request")
)

// Capability is one way to call an upstream model and how its usage is measured.
// Its measuring contract is generated from the public billing template.
type Capability struct {
	Billing   *BillingProfile `json:"billing,omitempty"`
	Operation Operation       `json:"operation"`
	Streaming bool            `json:"streaming,omitempty"`
	// BillableBounds has one finite quantity for every metering rule.
	BillableBounds map[string]string `json:"billable_bounds,omitempty"`
	UsageRules     []UsageRule       `json:"usage_rules,omitempty"`
	// SubtractPaths removes included sub-units before charging a separate
	// component (cached input already included in the input total).
	SubtractPaths map[string][]string `json:"subtract_paths,omitempty"`
}

// Path is an internal pointer into normalized quantity evidence; it is never
// configured by an operator. Supplier cost is calculated independently.
type UsageRule struct {
	Component      string `json:"component"`
	Unit           string `json:"unit"`
	Path           string `json:"path"`
	ZeroWhenAbsent bool   `json:"zero_when_absent,omitempty"`
}

func (c Capability) Verified() bool {
	if !(len(c.BillableBounds) > 0 && len(c.UsageRules) > 0) {
		return false
	}
	seen := map[string]bool{}
	for _, r := range c.UsageRules {
		if r.Component == "" || r.Unit == "" || r.Path == "" || seen[r.Component] {
			return false
		}
		seen[r.Component] = true
		b, ok := new(big.Rat).SetString(c.BillableBounds[r.Component])
		if !ok || b.Sign() < 0 {
			return false
		}
	}
	if len(seen) != len(c.BillableBounds) {
		return false
	}
	return true
}

type Request struct {
	nativeProtocol NativeProtocol
	nativeBody     json.RawMessage
	nativeOnly     bool

	InputFacts     map[string]string `json:"-"`
	WebSocketInput json.RawMessage   `json:"-"`
	ID             string            `json:"request_id"`
	PublicModel    string            `json:"model"`
	Operation      Operation         `json:"operation"`
	Stream         bool              `json:"stream"`
	Async          bool              `json:"async,omitempty"`
	ClientProtocol Operation         `json:"client_protocol,omitempty"`
	IncludeUsage   bool              `json:"include_usage,omitempty"`
	// Input and Params use Bifrost's canonical protocol schema. DecodeProtocol
	// below accepts standard endpoint bodies without losing unsupported fields.
	Input      json.RawMessage `json:"input"`
	Params     json.RawMessage `json:"params"`
	InputTypes []string        `json:"input_types"`
}

// ResponsesContext expands a connection-local previous response for HTTP/SSE
// upstreams. Admission must estimate usage against the expanded input.
func (r *Request) ResponsesContext(previous []json.RawMessage) error {
	var items []json.RawMessage
	if len(r.Input) > 0 && json.Unmarshal(r.Input, &items) != nil {
		return ErrInvalidRequest
	}
	size := 2
	for _, item := range previous {
		size += len(item) + 1
	}
	for _, item := range items {
		if len(item) == 0 || item[0] != '{' {
			return ErrInvalidRequest
		}
		size += len(item) + 1
	}
	if size > 16<<20 {
		return ErrInvalidRequest
	}
	items = append(append([]json.RawMessage{}, previous...), items...)
	r.Input, _ = json.Marshal(items)
	r.InputTypes = detectInputTypes(r.Input)
	r.nativeProtocol, r.nativeBody = "", nil
	return nil
}

// Attempt contains references only. Secret resolution is platform owned and is
// performed immediately before execution, never exposed through request JSON.
type Attempt struct {
	InputFacts              map[string]string `json:"input_facts,omitempty"`
	BillingParams           json.RawMessage   `json:"billing_params,omitempty"`
	CostSnapshot            json.RawMessage   `json:"cost_snapshot,omitempty"`
	ID                      string            `json:"attempt_id"`
	RequestID               string            `json:"request_id"`
	UpstreamID              string            `json:"upstream_id"`
	Provider                string            `json:"provider"`
	UpstreamModel           string            `json:"upstream_model"`
	PublicModel             string            `json:"public_model"`
	CredentialID            string            `json:"credential_id"`
	SubscriptionKind        string            `json:"subscription_kind,omitempty"`
	SubscriptionAccountID   string            `json:"subscription_account_id,omitempty"`
	SubscriptionOutputLimit int64             `json:"subscription_output_limit,omitempty"`
	BaseURL                 string            `json:"-"`
	ProviderBaseURL         string            `json:"-"`
	Deadline                time.Time         `json:"deadline"`
	Capability              Capability        `json:"capability"`
	TaskID                  string            `json:"task_id,omitempty"`
}
type Credential struct {
	ID           string
	Secret       string
	BoundBaseURL string
}
type CredentialSource interface {
	ResolveCredential(context.Context, string, string) (Credential, error)
}

type SubscriptionCredential struct {
	AccessToken string
	AccountID   string
	Endpoint    string
}

type SubscriptionCredentialSource interface {
	ResolveSubscriptionCredential(context.Context, Attempt, Operation) (SubscriptionCredential, error)
}

type Measurement struct {
	Component string `json:"component"`
	Unit      string `json:"unit"`
	Quantity  string `json:"quantity"`
}

// UsageSourceNormalized identifies measurements made by the billing profile.
const UsageSourceNormalized = "normalized_quantities"

type Usage struct {
	Source       string          `json:"source"` // provider_usage | verified_output | unknown
	Evidence     json.RawMessage `json:"evidence,omitempty"`
	Measurements []Measurement   `json:"measurements,omitempty"`
	// InputTokens is the aggregate provider token count, inclusive of cached input.
	InputTokens string `json:"input_tokens,omitempty"`
	// CacheWriteFallback records confirmed writes without a priced lifetime, keyed by input component.
	CacheWriteFallback map[string]string `json:"cache_write_fallback,omitempty"`
	Reliable           bool              `json:"reliable"`
}
type Result struct {
	InputFacts        map[string]string `json:"input_facts,omitempty"`
	Cost              *CostObservation  `json:"cost,omitempty"`
	AttemptID         string            `json:"attempt_id"`
	State             string            `json:"state"` // completed | submitted | failed | outcome_unknown
	Output            json.RawMessage   `json:"-"`
	Binary            []byte            `json:"-"`
	ContentType       string            `json:"content_type,omitempty"`
	TaskID            string            `json:"task_id,omitempty"`
	ProviderRequestID string            `json:"provider_request_id,omitempty"`
	Usage             Usage             `json:"usage"`
	OutputDelivered   bool              `json:"output_delivered"`
	ErrorCode         string            `json:"error_code,omitempty"`
	// Only the HTTP status and a system-owned ErrorCode cross the SDK boundary.
	// Supplier error text is never returned or recorded.
	ProviderStatus      int        `json:"provider_status,omitempty"`
	ProviderError       bool       `json:"-"` // An explicit error response or failed task status.
	TaskFailed          bool       `json:"-"` // The provider returned a terminal failure for the original task.
	PartialUsage        bool       `json:"-"` // Provider usage that has not passed the request's metering profile.
	SubscriptionRetryAt *time.Time `json:"-"`
}

func (r Result) HasUsageEvidence() bool {
	return r.Usage.Reliable || len(r.Usage.Measurements) > 0 || r.PartialUsage
}

// Money preserves the currency documented by the source. Supplier observations
// never become the platform's internal settlement asset or an FX conversion.
type Money struct {
	Currency string `json:"currency"`
	Amount   string `json:"amount"`
}

// CostModel identifies a model in the supplier price sheet.
type CostModel struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

type CostObservation struct {
	ReferenceCost *Money `json:"reference_cost,omitempty"`
	ReportedCost  *Money `json:"reported_cost,omitempty"`
	Source        string `json:"source"`
	Version       string `json:"version,omitempty"`
}
type CostMeter interface {
	Observe(context.Context, Attempt, any) *CostObservation
}
type Event struct {
	Data       json.RawMessage
	NativeBody json.RawMessage `json:"-"`
	Usage      *Usage
	RequestID  string
	Type       string
}

// Emit returns only after the downstream consumes the event. A non-nil error
// cancels the current upstream; it never triggers another generation.
type Emit func(context.Context, Event) error
type Adapter interface {
	Execute(context.Context, Attempt, Request, Emit) (Result, error)
}

func ValidateRequest(a Attempt, r Request) error {
	if a.ID == "" || a.RequestID != r.ID || r.ID == "" || r.PublicModel == "" || a.PublicModel != r.PublicModel || a.UpstreamModel == "" || a.CredentialID == "" || a.UpstreamID == "" || a.Deadline.IsZero() {
		return ErrInvalidRequest
	}
	c := a.Capability
	if r.Operation == VideoRetrieve || r.Operation == VideoDownload {
		if !c.Verified() || c.Operation != Video || r.Stream || a.TaskID == "" {
			return ErrUnsupported
		}
		return nil
	}
	if c.Billing != nil {
		if e := c.Billing.ValidateSpecifications(r.Params); e != nil {
			return e
		}
	}
	if !c.Verified() || c.Operation != r.Operation || c.Streaming != r.Stream {
		return ErrUnsupported
	}
	if len(r.Input) == 0 || !json.Valid(r.Input) {
		return ErrInvalidRequest
	}
	if r.Operation == Chat {
		var messages []struct {
			Role      string          `json:"role"`
			Content   json.RawMessage `json:"content"`
			ToolCalls json.RawMessage `json:"tool_calls"`
		}
		if json.Unmarshal(r.Input, &messages) != nil || len(messages) == 0 {
			return ErrInvalidRequest
		}
		for _, m := range messages {
			if !member([]string{"system", "developer", "user", "assistant", "tool"}, m.Role) {
				return ErrInvalidRequest
			}
			if len(m.Content) == 0 && len(m.ToolCalls) == 0 {
				return ErrInvalidRequest
			}
		}
	}
	if len(r.InputTypes) == 0 {
		return ErrInvalidRequest
	}
	var params map[string]json.RawMessage
	if len(r.Params) > 0 && json.Unmarshal(r.Params, &params) != nil {
		return ErrInvalidRequest
	}
	for k, v := range params {
		if string(v) == "null" {
			return fmt.Errorf("%w: null parameter %s", ErrInvalidRequest, k)
		}
		// Provider routing, caching and automatic tool loops never come from
		// customer parameters, even if a bad capability record allows them.
		switch k {
		case "store", "background":
			if string(v) != "false" {
				return fmt.Errorf("%w: managed parameter %s", ErrUnsupported, k)
			}
		case "fallbacks", "provider", "model", "api_key", "headers", "base_url", "extra_params", "previous_response_id":
			return fmt.Errorf("%w: managed parameter %s", ErrUnsupported, k)
		}
	}
	return nil
}
func member(values []string, key string) bool {
	for _, v := range values {
		if v == key {
			return true
		}
	}
	return false
}

func (op Operation) IsImage() bool {
	return op == Image || op == ImageEdit
}

// DecodeProtocol separates endpoint fields from the rest of the body without
// dropping customer parameters. Managed routing fields are rejected later;
// every other parameter is forwarded as the customer sent it.
func DecodeProtocol(id string, op Operation, body []byte) (Request, error) {
	r := Request{ID: id, Operation: op, InputTypes: []string{"text"}}
	var fields map[string]json.RawMessage
	if protocol := protocolForOperation(op); protocol != "" {
		var err error
		fields, err = nativeObject(body)
		if err != nil {
			return Request{}, err
		}
		r.nativeProtocol, r.nativeBody = protocol, bytes.Clone(body)
	} else if json.Unmarshal(body, &fields) != nil || fields == nil {
		return Request{}, ErrInvalidRequest
	}
	if json.Unmarshal(fields["model"], &r.PublicModel) != nil || strings.TrimSpace(r.PublicModel) == "" {
		return Request{}, ErrInvalidRequest
	}
	delete(fields, "model")
	if raw, ok := fields["stream"]; ok {
		if string(raw) == "null" || json.Unmarshal(raw, &r.Stream) != nil {
			return Request{}, ErrInvalidRequest
		}
		delete(fields, "stream")
	}
	switch op {
	case Chat, Messages:
		r.Input = fields["messages"]
		delete(fields, "messages")
	case Responses:
		r.Input = fields["input"]
		delete(fields, "input")
		var text string
		if json.Unmarshal(r.Input, &text) == nil {
			r.Input, _ = json.Marshal([]map[string]any{{"role": "user", "content": []map[string]string{{"type": "input_text", "text": text}}}})
		}
	case Embedding:
		r.Input = fields["input"]
		delete(fields, "input")
	case Image, Video:
		in := map[string]json.RawMessage{}
		for _, k := range []string{"prompt", "input_reference", "video_uri"} {
			if raw, ok := fields[k]; ok {
				in[k] = raw
				delete(fields, k)
			}
		}
		r.Input, _ = json.Marshal(in)
	case ImageEdit:
		in, err := decodeImageEdit(fields)
		if err != nil {
			return Request{}, err
		}
		r.Input = in
		r.InputTypes = []string{"text", "image"}
	case Speech:
		r.Input, _ = json.Marshal(map[string]json.RawMessage{"input": fields["input"]})
		delete(fields, "input")
	case Transcription:
		in := map[string]json.RawMessage{}
		for _, k := range []string{"file", "filename"} {
			if raw, ok := fields[k]; ok {
				in[k] = raw
				delete(fields, k)
			}
		}
		r.Input, _ = json.Marshal(in)
		r.InputTypes = []string{"audio"}
	default:
		return Request{}, ErrUnsupported
	}
	if op == Chat {
		if raw, ok := fields["max_tokens"]; ok {
			if _, duplicate := fields["max_completion_tokens"]; duplicate {
				return Request{}, ErrInvalidRequest
			}
			fields["max_completion_tokens"] = raw
			delete(fields, "max_tokens")
		}
	}
	if op == Chat || op == Responses {
		r.InputTypes = detectInputTypes(r.Input)
	}
	if raw, exists := fields["n"]; op.IsImage() && exists {
		var count int
		if json.Unmarshal(raw, &count) != nil || count < 1 || count > 10 {
			return Request{}, ErrInvalidRequest
		}
	}
	r.Params, _ = json.Marshal(fields)
	return r, nil
}
func detectInputTypes(input json.RawMessage) []string {
	types := []string{"text"}
	var root any
	if json.Unmarshal(input, &root) != nil {
		return types
	}
	var visit func(any)
	visit = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, item := range x {
				visit(item)
			}
		case map[string]any:
			if t, ok := x["type"].(string); ok {
				kind := ""
				switch t {
				case "image_url", "input_image":
					kind = "image"
				case "input_audio", "audio":
					kind = "audio"
				case "video_url", "input_video":
					kind = "video"
				}
				if kind != "" && !member(types, kind) {
					types = append(types, kind)
				}
			}
			for _, item := range x {
				visit(item)
			}
		}
	}
	visit(root)
	return types
}
