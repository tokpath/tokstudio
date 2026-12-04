package portal

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/httpx"
	"github.com/tokpath/tokstudio/backend/internal/usage"
	"gorm.io/gorm"
)

type partnerError struct {
	Status    int    `json:"-"`
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
	Details   any    `json:"details,omitempty"`
}

func (e *partnerError) Error() string { return e.Code }

func partnerInvalid(message string) error {
	return &partnerError{Status: http.StatusBadRequest, Code: "invalid_params", Message: message}
}

func partnerNotFound() *partnerError {
	return &partnerError{Status: http.StatusNotFound, Code: "not_found", Message: "记录不存在或不属于当前范围"}
}

func partnerIdempotencyConflict() error {
	return &partnerError{Status: http.StatusConflict, Code: "idempotency_conflict", Message: "同一幂等编号已用于不同请求"}
}

func partnerFailure(err error) partnerError {
	var public *partnerError
	if errors.As(err, &public) {
		return *public
	}
	switch {
	case errors.Is(err, organization.ErrNotFound), errors.Is(err, gorm.ErrRecordNotFound):
		return *partnerNotFound()
	case errors.Is(err, organization.ErrInvalidInput), errors.Is(err, commerce.ErrInvalidInput), errors.Is(err, ledger.ErrAmount), errors.Is(err, ledger.ErrPeriod), errors.Is(err, usage.ErrKey):
		return partnerError{Status: 400, Code: "invalid_params", Message: "请求参数格式错误或超出限制"}
	case errors.Is(err, organization.ErrForbidden), errors.Is(err, organization.ErrFrozen), errors.Is(err, organization.ErrBusinessClosed), errors.Is(err, ledger.ErrMonetaryNotReady):
		return partnerError{Status: 403, Code: "forbidden", Message: "当前经营状态或权限不允许本次操作"}
	case errors.Is(err, organization.ErrConflict), errors.Is(err, commerce.ErrConflict):
		return partnerError{Status: 409, Code: "conflict", Message: "当前记录与请求存在冲突"}
	case errors.Is(err, usage.ErrConflict):
		return partnerError{Status: 409, Code: "state_conflict", Message: "当前对象状态不允许本次操作"}
	case errors.Is(err, cooperation.ErrCoverage):
		return partnerError{Status: 409, Code: "insufficient_sales_capacity", Message: "可售额度不足，本次未发放。"}
	case errors.Is(err, incentives.ErrNotReady), errors.Is(err, context.DeadlineExceeded):
		return partnerError{Status: 503, Code: "service_unavailable", Message: "临时服务不可用，请稍后重试。", Retryable: true}
	default:
		return partnerError{Status: 500, Code: "internal_error", Message: "处理失败，请沿用本次操作编号重试", Retryable: true}
	}
}

func decodePartnerParams(raw json.RawMessage, dst any) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return partnerInvalid("请求参数必须是 JSON 对象")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil || d.Decode(new(any)) != io.EOF || !exactPartnerFields(raw, reflect.TypeOf(dst)) {
		return partnerInvalid("请求参数格式错误或含有未知字段")
	}
	return nil
}

var jsonUnmarshaler = reflect.TypeOf((*json.Unmarshaler)(nil)).Elem()

// The standard decoder accepts aliases that differ only by case, as well as
// repeated members. Reject them before checking any authorization or replay.
func exactPartnerFields(raw json.RawMessage, target reflect.Type) bool {
	for target.Kind() == reflect.Pointer {
		target = target.Elem()
	}
	if reflect.PointerTo(target).Implements(jsonUnmarshaler) {
		return true
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' || target.Kind() != reflect.Struct {
		return true
	}
	fields := make(map[string]reflect.Type)
	partnerFieldTypes(target, fields)
	d := json.NewDecoder(bytes.NewReader(raw))
	_, _ = d.Token()
	for d.More() {
		name, err := d.Token()
		if err != nil {
			return false
		}
		key, ok := name.(string)
		field, exists := fields[key]
		var value json.RawMessage
		if !ok || !exists || d.Decode(&value) != nil || !exactPartnerFields(value, field) {
			return false
		}
		delete(fields, key)
	}
	return true
}

func partnerFieldTypes(target reflect.Type, fields map[string]reflect.Type) {
	for i := 0; i < target.NumField(); i++ {
		field := target.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		switch {
		case name == "-":
			continue
		case name == "" && field.Anonymous && field.Type.Kind() == reflect.Struct:
			partnerFieldTypes(field.Type, fields)
		case field.IsExported():
			if name == "" {
				name = field.Name
			}
			fields[name] = field.Type
		}
	}
}

type partnerEnvelope struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type partnerCaller struct {
	ID, OperatorID, BrandID string
}

func (a *Application) partnerAPI(c *gin.Context) {
	caller, err := a.authenticatePartner(c)
	if err != nil {
		writePartnerError(c, err)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	var request partnerEnvelope
	data, err := io.ReadAll(c.Request.Body)
	if err != nil {
		writePartnerError(c, partnerInvalid("请求内容格式错误"))
		return
	}
	if err = decodePartnerParams(data, &request); err != nil {
		writePartnerError(c, err)
		return
	}
	params := bytes.TrimSpace(request.Params)
	if request.Method == "" || len(params) == 0 || params[0] != '{' {
		writePartnerError(c, partnerInvalid("请求必须包含方法名和参数对象"))
		return
	}
	result, err := a.dispatchPartner(c, caller, request)
	if err != nil {
		writePartnerError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"request_id": c.GetString("request_id"), "result": result})
}

func writePartnerError(c *gin.Context, err error) {
	failure := partnerFailure(err)
	failure.Message = httpx.LocalizedErrorMessage(httpx.RequestLocale(c.Request), failure.Code, failure.Message)
	c.AbortWithStatusJSON(failure.Status, gin.H{"request_id": c.GetString("request_id"), "error": failure})
}

func (a *Application) dispatchPartner(c *gin.Context, caller partnerCaller, request partnerEnvelope) (any, error) {
	ctx := c.Request.Context()
	resolve := func(ctx context.Context, tx *gorm.DB, id, external string) (string, error) {
		customer, _, err := a.resolvePartnerCustomer(ctx, tx, caller, partnerCustomerSelector{CustomerID: id, ExternalUserID: external})
		return customer.ID, err
	}
	switch request.Method {
	case "model.list":
		return a.partnerModelList(ctx, caller.OperatorID, request.Params)
	case "usage.list":
		return a.partnerUsageList(ctx, caller.OperatorID, request.Params, func(ctx context.Context, id, external string) (string, error) {
			return resolve(ctx, nil, id, external)
		})
	case "wallet.getBalance", "wallet.credit", "wallet.debit", "wallet.getTransaction", "wallet.listTransactions":
		return a.partnerWallet(ctx, caller.OperatorID, caller.ID, request.Method, request.Params, resolve)
	case "customer.get":
		return a.partnerGetCustomer(ctx, caller, request.Params)
	case "key.list":
		return a.partnerListKeys(ctx, caller, request.Params)
	case "customer.create", "customer.batchCreate", "customer.bindExternalId", "key.create", "key.disable", "key.enable", "key.rotate":
		id, err := uuid.Parse(c.GetHeader("Idempotency-Key"))
		if err != nil || id == uuid.Nil {
			return nil, partnerInvalid("写入请求需要 UUID 格式的 Idempotency-Key")
		}
		fingerprint, err := a.partnerFingerprint(request)
		if err != nil {
			return nil, err
		}
		if request.Method == "customer.batchCreate" {
			return a.partnerBatchCreate(c, caller, id.String(), fingerprint, request.Params)
		}
		return a.runPartnerCommand(ctx, caller, id.String(), fingerprint, func(tx *gorm.DB) (partnerMutation, error) {
			switch request.Method {
			case "customer.create", "customer.bindExternalId":
				return a.partnerCustomerMutation(ctx, tx, caller, request.Method, request.Params)
			default:
				return a.partnerKeyMutation(ctx, tx, caller, request.Method, request.Params)
			}
		})
	default:
		return nil, &partnerError{Status: 400, Code: "unknown_method", Message: "管理 API 方法不存在"}
	}
}

func (a *Application) partnerFingerprint(request partnerEnvelope) (string, error) {
	var target any
	switch request.Method {
	case "customer.create":
		target = new(partnerCreateCustomerInput)
	case "customer.bindExternalId":
		target = new(partnerCustomerSelector)
	case "customer.batchCreate":
		target = new(partnerBatchInput)
	case "key.create":
		target = new(partnerKeyCreateInput)
	default:
		target = new(partnerKeyChangeInput)
	}
	if err := decodePartnerParams(request.Params, target); err != nil {
		return "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(request.Params))
	decoder.UseNumber()
	var params map[string]any
	if err := decoder.Decode(&params); err != nil {
		return "", partnerInvalid("请求参数必须是 JSON 对象")
	}
	if batch, ok := target.(*partnerBatchInput); ok {
		items, _ := params["items"].([]any)
		for i, body := range batch.Items {
			// Malformed items still return their own error. Preserve their
			// distinct bytes so they can't replay a formerly valid item.
			if err := decodePartnerParams(body, new(partnerCreateCustomerInput)); err != nil {
				items[i] = body
			}
		}
	}
	raw, err := json.Marshal([]any{request.Method, params})
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, []byte(a.Config.AppKey))
	mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

type partnerMutation struct {
	Value      any
	Replay     any
	CustomerID string
}

type partnerSnapshot struct {
	Result    json.RawMessage `json:"result"`
	Customers []string        `json:"customers,omitempty"`
}

func partnerCommandScope(operator string) string { return "partner:" + operator }

func lockPartnerCommand(tx *gorm.DB, scope, id string) (commandRow, bool, error) {
	var row commandRow
	if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", scope+":"+id).Error; err != nil {
		return row, false, err
	}
	err := tx.Take(&row, "scope=? AND business_key=?", scope, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return row, false, nil
	}
	return row, err == nil, err
}

func (a *Application) partnerReplay(ctx context.Context, tx *gorm.DB, caller partnerCaller, row commandRow, fingerprint string) (partnerSnapshot, error) {
	var snapshot partnerSnapshot
	if row.Fingerprint != fingerprint {
		return snapshot, partnerIdempotencyConflict()
	}
	if err := json.Unmarshal(row.Response, &snapshot); err != nil {
		return snapshot, err
	}
	for _, customerID := range snapshot.Customers {
		if _, _, err := a.lockPartnerCustomer(ctx, tx, caller, partnerCustomerSelector{CustomerID: customerID}); err != nil {
			return snapshot, err
		}
	}
	return snapshot, nil
}

func (a *Application) runPartnerCommand(ctx context.Context, caller partnerCaller, id, fingerprint string, mutate func(*gorm.DB) (partnerMutation, error)) (any, error) {
	var result any
	scope := partnerCommandScope(caller.OperatorID)
	err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row, found, err := lockPartnerCommand(tx, scope, id)
		if err != nil {
			return err
		}
		if found {
			snapshot, err := a.partnerReplay(ctx, tx, caller, row, fingerprint)
			result = snapshot.Result
			return err
		}
		out, err := mutate(tx)
		if err != nil {
			return err
		}
		result = out.Value
		if out.Replay == nil {
			out.Replay = out.Value
		}
		raw, err := json.Marshal(out.Replay)
		if err != nil {
			return err
		}
		response, err := json.Marshal(partnerSnapshot{Result: raw, Customers: []string{out.CustomerID}})
		if err != nil {
			return err
		}
		return tx.Create(&commandRow{Scope: scope, BusinessKey: id, Fingerprint: fingerprint, Response: response, CreatedAt: time.Now().UTC()}).Error
	})
	return result, err
}
