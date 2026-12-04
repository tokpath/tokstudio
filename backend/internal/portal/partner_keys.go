package portal

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/pagecursor"
	"github.com/tokpath/tokstudio/backend/internal/usage"
	"gorm.io/gorm"
)

type partnerKeyListParams struct {
	partnerCustomerSelector
	Limit  *int   `json:"limit"`
	Cursor string `json:"cursor"`
}

func partnerKeyDTO(k usage.Key, budget usage.Budget) gin.H {
	view := keyDTO(k, budget)
	delete(view, "prefix")
	view["created_at"] = k.CreatedAt.UTC()
	return view
}

func invalidPartnerKeyCursor() error {
	return &partnerError{Status: 400, Code: "invalid_cursor", Message: "模型 Key 列表游标无效，请从首页查询"}
}

func (a *Application) partnerListKeys(ctx context.Context, caller partnerCaller, raw json.RawMessage) (any, error) {
	var input partnerKeyListParams
	if err := decodePartnerParams(raw, &input); err != nil {
		return nil, err
	}
	limit := 50
	if input.Limit != nil {
		limit = *input.Limit
		if limit < 1 || limit > 100 {
			return nil, partnerInvalid("limit 须为 1–100 的整数")
		}
	}
	items := []gin.H{}
	var next *string
	err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		c, _, err := a.lockPartnerCustomer(ctx, tx, caller, input.partnerCustomerSelector)
		if err != nil {
			return err
		}
		scope := "partner-keys:" + caller.OperatorID + ":" + c.ID + ":" + strconv.Itoa(limit)
		var beforeTime time.Time
		var beforeID string
		if input.Cursor != "" {
			if len(input.Cursor) > 512 {
				return invalidPartnerKeyCursor()
			}
			position, err := pagecursor.Decode(input.Cursor, scope, a.Config.AppKey)
			if err != nil || position == nil {
				return invalidPartnerKeyCursor()
			}
			id, err := uuid.Parse(position.ID)
			if err != nil || id == uuid.Nil {
				return invalidPartnerKeyCursor()
			}
			beforeTime, beforeID = position.At, id.String()
		}
		keys, err := a.Usage.ListPartnerKeys(ctx, tx, c.ID, beforeTime, beforeID, limit+1)
		if err != nil {
			return err
		}
		if len(keys) > limit {
			keys = keys[:limit]
			at := keys[len(keys)-1]
			cursor := pagecursor.Encode(at.CreatedAt, at.ID, scope, a.Config.AppKey)
			next = &cursor
		}
		budgets, err := a.Usage.KeyBudgets(ctx, tx, keys, time.Time{})
		if err != nil {
			return err
		}
		for _, k := range keys {
			v := partnerKeyDTO(k, budgets[k.ID])
			secret, err := a.Usage.OpenKeySecret(k)
			if err != nil {
				return err
			}
			v["secret"] = nil
			if secret != "" {
				v["secret"] = secret
			}
			items = append(items, v)
		}
		return nil
	})
	return gin.H{"items": items, "next_cursor": next}, err
}

type partnerKeyCreateInput struct {
	partnerCustomerSelector
	Name     string          `json:"name"`
	Secret   json.RawMessage `json:"secret"`
	ModelIDs []string        `json:"model_ids"`
	Budget   struct {
		LimitATG *ledger.Decimal `json:"limit_atg"`
		Period   ledger.Period   `json:"period"`
		Timezone string          `json:"timezone"`
	} `json:"budget"`
	RateLimitRPM     *int64 `json:"rate_limit_rpm"`
	ConcurrencyLimit *int64 `json:"concurrency_limit"`
}

type partnerKeyChangeInput struct {
	partnerCustomerSelector
	KeyID string `json:"key_id"`
}

func partnerImportedSecret(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	invalid := &partnerError{Status: 400, Code: "invalid_key_format", Message: "导入的模型密钥格式不正确"}
	var secret string
	if err := json.Unmarshal(raw, &secret); err != nil || len(secret) < 24 || len(secret) > 256 || strings.HasPrefix(secret, partnerCredentialPrefix) {
		return "", invalid
	}
	for _, ch := range secret {
		if ch < 0x21 || ch > 0x7e {
			return "", invalid
		}
	}
	return secret, nil
}

func (a *Application) partnerKeyMutation(ctx context.Context, tx *gorm.DB, caller partnerCaller, method string, raw json.RawMessage) (partnerMutation, error) {
	if method == "key.create" {
		return a.partnerCreateKey(ctx, tx, caller, raw)
	}
	var input partnerKeyChangeInput
	if err := decodePartnerParams(raw, &input); err != nil {
		return partnerMutation{}, err
	}
	id, err := uuid.Parse(input.KeyID)
	if err != nil || id == uuid.Nil {
		return partnerMutation{}, partnerInvalid("模型 Key 编号必须是 UUID")
	}
	c, err := a.partnerKeyCustomer(ctx, tx, caller, input.partnerCustomerSelector, method != "key.disable")
	if err != nil {
		return partnerMutation{}, err
	}
	if method == "key.rotate" {
		out, err := a.Usage.RotatePartnerKey(ctx, tx, c.ID, id.String())
		if err != nil {
			return partnerMutation{}, err
		}
		return a.partnerKeySecretResult(ctx, tx, out, true)
	}
	state := "disabled"
	if method == "key.enable" {
		state = "active"
	}
	out, err := a.Usage.SetPartnerKeyState(ctx, tx, c.ID, id.String(), state)
	if err != nil {
		return partnerMutation{}, err
	}
	budget, err := a.Usage.KeyBudget(ctx, tx, out, time.Time{})
	if err != nil {
		return partnerMutation{}, err
	}
	return partnerMutation{Value: gin.H{"key": partnerKeyDTO(out, budget)}, CustomerID: c.ID}, nil
}

func (a *Application) partnerKeyCustomer(ctx context.Context, tx *gorm.DB, caller partnerCaller, selector partnerCustomerSelector, enable bool) (organization.Customer, error) {
	c, _, err := a.lockPartnerCustomer(ctx, tx, caller, selector)
	if err != nil {
		return c, err
	}
	if err = a.Organization.LockCustomerResponsibility(ctx, tx, c.ID); err != nil {
		return c, err
	}
	if !enable {
		return c, nil
	}
	if err = a.Organization.RequirePartnerBusiness(ctx, tx, caller.OperatorID, organization.ModelUsage); err != nil {
		return c, err
	}
	c, err = a.Organization.GetCustomer(ctx, tx, c.ID)
	if err == nil && c.Status != "active" {
		return c, &partnerError{Status: 409, Code: "state_conflict", Message: "当前客户状态不允许本次操作"}
	}
	if err != nil {
		return c, err
	}
	return c, a.Organization.RequireUnfrozen(ctx, tx, c.BrandID, caller.OperatorID, c.ID, string(organization.ModelUsage))
}

func (a *Application) partnerCreateKey(ctx context.Context, tx *gorm.DB, caller partnerCaller, raw json.RawMessage) (partnerMutation, error) {
	var input partnerKeyCreateInput
	if err := decodePartnerParams(raw, &input); err != nil {
		return partnerMutation{}, err
	}
	secret, err := partnerImportedSecret(input.Secret)
	if err != nil {
		return partnerMutation{}, err
	}
	if strings.ContainsRune(input.Name, 0) {
		return partnerMutation{}, partnerInvalid("请求参数格式错误或超出限制")
	}
	c, err := a.partnerKeyCustomer(ctx, tx, caller, input.partnerCustomerSelector, true)
	if err != nil {
		return partnerMutation{}, err
	}
	if input.Budget.Period == "" {
		input.Budget.Period = ledger.Lifetime
	}
	if input.Budget.Timezone == "" {
		input.Budget.Timezone = "UTC"
	}
	config := usage.KeyInput{
		Name: input.Name, ModelIDs: input.ModelIDs, BudgetLimit: input.Budget.LimitATG,
		Period: input.Budget.Period, Timezone: input.Budget.Timezone,
		RateLimitRPM: input.RateLimitRPM, ConcurrencyLimit: input.ConcurrencyLimit,
	}
	out, err := a.Usage.CreatePartnerKey(ctx, tx, c.ID, config, secret)
	if errors.Is(err, usage.ErrPartnerKeyOccupied) {
		return partnerMutation{}, &partnerError{Status: 409, Code: "key_conflict", Message: "该密钥已被占用"}
	}
	if err != nil {
		return partnerMutation{}, err
	}
	return a.partnerKeySecretResult(ctx, tx, out, secret == "")
}

func (a *Application) partnerKeySecretResult(ctx context.Context, tx *gorm.DB, out usage.KeySecret, show bool) (partnerMutation, error) {
	budget, err := a.Usage.KeyBudget(ctx, tx, out.Key, time.Time{})
	if err != nil {
		return partnerMutation{}, err
	}
	key := partnerKeyDTO(out.Key, budget)
	snapshot := gin.H{"key": key, "secret": nil}
	result := partnerMutation{Value: snapshot, Replay: snapshot, CustomerID: out.Key.CustomerID}
	if show {
		result.Value = gin.H{"key": key, "secret": out.Secret}
	}
	return result, nil
}
