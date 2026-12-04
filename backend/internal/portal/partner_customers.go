package portal

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/httpx"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type partnerCustomerSelector struct {
	CustomerID     string `json:"customer_id"`
	ExternalUserID string `json:"external_user_id"`
}

type partnerCustomerBinding struct {
	OperatorID     string `gorm:"primaryKey"`
	ExternalUserID string `gorm:"primaryKey"`
	CustomerID     string
	CreatedAt      time.Time
}

func (partnerCustomerBinding) TableName() string { return "portal_partner_customer_bindings" }

type partnerCustomer struct {
	CustomerID     string    `json:"customer_id"`
	ExternalUserID *string   `json:"external_user_id"`
	DisplayName    string    `json:"display_name"`
	Email          *string   `json:"email"`
	EmailVerified  bool      `json:"email_verified"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
}

type partnerCreateCustomerInput struct {
	ExternalUserID string  `json:"external_user_id"`
	DisplayName    *string `json:"display_name"`
	Email          *string `json:"email"`
}

type partnerCustomerResult struct {
	Customer partnerCustomer `json:"customer"`
	Created  bool            `json:"created"`
}

func validPartnerExternalID(id string) bool {
	return id != "" && utf8.RuneCountInString(id) <= 128 && !strings.ContainsRune(id, 0)
}

func (a *Application) partnerDB(ctx context.Context, tx *gorm.DB) *gorm.DB {
	if tx == nil {
		tx = a.DB
	}
	return tx.WithContext(ctx)
}

func (a *Application) resolvePartnerCustomer(ctx context.Context, tx *gorm.DB, caller partnerCaller, selector partnerCustomerSelector) (organization.Customer, organization.Ownership, error) {
	var customer organization.Customer
	var own organization.Ownership
	id := selector.CustomerID
	switch {
	case (id == "") == (selector.ExternalUserID == ""):
		return customer, own, partnerInvalid("请选择一个客户标识")
	case id != "":
		parsed, err := uuid.Parse(id)
		if err != nil || parsed == uuid.Nil {
			return customer, own, partnerInvalid("客户编号必须是 UUID")
		}
		id = parsed.String()
	default:
		if !validPartnerExternalID(selector.ExternalUserID) {
			return customer, own, partnerInvalid("外部用户 ID 必须为 1–128 个字符")
		}
		var binding partnerCustomerBinding
		if err := a.partnerDB(ctx, tx).Take(&binding, "operator_id=? AND external_user_id=?", caller.OperatorID, selector.ExternalUserID).Error; err != nil {
			return customer, own, err
		}
		id = binding.CustomerID
	}
	own, err := a.Organization.CurrentOwnership(ctx, tx, id)
	if err != nil {
		return customer, own, err
	}
	if own.OperatorID != caller.OperatorID || own.BrandID != caller.BrandID {
		return customer, own, partnerNotFound()
	}
	customer, err = a.Organization.GetCustomer(ctx, tx, id)
	return customer, own, err
}

func (a *Application) lockPartnerCustomer(ctx context.Context, tx *gorm.DB, caller partnerCaller, selector partnerCustomerSelector) (organization.Customer, organization.Ownership, error) {
	customer, own, err := a.resolvePartnerCustomer(ctx, tx, caller, selector)
	if err != nil {
		return customer, own, err
	}
	own, err = a.Organization.LockOwnership(ctx, tx, customer.ID, caller.OperatorID, own.Version)
	if errors.Is(err, organization.ErrStaleOwnership) {
		err = partnerNotFound()
	}
	return customer, own, err
}

func (a *Application) partnerCustomerDTO(ctx context.Context, tx *gorm.DB, operator string, customer organization.Customer) (partnerCustomer, error) {
	out := partnerCustomer{CustomerID: customer.ID, DisplayName: customer.DisplayName, Status: customer.Status, CreatedAt: customer.RegisteredAt.UTC()}
	switch out.Status {
	case "suspended":
		out.Status = "stopped"
	case "anonymized":
		out.Status = "closed"
	}
	var binding partnerCustomerBinding
	err := a.partnerDB(ctx, tx).Take(&binding, "operator_id=? AND customer_id=?", operator, customer.ID).Error
	if err == nil {
		out.ExternalUserID = &binding.ExternalUserID
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return out, err
	}
	email, verified, err := a.Organization.CustomerContact(ctx, tx, customer)
	if email != "" {
		out.Email = &email
	}
	out.EmailVerified = verified
	return out, err
}

func (a *Application) partnerGetCustomer(ctx context.Context, caller partnerCaller, raw json.RawMessage) (any, error) {
	var selector partnerCustomerSelector
	if err := decodePartnerParams(raw, &selector); err != nil {
		return nil, err
	}
	var result partnerCustomer
	err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		c, _, err := a.lockPartnerCustomer(ctx, tx, caller, selector)
		if err != nil {
			return err
		}
		result, err = a.partnerCustomerDTO(ctx, tx, caller.OperatorID, c)
		return err
	})
	return gin.H{"customer": result}, err
}

func lockPartnerExternalID(tx *gorm.DB, operator, external string) error {
	return tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", "partner-external:"+operator+":"+external).Error
}

func (a *Application) partnerCreateCustomer(ctx context.Context, tx *gorm.DB, caller partnerCaller, raw json.RawMessage) (partnerCustomerResult, error) {
	var input partnerCreateCustomerInput
	var result partnerCustomerResult
	if err := decodePartnerParams(raw, &input); err != nil {
		return result, err
	}
	if !validPartnerExternalID(input.ExternalUserID) {
		return result, partnerInvalid("外部用户 ID 必须为 1–128 个字符")
	}
	name := input.ExternalUserID
	if input.DisplayName != nil {
		name = *input.DisplayName
		if name == "" || utf8.RuneCountInString(name) > 128 || strings.ContainsRune(name, 0) {
			return result, partnerInvalid("客户名称必须为 1–128 个字符")
		}
	}
	if input.Email != nil {
		email, err := organization.NormalizeEmail(*input.Email)
		if err != nil {
			return result, partnerInvalid("联系邮箱格式无效")
		}
		input.Email = &email
	}
	if err := lockPartnerExternalID(tx, caller.OperatorID, input.ExternalUserID); err != nil {
		return result, err
	}
	var binding partnerCustomerBinding
	err := tx.Take(&binding, "operator_id=? AND external_user_id=?", caller.OperatorID, input.ExternalUserID).Error
	if err == nil {
		c, _, err := a.lockPartnerCustomer(ctx, tx, caller, partnerCustomerSelector{CustomerID: binding.CustomerID})
		if err != nil {
			return result, err
		}
		result.Customer, err = a.partnerCustomerDTO(ctx, tx, caller.OperatorID, c)
		return result, err
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return result, err
	}
	reference := uuid.NewString()
	created, err := a.Organization.CreatePartnerCustomer(ctx, tx, caller.OperatorID, caller.ID, reference, name, input.Email, organization.RegistrationHookFunc(a.partnerRegistrationReward))
	if errors.Is(err, organization.ErrEmailAlreadyRegistered) {
		return result, &partnerError{Status: 409, Code: "conflict", Message: "联系邮箱与已有登录身份冲突，请核对客户编号后绑定"}
	}
	if err != nil {
		return result, err
	}
	binding = partnerCustomerBinding{OperatorID: caller.OperatorID, ExternalUserID: input.ExternalUserID, CustomerID: created.Customer.ID, CreatedAt: created.Customer.RegisteredAt}
	if err = tx.Create(&binding).Error; err != nil {
		return result, err
	}
	result.Created = true
	result.Customer, err = a.partnerCustomerDTO(ctx, tx, caller.OperatorID, created.Customer)
	return result, err
}

func (a *Application) partnerRegistrationReward(ctx context.Context, tx *gorm.DB, created organization.RegistrationResult) error {
	// The registration promise uses the authenticated API registration event as
	// evidence. It needs no email verification intent or stored credentials.
	intent := organization.RegistrationIntent{
		ID: created.Ownership.EvidenceReference, BrandID: created.Customer.BrandID,
		OperatorID: created.Ownership.OperatorID, Purpose: "registration", Status: "verified",
		ExpiresAt: created.Customer.RegisteredAt.Add(30 * time.Minute),
	}
	if _, err := a.Incentives.PrepareRegistrationPromise(ctx, tx, intent); err != nil {
		return err
	}
	return a.Incentives.OnRegistered(ctx, tx, created)
}

func (a *Application) partnerCustomerMutation(ctx context.Context, tx *gorm.DB, caller partnerCaller, method string, raw json.RawMessage) (partnerMutation, error) {
	if method == "customer.create" {
		out, err := a.partnerCreateCustomer(ctx, tx, caller, raw)
		return partnerMutation{Value: out, CustomerID: out.Customer.CustomerID}, err
	}
	var input partnerCustomerSelector
	if err := decodePartnerParams(raw, &input); err != nil {
		return partnerMutation{}, err
	}
	if input.CustomerID == "" || !validPartnerExternalID(input.ExternalUserID) {
		return partnerMutation{}, partnerInvalid("绑定需要客户编号及 1–128 字符的外部 ID")
	}
	if err := lockPartnerExternalID(tx, caller.OperatorID, input.ExternalUserID); err != nil {
		return partnerMutation{}, err
	}
	c, _, err := a.lockPartnerCustomer(ctx, tx, caller, partnerCustomerSelector{CustomerID: input.CustomerID})
	if err != nil {
		return partnerMutation{}, err
	}
	var binding partnerCustomerBinding
	err = tx.Take(&binding, "operator_id=? AND customer_id=? AND external_user_id=?", caller.OperatorID, c.ID, input.ExternalUserID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if err = a.Organization.RequirePartnerBusiness(ctx, tx, caller.OperatorID, organization.Registration); err != nil {
			return partnerMutation{}, err
		}
		if err = a.Organization.RequireUnfrozen(ctx, tx, c.BrandID, caller.OperatorID, c.ID, string(organization.Registration)); err != nil {
			return partnerMutation{}, err
		}
		binding = partnerCustomerBinding{OperatorID: caller.OperatorID, CustomerID: c.ID, ExternalUserID: input.ExternalUserID, CreatedAt: time.Now().UTC()}
		save := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&binding)
		if save.Error != nil {
			return partnerMutation{}, save.Error
		}
		if save.RowsAffected == 0 {
			return partnerMutation{}, &partnerError{Status: 409, Code: "conflict", Message: "客户编号或外部 ID 已绑定其他记录"}
		}
	} else if err != nil {
		return partnerMutation{}, err
	}
	out, err := a.partnerCustomerDTO(ctx, tx, caller.OperatorID, c)
	return partnerMutation{Value: gin.H{"customer": out}, CustomerID: c.ID}, err
}

type partnerBatchItem struct {
	Index  int                    `json:"index"`
	Result *partnerCustomerResult `json:"result,omitempty"`
	Error  *partnerError          `json:"error,omitempty"`
}

type partnerBatchResult struct {
	Items []partnerBatchItem `json:"items"`
}

type partnerBatchInput struct {
	Items []json.RawMessage `json:"items"`
}

func (a *Application) partnerBatchCreate(c *gin.Context, caller partnerCaller, id, fingerprint string, raw json.RawMessage) (any, error) {
	var input partnerBatchInput
	if err := decodePartnerParams(raw, &input); err != nil {
		return nil, err
	}
	if len(input.Items) < 1 || len(input.Items) > 100 {
		return nil, partnerInvalid("批量创建须包含 1–100 项")
	}
	ctx := c.Request.Context()
	scope := partnerCommandScope(caller.OperatorID)
	var replay json.RawMessage
	err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row, found, err := lockPartnerCommand(tx, scope, id)
		if err != nil {
			return err
		}
		if found {
			snapshot, err := a.partnerReplay(ctx, tx, caller, row, fingerprint)
			if string(snapshot.Result) != "null" {
				replay = snapshot.Result
			}
			return err
		}
		return tx.Create(&commandRow{Scope: scope, BusinessKey: id, Fingerprint: fingerprint, Response: json.RawMessage(`{"result":null}`), CreatedAt: time.Now().UTC()}).Error
	})
	if err != nil || replay != nil {
		return replay, err
	}

	results := partnerBatchResult{Items: make([]partnerBatchItem, 0, len(input.Items))}
	customers := make([]string, 0, len(input.Items))
	for index, body := range input.Items {
		item, err := a.partnerBatchCreateItem(ctx, caller, scope+":"+id, fingerprint, httpx.RequestLocale(c.Request), index, body)
		if err != nil {
			return nil, err
		}
		results.Items = append(results.Items, item)
		if item.Result != nil {
			customers = append(customers, item.Result.Customer.CustomerID)
		}
	}
	value, err := json.Marshal(results)
	if err != nil {
		return nil, err
	}
	response, err := json.Marshal(partnerSnapshot{Result: value, Customers: customers})
	if err != nil {
		return nil, err
	}
	err = a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row, _, err := lockPartnerCommand(tx, scope, id)
		if err != nil {
			return err
		}
		if _, err = a.partnerReplay(ctx, tx, caller, commandRow{Fingerprint: row.Fingerprint, Response: response}, fingerprint); err != nil {
			return err
		}
		return tx.Model(&commandRow{}).Where("scope=? AND business_key=?", scope, id).Update("response", json.RawMessage(response)).Error
	})
	return results, err
}

func (a *Application) partnerBatchCreateItem(ctx context.Context, caller partnerCaller, scope, fingerprint, locale string, index int, raw json.RawMessage) (partnerBatchItem, error) {
	item := partnerBatchItem{Index: index}
	id := strconv.Itoa(index)
	err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row, found, err := lockPartnerCommand(tx, scope, id)
		if err != nil {
			return err
		}
		if found {
			snapshot, err := a.partnerReplay(ctx, tx, caller, row, fingerprint)
			if err != nil {
				return err
			}
			return json.Unmarshal(snapshot.Result, &item)
		}
		var result partnerCustomerResult
		mutationErr := tx.Transaction(func(savepoint *gorm.DB) error {
			var err error
			result, err = a.partnerCreateCustomer(ctx, savepoint, caller, raw)
			return err
		})
		var customers []string
		if mutationErr == nil {
			item.Result = &result
			customers = []string{result.Customer.CustomerID}
		} else {
			failure := partnerFailure(mutationErr)
			if failure.Status >= 500 {
				return mutationErr
			}
			failure.Message = httpx.LocalizedErrorMessage(locale, failure.Code, failure.Message)
			item.Error = &failure
		}
		raw, err := json.Marshal(item)
		if err != nil {
			return err
		}
		response, err := json.Marshal(partnerSnapshot{Result: raw, Customers: customers})
		if err != nil {
			return err
		}
		return tx.Create(&commandRow{Scope: scope, BusinessKey: id, Fingerprint: fingerprint, Response: response, CreatedAt: time.Now().UTC()}).Error
	})
	return item, err
}
