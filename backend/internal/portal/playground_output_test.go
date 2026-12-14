package portal

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

func TestPlaygroundOutputPreviewsProviderImages(t *testing.T) {
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	base64Image := base64.StdEncoding.EncodeToString(picture.Bytes())
	dataURL := "data:image/png;base64," + base64Image
	const imageURL = "https://images.example.test/path%2Bname.png?token=a%2Bb%2Fc%3D&x=2"
	const otherURL = "https://images.example.test/other.png"
	for _, test := range []struct {
		name, raw, text string
		operation       modelruntime.Operation
		images          []string
	}{
		{
			name:      "generation with URL and base64",
			raw:       fmt.Sprintf(`{"data":[{"url":%q},{"b64_json":%q}]}`, imageURL, base64Image),
			operation: modelruntime.Image,
			images:    []string{imageURL, dataURL},
		},
		{
			name:      "editing falls back to URL and normalizes base64 data URL",
			raw:       fmt.Sprintf(`{"data":[{"b64_json":"invalid","url":%q},{"b64_json":%q}]}`, imageURL, "DATA:IMAGE/PNG;BASE64,"+strings.TrimRight(base64Image, "=")),
			operation: modelruntime.ImageEdit,
			images:    []string{imageURL, dataURL},
		},
		{
			name:      "chat preserves text and collects image parts and message images",
			raw:       fmt.Sprintf(`{"choices":[{"message":{"content":[{"type":"text","text":"caption"},{"type":"image_url","image_url":{"url":%q}}],"images":[{"type":"image_url","image_url":{"url":%q}}]}}]}`, imageURL, dataURL),
			text:      "caption",
			operation: modelruntime.Chat,
			images:    []string{imageURL, dataURL},
		},
		{
			name:      "responses stream receipt contains tool result and typed content",
			raw:       fmt.Sprintf(`{"type":"response.completed","response":{"output":[{"type":"image_generation_call","result":%q},{"type":"message","content":[{"type":"output_text","text":"first"},{"type":"output_image","image_url":%q},{"type":"output_text","text":"second"}]}]}}`, base64Image, otherURL),
			text:      "first\nsecond",
			operation: modelruntime.Responses,
			images:    []string{dataURL, otherURL},
		},
		{
			name:      "messages collects images with text",
			raw:       fmt.Sprintf(`{"content":[{"type":"text","text":"caption"},{"type":"image","b64_json":%q}]}`, base64Image),
			text:      "caption",
			operation: modelruntime.Messages,
			images:    []string{dataURL},
		},
		{
			name:      "embedded data must be a verified raster with a matching image MIME",
			raw:       fmt.Sprintf(`{"data":[{"b64_json":%q},{"b64_json":%q},{"b64_json":%q},{"url":"javascript:alert(1)"}]}`, "data:image/svg+xml;base64,"+base64Image, "data:image/jpeg;base64,"+base64Image, "iVBORw0KGgo="),
			operation: modelruntime.Image,
		},
		{
			name:      "image preview keeps result order up to four items",
			raw:       `{"data":[{"url":"https://example.test/1"},{"url":"https://example.test/1"},{"url":"https://example.test/2"},{"url":"https://example.test/3"},{"url":"https://example.test/4"}]}`,
			operation: modelruntime.Image,
			images:    []string{"https://example.test/1", "https://example.test/1", "https://example.test/2", "https://example.test/3"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			const resultURL = "/api/v1/me/requests/fixture/result"
			for _, url := range []string{"", resultURL} {
				expected := slices.Clone(test.images)
				if url != "" {
					for index, source := range expected {
						if strings.HasPrefix(source, "data:") {
							expected[index] = fmt.Sprintf("%s?view=image&index=%d", url, index)
						}
					}
				}
				out := gin.H{}
				playgroundOutput(test.operation, []byte(test.raw), maxPlaygroundPreviewImages, url != "").write(out, url)
				images, _ := out["images"].([]string)
				text, _ := out["text"].(string)
				if text != test.text || !slices.Equal(images, expected) || (out["media_kind"] == "image") != (len(expected) > 0) {
					t.Fatalf("preview text=%q images=%v kind=%v", text, images, out["media_kind"])
				}
			}
		})
	}
}

func TestPlaygroundPreviewHTTPSImageURL(t *testing.T) {
	for _, raw := range []string{
		"http://image.example.test/file.png",
		"//image.example.test/file.png",
		"https:/image.example.test/file.png",
		"https://",
		"https://user:pass@image.example.test/file.png",
		"https://@image.example.test/file.png",
		"https://image.example.test:invalid/file.png",
		"https://image example.test/file.png",
		"https://image.example.test\\fake.test/file.png",
		"https://image.example.test/file%f",
	} {
		if got := previewHTTPSImage(raw); got != "" {
			t.Errorf("invalid URL %q previewed as %q", raw, got)
		}
	}
	const signed = "HTTPS://IMAGES.example.test:9443/content.png?sign=%2b"
	if got := previewHTTPSImage(signed); got != signed {
		t.Fatal("did not preserve the signed URL", got)
	}
}

func TestPlaygroundOutputPreviewsTextAndVectorMetadata(t *testing.T) {
	for _, test := range []struct {
		operation modelruntime.Operation
		raw, text string
	}{
		{modelruntime.Chat, `{"choices":[{"message":{"content":"chat text"}}]}`, "chat text"},
		{modelruntime.Responses, `{"output_text":"response text"}`, "response text"},
		{modelruntime.Messages, `{"content":[{"type":"text","text":"message text"}]}`, "message text"},
		{modelruntime.Transcription, `{"text":"transcribed text","segments":[{"text":"repeated"}]}`, "transcribed text"},
		{modelruntime.Transcription, `{"segments":[{"text":"one"},{"text":"two"}]}`, "one\ntwo"},
		{modelruntime.Transcription, `"plain text"`, "plain text"},
	} {
		out := gin.H{}
		playgroundOutput(test.operation, []byte(test.raw), maxPlaygroundPreviewImages, false).write(out, "")
		if out["text"] != test.text || len(out) != 1 {
			t.Errorf("%s preview is %v, want %q", test.raw, out, test.text)
		}
	}
	for _, test := range []struct {
		raw               string
		count, dimensions any
	}{
		{`{"data":[{"embedding":[1,2]},{"embedding":[3,4]}]}`, 2, 2},
		{`{"data":[{"embedding":"AACAPw=="},{"embedding":[1,2]}]}`, 2, nil},
		{`{"data":[{"embedding":[1,2]},{"embedding":[3]}]}`, 2, nil},
		{`{"data":[{"embedding":[1],"encoding_format":"binary"}]}`, 1, nil},
		{`{"data":[{"embedding":[1,null]}]}`, 1, nil},
		{`{"data":[]}`, 0, nil},
		{`{"object":"list"}`, nil, nil},
	} {
		out := gin.H{}
		playgroundOutput(modelruntime.Embedding, []byte(test.raw), maxPlaygroundPreviewImages, false).write(out, "")
		summary, _ := out["vector_summary"].(gin.H)
		if summary["count"] != test.count || summary["dimensions"] != test.dimensions || out["text"] != nil {
			t.Errorf("%s preview is %v, want count=%v dimensions=%v", test.raw, out, test.count, test.dimensions)
		}
	}
}

func TestPlaygroundRetainedImageCanExceedInlineLimit(t *testing.T) {
	var picture bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&picture, image.NewNRGBA(image.Rect(0, 0, 2048, 1376))); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(picture.Bytes())
	if len(encoded) <= maxInlinePreviewBase64Bytes {
		t.Fatalf("fixture needs a Base64 image beyond the inline limit, got %d bytes", len(encoded))
	}
	result := modelruntime.Result{Output: json.RawMessage(fmt.Sprintf(`{"data":[{"b64_json":%q}]}`, encoded))}
	r := usage.Request{ID: uuid.NewString(), Status: "completed", Operation: modelruntime.Image}
	retained := &usage.ResultInfo{ExpiresAt: time.Now().Add(time.Minute)}
	resultURL := "/api/v1/me/requests/" + r.ID + "/result"
	assertResponse := func(meta *usage.ResultInfo, images []string) {
		t.Helper()
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		writeResultPreview(c, http.StatusOK, r, meta, result)
		var body struct{ Images []string }
		if recorder.Body.Len() > 1024 || json.Unmarshal(recorder.Body.Bytes(), &body) != nil || !slices.Equal(body.Images, images) {
			t.Fatalf("unexpected image preview length=%d image count=%d, want %d images", recorder.Body.Len(), len(body.Images), len(images))
		}
	}
	assertResponse(nil, nil)
	assertResponse(retained, []string{resultURL + "?view=image&index=0"})

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	writeResultPreviewImage(c, r, result, 0)
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "image/png" || !bytes.Equal(recorder.Body.Bytes(), picture.Bytes()) {
		t.Fatalf("unexpected raster response status=%d type=%q size=%d", recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body.Len())
	}
}

func TestPostgresPlaygroundImagePreviewAndOriginalResult(t *testing.T) {
	f := setupPortal(t)
	if f.a.ObjectStore == nil {
		f.a.Usage.ResultStore = &modelTaskTestStore{}
	}
	model := f.configureExternalCatalog(t, "http://127.0.0.1:19001", modelruntime.Image)
	const owner = "image-preview@model-task.test"
	_, secret := f.modelTaskClient(t, owner)
	ctx := t.Context()
	selected, err := f.a.Usage.AuthenticateKey(ctx, f.a.Installation.BrandID, secret)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	const imageURL = "https://example.test/image.png?token=%2B"
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	encoded := base64.RawStdEncoding.EncodeToString(picture.Bytes())
	f.a.Usage.Runtime = playgroundRuntimeFunc(func(context.Context, modelruntime.Attempt, modelruntime.Request, modelruntime.Emit) (modelruntime.Result, error) {
		calls.Add(1)
		return modelruntime.Result{
			State:  "completed",
			Output: json.RawMessage(fmt.Sprintf(`{"data":[{"url":%q},{"b64_json":%q}],"extra":"original result"}`, imageURL, encoded)),
			Usage: modelruntime.Usage{Reliable: true, Source: "verified_output",
				Measurements: []modelruntime.Measurement{{Component: "output_image_images", Unit: "image", Quantity: "1"}}},
		}, nil
	})
	idempotency := uuid.NewString()
	status, immediate, headers := f.call(t, "POST", "/v1/me/playground", map[string]string{
		"model": model, "capability": "image", "key_id": selected.ID, "input": "preview image",
	}, idempotency)
	mustOK(t, status, immediate)
	id, _ := immediate["request_id"].(string)
	path := "/v1/me/requests/" + id + "/result"
	imagePath := path + "?view=image&index=1"
	checkPreview := func(body map[string]any, header http.Header) {
		t.Helper()
		images, _ := body["images"].([]any)
		if id == "" || body["request_id"] != id || body["status"] != "completed" || body["charged_atg"] != "0.25" ||
			body["result_url"] != "/api"+path || body["result_expires_at"] == nil || header.Get("X-TokenHub-Request-ID") != id ||
			body["media_kind"] != "image" || body["extra"] != nil || len(images) != 2 || images[0] != imageURL || images[1] != "/api"+imagePath {
			t.Fatalf("unexpected image preview %v", body)
		}
	}
	checkPreview(immediate, headers)
	for _, endpoint := range []string{
		"/v1/me/playground/request?key_id=" + selected.ID + "&idempotency_key=" + idempotency, path + "?view=preview",
	} {
		status, preview, headers := f.call(t, "GET", endpoint, nil, "")
		mustOK(t, status, preview)
		checkPreview(preview, headers)
	}
	response, err := f.client.Get(f.server.URL + imagePath)
	if err != nil {
		t.Fatal(err)
	}
	media, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "image/png" ||
		response.Header.Get("Cache-Control") != "no-store" || response.Header.Get("X-TokenHub-Request-ID") != id ||
		response.ContentLength != int64(picture.Len()) || !bytes.Equal(media, picture.Bytes()) {
		t.Fatalf("unexpected preview image status=%d type=%q size=%d: %v", response.StatusCode, response.Header.Get("Content-Type"), len(media), err)
	}
	status, failure, _ := f.call(t, "GET", path+"?view=image&index=0", nil, "")
	mustPlaygroundError(t, status, failure, http.StatusGone, "result_unavailable")
	status, failure, _ = f.call(t, "GET", path+"?view=image&index=4", nil, "")
	mustPlaygroundError(t, status, failure, http.StatusBadRequest, "invalid_input")

	status, original, _ := f.call(t, "GET", path, nil, "")
	mustOK(t, status, original)
	items, _ := original["data"].([]any)
	if len(items) != 2 || previewObject(items[1])["b64_json"] != encoded || original["extra"] != "original result" || original["images"] != nil || calls.Load() != 1 {
		t.Fatalf("download or previews changed the original result or call count: %v, %d", original, calls.Load())
	}

	const foreign = "foreign-preview@model-task.test"
	f.registered(t, foreign)
	f.login(t, "customer", foreign, "customer-password-test")
	for _, endpoint := range []string{path + "?view=preview", imagePath} {
		status, failure, _ := f.call(t, "GET", endpoint, nil, "")
		mustPlaygroundError(t, status, failure, http.StatusNotFound, "not_found")
	}
	f.login(t, "customer", owner, "customer-password-test")
	var objectKey string
	if err := f.a.DB.Table("usage_results").Select("object_key").Where("request_id=?", id).Scan(&objectKey).Error; err != nil || objectKey == "" {
		t.Fatalf("no test result object: %q, %v", objectKey, err)
	}
	if err := f.a.Usage.ResultStore.Delete(ctx, objectKey); err != nil {
		t.Fatal(err)
	}
	status, failure, _ = f.call(t, "GET", path+"?view=preview", nil, "")
	mustPlaygroundError(t, status, failure, http.StatusServiceUnavailable, "object_store_unavailable")
	if err := f.a.DB.Exec("UPDATE usage_results SET expires_at=clock_timestamp()-interval '1 minute' WHERE request_id=?", id).Error; err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{path + "?view=preview", imagePath} {
		status, failure, _ := f.call(t, "GET", endpoint, nil, "")
		mustPlaygroundError(t, status, failure, http.StatusGone, "result_unavailable")
	}
}

func TestToolPreviewPreservesArgumentsAndSeparatesCallIDs(t *testing.T) {
	for _, tc := range []struct {
		op   modelruntime.Operation
		data string
	}{
		{modelruntime.Chat, `{"choices":[{"message":{"content":null,"tool_calls":[{"id":"local-1","function":{"name":"now","arguments":"{}"}},{"id":"local-2","function":{"name":"later","arguments":{"id":123456789123456789}}}]}}]}`},
		{modelruntime.Responses, `{"response":{"output":[{"type":"function_call","id":"event","call_id":"local-1","name":"now","arguments":"{}"},{"type":"function_call","call_id":"local-2","name":"later","arguments":"{\"id\":123456789123456789}"}]}}`},
		{modelruntime.Messages, `{"content":[{"type":"tool_use","id":"local-1","name":"now","input":{}},{"type":"tool_use","id":"local-2","name":"later","input":{"id":123456789123456789}}]}`},
	} {
		result := playgroundOutput(tc.op, []byte(tc.data), 4, true)
		fields := map[string]any{}
		result.write(fields, "")
		tools, ok := fields["tool_calls"].([]toolPreview)
		if !ok || len(tools) != 2 || tools[0] != (toolPreview{"local-1", "now", "{}"}) || tools[1] != (toolPreview{"local-2", "later", `{"id":123456789123456789}`}) {
			t.Fatalf("%v: %v", tc.op, fields)
		}
	}
}
