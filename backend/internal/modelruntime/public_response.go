package modelruntime

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Protocols use snake_case, camelCase and hyphenated variants of the same keys.
// Normalize for comparison only. Do not rename fields in the response.
var envelopeSeparators = strings.NewReplacer("_", "", "-", "")

// Only walk protocol envelopes. User text, tool arguments, item IDs,
// continuation signatures and extension values must survive unchanged.
func directOutput(raw []byte, model string) (json.RawMessage, error) {
	return publicEnvelope(raw, model, 0, true)
}

func publicEnvelope(raw []byte, model string, depth int, protocol bool) (json.RawMessage, error) {
	var object map[string]json.RawMessage
	if depth > 10 || json.Unmarshal(raw, &object) != nil || object == nil || protocol && protocolFailure(object) {
		return nil, &UpstreamFailure{}
	}
	for k, v := range object {
		field := envelopeSeparators.Replace(strings.ToLower(k))
		switch field {
		case "model", "modelversion":
			if len(v) > 0 && v[0] == '"' {
				object[k], _ = json.Marshal(model)
			}
		case "extrafields", "provider", "providername", "providerid", "providermetadata", "providermodel", "providerrequestid",
			"upstream", "upstreammodel", "upstreamprovider", "upstreamurl", "upstreamid", "upstreamrequestid",
			"requesturl", "baseurl", "endpoint", "route", "routing", "server", "headers", "responseheaders", "internalmetadata",
			"rawresponse", "rawrequest", "debug", "systemfingerprint", "xrequestid", "requestid", "proxy", "traceid",
			"cost", "costinusdticks", "costdetails", "pricing", "billing", "apikey", "vendor", "supplier", "backendfingerprint",
			"routingmetadata", "backend", "usagesource", "meteringsource", "billingsource", "diagnostics", "timingmetrics",
			"internalchatmessagemetadatapassthrough", "openaichatgptmoderationmetadata", "accessprograms":
			delete(object, k)
		case "prompt":
			// Responses prompt templates are public API objects. Never echo
			// a supplier's expanded prompt or internal prompt text.
			if len(v) > 0 && v[0] != '{' && string(v) != "null" {
				delete(object, k)
			}
		case "response", "message", "usage", "usagemetadata", "billingusage", "metadata", "delta", "item", "contentblock",
			"prompttokensdetails", "completiontokensdetails", "inputtokensdetails", "outputtokensdetails":
			if len(v) > 0 && v[0] == '{' {
				child, err := publicEnvelope(v, model, depth+1, protocol && (field == "response" || field == "message"))
				if err != nil {
					return nil, err
				}
				object[k] = child
			}
		case "choices", "candidates", "output", "data":
			// Only sanitize known response containers. Do not walk into free-form
			// tool inputs, thought signatures, model content or user's arguments.
			if !protocol || len(v) < 2 || v[0] != '[' {
				continue
			}
			var items []json.RawMessage
			if json.Unmarshal(v, &items) != nil {
				return nil, &UpstreamFailure{}
			}
			for i, item := range items {
				if len(item) > 0 && item[0] == '{' {
					child, e := publicEnvelope(item, model, depth+1, true)
					if e != nil {
						return nil, e
					}
					items[i] = child
				}
			}
			object[k], _ = json.Marshal(items)
		}
	}
	return json.Marshal(object)
}

// Task references and signed storage URLs are internal. The public API
// provides status and download by the admitted request ID.
func publicVideo(raw []byte, id string) json.RawMessage {
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || object == nil {
		return nil
	}
	for k := range object {
		switch k {
		case "status", "progress", "created_at", "completed_at", "expires_at", "model", "object", "size", "seconds", "usage":
		default:
			delete(object, k)
		}
	}
	object["id"], _ = json.Marshal(id)
	result, _ := json.Marshal(object)
	return result
}

func containsImageLink(raw []byte) bool {
	return gjson.GetBytes(raw, "data.#(url).url").String() != ""
}

// Passthrough streams can carry a final image URL instead of b64_json.
// Share the same egress filter and size/format validation as retained images.
func (b *Bifrost) inlineImageFrame(ctx context.Context, raw []byte) ([]byte, error) {
	if containsImageLink(raw) {
		var images schemas.BifrostImageGenerationResponse
		if json.Unmarshal(raw, &images) != nil {
			return nil, ErrUsageUnknown
		}
		retained, err := b.retainImageResponse(ctx, &images)
		if err != nil {
			return nil, err
		}
		raw, err = sjson.SetBytes(raw, "data", retained.(*schemas.BifrostImageGenerationResponse).Data)
		if err != nil {
			return nil, err
		}
	}
	if url := gjson.GetBytes(raw, "url").String(); url != "" {
		image := schemas.ImageData{URL: url, B64JSON: gjson.GetBytes(raw, "b64_json").String()}
		retained, err := b.retainImageResponse(ctx, &schemas.BifrostImageGenerationResponse{Data: []schemas.ImageData{image}})
		if err != nil {
			return nil, err
		}
		raw, err = sjson.DeleteBytes(raw, "url")
		if err != nil {
			return nil, err
		}
		return sjson.SetBytes(raw, "b64_json", retained.(*schemas.BifrostImageGenerationResponse).Data[0].B64JSON)
	}
	return raw, nil
}

// Save an opaque correlation ID for platform staff only. Never store a URL,
// a signed download token or a response fragment as a request ID.
func responseReference(raw []byte) string {
	for _, field := range []string{"request_id", "response.id", "message.id", "responseId", "id"} {
		v := gjson.GetBytes(raw, field)
		if v.Type != gjson.String {
			continue
		}
		id := v.String()
		if len(id) == 0 || len(id) > 128 || strings.ContainsAny(id, " /?#&=@%") {
			continue
		}
		if strings.IndexFunc(id, func(c rune) bool {
			return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.')
		}) < 0 {
			return id
		}
	}
	return ""
}
