package portal

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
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
			out := gin.H{}
			playgroundOutput(out, test.operation, []byte(test.raw))
			images, _ := out["images"].([]string)
			text, _ := out["text"].(string)
			if text != test.text || !slices.Equal(images, test.images) || (out["media_kind"] == "image") != (len(test.images) > 0) {
				t.Fatalf("preview text=%q images=%v kind=%v", text, images, out["media_kind"])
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
		playgroundOutput(out, test.operation, []byte(test.raw))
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
		playgroundOutput(out, modelruntime.Embedding, []byte(test.raw))
		summary, _ := out["vector_summary"].(gin.H)
		if summary["count"] != test.count || summary["dimensions"] != test.dimensions || out["text"] != nil {
			t.Errorf("%s preview is %v, want count=%v dimensions=%v", test.raw, out, test.count, test.dimensions)
		}
	}
}

func TestPostgresPlaygroundImagePreviewAndOriginalResult(t *testing.T) {
	f := setupPortal(t)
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
	f.a.Usage.Runtime = playgroundRuntimeFunc(func(context.Context, modelruntime.Attempt, modelruntime.Request, modelruntime.Emit) (modelruntime.Result, error) {
		calls.Add(1)
		return modelruntime.Result{
			State: "completed", ContentType: "application/json",
			Output: json.RawMessage(`{"data":[{"url":"` + imageURL + `"}],"extra":"original result"}`),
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
	checkPreview := func(body map[string]any, header http.Header) {
		t.Helper()
		images, _ := body["images"].([]any)
		if id == "" || body["request_id"] != id || body["status"] != "completed" || body["charged_atg"] != "0.25" ||
			body["result_url"] != "/api"+path || body["result_expires_at"] == nil || header.Get("X-TokenHub-Request-ID") != id ||
			body["media_kind"] != "image" || body["extra"] != nil || len(images) != 1 || images[0] != imageURL {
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
	status, original, _ := f.call(t, "GET", path, nil, "")
	mustOK(t, status, original)
	if original["data"] == nil || original["extra"] != "original result" || original["images"] != nil || calls.Load() != 1 {
		t.Fatalf("download or previews changed the original result or call count: %v, %d", original, calls.Load())
	}

	const foreign = "foreign-preview@model-task.test"
	f.registered(t, foreign)
	f.login(t, "customer", foreign, "customer-password-test")
	status, failure, _ := f.call(t, "GET", path+"?view=preview", nil, "")
	mustPlaygroundError(t, status, failure, http.StatusNotFound, "not_found")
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
	status, failure, _ = f.call(t, "GET", path+"?view=preview", nil, "")
	mustPlaygroundError(t, status, failure, http.StatusGone, "result_unavailable")
}
