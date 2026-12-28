package portal

import (
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

const (
	elevenLabsModelAPI     = "elevenlabs_model_api"
	elevenLabsOutputFormat = "mp3_44100_128"
)

var elevenLabsVoiceID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
var elevenLabsSpeechFields = map[string]string{"model_id": "model_id", "text": "text"}

func (a *Application) elevenLabsRoutes(r *gin.RouterGroup) {
	r.POST("/text-to-speech/:voice_id", a.elevenLabsSpeech)
}

func elevenLabsError(code, message string) gin.H {
	return gin.H{"detail": gin.H{"status": code, "message": message}}
}

func (a *Application) elevenLabsSpeech(c *gin.Context) {
	key, ok := a.authenticateModelKey(c, c.GetHeader("xi-api-key"))
	if !ok {
		return
	}
	diagnostic := a.captureModelDiagnostic(c, key.CustomerID, key.ID, 0)
	businessKey, ok := modelBusinessKey(c)
	if !ok {
		return
	}
	if contentType := c.GetHeader("Content-Type"); contentType != "" {
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || mediaType != "application/json" {
			handleError(c, modelruntime.ErrInvalidRequest)
			return
		}
	}
	if diagnostic != nil {
		voice := c.Param("voice_id")
		if elevenLabsVoiceID.MatchString(voice) {
			diagnostic.protocol.Voice = voice
		}
		if query, e := url.ParseQuery(c.Request.URL.RawQuery); e == nil && query.Get("output_format") == elevenLabsOutputFormat {
			diagnostic.protocol.OutputFormat = elevenLabsOutputFormat
		}
	}
	raw, err := modelBody(c, modelruntime.Speech)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			fail(c, http.StatusRequestEntityTooLarge, "invalid_input", "请求内容过大", false)
			return
		}
		handleError(c, modelruntime.ErrInvalidRequest)
		return
	}
	input, err := elevenLabsSpeechInput(c.Param("voice_id"), c.Request.URL.RawQuery, raw)
	if err != nil {
		handleError(c, err)
		return
	}
	ctx := diagnostic.admission(c.Request.Context())
	out, err := a.Usage.Execute(ctx, key, businessKey, input, nil)
	if ctx.Err() != nil {
		return
	}
	if out.Request.ID != "" {
		c.Header("X-TokenHub-Request-ID", out.Request.ID)
		c.Header("X-TokenHub-Request-Status", out.Request.Status)
		c.Set("request_id", out.Request.ID)
	}
	if err != nil {
		handleError(c, err)
		return
	}
	if len(out.Result.Binary) == 0 {
		handleError(c, &modelruntime.UpstreamFailure{})
		return
	}
	c.Data(http.StatusOK, "audio/mpeg", out.Result.Binary)
}

func elevenLabsSpeechInput(voiceID, rawQuery string, body []byte) (modelruntime.Request, error) {
	if !elevenLabsVoiceID.MatchString(voiceID) {
		return modelruntime.Request{}, modelruntime.ErrInvalidRequest
	}
	query, err := url.ParseQuery(rawQuery)
	format := query["output_format"]
	supportedFormat := len(query) == 0 || len(query) == 1 && len(format) == 1 && format[0] == elevenLabsOutputFormat
	if err != nil || !supportedFormat {
		return modelruntime.Request{}, modelruntime.ErrInvalidRequest
	}
	fields, err := strictModelObject(body, elevenLabsSpeechFields)
	direct := errors.Is(err, modelruntime.ErrUnsupported)
	if direct {
		err = json.Unmarshal(body, &fields)
	}
	if err != nil {
		return modelruntime.Request{}, modelruntime.ErrInvalidRequest
	}
	var model, text string
	if json.Unmarshal(fields["model_id"], &model) != nil || json.Unmarshal(fields["text"], &text) != nil ||
		strings.TrimSpace(model) == "" || strings.TrimSpace(text) == "" {
		return modelruntime.Request{}, modelruntime.ErrInvalidRequest
	}
	canonical, err := json.Marshal(map[string]string{
		"model":           model,
		"input":           text,
		"voice":           voiceID,
		"response_format": "mp3",
	})
	if err != nil {
		return modelruntime.Request{}, err
	}
	input, err := modelruntime.DecodeProtocol(uuid.NewString(), modelruntime.Speech, canonical)
	if err != nil {
		return modelruntime.Request{}, err
	}
	input.ElevenLabsExplicitFormat = len(format) > 0
	if direct {
		err = input.SetDirectBody(modelruntime.ProtocolElevenLabsSpeech, body)
		return input, err
	}
	if err := input.SetNativeBody(modelruntime.ProtocolElevenLabsSpeech, body); err != nil {
		return modelruntime.Request{}, err
	}
	return input, nil
}
