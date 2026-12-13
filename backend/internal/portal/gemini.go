package portal

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/platform/httpx"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

const geminiModelAPI = "gemini_model_api"

func geminiModelProtocol(c *gin.Context) {
	c.Set(geminiModelAPI, true)
}

func (a *Application) geminiRoutes(r *gin.RouterGroup) {
	// Gin decodes the URL path once. The catch-all keeps slashes in public IDs.
	r.POST("/models/*modelAction", a.geminiGenerateContent)
}

func (a *Application) geminiGenerateContent(c *gin.Context) {
	path := strings.TrimPrefix(c.Param("modelAction"), "/")
	model, stream := strings.CutSuffix(path, ":streamGenerateContent")
	if !stream {
		var ok bool
		model, ok = strings.CutSuffix(path, ":generateContent")
		if !ok {
			fail(c, http.StatusNotFound, "not_found", "接口不存在", false)
			return
		}
	}
	key, ok := a.authenticateModelKey(c, c.GetHeader("X-Goog-Api-Key"))
	if !ok {
		return
	}
	diagnostic := a.captureModelDiagnostic(c, key.CustomerID, key.ID, 0)
	query, err := url.ParseQuery(c.Request.URL.RawQuery)
	alt := query["alt"]
	validFormat := stream && len(query) == 1 && len(alt) == 1 && alt[0] == "sse" ||
		!stream && (len(query) == 0 || len(query) == 1 && len(alt) == 1 && alt[0] == "json")
	if err != nil || !validFormat || strings.TrimSpace(model) == "" {
		handleError(c, modelruntime.ErrInvalidRequest)
		return
	}
	if diagnostic != nil {
		diagnostic.protocol.Action = "generateContent"
		if stream {
			diagnostic.protocol.Action = "streamGenerateContent"
		}
		if modelDiagnosticModel.MatchString(model) {
			diagnostic.protocol.Model = model
		}
		diagnostic.protocol.Alt = query.Get("alt")
	}
	businessKey, ok := modelBusinessKey(c)
	if !ok {
		return
	}
	diagnostic.phase("body")
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 16<<20))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			fail(c, http.StatusRequestEntityTooLarge, "invalid_input", "请求内容过大", false)
		} else {
			handleError(c, modelruntime.ErrInvalidRequest)
		}
		return
	}
	diagnostic.body(raw)
	id := uuid.NewString()
	input, err := decodeGemini(c.Request.Context(), id, model, stream, raw)
	if errors.Is(err, modelruntime.ErrUnsupported) {
		input, err = directGemini(id, model, stream, raw)
	}
	if errors.Is(err, modelruntime.ErrUnsupported) {
		fail(c, http.StatusBadRequest, "invalid_input", "Gemini 接口支持文本对话、自定义函数和部分生成参数", false)
		return
	}
	if err != nil {
		handleError(c, err)
		return
	}
	a.executeGemini(diagnostic.admission(c.Request.Context()), c, key, businessKey, input)
}

func (a *Application) executeGemini(ctx context.Context, c *gin.Context, key usage.Key, businessKey string, input modelruntime.Request) {
	streamed, disconnected := false, false
	var emit modelruntime.Emit
	if input.Stream {
		output := newGeminiStreamOutput()
		defer output.close()
		emit = func(ctx context.Context, event modelruntime.Event) error {
			if disconnected || c.Request.Context().Err() != nil {
				disconnected = true
				return usage.ErrClientDisconnected
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			var frames []json.RawMessage
			if len(event.NativeBody) != 0 {
				frames = []json.RawMessage{event.NativeBody}
			} else {
				var err error
				frames, err = output.frames(event.Data, input.PublicModel)
				if err != nil {
					return err
				}
			}
			if len(frames) == 0 {
				return nil
			}
			if !streamed {
				c.Header("Content-Type", "text/event-stream")
				c.Header("Cache-Control", "no-cache, no-transform")
				c.Header("X-Accel-Buffering", "no")
				c.Header("X-TokenHub-Request-ID", event.RequestID)
				c.Status(http.StatusOK)
				streamed = true
			}
			for _, frame := range frames {
				if err := writeModelEvent(c, "", frame); err != nil {
					disconnected = true
					return usage.ErrClientDisconnected
				}
				c.Writer.Flush()
			}
			return nil
		}
	}
	result, err := a.Usage.Execute(ctx, key, businessKey, input, emit)
	if disconnected || c.Request.Context().Err() != nil {
		return
	}
	if streamed {
		if err != nil {
			message := httpx.LocalizedErrorMessage(httpx.RequestLocale(c.Request), "upstream_error", httpx.UpstreamUnavailableMessage)
			body, _ := json.Marshal(geminiError(http.StatusBadGateway, message))
			_ = writeModelEvent(c, "", body)
			c.Writer.Flush()
		}
		return
	}
	if result.Request.ID != "" {
		c.Header("X-TokenHub-Request-ID", result.Request.ID)
		c.Header("X-TokenHub-Request-Status", result.Request.Status)
		c.Set("request_id", result.Request.ID)
	}
	switch {
	case err != nil:
		handleError(c, err)
	case input.Stream:
		handleError(c, &modelruntime.UpstreamFailure{})
	default:
		body, err := geminiModelOutput(result.Result.Output, input.PublicModel)
		if err != nil {
			handleError(c, err)
			return
		}
		c.Data(http.StatusOK, "application/json", body)
	}
}

func geminiError(status int, message string) gin.H {
	var code string
	switch status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType:
		code = "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		code = "UNAUTHENTICATED"
	case http.StatusForbidden:
		code = "PERMISSION_DENIED"
	case http.StatusNotFound:
		code = "NOT_FOUND"
	case http.StatusConflict:
		code = "ABORTED"
	case http.StatusGone:
		code = "FAILED_PRECONDITION"
	case http.StatusTooManyRequests:
		code = "RESOURCE_EXHAUSTED"
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		code = "UNAVAILABLE"
	case http.StatusGatewayTimeout:
		code = "DEADLINE_EXCEEDED"
	default:
		code = "INTERNAL"
	}
	return gin.H{"error": gin.H{"code": status, "message": message, "status": code}}
}
