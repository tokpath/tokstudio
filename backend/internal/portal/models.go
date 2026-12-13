package portal

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

func (a *Application) modelRoutes(r *gin.RouterGroup) {
	r.GET("/models", a.apiModels)
	r.GET("/balance", a.apiBalance)
	r.GET("/usage", a.apiKeyUsage)
	r.GET("/responses", a.responsesWebSocket)
	for path, op := range map[string]modelruntime.Operation{"/chat/completions": modelruntime.Chat, "/responses": modelruntime.Responses, "/messages": modelruntime.Messages, "/embeddings": modelruntime.Embedding, "/images/generations": modelruntime.Image, "/images/edits": modelruntime.ImageEdit, "/audio/speech": modelruntime.Speech, "/audio/transcriptions": modelruntime.Transcription, "/videos": modelruntime.Video} {
		r.POST(path, a.executeModel(op, false))
	}
	r.POST("/images/generations/async", a.executeModel(modelruntime.Image, true))
	r.POST("/images/edits/async", a.executeModel(modelruntime.ImageEdit, true))
	a.imageBatchRoutes(r.Group("/images/batches"))
	r.POST("/videos/generations", a.executeModel(modelruntime.Video, false))
	r.GET("/images/tasks/:id", a.imageTaskStatus)
	r.GET("/videos/:id", a.videoStatus)
	r.GET("/videos/:id/content", a.videoContent)
}
func (a *Application) apiKey(c *gin.Context) (usage.Key, bool) {
	header := c.GetHeader("Authorization")
	if header == "" && c.GetBool(messagesModelAPI) && c.GetHeader("X-Api-Key") != "" {
		header = "Bearer " + c.GetHeader("X-Api-Key")
	}
	if !strings.HasPrefix(header, "Bearer ") {
		fail(c, 401, "invalid_api_key", "请使用当前品牌 API Key", false)
		return usage.Key{}, false
	}
	return a.authenticateModelKey(c, strings.TrimPrefix(header, "Bearer "))
}

func (a *Application) authenticateModelKey(c *gin.Context, token string) (usage.Key, bool) {
	site := brand(c).ID
	var platformBrand string
	if a.internalHostname(bareHost(a.requestHost(c))) || a.allowLegacyChannel(c, site) {
		platformBrand = a.Installation.BrandID
	}
	k, e := a.Usage.AuthenticateSiteKey(c.Request.Context(), site, token, platformBrand, a.Installation.OperatorID)
	if e != nil {
		fail(c, 401, "invalid_api_key", "API Key 不可用或不属于当前品牌", false)
		return k, false
	}
	return k, true
}

// strictModelObject accepts only known keys and normalizes each to its
// canonical name before checking for duplicates. This keeps SDK converters
// from silently ignoring or overriding a supplied field.
func strictModelObject(raw []byte, allowed map[string]string) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	first, err := decoder.Token()
	if err != nil || first != json.Delim('{') {
		return nil, modelruntime.ErrInvalidRequest
	}
	fields := make(map[string]json.RawMessage, len(allowed))
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			return nil, modelruntime.ErrInvalidRequest
		}
		field, ok := allowed[name.(string)]
		if !ok {
			return nil, modelruntime.ErrUnsupported
		}
		var value json.RawMessage
		if _, duplicate := fields[field]; duplicate || decoder.Decode(&value) != nil || string(value) == "null" {
			return nil, modelruntime.ErrInvalidRequest
		}
		fields[field] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, modelruntime.ErrInvalidRequest
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, modelruntime.ErrInvalidRequest
	}
	return fields, nil
}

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
		obj := map[string]any{}
		for k, v := range c.Request.MultipartForm.Value {
			if len(v) != 1 {
				return nil, modelruntime.ErrInvalidRequest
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

func (a *Application) executeModel(op modelruntime.Operation, async bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		if op == modelruntime.Messages {
			c.Set(messagesModelAPI, true)
		}
		k, ok := a.apiKey(c)
		if !ok {
			return
		}
		diagnostic := a.captureModelDiagnostic(c, k.CustomerID, k.ID, 0)
		businessKey, ok := modelBusinessKey(c)
		if !ok {
			return
		}
		raw, e := modelBody(c, op)
		if e != nil {
			handleError(c, modelruntime.ErrInvalidRequest)
			return
		}
		input, e := modelruntime.DecodeProtocol(uuid.NewString(), op, raw)
		if value, ok := c.Get("model_upload"); e == nil && ok {
			input.SetMultipart(c.GetHeader("Content-Type"), value.([]byte))
		}
		if e != nil {
			handleError(c, e)
			return
		}
		ctx := diagnostic.admission(c.Request.Context())
		if async {
			request, err := a.Usage.SubmitImage(ctx, k, businessKey, input)
			if c.Request.Context().Err() != nil {
				return
			}
			if err != nil {
				handleError(c, err)
				return
			}
			path := "/v1/images/tasks/" + request.ID
			c.Header("Location", path)
			c.Header("Retry-After", "3")
			c.Header("X-TokenHub-Request-ID", request.ID)
			c.Header("X-TokenHub-Request-Status", request.Status)
			c.JSON(http.StatusAccepted, imageTaskView(request))
			return
		}
		streamed, disconnected := false, false
		var emit modelruntime.Emit
		if input.Stream {
			emit = func(ctx context.Context, event modelruntime.Event) error {
				if disconnected || c.Request.Context().Err() != nil {
					disconnected = true
					return usage.ErrClientDisconnected
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				if !streamed {
					c.Header("Content-Type", "text/event-stream")
					c.Header("Cache-Control", "no-cache, no-transform")
					c.Header("X-Accel-Buffering", "no")
					c.Header("X-TokenHub-Request-ID", event.RequestID)
					c.Status(200)
					streamed = true
				}
				if e := writeModelEvent(c, event.Type, event.Data); e != nil {
					disconnected = true
					return usage.ErrClientDisconnected
				}
				c.Writer.Flush()
				return nil
			}
		}
		out, e := a.Usage.Execute(ctx, k, businessKey, input, emit)
		if disconnected || c.Request.Context().Err() != nil {
			return
		}
		if streamed {
			if e != nil {
				message := "请求中断或用量待核实，请查询原请求"
				if op == modelruntime.Messages {
					b, _ := json.Marshal(messagesError(http.StatusBadGateway, message, out.Request.ID))
					_ = writeModelEvent(c, "error", b)
				} else {
					b, _ := json.Marshal(gin.H{"error": gin.H{"code": "request_interrupted", "message": message, "request_id": out.Request.ID}})
					_ = writeModelEvent(c, "", b)
				}
			}
			if op != modelruntime.Messages {
				_ = writeModelEvent(c, "", []byte("[DONE]"))
			}
			c.Writer.Flush()
			return
		}
		if out.Request.ID != "" {
			c.Header("X-TokenHub-Request-ID", out.Request.ID)
			c.Header("X-TokenHub-Request-Status", out.Request.Status)
			c.Set("request_id", out.Request.ID)
		}
		if e != nil {
			handleError(c, e)
			return
		}
		if len(out.Result.Binary) > 0 && (op != modelruntime.Video || len(out.Result.Output) == 0) {
			c.Data(200, out.Result.ContentType, out.Result.Binary)
			return
		}
		if len(out.Result.Output) > 0 {
			if op == modelruntime.Video {
				var video map[string]any
				if json.Unmarshal(out.Result.Output, &video) == nil {
					video["id"] = out.Request.ID
					video["status"] = videoProtocolStatus(out.Request.Status)
					c.JSON(200, video)
					return
				}
			}
			c.Data(200, "application/json", out.Result.Output)
			return
		}
		c.JSON(202, gin.H{"id": out.Request.ID, "object": "video", "status": videoProtocolStatus(out.Request.Status), "model": out.Request.CallName(), "created_at": out.Request.AcceptedAt.Unix(), "delivered_at": out.Request.DeliveredAt})
	}
}

func modelBusinessKey(c *gin.Context) (string, bool) {
	value := c.GetHeader("Idempotency-Key")
	if value == "" {
		return uuid.NewString(), true
	}
	if len(value) > 150 {
		fail(c, 400, "invalid_idempotency_key", "请求编号过长", false)
		return "", false
	}
	return value, true
}

func writeModelEvent(c *gin.Context, kind string, data []byte) error {
	if kind != "" {
		if _, err := fmt.Fprintf(c.Writer, "event: %s\n", kind); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(c.Writer, "data: %s\n\n", data)
	return err
}
func (a *Application) modelRequestForKey(c *gin.Context) (usage.Request, bool) {
	key, ok := a.apiKey(c)
	if !ok {
		return usage.Request{}, false
	}
	r, e := a.Usage.RequestForKey(c.Request.Context(), key, c.Param("id"))
	if e != nil {
		handleError(c, e)
		return r, false
	}
	return r, true
}

func imageTaskView(r usage.Request) gin.H {
	return gin.H{"id": r.ID, "object": "image.task", "status": videoProtocolStatus(r.Status),
		"model": r.CallName(), "created_at": r.AcceptedAt.Unix(), "delivered_at": r.DeliveredAt}
}

func (a *Application) imageTaskStatus(c *gin.Context) {
	r, ok := a.modelRequestForKey(c)
	if !ok {
		return
	}
	if !r.Operation.IsImage() || !r.AsyncImage && !r.Streaming {
		handleError(c, modelruntime.ErrInvalidRequest)
		return
	}
	view := imageTaskView(r)
	if r.Status == "completed" {
		ctx := c.Request.Context()
		meta, err := a.Usage.ResultMetadata(ctx, r.CustomerID, r.ID)
		if err != nil {
			handleError(c, err)
			return
		}
		if meta == nil {
			if r.CompletedAt != nil && r.CompletedAt.Add(a.Usage.ResultRetention).After(time.Now()) {
				fail(c, http.StatusServiceUnavailable, "result_unavailable", "结果暂不可用，请使用原请求编号重试", true)
			} else {
				handleError(c, usage.ErrResultUnavailable)
			}
			return
		}
		result, err := a.Usage.ReadResult(ctx, r.CustomerID, r.ID)
		if err != nil || len(result.Output) == 0 {
			if errors.Is(err, usage.ErrResultUnavailable) && !meta.ExpiresAt.After(time.Now()) {
				handleError(c, err)
			} else {
				fail(c, http.StatusServiceUnavailable, "result_unavailable", "结果暂不可用，请使用原请求编号重试", true)
			}
			return
		}
		view["result"], view["expires_at"] = result.Output, meta.ExpiresAt.Unix()
	}
	if r.Reason != "" && r.Status != "completed" {
		view["reason"] = r.Reason
	}
	c.JSON(http.StatusOK, view)
}

func (a *Application) videoStatus(c *gin.Context) {
	r, ok := a.modelRequestForKey(c)
	if !ok {
		return
	}
	if r.Operation != modelruntime.Video {
		handleError(c, modelruntime.ErrInvalidRequest)
		return
	}
	updated, e := a.Usage.RefreshAsync(c.Request.Context(), r.ID)
	if e == nil {
		r = updated
	}
	c.JSON(200, gin.H{"id": r.ID, "object": "video", "status": videoProtocolStatus(r.Status), "model": r.CallName(), "created_at": r.AcceptedAt.Unix(), "delivered_at": r.DeliveredAt, "reason": r.Reason})
}
func (a *Application) videoContent(c *gin.Context) {
	r, ok := a.modelRequestForKey(c)
	if !ok {
		return
	}
	result, e := a.Usage.DownloadAsync(c.Request.Context(), r.CustomerID, r.ID)
	if e != nil {
		handleError(c, e)
		return
	}
	c.Data(200, result.ContentType, result.Binary)
}
func requestSummaryDTO(r usage.Request, keyName *string) gin.H {
	held := ledger.Zero()
	switch r.Status {
	case "accepted", "executing", "submitted", "awaiting_usage":
		held = r.EstimateATG
	}
	name := "网页体验"
	if keyName != nil {
		name = *keyName
	}
	out := gin.H{"id": r.ID, "model_id": r.CallName(), "key_name": name, "source": r.Source, "status": r.Status, "actual_atg": r.ActualATG, "charged_atg": r.ChargedATG, "corrected_atg": r.CorrectedATG, "corrected_charged_atg": r.CorrectedChargedATG, "net_actual_atg": r.ActualATG.Sub(r.CorrectedATG), "net_charged_atg": r.ChargedATG.Sub(r.CorrectedChargedATG), "held_atg": held, "created_at": r.AcceptedAt, "reason": r.Reason}
	if r.DeliveredAt != nil {
		out["delivered_at"] = r.DeliveredAt
	}
	return out
}

func (a *Application) requestDTO(ctx context.Context, r usage.Request) (gin.H, error) {
	var keyName *string
	if key, e := a.Usage.GetKey(ctx, r.CustomerID, r.KeyID); e == nil {
		keyName = &key.Name
	}
	out := requestSummaryDTO(r, keyName)
	meta, e := a.Usage.ResultMetadata(ctx, r.CustomerID, r.ID)
	if e != nil {
		return nil, e
	}
	if meta != nil {
		out["result_url"] = "/api/v1/me/requests/" + r.ID + "/result"
		out["result_expires_at"] = meta.ExpiresAt
	}
	if e = a.billingDetails(ctx, r, out); e != nil {
		return nil, e
	}
	return out, nil
}
func (a *Application) requests(c *gin.Context) {
	rows, e := a.Usage.ListRequestsPage(c.Request.Context(), subject(c).Customer.Customer.ID, c.Query("cursor"), c.Query("q"), 51)
	if e != nil {
		handleError(c, e)
		return
	}
	next := ""
	if len(rows) > 50 {
		rows = rows[:50]
		next = usage.RequestCursor(rows[49].Request)
	}
	items := make([]gin.H, 0, len(rows))
	for _, r := range rows {
		items = append(items, requestSummaryDTO(r.Request, r.KeyName))
	}
	c.JSON(200, gin.H{"items": items, "next_cursor": next})
}
func (a *Application) requestDetail(c *gin.Context) {
	r, e := a.Usage.GetRequest(c.Request.Context(), subject(c).Customer.Customer.ID, c.Param("id"))
	if e != nil {
		handleError(c, e)
		return
	}
	dto, e := a.requestDTO(c.Request.Context(), r)
	if e != nil {
		handleError(c, e)
		return
	}
	c.JSON(200, dto)
}
func (a *Application) requestResult(c *gin.Context) {
	ctx := c.Request.Context()
	customerID, requestID := subject(c).Customer.Customer.ID, c.Param("id")
	view := c.Query("view")
	if view == "preview" || view == "image" {
		var imageIndex int
		if view == "image" {
			index := c.Query("index")
			var err error
			imageIndex, err = strconv.Atoi(index)
			if err != nil || imageIndex < 0 || imageIndex >= maxPlaygroundPreviewImages || index != strconv.Itoa(imageIndex) {
				handleError(c, modelruntime.ErrInvalidRequest)
				return
			}
		}
		request, meta, result, err := a.Usage.ReadCustomerResultPreview(ctx, customerID, requestID)
		if err != nil {
			handleError(c, err)
			return
		}
		if view == "image" {
			writeResultPreviewImage(c, request, result, imageIndex)
			return
		}
		writeResultPreview(c, http.StatusOK, request, meta, result)
		return
	}
	result, e := a.Usage.ReadCustomerResult(ctx, customerID, requestID)
	if e != nil {
		handleError(c, e)
		return
	}
	if len(result.Binary) > 0 {
		c.Header("Content-Disposition", "attachment")
		c.Data(200, result.ContentType, result.Binary)
		return
	}
	c.Data(200, "application/json", result.Output)
}
func (a *Application) playground(c *gin.Context) {
	customerID := subject(c).Customer.Customer.ID
	diagnostic := a.captureModelDiagnostic(c, customerID, "", 0)
	businessKey, ok := key(c)
	if !ok {
		return
	}
	raw, e := modelBody(c, modelruntime.Transcription)
	if e != nil {
		handleError(c, modelruntime.ErrInvalidRequest)
		return
	}
	var in struct{ KeyID, Model, Capability, Input, Voice, ResponseFormat, Seconds, File, Filename string }
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		handleError(c, modelruntime.ErrInvalidRequest)
		return
	}
	decode := func(k string, v *string) { _ = json.Unmarshal(fields[k], v) }
	decode("key_id", &in.KeyID)
	if _, e = uuid.Parse(in.KeyID); e != nil {
		fail(c, http.StatusBadRequest, "playground_key_required", "请选择用于网页体验的 API Key。", false)
		return
	}
	decode("model", &in.Model)
	decode("capability", &in.Capability)
	decode("input", &in.Input)
	decode("voice", &in.Voice)
	decode("response_format", &in.ResponseFormat)
	decode("seconds", &in.Seconds)
	decode("file", &in.File)
	decode("filename", &in.Filename)
	op := modelruntime.Operation(in.Capability)
	if op == "image" {
		op = modelruntime.Image
	}
	if op == "video" {
		op = modelruntime.Video
	}
	obj := map[string]any{"model": in.Model}
	switch op {
	case modelruntime.Chat:
		obj["messages"] = []any{gin.H{"role": "user", "content": in.Input}}
	case modelruntime.Responses:
		obj["input"] = in.Input
	case modelruntime.Embedding:
		obj["input"] = in.Input
	case modelruntime.Image:
		obj["prompt"] = in.Input
	case modelruntime.ImageEdit:
		obj["prompt"] = in.Input
		obj["image"] = gin.H{"image": in.File}
	case modelruntime.Speech:
		obj["input"] = in.Input
		if in.Voice != "" {
			obj["voice"] = in.Voice
		}
		if in.ResponseFormat != "" {
			obj["response_format"] = in.ResponseFormat
		}
	case modelruntime.Transcription:
		obj["file"] = in.File
		obj["filename"] = in.Filename
	case modelruntime.Video:
		obj["prompt"] = in.Input
		if in.Seconds != "" {
			obj["seconds"] = in.Seconds
		}
	default:
		handleError(c, modelruntime.ErrUnsupported)
		return
	}
	if value, ok := fields["parameters"]; ok {
		var parameters map[string]json.RawMessage
		var encoded string
		if json.Unmarshal(value, &encoded) == nil {
			value = json.RawMessage(encoded)
		}
		if json.Unmarshal(value, &parameters) != nil {
			handleError(c, modelruntime.ErrInvalidRequest)
			return
		}
		for name, value := range parameters {
			if contains([]string{"key_id", "model", "messages", "input", "prompt", "file", "filename", "image", "images", "stream"}, name) {
				handleError(c, modelruntime.ErrUnsupported)
				return
			}
			var decoded any
			decoder := json.NewDecoder(strings.NewReader(string(value)))
			decoder.UseNumber()
			if decoder.Decode(&decoded) != nil {
				handleError(c, modelruntime.ErrInvalidRequest)
				return
			}
			obj[name] = decoded
		}
	}
	encoded, _ := json.Marshal(obj)
	input, e := modelruntime.DecodeProtocol(uuid.NewString(), op, encoded)
	if e != nil {
		handleError(c, e)
		return
	}
	out, e := a.Usage.ExecutePlayground(diagnostic.admission(c.Request.Context()), customerID, brand(c).ID, in.KeyID, businessKey, input)
	if c.Request.Context().Err() != nil {
		return
	}
	switch {
	case errors.Is(e, usage.ErrModelNotAllowed):
		fail(c, http.StatusForbidden, "playground_model_not_allowed", "所选 API Key 的模型范围不包含此模型。", false)
	case errors.Is(e, usage.ErrKey):
		fail(c, http.StatusBadRequest, "playground_key_unavailable", "所选 API Key 不可用，请选择当前账号的有效 Key。", false)
	case errors.Is(e, catalog.ErrModelNotVisible):
		handleError(c, modelruntime.ErrUnsupported)
	case e != nil:
		handleError(c, e)
	default:
		status := http.StatusOK
		switch out.Request.Status {
		case "accepted", "executing", "submitted", "awaiting_usage":
			status = http.StatusAccepted
		}
		a.writePlaygroundResult(c, status, out.Request, out.Result)
	}
}

func (a *Application) playgroundRequest(c *gin.Context) {
	r, e := a.Usage.GetPlaygroundRequest(c.Request.Context(), subject(c).Customer.Customer.ID, brand(c).ID, c.Query("key_id"), c.Query("idempotency_key"))
	if e != nil {
		handleError(c, e)
		return
	}
	a.writePlaygroundResult(c, http.StatusOK, r, modelruntime.Result{})
}

func videoProtocolStatus(status string) string {
	switch status {
	case "accepted":
		return "queued"
	case "executing", "submitted", "awaiting_usage":
		return "in_progress"
	case "free":
		return "failed"
	}
	return status
}

// apiModels exposes only this verified key's current authorized public models.
func (a *Application) apiModels(c *gin.Context) {
	if c.Request.URL.Query().Has("view") {
		a.apiModelDetails(c)
		return
	}
	a.writeAPIModels(c, false)
}

func (a *Application) writeAPIModels(c *gin.Context, imagesOnly bool) {
	k, ok := a.apiKey(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	ownership, e := a.Organization.CurrentOwnership(ctx, nil, k.CustomerID)
	if e != nil {
		handleError(c, e)
		return
	}
	op, e := a.Organization.GetOperator(ctx, nil, ownership.OperatorID)
	if e != nil {
		handleError(c, e)
		return
	}
	if op.BrandID != k.BrandID {
		handleError(c, organization.ErrForbidden)
		return
	}
	allowed, e := a.allowedKeyModelIDs(ctx, k)
	if e != nil {
		handleError(c, e)
		return
	}
	rows, e := a.callableCatalogInPool(ctx, op, k.ModelPoolID(), false, allowed)
	if e != nil {
		handleError(c, e)
		return
	}
	data := []gin.H{}
	for _, m := range rows {
		if m.Status != "available" {
			continue
		}
		if imagesOnly {
			var images bool
			for _, capability := range m.Capabilities {
				images = images || capability.Operation.IsImage()
			}
			if !images {
				continue
			}
		}
		data = append(data, gin.H{"id": m.ID, "object": "model", "owned_by": brand(c).Name})
	}
	c.JSON(200, gin.H{"object": "list", "data": data})
}
