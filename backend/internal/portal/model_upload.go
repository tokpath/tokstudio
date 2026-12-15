package portal

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func modelBody(c *gin.Context, op modelruntime.Operation) ([]byte, error) {
	capture, _ := c.Get(modelDiagnosticContextKey)
	diagnostic, _ := capture.(*modelDiagnosticCapture)
	diagnostic.phase("body")
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<20)
	if strings.HasPrefix(c.GetHeader("Content-Type"), "multipart/form-data") {
		var upload bytes.Buffer
		c.Request.Body = io.NopCloser(io.TeeReader(c.Request.Body, &upload))
		if e := c.Request.ParseMultipartForm(16 << 20); e != nil {
			return nil, e
		}
		defer c.Request.MultipartForm.RemoveAll()
		c.Set("model_upload", upload.Bytes())
		diagnostic.multipart(c.Request.MultipartForm)
		if op == modelruntime.ImageEdit {
			return multipartImageEdit(c)
		}
		form := c.Request.MultipartForm
		if op != modelruntime.Transcription || len(form.File) != 1 || len(form.File["file"]) != 1 {
			return nil, modelruntime.ErrInvalidRequest
		}
		obj := map[string]any{}
		for k, v := range form.Value {
			if len(v) != 1 || k == "file" || k == "filename" {
				return nil, modelruntime.ErrInvalidRequest
			}
			if k == "stream" {
				if v[0] != "true" && v[0] != "false" {
					return nil, modelruntime.ErrInvalidRequest
				}
				obj[k] = v[0] == "true"
				continue
			}
			obj[k] = v[0]
		}
		file, header, e := c.Request.FormFile("file")
		if e != nil {
			return nil, e
		}
		defer file.Close()
		raw, e := io.ReadAll(io.LimitReader(file, (16<<20)+1))
		if e != nil || len(raw) > 16<<20 {
			return nil, modelruntime.ErrInvalidRequest
		}
		obj["file"] = base64.StdEncoding.EncodeToString(raw)
		obj["filename"] = header.Filename
		return json.Marshal(obj)
	}
	raw, err := io.ReadAll(c.Request.Body)
	if err == nil {
		diagnostic.body(raw)
	}
	return raw, err
}
func multipartImageEdit(c *gin.Context) ([]byte, error) {
	form := c.Request.MultipartForm
	body := make(map[string]any, len(form.Value)+2)
	for key, vals := range form.Value {
		if len(vals) != 1 {
			return nil, modelruntime.ErrInvalidRequest
		}
		switch key {
		case "n", "output_compression", "partial_images":
			value, err := strconv.Atoi(vals[0])
			if err != nil {
				return nil, modelruntime.ErrInvalidRequest
			}
			body[key] = value
		case "stream":
			if vals[0] != "true" && vals[0] != "false" {
				return nil, modelruntime.ErrInvalidRequest
			}
			body[key] = vals[0] == "true"
		default:
			body[key] = vals[0]
		}
	}
	images := make([]map[string][]byte, 0)
	if len(form.File["image"]) > 0 && len(form.File["image[]"]) > 0 {
		return nil, modelruntime.ErrInvalidRequest
	}
	for key, files := range form.File {
		if key != "image" && key != "image[]" && key != "mask" || key == "mask" && len(files) != 1 {
			return nil, modelruntime.ErrInvalidRequest
		}
		for _, header := range files {
			f, err := header.Open()
			if err != nil {
				return nil, err
			}
			raw, err := io.ReadAll(io.LimitReader(f, (16<<20)+1))
			_ = f.Close()
			if err != nil || len(raw) == 0 || len(raw) > 16<<20 {
				return nil, modelruntime.ErrInvalidRequest
			}
			if key == "mask" {
				if body["mask"] != nil {
					return nil, modelruntime.ErrInvalidRequest
				}
				body["mask"] = raw
			} else {
				images = append(images, map[string][]byte{"image": raw})
			}
		}
	}
	if len(images) > 0 {
		if body["image"] != nil || body["images"] != nil {
			return nil, modelruntime.ErrInvalidRequest
		}
		body["images"] = images
	}
	return json.Marshal(body)
}

// The browser submits local identifiers and input fields, not a provider
// request. Build an upstream form only from its validated model projection.
// The standard path still uses the same canonical input for SDK conversion.
func playgroundUpload(input *modelruntime.Request, header *multipart.FileHeader, encoded string, fields map[string]any) error {
	name := "file"
	switch input.Operation {
	case modelruntime.ImageEdit:
		name = "image"
	case modelruntime.Transcription:
	default:
		return modelruntime.ErrInvalidRequest
	}
	var raw bytes.Buffer
	form := multipart.NewWriter(&raw)
	for key, value := range fields {
		if key == "file" || key == "image" || key == "filename" {
			continue
		}
		if strings.ContainsAny(key, "\r\n") {
			return modelruntime.ErrInvalidRequest
		}
		text, ok := value.(string)
		if !ok {
			data, err := json.Marshal(value)
			if err != nil {
				return modelruntime.ErrInvalidRequest
			}
			text = string(data)
		}
		if err := form.WriteField(key, text); err != nil {
			return err
		}
	}
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": name, "filename": header.Filename}))
	h.Set("Content-Type", header.Header.Get("Content-Type"))
	part, err := form.CreatePart(h)
	if err != nil {
		return err
	}
	if _, err = io.Copy(part, base64.NewDecoder(base64.StdEncoding, strings.NewReader(encoded))); err != nil {
		return modelruntime.ErrInvalidRequest
	}
	if err := form.Close(); err != nil {
		return err
	}
	input.SetMultipart(form.FormDataContentType(), raw.Bytes())
	return nil
}

// The playground is the client. Compose a native generateContent request for
// image-only Gemini models here, before the ordinary direct dispatch path.
func playgroundGeminiImage(input *modelruntime.Request, prompt, encoded string) error {
	parts := []gin.H{{"text": prompt}}
	if input.Operation == modelruntime.ImageEdit {
		header := encoded[:min(len(encoded), 684)]
		sample, err := base64.StdEncoding.DecodeString(header)
		mimeType := http.DetectContentType(sample)
		if err != nil || (mimeType != "image/png" && mimeType != "image/jpeg" && mimeType != "image/webp") {
			return modelruntime.ErrInvalidRequest
		}
		parts = append(parts, gin.H{"inlineData": gin.H{"data": encoded, "mimeType": mimeType}})
	}
	raw, err := json.Marshal(gin.H{
		"contents":         []gin.H{{"role": "user", "parts": parts}},
		"generationConfig": gin.H{"responseModalities": []string{"TEXT", "IMAGE"}},
	})
	if err != nil {
		return err
	}
	return input.SetDirectBody(modelruntime.ProtocolGeminiGenerateContent, raw)
}
