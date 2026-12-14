package portal

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

type uploadCredentials struct{}

func (uploadCredentials) ResolveCredential(context.Context, string, string) (modelruntime.Credential, error) {
	return modelruntime.Credential{ID: "credential", Secret: "loopback-only"}, nil
}

func TestDirectUploadFromAPIAndPlayground(t *testing.T) {
	runtime, err := modelruntime.NewBifrost(t.Context(), modelruntime.BifrostConfig{
		AllowTestLoopback: true, Providers: []string{"openai"}, Credentials: uploadCredentials{},
		EndpointGuard: func(_ context.Context, u string) error {
			if !strings.HasPrefix(u, "http://127.0.0.1:") {
				return modelruntime.ErrInvalidRequest
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	for _, tc := range []struct {
		name        string
		op          modelruntime.Operation
		web, stream bool
	}{
		{"transcription", modelruntime.Transcription, false, false},
		{"transcription-sse", modelruntime.Transcription, false, true},
		{"transcription-web", modelruntime.Transcription, true, false},
		{"image-edit", modelruntime.ImageEdit, false, false},
		{"image-edit-web", modelruntime.ImageEdit, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			image := tc.op == modelruntime.ImageEdit
			field, filename, path := "file", "voice.wav", "/v1/audio/transcriptions"
			if image {
				field, filename, path = "image", "photo.png", "/v1/images/edits"
			}
			file := []byte{0, 1, 2, 3, 244, 255, 13, 10, 7}
			var buf bytes.Buffer
			writer := multipart.NewWriter(&buf)
			_ = writer.WriteField("model", "public")
			fieldIn := field
			if tc.web {
				_ = writer.WriteField("key_id", "local-only")
				_ = writer.WriteField("capability", string(tc.op))
				fieldIn = "file"
				if image {
					_ = writer.WriteField("input", "edit")
				}
			} else {
				_ = writer.WriteField("vendor_option", "retain")
				if image {
					_ = writer.WriteField("prompt", "edit")
				}
				if tc.stream {
					_ = writer.WriteField("stream", "true")
				}
			}
			part, err := writer.CreateFormFile(fieldIn, filename)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = part.Write(file)
			_ = writer.Close()
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", path, &buf)
			c.Request.Header.Set("Content-Type", writer.FormDataContentType())
			bodyOp := tc.op
			if tc.web {
				bodyOp = modelruntime.Transcription
			}
			body, err := modelBody(c, bodyOp)
			if err != nil {
				t.Fatal(err)
			}
			obj := map[string]any{"model": "public"}
			if tc.web {
				var in struct{ Input, File, Filename string }
				if err := json.Unmarshal(body, &in); err != nil || in.File != base64.StdEncoding.EncodeToString(file) {
					t.Fatal("input file lost", err)
				}
				if image {
					obj["prompt"] = in.Input
					obj["image"] = map[string]string{"image": in.File}
				} else {
					obj["file"] = in.File
					obj["filename"] = in.Filename
				}
				body, _ = json.Marshal(obj)
			}
			request, err := modelruntime.DecodeProtocol("req", tc.op, body)
			if err != nil || request.Stream != tc.stream {
				t.Fatal(err, request.Stream)
			}
			if tc.web {
				err = playgroundUpload(&request, c.Request.MultipartForm.File["file"][0], base64.StdEncoding.EncodeToString(file), obj)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				request.SetMultipart(c.GetHeader("Content-Type"), c.MustGet("model_upload").([]byte))
			}
			if image && !tc.web {
				queued, e := request.MarshalQueued()
				if e != nil || request.UnmarshalQueued(queued) != nil {
					t.Fatal("lost queued edit")
				}
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != path || r.Header.Get("Authorization") != "Bearer loopback-only" {
					t.Error("route or credential")
				}
				if err := r.ParseMultipartForm(1 << 16); err != nil {
					t.Error(err)
					return
				}
				if r.FormValue("model") != "upstream" || r.FormValue("input") != "" || r.FormValue("key_id") != "" || r.FormValue("capability") != "" ||
					(!tc.web && r.FormValue("vendor_option") != "retain") || image && r.FormValue("prompt") != "edit" || tc.stream && r.FormValue("stream") != "true" {
					t.Error("forwarded wrong fields")
				}
				f, h, err := r.FormFile(field)
				if err != nil {
					t.Error(err)
					return
				}
				defer f.Close()
				data, err := io.ReadAll(f)
				if err != nil || !bytes.Equal(data, file) || h.Filename != filename {
					t.Error("file changed")
				}
				reply := `{"type":"transcript.text.done","text":"ok","usage":{"type":"duration","seconds":1.25}}`
				if image {
					reply = `{"data":[{"b64_json":"dGVzdA=="}]}`
				}
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: "+reply+"\n\n")
					w.(http.Flusher).Flush()
				} else {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, reply)
				}
			}))
			defer srv.Close()
			a := modelruntime.Attempt{ID: "attempt", RequestID: "req", PublicModel: "public", UpstreamModel: "upstream", CredentialID: "credential", Provider: "openai", UpstreamID: "up", BaseURL: srv.URL + path, Direct: true, Deadline: time.Now().Add(10 * time.Second), Capability: modelruntime.DefaultBilling(tc.op).Capability(tc.op, tc.stream)}
			var streamed bool
			out, err := runtime.Execute(t.Context(), a, request, func(_ context.Context, e modelruntime.Event) error { streamed = json.Valid(e.Data); return nil })
			if err != nil || out.State != "completed" || !out.Usage.Reliable || streamed != tc.stream || len(out.Usage.Measurements) != 1 {
				t.Fatal(err, out.State, out.Usage, streamed)
			}
			m := out.Usage.Measurements[0]
			if !image && !strings.HasPrefix(m.Quantity, "1.25") || image && !strings.HasPrefix(m.Quantity, "1.") {
				t.Fatal(m)
			}
		})
	}
}
