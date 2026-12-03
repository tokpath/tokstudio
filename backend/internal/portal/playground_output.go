package portal

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/url"
	"strings"
	"unicode"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/usage"
	_ "golang.org/x/image/webp"
)

func (a *Application) writePlaygroundResult(c *gin.Context, status int, r usage.Request, result modelruntime.Result) {
	var meta *usage.ResultInfo
	if r.Status == "completed" {
		ctx := c.Request.Context()
		if len(result.Output) == 0 && len(result.Binary) == 0 {
			_, meta, result, _ = a.Usage.ReadCustomerResultPreview(ctx, r.CustomerID, r.ID)
		} else {
			meta, _ = a.Usage.ResultMetadata(ctx, r.CustomerID, r.ID)
		}
	}
	writeResultPreview(c, status, r, meta, result)
}

func writeResultPreview(c *gin.Context, status int, r usage.Request, meta *usage.ResultInfo, result modelruntime.Result) {
	out := gin.H{"request_id": r.ID, "status": r.Status, "charged_atg": r.ChargedATG, "reason": r.Reason}
	if r.Status == "completed" {
		contentType := result.ContentType
		if meta != nil {
			out["result_url"] = "/api/v1/me/requests/" + r.ID + "/result"
			out["result_expires_at"] = meta.ExpiresAt
			if contentType == "" {
				contentType = meta.ContentType
			}
		}
		switch {
		case r.Operation == modelruntime.Video:
			out["media_kind"] = "video"
		case strings.HasPrefix(contentType, "audio/"), r.Operation == modelruntime.Speech && len(result.Binary) > 0:
			out["media_kind"] = "audio"
		default:
			playgroundOutput(out, r.Operation, result.Output)
		}
	}
	c.Header("X-TokenHub-Request-ID", r.ID)
	c.JSON(status, out)
}

func playgroundOutput(out gin.H, operation modelruntime.Operation, data []byte) {
	if len(data) == 0 {
		return
	}
	var value map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		if operation == modelruntime.Transcription {
			var text string
			if json.Unmarshal(data, &text) == nil && text != "" {
				out["text"] = text
			}
		}
		return
	}
	if operation == modelruntime.Embedding {
		if summary := embeddingPreview(value["data"]); summary != nil {
			out["vector_summary"] = summary
		}
		return
	}

	if operation == modelruntime.Responses {
		if response := previewObject(value["response"]); response != nil {
			value = response
		}
	}

	var texts, images []string
	addText := func(raw any) {
		if text, ok := raw.(string); ok && text != "" {
			texts = append(texts, text)
		}
	}
	addImage := func(rawURL, rawBase64 any) {
		if len(images) >= 4 {
			return
		}
		encoded, _ := rawBase64.(string)
		source := previewRasterImage(encoded)
		if source == "" {
			address, _ := rawURL.(string)
			if len(address) >= len("data:") && strings.EqualFold(address[:len("data:")], "data:") {
				source = previewRasterImage(address)
			} else {
				source = previewHTTPSImage(address)
			}
		}
		if source != "" {
			images = append(images, source)
		}
	}
	addImagePart := func(part map[string]any) {
		address := part["image_url"]
		if nested := previewObject(address); nested != nil {
			address = nested["url"]
		}
		if address == nil {
			address = part["url"]
		}
		addImage(address, part["b64_json"])
	}
	addContent := func(raw any) {
		addText(raw)
		for _, item := range previewList(raw) {
			part := previewObject(item)
			switch part["type"] {
			case "image_url", "output_image", "image":
				addImagePart(part)
			default:
				addText(part["text"])
			}
		}
	}

	addText(value["text"])
	switch operation {
	case modelruntime.Image, modelruntime.ImageEdit:
		for _, item := range previewList(value["data"]) {
			row := previewObject(item)
			addImage(row["url"], row["b64_json"])
		}
	case modelruntime.Chat:
		for _, item := range previewList(value["choices"]) {
			message := previewObject(previewObject(item)["message"])
			addContent(message["content"])
			for _, image := range previewList(message["images"]) {
				addImagePart(previewObject(image))
			}
		}
	case modelruntime.Responses:
		for _, item := range previewList(value["output"]) {
			output := previewObject(item)
			switch output["type"] {
			case "image_generation_call":
				addImage(nil, output["result"])
			case "output_image":
				addImagePart(output)
			default:
				addContent(output["content"])
			}
		}
		if len(texts) == 0 {
			addText(value["output_text"])
		}
	case modelruntime.Messages:
		addContent(value["content"])
	case modelruntime.Transcription:
		if len(texts) == 0 {
			addContent(value["segments"])
		}
	}
	if len(texts) > 0 {
		out["text"] = strings.Join(texts, "\n")
	}
	if len(images) > 0 {
		out["images"] = images
		out["media_kind"] = "image"
	}
}

func previewObject(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

func previewList(value any) []any {
	list, _ := value.([]any)
	return list
}

// Keep the original signed URL when the browser can display it directly.
func previewHTTPSImage(raw string) string {
	if strings.ContainsFunc(raw, func(r rune) bool { return r == '\\' || unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return ""
	}
	return raw
}

func previewRasterImage(value string) string {
	encoded := strings.TrimSpace(value)
	var declared string
	if header, payload, ok := strings.Cut(encoded, ","); ok {
		header = strings.ToLower(header)
		mediaType, isData := strings.CutPrefix(header, "data:")
		var isBase64 bool
		declared, isBase64 = strings.CutSuffix(mediaType, ";base64")
		if !isData || !isBase64 || !strings.HasPrefix(declared, "image/") {
			return ""
		}
		if declared == "image/jpg" {
			declared = "image/jpeg"
		}
		encoded = payload
	}
	if encoded == "" || len(encoded) > 14<<20 {
		return ""
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(encoded)
	}
	if err != nil {
		return ""
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || config.Width <= 0 || config.Height <= 0 {
		return ""
	}
	switch format {
	case "png", "jpeg", "webp", "gif":
		mediaType := "image/" + format
		if declared == "" || declared == mediaType {
			return "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(raw)
		}
	}
	return ""
}

func embeddingPreview(raw any) gin.H {
	rows, ok := raw.([]any)
	if !ok {
		return nil
	}
	summary := gin.H{"count": len(rows)}
	dimensions := 0
	for i, item := range rows {
		row := previewObject(item)
		vector, ok := row["embedding"].([]any)
		if !ok || len(vector) == 0 || row["encoding_format"] == "binary" || row["encoding_format"] == "ubinary" {
			return summary
		}
		if i == 0 {
			dimensions = len(vector)
		} else if len(vector) != dimensions {
			return summary
		}
		for _, coordinate := range vector {
			if _, ok := coordinate.(json.Number); !ok {
				return summary
			}
		}
	}
	if dimensions > 0 {
		summary["dimensions"] = dimensions
	}
	return summary
}
