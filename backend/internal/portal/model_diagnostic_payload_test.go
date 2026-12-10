package portal

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/textproto"
	"strings"
	"testing"
)

func TestModelDiagnosticPayloadPreservesJSON(t *testing.T) {
	prompt := strings.Repeat("Keep the original text, whitespace and multilingual characters 例え 🌻.\n", 10000)
	raw := []byte(fmt.Sprintf(` {
  "Model":" test ", "precision":9007199254740993123456789, "exponent":1.095e-310,
  "Unknown-key":[{},[],null,false,0,"", {"CaseSensitive":true,"CaseSensitive":false}],
  "messages":[{"role":"user","content":%s}], "nested":{"max_tokens":1,"ordinary":"Bearer bonds"}
} `, modelDiagnosticMarshal(prompt)))
	clean, err := modelDiagnosticPayload("application/json; charset=utf-8", raw)
	if err != nil || !bytes.Equal(clean, raw) {
		t.Fatalf("unchanged JSON did not round-trip, error %v, got %d bytes, want %d", err, len(clean), len(raw))
	}
}

func TestModelDiagnosticPayloadSanitizesProtocolAttachments(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0x41, 0x0f, 0x22}, 2000)...)
	png64 := base64.StdEncoding.EncodeToString(png)
	pdf := []byte("%PDF-1.2\nprivate document text\n")
	pdf64 := base64.RawStdEncoding.EncodeToString(pdf)
	audio := []byte("RIFF\x00\x00\x00\x00WAVEfmt \x00\x00\x00\x00")
	audio64 := base64.StdEncoding.EncodeToString(audio)
	videoURL := "https://signed-user:signed-password@example.org/private.mp4?X-Amz-Signature=video-secret#private-fragment"
	raw := []byte(fmt.Sprintf(`{
  "openAI":{"input":[{"type":"input_image","image_url":{"detail":"auto","url":"data:image/jpeg;base64,%s"}},
    {"type":"input_audio","input_audio":{"data":"%s","format":"wav"}},
    {"type":"input_video","video_url":"%s"},
    {"type":"input_file","file_id":"file-private-id","filename":"private-filename.pdf"}]},
  "gemini":{"contents":[{"parts":[{"inlineData":{"data":"%s","mimeType":"image/png; name=hidden-name"}},
    {"file_data":{"mime_type":"video/mp4","file_uri":"gs://signed-bucket/private-object?signature=gemini-secret"}}]}]},
  "claude":{"messages":[{"content":[{"type":"document","source":{"data":"%s","media_type":"application/pdf","type":"base64"}}]}]},
  "image":[137,80,78,71,13,10,26,10],
  "opaqueBinary":"%s", "percentEncoded":"data:application/pdf;base64,JVBERi0xLjI%%3D",
  "other":{"arbitraryURL":"https\u003a\/\/secrethost.invalid/private?token=opaque-secret",
    "X\u002dGoog\u002dApi\u002dKey":"credential-value", "headers":{"Custom":"header-secret"},
    "note":"Keep this text https://example.org/a?sig=inline-secret and this text"},
  "count":9007199254740993123456789,"empty":[]
}`, png64, audio64, videoURL, png64, pdf64, png64))
	clean, err := modelDiagnosticPayload("application/json", raw)
	if err != nil || !json.Valid(clean) {
		t.Fatalf("sanitizing JSON: %v", err)
	}
	for _, secret := range []string{
		png64, pdf64, audio64, "video-secret", "signed-user", "signed-password", "private-fragment", "file-private-id",
		"private-filename.pdf", "signed-bucket", "private-object", "gemini-secret", "hidden-name", "secrethost.invalid",
		"opaque-secret", "credential-value", "header-secret", "inline-secret", "JVBERi0xLjI",
	} {
		if bytes.Contains(clean, []byte(secret)) {
			t.Fatalf("diagnosis retained private data (%d bytes)", len(secret))
		}
	}
	for _, expected := range []string{
		`"kind":"data_uri","declared_mime_type":"image/jpeg","detected_mime_type":"image/png","size_bytes":` + fmt.Sprint(len(png)),
		`"format":"wav"`, `"kind":"base64","detected_mime_type":"audio/wave","size_bytes":` + fmt.Sprint(len(audio)),
		`"video_url":{"kind":"url"}`, `"file_uri":{"kind":"url"}`, `"mimeType":"image/png"`, `"media_type":"application/pdf"`,
		`"kind":"base64","detected_mime_type":"application/pdf","size_bytes":` + fmt.Sprint(len(pdf)),
		`"percentEncoded":{"kind":"data_uri","declared_mime_type":"application/pdf","detected_mime_type":"application/pdf","size_bytes":8}`,
		`"kind":"bytes","detected_mime_type":"image/png","size_bytes":8`,
		`"opaqueBinary":{"kind":"base64","detected_mime_type":"image/png"`,
		`Keep this text [reference omitted] and this text`, `"count":9007199254740993123456789`, `"empty":[]`,
	} {
		if !bytes.Contains(clean, []byte(expected)) {
			t.Errorf("missing %q in %s", expected, clean)
		}
	}
}

func TestModelDiagnosticPayloadKeepsJSONEncodedParametersAndArgumentsAsStrings(t *testing.T) {
	params := `{"tools":[{"Type":"function","parameters":{"required":[],"additionalProperties":false}}],"x-api-key":"nested-param-secret","highPrecision":9007199254740993123456789}`
	args := `{"files":[{"file_data":"aGVsbG8=","version":null,"shape":{}}],"headers":{"Custom":"nested-header-secret"}}`
	raw := []byte(fmt.Sprintf(`{"parameters":%s,"tools":[{"function":{"arguments":%s}}]}`, modelDiagnosticMarshal(params), modelDiagnosticMarshal(args)))
	clean, err := modelDiagnosticPayload("application/json", raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"nested-param-secret", "nested-header-secret", "aGVsbG8="} {
		if bytes.Contains(clean, []byte(secret)) {
			t.Fatal("JSON string wrapper retained private data")
		}
	}
	var out struct {
		Parameters string
		Tools      []struct{ Function struct{ Arguments string } }
	}
	if err := json.Unmarshal(clean, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Parameters, `"required":[],"additionalProperties":false`) || !strings.Contains(out.Parameters, `"highPrecision":9007199254740993123456789`) {
		t.Fatalf("parameter JSON lost its types or precision: %s", out.Parameters)
	}
	if !strings.Contains(out.Tools[0].Function.Arguments, `"size_bytes":5},"version":null,"shape":{}`) {
		t.Fatalf("argument JSON lost safe properties: %s", out.Tools[0].Function.Arguments)
	}
}

func TestModelDiagnosticPayloadPreservesToolSchemaAndPublicLinks(t *testing.T) {
	raw := []byte(`{
  "tools":[{"type":"function","function":{"parameters":{
    "$schema":"https://json-schema.org/draft/2020-12/schema",
    "properties":{
      "api_key":{"type":"string","default":"private-schema-key","examples":["private-schema-example"]},
      "password":{"anyOf":[{"type":"string","const":"private-schema-password"}]},
      "file":{"type":"string","example":"https://example.org/private.pdf"},
      "ordinary":{"type":"object","default":{"password":"private-nested-value"}}
    },
    "required":["api_key","password","file"]
  }}}],
  "properties":{"api_key":{"name":"private-input-key"}},
  "text":"Open https://example.org/docs?language=zh and read https://example.org/file.pdf.",
  "relative":"/files/get?%58-Amz-Signature=private-relative-signature"
}`)
	clean, err := modelDiagnosticPayload("application/json", raw)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(clean, []byte("private-")) || bytes.Contains(clean, []byte("file.pdf")) {
		t.Fatal("diagnosis retained a schema example, file reference or credential")
	}
	for _, expected := range []string{
		`"api_key":{"type":"string","default":"[REDACTED]","examples":"[REDACTED]"}`,
		`"password":{"anyOf":[{"type":"string","const":"[REDACTED]"}]}`,
		`"file":{"type":"string","example":"[REDACTED]"}`,
		`"required":["api_key","password","file"]`,
		`"$schema":"https://json-schema.org/draft/2020-12/schema"`,
		`https://example.org/docs?language=zh and read [reference omitted]`,
	} {
		if !bytes.Contains(clean, []byte(expected)) {
			t.Errorf("missing %q in %s", expected, clean)
		}
	}
}

func TestModelDiagnosticPayloadMultipart(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, field := range [][2]string{
		{"prompt", "Retain the prompt even if it contains Bearer bonds"},
		{"n", "9007199254740993123456789"},
		{"request", `{"api_key":"nested-key-secret","keep":false,"f":{"file_url":"https://secret-host.invalid/key?Signature=url-secret"}}`},
		{"x-api-key", "field-secret"},
		{"input_audio", `{"format":"wav","data":"aGVsbG8="}`},
	} {
		if err := writer.WriteField(field[0], field[1]); err != nil {
			t.Fatal(err)
		}
	}
	file := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte("private-png-content"), 300)...)
	header := textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="image[]"; filename="private-filename.img"`},
		"Content-Type":        {`image/jpeg; name="private-type-name.img"`},
		"X-Signed-Header":     {"private-header-value"},
	}
	part, err := writer.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(file); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	form, err := multipart.NewReader(bytes.NewReader(body.Bytes()), writer.Boundary()).ReadForm(128)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = form.RemoveAll() })
	parsed, err := modelDiagnosticMultipart(form)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"nested-key-secret", "field-secret", "private-filename", "private-type-name", "private-header-value", "private-png-content", "secret-host", "url-secret", "aGVsbG8="} {
		if bytes.Contains(parsed, []byte(secret)) {
			t.Fatalf("diagnosis retained private multipart data")
		}
	}
	var formDiagnostic struct {
		Fields map[string][]string
		Files  map[string][]modelDiagnosticAttachment
	}
	if err := json.Unmarshal(parsed, &formDiagnostic); err != nil {
		t.Fatal(err)
	}
	summary := formDiagnostic.Files["image[]"][0]
	if summary.SizeBytes == nil || *summary.SizeBytes != int64(len(file)) || summary.DeclaredMIMEType != "image/jpeg" || summary.DetectedMIMEType != "image/png" {
		t.Fatalf("upload metadata incomplete: %+v", summary)
	}
	if formDiagnostic.Fields["n"][0] != "9007199254740993123456789" || !strings.Contains(formDiagnostic.Fields["request"][0], `"keep":false`) ||
		!strings.Contains(formDiagnostic.Fields["input_audio"][0], `"size_bytes":5`) || !strings.Contains(formDiagnostic.Fields["prompt"][0], "Bearer bonds") {
		t.Fatal("multipart text fields did not retain their safe values")
	}
}

func TestModelDiagnosticPayloadRejectsInvalidBodiesWithoutContent(t *testing.T) {
	for _, raw := range [][]byte{
		[]byte(`{"secret":"first"} {"secret":"second"}`),
		[]byte(`{"unexpected close"]`),
		[]byte(`{"prompt":"` + strings.Repeat("private-and-incomplete", 1<<17)),
	} {
		clean, err := modelDiagnosticPayload("application/json", raw)
		if err != errModelDiagnosticPayload || clean != nil {
			t.Fatalf("invalid body returned payload or an unsafe error: %v", err)
		}
	}
	if clean, err := modelDiagnosticPayload("multipart/form-data; boundary=z", []byte("--z\r\nContent-Disposition: form-data; name=private\r\n\r\nunfinished")); err != errModelDiagnosticPayload || clean != nil {
		t.Fatalf("truncated multipart body returned payload or an unsafe error: %v", err)
	}
}
