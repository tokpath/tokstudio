package portal

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/usage"
	_ "golang.org/x/image/webp"
)

const (
	maxPlaygroundPreviewImages  = 4
	maxInlinePreviewBase64Bytes = 14 << 20
)

type playgroundPreview struct {
	text    string
	images  []playgroundPreviewImage
	vectors gin.H
	tools   []toolPreview
}

type toolPreview struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Expose only the requested function and its arguments. The browser never
// executes tool calls. Preserve the original argument text even if incomplete.
func (p *playgroundPreview) tool(id any, call map[string]any, arguments any) {
	name, _ := call["name"].(string)
	if name == "" {
		return
	}
	key, _ := id.(string)
	args, ok := arguments.(string)
	if !ok && arguments != nil {
		raw, err := json.Marshal(arguments)
		if err != nil {
			return
		}
		args = string(raw)
	}
	p.tools = append(p.tools, toolPreview{ID: key, Name: name, Arguments: args})
}

type playgroundPreviewImage struct {
	url, encoded, mediaType string
	encoding                *base64.Encoding
	size                    int
}

func (a *Application) writePlaygroundResult(c *gin.Context, status int, r usage.Request, result modelruntime.Result) {
	var meta *usage.ResultInfo
	if r.Status == "completed" {
		ctx := c.Request.Context()
		if len(result.Output) == 0 && len(result.Binary) == 0 {
			_, meta, result, _ = a.Usage.ReadCustomerResultPreview(ctx, r.CustomerID, brand(c).ID, r.ID)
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
		var resultURL string
		if meta != nil {
			resultURL = "/api/v1/me/requests/" + r.ID + "/result"
			out["result_url"] = resultURL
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
			playgroundOutput(r.Operation, result.Output, maxPlaygroundPreviewImages, resultURL != "").write(out, resultURL)
		}
	}
	c.Header("X-TokenHub-Request-ID", r.ID)
	c.JSON(status, out)
}

func writeResultPreviewImage(c *gin.Context, r usage.Request, result modelruntime.Result, index int) {
	images := playgroundOutput(r.Operation, result.Output, index+1, true).images
	if index >= len(images) || images[index].encoding == nil {
		handleError(c, usage.ErrResultUnavailable)
		return
	}
	image := images[index]
	c.Header("X-TokenHub-Request-ID", r.ID)
	c.DataFromReader(http.StatusOK, int64(image.size), image.mediaType, base64.NewDecoder(image.encoding, strings.NewReader(image.encoded)), nil)
}

func (p playgroundPreview) write(out gin.H, resultURL string) {
	if p.text != "" {
		out["text"] = p.text
	}
	if len(p.tools) > 0 {
		out["tool_calls"] = p.tools
	}
	if p.vectors != nil {
		out["vector_summary"] = p.vectors
	}
	images := make([]string, 0, len(p.images))
	for index, image := range p.images {
		switch {
		case image.encoding == nil:
			images = append(images, image.url)
		case resultURL != "":
			images = append(images, resultURL+"?view=image&index="+strconv.Itoa(index))
		default:
			raw, err := image.encoding.DecodeString(image.encoded)
			if err == nil {
				images = append(images, "data:"+image.mediaType+";base64,"+base64.StdEncoding.EncodeToString(raw))
			}
		}
	}
	if len(images) > 0 {
		out["images"] = images
		out["media_kind"] = "image"
	}
}

func playgroundOutput(operation modelruntime.Operation, data []byte, imageLimit int, retained bool) playgroundPreview {
	var preview playgroundPreview
	if len(data) == 0 {
		return preview
	}
	var value map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		if operation == modelruntime.Transcription {
			var text string
			if json.Unmarshal(data, &text) == nil {
				preview.text = text
			}
		}
		return preview
	}
	if operation == modelruntime.Embedding {
		preview.vectors = embeddingPreview(value["data"])
		return preview
	}

	if operation == modelruntime.Responses {
		if response := previewObject(value["response"]); response != nil {
			value = response
		}
	}

	var texts []string
	addText := func(raw any) {
		if text, ok := raw.(string); ok && text != "" {
			texts = append(texts, text)
		}
	}
	addImage := func(rawURL, rawBase64 any) {
		if len(preview.images) >= imageLimit {
			return
		}
		encoded, _ := rawBase64.(string)
		image := previewRasterImage(encoded, retained)
		if image.encoding == nil {
			address, _ := rawURL.(string)
			if len(address) >= len("data:") && strings.EqualFold(address[:len("data:")], "data:") {
				image = previewRasterImage(address, retained)
			} else {
				image.url = previewHTTPSImage(address)
			}
		}
		if image.encoding != nil || image.url != "" {
			preview.images = append(preview.images, image)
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
			case "tool_use":
				preview.tool(part["id"], part, part["input"])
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
		for _, encoded := range modelruntime.GeminiImages(value) {
			addImage(nil, encoded)
		}
		for _, item := range previewList(value["data"]) {
			row := previewObject(item)
			addImage(row["url"], row["b64_json"])
		}
	case modelruntime.Chat:
		for _, item := range previewList(value["choices"]) {
			message := previewObject(previewObject(item)["message"])
			addContent(message["content"])
			for _, raw := range previewList(message["tool_calls"]) {
				call := previewObject(raw)
				fn := previewObject(call["function"])
				preview.tool(call["id"], fn, fn["arguments"])
			}
			if fn := previewObject(message["function_call"]); fn != nil {
				preview.tool(nil, fn, fn["arguments"])
			}
			for _, image := range previewList(message["images"]) {
				addImagePart(previewObject(image))
			}
		}
	case modelruntime.Responses:
		for _, item := range previewList(value["output"]) {
			output := previewObject(item)
			switch output["type"] {
			case "function_call":
				preview.tool(output["call_id"], output, output["arguments"])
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
	preview.text = strings.Join(texts, "\n")
	return preview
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

func previewRasterImage(value string, retained bool) playgroundPreviewImage {
	encoded := strings.TrimSpace(value)
	var declared string
	if header, payload, ok := strings.Cut(encoded, ","); ok {
		header = strings.ToLower(header)
		mediaType, isData := strings.CutPrefix(header, "data:")
		var isBase64 bool
		declared, isBase64 = strings.CutSuffix(mediaType, ";base64")
		if !isData || !isBase64 || !strings.HasPrefix(declared, "image/") {
			return playgroundPreviewImage{}
		}
		if declared == "image/jpg" {
			declared = "image/jpeg"
		}
		encoded = payload
	}
	if encoded == "" || !retained && len(encoded) > maxInlinePreviewBase64Bytes {
		return playgroundPreviewImage{}
	}
	encoding, size := previewBase64Encoding(encoded)
	if encoding == nil {
		return playgroundPreviewImage{}
	}
	config, format, err := image.DecodeConfig(base64.NewDecoder(encoding, strings.NewReader(encoded)))
	if err != nil || config.Width <= 0 || config.Height <= 0 {
		return playgroundPreviewImage{}
	}
	switch format {
	case "png", "jpeg", "webp", "gif":
		mediaType := "image/" + format
		if declared == "" || declared == mediaType {
			return playgroundPreviewImage{encoded: encoded, mediaType: mediaType, encoding: encoding, size: size}
		}
	}
	return playgroundPreviewImage{}
}

// Check the complete payload without allocating a decoded copy. The preview
// JSON needs only the image header; the media request decodes the chosen image.
func previewBase64Encoding(encoded string) (*base64.Encoding, int) {
	var length, padding int
	for i := range len(encoded) {
		b := encoded[i]
		switch {
		case b == '\r' || b == '\n':
		case b == '=':
			padding++
		case padding == 0 && (b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '+' || b == '/'):
			length++
		default:
			return nil, 0
		}
	}
	if padding == 0 && length%4 != 1 {
		return base64.RawStdEncoding, base64.RawStdEncoding.DecodedLen(length)
	}
	if padding > 0 && padding <= 2 && (length+padding)%4 == 0 {
		return base64.StdEncoding, base64.StdEncoding.DecodedLen(length+padding) - padding
	}
	return nil, 0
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
