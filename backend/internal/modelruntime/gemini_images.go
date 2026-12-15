package modelruntime

import (
	"strings"

	"github.com/tidwall/gjson"
)

// IsGeminiImage checks an already projected request without traversing its
// (potentially large) inline image again for every provider and capability.
func (r Request) IsGeminiImage() bool {
	return r.Operation.IsImage() && r.nativeProtocol == ProtocolGeminiGenerateContent
}

// Gemini uses one endpoint for text, image generation and image editing. This
// projection is only used for an image-only offering, never on a chat route.
func (r Request) GeminiImageOperation() Operation {
	if r.Stream || r.nativeProtocol != ProtocolGeminiGenerateContent {
		return ""
	}
	op := Image
	gjson.GetBytes(r.nativeBody, "contents").ForEach(func(_, content gjson.Result) bool {
		content.Get("parts").ForEach(func(_, part gjson.Result) bool {
			for _, field := range []string{"inlineData", "inline_data", "fileData", "file_data"} {
				data := part.Get(field)
				if !data.Exists() {
					continue
				}
				if imageMIME(data.Get("mimeType").String()) || imageMIME(data.Get("mime_type").String()) {
					op = ImageEdit
					return false
				}
			}
			return true
		})
		return op != ImageEdit
	})
	return op
}

// Only advertise what we can meter directly. A variant, an input price or a
// token-based profile needs different evidence than a delivered image count.
func (c Capability) GeminiImageCount() bool {
	return !c.Streaming && c.countsImages() && len(c.Billing.Input) == 0 &&
		len(c.Billing.Output) == 1 && len(c.Billing.Output[0].Variants) == 0
}

func imageMIME(mime string) bool {
	return strings.HasPrefix(strings.ToLower(mime), "image/")
}

// GeminiImages returns the delivered images shared by settlement and preview.
// Skip thought parts, non-image media and empty payloads. Do not re-encode
// large blobs to count them.
func GeminiImages(body map[string]any) []string {
	var images []string
	candidates, _ := body["candidates"].([]any)
	for _, raw := range candidates {
		candidate, _ := raw.(map[string]any)
		content, _ := candidate["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		for _, rawPart := range parts {
			part, _ := rawPart.(map[string]any)
			if part["thought"] == true {
				continue
			}
			data, _ := part["inlineData"].(map[string]any)
			if data == nil {
				data, _ = part["inline_data"].(map[string]any)
			}
			mime, _ := data["mimeType"].(string)
			if mime == "" {
				mime, _ = data["mime_type"].(string)
			}
			encoded, _ := data["data"].(string)
			if imageMIME(mime) && strings.TrimSpace(encoded) != "" {
				images = append(images, encoded)
			}
		}
	}
	return images
}
