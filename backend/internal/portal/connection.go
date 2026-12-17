package portal

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

var errSupplierProbeUnsupported = errors.New("supplier operation has no representative probe")
var errSupplierMediaConfirmation = errors.New("supplier media probe requires confirmation")
var errSupplierProbePending = errors.New("supplier verification is in progress")
var errSupplierProbeUnconfirmed = errors.New("supplier verification result has not been confirmed")

const supplierProbeWindow = 55 * time.Second
const deleteSupplierCredentialAction = "delete_credential"

type supplierProbeReceipt struct {
	State     string    `json:"state"`
	StartedAt time.Time `json:"started_at"`
}

type supplierConnectionDirectoryResponse struct {
	Connection      catalog.SupplierConnection        `json:"connection"`
	Items           []catalog.SupplierConnectionModel `json:"items"`
	DiscoveryStatus string                            `json:"discovery_status,omitempty"`
}

func supplierConnectionDirectory(ctx context.Context, cat catalog.CommerceCatalog, actor, id string) (supplierConnectionDirectoryResponse, error) {
	connection, models, err := cat.SupplierConnectionInventory(ctx, actor, id)
	return supplierConnectionDirectoryResponse{Connection: connection, Items: models, DiscoveryStatus: connection.DiscoveryStatus}, err
}

func (a *Application) supplierConnections(c *gin.Context) {
	op, _, ok := a.staffScope(c, "providers")
	if !ok {
		return
	}
	items, err := a.Catalog.SupplierConnections(c.Request.Context(), op.ID)
	if err != nil {
		handleError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (a *Application) saveSupplierConnection(c *gin.Context) {
	op, _, ok := a.staffScope(c, "providers")
	if !ok {
		return
	}
	var in catalog.SupplierConnectionInput
	if !body(c, &in) {
		return
	}
	ctx := c.Request.Context()
	raw, err := a.command(c, "save-supplier-connection:"+op.ID, in, func(tx *gorm.DB) (any, error) {
		base, adapter, err := catalog.NormalizeSupplierConnectionURL(in.BaseURL, in.Adapter)
		if err != nil {
			return nil, err
		}
		validationCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := a.guardEndpoint(validationCtx, base); err != nil {
			return nil, errSupplierDestination
		}
		in.Adapter = adapter
		return a.Catalog.WithDB(tx).SaveSupplierConnection(ctx, op.ID, in)
	})
	supplierConnectionResponse(c, raw, err)
}

func (a *Application) previewSupplierConnectionDeletion(c *gin.Context) {
	op, _, ok := a.staffScope(c, "providers")
	if !ok {
		return
	}
	preview, err := a.Catalog.PreviewSupplierConnectionDeletion(c.Request.Context(), op.ID, c.Param("connectionId"))
	if err != nil {
		handleError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, preview)
}

func (a *Application) deleteSupplierConnection(c *gin.Context) {
	op, actor, ok := a.staffScope(c, "providers")
	if !ok {
		return
	}
	var input struct {
		ConfirmationToken string `json:"confirmation_token"`
	}
	if !body(c, &input) {
		return
	}
	if input.ConfirmationToken == "" {
		handleError(c, catalog.ErrInvalidInput)
		return
	}
	id, ctx := c.Param("connectionId"), c.Request.Context()
	raw, err := a.command(c, "delete-supplier-connection:"+op.ID+":"+actor+":"+id, input, func(tx *gorm.DB) (any, error) {
		if err := a.Organization.RequirePermission(ctx, tx, actor, op.ID, "catalog.manage"); err != nil {
			return nil, err
		}
		_, err := a.Catalog.WithDB(tx).DeleteSupplierConnection(ctx, op.ID, id, input.ConfirmationToken)
		return commandResult(id, "deleted"), err
	})
	switch {
	case errors.Is(err, catalog.ErrCatalogVersion):
		fail(c, http.StatusConflict, "supplier_connection_delete_preview_changed", "密钥或关联配置已变化。请重新查看影响并确认删除。", false)
	case errors.Is(err, catalog.ErrSupplierConnectionInUse):
		fail(c, http.StatusConflict, "supplier_connection_delete_in_use", "仍有请求或视频结果依赖此密钥。请等待请求和结果处理完毕，再重新查看删除影响。", false)
	default:
		jsonResponse(c, raw, err)
	}
}

func (a *Application) supplierConnectionModels(c *gin.Context) {
	op, _, ok := a.staffScope(c, "providers")
	if !ok {
		return
	}
	a.writeSupplierConnectionDirectory(c, op.ID, c.Param("connectionId"))
}

func (a *Application) writeSupplierConnectionDirectory(c *gin.Context, actor, id string) {
	directory, err := supplierConnectionDirectory(c.Request.Context(), a.Catalog, actor, id)
	if err != nil {
		supplierConnectionResponse(c, nil, err)
		return
	}
	c.JSON(http.StatusOK, directory)
}

func (a *Application) addSupplierConnectionModels(c *gin.Context) {
	op, _, ok := a.staffScope(c, "providers")
	if !ok {
		return
	}
	var in struct {
		Models    string `json:"models"`
		Operation string `json:"operation"`
	}
	if !body(c, &in) {
		return
	}
	id, ctx := c.Param("connectionId"), c.Request.Context()
	_, err := a.command(c, "paste-supplier-models:"+op.ID+":"+id, in, func(tx *gorm.DB) (any, error) {
		cat := a.Catalog.WithDB(tx)
		conn, err := cat.SupplierConnection(ctx, op.ID, id)
		if err != nil {
			return nil, err
		}
		rows, err := manualSupplierModels(conn.Adapter, in.Models, in.Operation)
		if err != nil {
			return nil, err
		}
		secret, err := cat.SupplierConnectionSecret(ctx, op.ID, conn)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if supplierContainsSecret(row.SourceModel, secret) {
				return nil, catalog.ErrInvalidInput
			}
		}
		if err := cat.AddSupplierConnectionModels(ctx, op.ID, id, rows); err != nil {
			return nil, err
		}
		return commandResult(id, "saved"), nil
	})
	if err != nil {
		supplierConnectionResponse(c, nil, err)
		return
	}
	a.writeSupplierConnectionDirectory(c, op.ID, id)
}

func manualSupplierModels(adapter, source, operation string) ([]catalog.SupplierConnectionModel, error) {
	if adapter == "" || len(source) > 128<<10 {
		return nil, catalog.ErrInvalidInput
	}
	selected := supplierOperation(operation)
	if operation != "" && selected == "" {
		return nil, catalog.ErrInvalidInput
	}
	names := strings.FieldsFunc(source, func(r rune) bool { return unicode.IsSpace(r) || r == ',' || r == '，' })
	if len(names) == 0 || len(names) > catalog.MaxSupplierDirectoryModels {
		return nil, catalog.ErrInvalidInput
	}
	out := make([]catalog.SupplierConnectionModel, 0, len(names))
	for _, name := range names {
		model := catalog.SupplierRuntimeModel(adapter, name)
		if model == "" {
			return nil, catalog.ErrInvalidInput
		}
		row := catalog.SupplierConnectionModel{
			Model: model, SourceModel: name, Source: "manual", Adapter: adapter,
			Capabilities: []modelruntime.Capability{}, CapabilitySource: "manual",
		}
		op := selected
		if op == "" {
			op = guessSupplierOperation(adapter, model)
			row.CapabilitySource = "inferred"
		}
		if op != "" {
			row.Capabilities = append(row.Capabilities, modelruntime.Capability{Operation: op})
		}
		out = append(out, row)
	}
	return out, nil
}

func (a *Application) discoverSupplierConnection(c *gin.Context) {
	op, _, ok := a.staffScope(c, "providers")
	if !ok {
		return
	}
	var in struct{}
	if !body(c, &in) {
		return
	}
	id, ctx := c.Param("connectionId"), c.Request.Context()
	_, err := a.command(c, "discover-supplier-models:"+op.ID+":"+id, in, func(tx *gorm.DB) (any, error) {
		cat := a.Catalog.WithDB(tx)
		conn, err := cat.SupplierConnection(ctx, op.ID, id)
		if err != nil {
			return nil, err
		}
		models, result, err := a.readSupplierDirectory(ctx, cat, op.ID, conn)
		if err != nil {
			return nil, err
		}
		if err := cat.StoreSupplierConnectionDirectory(ctx, op.ID, conn, models, result.status); err != nil {
			return nil, err
		}
		return commandResult(id, result.status), nil
	})
	if err != nil {
		supplierConnectionResponse(c, nil, err)
		return
	}
	a.writeSupplierConnectionDirectory(c, op.ID, id)
}

func (a *Application) verifySupplierConnection(c *gin.Context) {
	op, _, ok := a.staffScope(c, "providers")
	if !ok {
		return
	}
	var in struct {
		ModelID    string `json:"model_id"`
		Operation  string `json:"operation"`
		AllowMedia bool   `json:"allow_media"`
	}
	if !body(c, &in) {
		return
	}
	id, ctx := c.Param("connectionId"), c.Request.Context()
	scope := "verify-supplier-model:" + op.ID + ":" + id
	var selected catalog.SupplierConnection
	var model catalog.SupplierConnectionModel
	var operation modelruntime.Operation
	raw, err := a.command(c, scope, in, func(tx *gorm.DB) (any, error) {
		cat := a.Catalog.WithDB(tx)
		directory, err := supplierConnectionDirectory(ctx, cat, op.ID, id)
		if err != nil {
			return nil, err
		}
		conn := directory.Connection
		row := slices.IndexFunc(directory.Items, func(model catalog.SupplierConnectionModel) bool { return model.ID == in.ModelID })
		if row < 0 {
			return nil, gorm.ErrRecordNotFound
		}
		model = directory.Items[row]
		operation = supplierOperation(in.Operation)
		if in.Operation == "" {
			operation = modelruntime.Chat
		}
		if operation == "" || catalog.SupplierRuntimeModel(model.Adapter, model.Model) == "" ||
			!supplierProbeSupported(model.Adapter, operation) || strings.EqualFold(in.Operation, "messages") && model.Adapter != "anthropic" {
			return nil, errSupplierProbeUnsupported
		}
		if supplierMediaOperation(operation) && !in.AllowMedia {
			return nil, errSupplierMediaConfirmation
		}
		if !conn.Enabled || !modelruntime.SameProviderOrigin(conn.BaseURL, model.BaseURL) {
			return nil, errSupplierDestination
		}
		selected = conn
		return supplierProbeReceipt{State: "pending", StartedAt: time.Now().UTC()}, nil
	})
	if err != nil {
		supplierConnectionResponse(c, nil, err)
		return
	}
	var receipt supplierProbeReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		supplierConnectionResponse(c, nil, err)
		return
	}
	if selected.ID != "" {
		// Reserve the idempotency key before contacting the supplier. The
		// process can persist proof even if the browser loses its connection.
		runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), supplierProbeWindow)
		defer cancel()
		err := a.runSupplierProbe(runCtx, op.ID, selected, model, operation, scope, c.GetHeader("Idempotency-Key"), receipt)
		if err != nil {
			supplierConnectionResponse(c, nil, err)
			return
		}
	} else {
		switch receipt.State {
		case "pending":
			err = errSupplierProbePending
			if time.Since(receipt.StartedAt) > supplierProbeWindow {
				err = errSupplierProbeUnconfirmed
			}
		case "stale":
			err = catalog.ErrCatalogVersion
		case "stopped":
			err = errSupplierDestination
		}
		if err != nil {
			supplierConnectionResponse(c, nil, err)
			return
		}
	}
	models, err := a.Catalog.SupplierConnectionModels(ctx, op.ID, id)
	if err != nil {
		supplierConnectionResponse(c, nil, err)
		return
	}
	for _, model := range models {
		if model.ID == in.ModelID {
			c.JSON(http.StatusOK, model)
			return
		}
	}
	supplierConnectionResponse(c, nil, gorm.ErrRecordNotFound)
}

// A failed DNS lookup is a known network outcome, even when no HTTP
// connection could be opened. Policy and credential errors still fail closed.
func (a *Application) readSupplierDirectory(ctx context.Context, cat catalog.CommerceCatalog, actor string, conn catalog.SupplierConnection) ([]catalog.SupplierConnectionModel, supplierDiscovery, error) {
	client, err := a.authorizedSupplierConnectionClient(ctx, cat, actor, conn, nil)
	if err == errSupplierNetwork || err == context.DeadlineExceeded {
		return nil, supplierDiscovery{status: "failed", code: supplierVerificationFailure(0, err)}, nil
	}
	if err != nil {
		return nil, supplierDiscovery{}, err
	}
	defer client.client.CloseIdleConnections()
	models, result := client.discover(ctx)
	return models, result, nil
}

func (a *Application) performSupplierProbe(ctx context.Context, actor string, connection catalog.SupplierConnection, model catalog.SupplierConnectionModel, operation modelruntime.Operation) (catalog.SupplierConnectionVerification, error) {
	client, probeErr := a.authorizedSupplierConnectionClient(ctx, a.Catalog, actor, connection, &model)
	if probeErr == errSupplierNetwork || probeErr == context.DeadlineExceeded {
		return catalog.SupplierConnectionVerification{Operation: operation, Status: "failed", Code: supplierVerificationFailure(0, probeErr), CheckedAt: time.Now().UTC()}, nil
	}
	var verification catalog.SupplierConnectionVerification
	if probeErr == nil {
		defer client.client.CloseIdleConnections()
		if client.containsSecret(model.Model) || client.containsSecret(model.SourceModel) {
			probeErr = catalog.ErrInvalidInput
		} else {
			verification = client.verify(ctx, catalog.SupplierRuntimeModel(model.Adapter, model.Model), operation)
		}
	}
	return verification, probeErr
}

func (a *Application) runSupplierProbe(ctx context.Context, actor string, connection catalog.SupplierConnection, model catalog.SupplierConnectionModel, operation modelruntime.Operation, scope, key string, receipt supplierProbeReceipt) error {
	verification, probeErr := a.performSupplierProbe(ctx, actor, connection, model, operation)
	err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if probeErr == nil {
			_, probeErr = a.Catalog.WithDB(tx).RecordSupplierConnectionVerification(ctx, actor, connection, model, verification)
		}
		switch {
		case probeErr == nil:
			receipt.State = "settled"
		case errors.Is(probeErr, errSupplierDestination), errors.Is(probeErr, catalog.ErrInvalidInput):
			receipt.State = "stopped"
		case errors.Is(probeErr, catalog.ErrCatalogVersion), errors.Is(probeErr, gorm.ErrRecordNotFound):
			receipt.State = "stale"
		default:
			return probeErr
		}
		raw, err := json.Marshal(receipt)
		if err != nil {
			return err
		}
		return tx.Table("portal_commands").Where("scope=? AND business_key=?", scope, key).Update("response", string(raw)).Error
	})
	if err != nil {
		return err
	}
	return probeErr
}

func (a *Application) authorizedSupplierConnectionClient(ctx context.Context, cat catalog.CommerceCatalog, actor string, conn catalog.SupplierConnection, model *catalog.SupplierConnectionModel) (*supplierHTTP, error) {
	if conn.BaseURL == "" || conn.Adapter == "" || !conn.Enabled {
		return nil, errSupplierDestination
	}
	secret, err := cat.SupplierConnectionSecret(ctx, actor, conn)
	if err != nil {
		return nil, err
	}
	if model != nil {
		if !modelruntime.SameProviderOrigin(conn.BaseURL, model.BaseURL) {
			return nil, errSupplierDestination
		}
		conn.BaseURL, conn.Adapter = model.BaseURL, model.Adapter
	}
	dnsCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return a.supplierConnectionClient(dnsCtx, conn, secret)
}

func supplierConnectionResponse(c *gin.Context, raw json.RawMessage, err error) {
	if exposed := supplierPublicError(err); exposed != nil {
		fail(c, exposed.Status, exposed.Code, exposed.Message, exposed.Retryable)
		return
	}
	jsonResponse(c, raw, err)
}
func supplierPublicError(err error) *partnerError {
	switch {
	case errors.Is(err, catalog.ErrSupplierAdapterRequired):
		return &partnerError{Status: http.StatusBadRequest, Code: "supplier_adapter_required", Message: "请选择供应商 API 协议。", Retryable: false}
	case errors.Is(err, catalog.ErrSupplierConnectionEndpoint):
		return &partnerError{Status: http.StatusConflict, Code: "supplier_connection_endpoint_changed", Message: "现有密钥已绑定供应商地址和协议。请为其他地址保存新的连接与密钥。", Retryable: false}
	case errors.Is(err, errSupplierDestination):
		return &partnerError{Status: http.StatusBadRequest, Code: "supplier_destination_unavailable", Message: "供应商地址不可用。请核对 HTTPS 地址、接入协议和网络访问权限。", Retryable: false}
	case errors.Is(err, errSupplierProbeUnsupported):
		return &partnerError{Status: http.StatusBadRequest, Code: "supplier_verification_not_supported", Message: "当前协议没有这个操作的验证请求。请选择可验证的操作。", Retryable: false}
	case errors.Is(err, errSupplierMediaConfirmation):
		return &partnerError{Status: http.StatusBadRequest, Code: "supplier_media_confirmation_required", Message: "请先确认媒体验证可能产生供应商费用。", Retryable: false}
	case errors.Is(err, errSupplierProbePending):
		return &partnerError{Status: http.StatusConflict, Code: "supplier_verification_pending", Message: "正在验证这条线路，请稍后刷新模型列表。", Retryable: true}
	case errors.Is(err, errSupplierProbeUnconfirmed):
		return &partnerError{Status: http.StatusConflict, Code: "supplier_verification_unconfirmed", Message: "无法确认上次验证是否完成。请查看供应商记录后再发起验证。", Retryable: false}
	default:
		return nil
	}
}
