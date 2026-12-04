package portal

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

type openAPIPage struct {
	Limit  *int   `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

func (p openAPIPage) size() (int, error) {
	if p.Limit == nil {
		return 50, nil
	}
	if *p.Limit < 1 || *p.Limit > 100 {
		return 0, partnerInvalid("limit 须为 1–100 的整数")
	}
	return *p.Limit, nil
}

func openAPIQuery(c *gin.Context, allowed ...string) (url.Values, error) {
	values, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		return nil, partnerInvalid("查询参数格式错误")
	}
	for key, value := range values {
		valid := false
		for _, name := range allowed {
			valid = valid || key == name
		}
		if !valid || len(value) != 1 {
			return nil, partnerInvalid("查询含有未知或重复的参数")
		}
	}
	return values, nil
}

func openAPIQueryPage(query url.Values) (openAPIPage, error) {
	p := openAPIPage{Cursor: query.Get("cursor")}
	if query.Has("limit") {
		value, err := strconv.Atoi(query.Get("limit"))
		if err != nil {
			return p, partnerInvalid("limit 须为 1–100 的整数")
		}
		p.Limit = &value
	}
	return p, nil
}

type openAPIPosition struct {
	AsOf  time.Time `json:"as_of,omitempty"`
	At    time.Time `json:"at,omitempty"`
	ID    string    `json:"id"`
	Scope string    `json:"scope"`
}

func openAPIInvalidCursor() error {
	return &partnerError{Status: http.StatusBadRequest, Code: "invalid_cursor", Message: "分页游标无效，请从首页重新查询"}
}

func (a *Application) openAPICursorMAC(data []byte) []byte {
	mac := hmac.New(sha256.New, []byte(a.Config.AppKey))
	mac.Write([]byte("tokenhub/open-api/cursor/v1\x00"))
	mac.Write(data)
	return mac.Sum(nil)
}

func (a *Application) openAPINext(scope string, value openAPIPosition) string {
	value.Scope = scope
	data, _ := json.Marshal(value)
	codec := base64.RawURLEncoding
	return codec.EncodeToString(data) + "." + codec.EncodeToString(a.openAPICursorMAC(data))
}

func (a *Application) openAPICursor(raw, scope string) (openAPIPosition, error) {
	var value openAPIPosition
	if raw == "" {
		return value, nil
	}
	if len(raw) > 1024 {
		return value, openAPIInvalidCursor()
	}
	body, tag, ok := strings.Cut(raw, ".")
	codec := base64.RawURLEncoding
	data, dataErr := codec.DecodeString(body)
	signature, sigErr := codec.DecodeString(tag)
	if !ok || dataErr != nil || sigErr != nil || !hmac.Equal(signature, a.openAPICursorMAC(data)) ||
		json.Unmarshal(data, &value) != nil || value.Scope != scope || value.ID == "" {
		return openAPIPosition{}, openAPIInvalidCursor()
	}
	return value, nil
}

func openAPIReadError(c *gin.Context, err error) {
	e := partnerFailure(err)
	fail(c, e.Status, e.Code, e.Message, e.Retryable)
}
