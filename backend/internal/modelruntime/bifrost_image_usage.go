package modelruntime

import (
	"encoding/json"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
)

// The SDK's image usage omits cache details. Keep only the native usage
// object, so routing checks and public output never process another image body.
func retainNativeImageUsage(extra *schemas.BifrostResponseExtraFields, complete bool) {
	raw := extra.RawResponse
	extra.RawResponse = nil
	if !complete {
		return
	}
	var usage gjson.Result
	switch response := raw.(type) {
	case json.RawMessage:
		usage = gjson.GetBytes(response, "usage")
	case string:
		usage = gjson.Get(response, "usage")
	}
	if usage.IsObject() {
		extra.RawResponse = map[string]json.RawMessage{"usage": json.RawMessage(usage.Raw)}
	}
}
