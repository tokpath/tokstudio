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
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

const operationAPIContext = "operation-api"

type operationCall struct {
	operationIdentity
	a                         *Application
	c                         *gin.Context
	ctx                       context.Context
	tx                        *gorm.DB
	actor, hash               string
	spec                      *operationMethod
	p                         opParams
	input                     []byte
	filename, media           string
	cleanup                   func()
	id, commandID, businessID string
	asOf                      time.Time
	limit                     int
	position                  openAPIPosition
	scope                     string
	secret                    gin.H
	download                  func()
	details                   any
	target                    string
	// Network actions are submitted only after the durable intent commits.
	remote func() (gin.H, error)
}

func (o *operationCall) may(method string) bool { return o.allows(operationIndex[method]) }
func (o *operationCall) require(method string) error {
	if !o.may(method) {
		return organization.ErrForbidden
	}
	return nil
}

func (o *operationCall) preview() bool { return o.p.flag("dry_run") }

func (a *Application) operationAPI(c *gin.Context) {
	c.Set(operationAPIContext, true)
	if a.Config.DisableOperationAPI {
		handleError(c, organization.ErrNotFound)
		return
	}
	ctx := c.Request.Context()
	o := &operationCall{a: a, c: c, ctx: ctx, tx: a.DB.WithContext(ctx), asOf: time.Now().UTC(), id: uuid.NewString()}
	result, err := o.run()
	if err != nil {
		var public *partnerError
		if errors.As(err, &public) {
			if public.Details != nil {
				o.details = public.Details
			}
			c.Set("operation-error-details", o.details)
			fail(c, public.Status, public.Code, public.Message, public.Retryable)
		} else {
			c.Set("operation-error-details", o.details)
			handleError(c, err)
		}
		return
	}
	if o.download != nil {
		o.download()
		return
	}
	c.JSON(200, gin.H{"request_id": c.GetString("request_id"), "result": result})
}

func (o *operationCall) run() (gin.H, error) {
	var err error
	o.hash, err = o.a.operationTokenHash(o.c)
	if err != nil {
		return nil, err
	}
	o.operationIdentity, err = o.a.authenticateOperation(o.ctx, o.tx, o.hash, false)
	if err != nil {
		return nil, err
	}
	o.actor = o.member.StaffID
	if o.c.Request.URL.RawQuery != "" {
		return nil, opInvalid("query")
	}
	r, e := o.envelope()
	if e != nil {
		return nil, e
	}
	o.spec = operationIndex[r.Method]
	if !o.allows(o.spec) {
		return nil, organization.ErrForbidden
	}
	if o.spec.Method != "supply.register" && (o.spec.Mode == "upload") != (o.input != nil) {
		return nil, opInvalid("file")
	}
	o.p, e = o.spec.parse(r.Params)
	if e != nil {
		return nil, e
	}
	if e = o.limitRequests(); e != nil {
		return nil, e
	}
	if o.spec.writes() && !o.preview() {
		k, e := uuid.Parse(o.c.GetHeader("Idempotency-Key"))
		if e != nil || k == uuid.Nil || len(o.c.Request.Header.Values("Idempotency-Key")) != 1 {
			return nil, opInvalid("Idempotency-Key")
		}
		o.commandID = k.String()
		// Domain keys cannot collide across two tools or with a human request.
		o.businessID = uuid.NewSHA1(uuid.MustParse(o.key.ID), k[:]).String()
	} else {
		o.businessID = o.id
	}
	if e = o.initPage(); e != nil {
		return nil, e
	}
	if o.key.LastUsedAt == nil || time.Since(*o.key.LastUsedAt) >= 5*time.Minute {
		if e = o.tx.Model(&operationKey{}).Where("id=? AND (last_used_at IS NULL OR last_used_at<?)", o.key.ID, o.asOf.Add(-5*time.Minute)).UpdateColumn("last_used_at", o.asOf).Error; e != nil {
			return nil, e
		}
	}
	if o.spec.writes() {
		if e := o.validateSupplierURL(); e != nil {
			return nil, e
		}
		return o.mutate()
	}
	result, e := o.invoke()
	if e == nil && (o.spec.Mode == "sensitive" || o.spec.Mode == "download") {
		row := o.activity("accessed")
		e = o.tx.Create(&row).Error
	}
	return result, e
}

func (o *operationCall) envelope() (partnerEnvelope, error) {
	var env partnerEnvelope
	c := o.c
	media, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil {
		return env, opInvalid("Content-Type")
	}
	var data []byte
	switch media {
	case "application/json":
		data, err = io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20))
	case "multipart/form-data":
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 12<<20)
		reader, e := c.Request.MultipartReader()
		if e != nil {
			return env, opInvalid("file")
		}
		for {
			part, e := reader.NextPart()
			if errors.Is(e, io.EOF) {
				break
			}
			if e != nil {
				return env, opInvalid("file")
			}
			switch part.FormName() {
			case "request":
				if data != nil || part.FileName() != "" {
					return env, opInvalid("request")
				}
				data, err = io.ReadAll(io.LimitReader(part, 1<<20+1))
				if err != nil || len(data) > 1<<20 {
					return env, opInvalid("request")
				}
			case "file":
				if o.input != nil || part.FileName() == "" || len(part.FileName()) > 255 {
					return env, opInvalid("file")
				}
				o.filename = part.FileName()
				o.media = part.Header.Get("Content-Type")
				o.input, err = io.ReadAll(io.LimitReader(part, 10<<20+1))
				if err != nil || len(o.input) == 0 || len(o.input) > 10<<20 {
					return env, opInvalid("file")
				}
			default:
				return env, opInvalid("file")
			}
		}
		if o.input == nil {
			return env, opInvalid("file")
		}
	default:
		return env, opInvalid("Content-Type")
	}
	if err != nil || strictOperationJSON(data, &env) != nil || decodePartnerParams(data, &env) != nil || env.Method == "" || len(env.Params) == 0 {
		return env, opInvalid("request")
	}
	return env, nil
}

func (o *operationCall) limitRequests() error {
	group, max := "read", 600
	switch {
	case o.spec.Paid:
		group, max = "probe", 20
	case o.spec.Method == "export.create":
		group, max = "export", 15
	case o.spec.Remote || o.spec.Mode == "upload":
		group, max = "external", 60
	case o.spec.writes():
		group, max = "write", 240
	}
	if o.a.Redis == nil {
		return errTemporaryUnavailable
	}
	ctx, cancel := context.WithTimeout(o.ctx, 2*time.Second)
	defer cancel()
	name := o.a.temporaryKey("operations", o.key.ID+":"+group)
	allowed, e := authRate.Run(ctx, o.a.Redis, []string{name}, time.Minute.Milliseconds(), max).Int()
	if e != nil {
		return errTemporaryUnavailable
	}
	if allowed != 1 {
		wait := maxIntSeconds(o.a.Redis.TTL(ctx, name).Val())
		o.c.Header("Retry-After", strconv.Itoa(wait))
		return &partnerError{Status: 429, Code: "rate_limited", Message: "请求过于频繁，请稍后重试", Retryable: true, Details: gin.H{"retry_after": wait}}
	}
	return nil
}

func maxIntSeconds(d time.Duration) int { return max(1, int(d/time.Second)) }

func (o *operationCall) fingerprint() string {
	mac := hmac.New(sha256.New, []byte(o.a.Config.AppKey))
	mac.Write(opJSON([]any{o.spec.Method, o.op.ID, o.p, o.filename, o.media, sha256.Sum256(o.input)}))
	return hex.EncodeToString(mac.Sum(nil))
}

func (o *operationCall) initPage() error {
	o.limit = int(o.p.num("limit"))
	if o.limit == 0 {
		o.limit = 50
	}
	o.scope = "operations/" + o.a.temporaryFingerprint("operation-page", string(opJSON([]any{o.key.ID, o.op.ID, o.actor, o.spec.Method, o.p.business()})))
	if o.p.str("cursor") == "" {
		if _, paged := o.spec.Input["properties"].(map[string]any)["cursor"]; paged {
			// Rows can be timestamped by Go or by PostgreSQL. Include a
			// just-committed write even when their clocks differ slightly.
			return o.tx.Raw("SELECT greatest(clock_timestamp(), ?::timestamptz)", o.asOf).Row().Scan(&o.asOf)
		}
		return nil
	}
	pos, err := o.a.openAPICursor(o.p.str("cursor"), o.scope)
	if err != nil || pos.AsOf.IsZero() {
		return openAPIInvalidCursor()
	}
	o.position, o.asOf = pos, pos.AsOf
	return nil
}

func (o *operationCall) page(items any, next string, at time.Time) gin.H {
	var cursor *string
	if next != "" {
		token := o.a.openAPINext(o.scope, openAPIPosition{ID: next, At: at, AsOf: o.asOf})
		cursor = &token
	}
	return gin.H{"items": items, "next_cursor": cursor, "as_of": o.asOf}
}

// Use on small, deterministically ordered projections. High-volume queries
// seek directly by the indexed time/ID tuple in the corresponding handler.
func opSlice[T any](o *operationCall, rows []T, key func(T) string) (gin.H, error) {
	if o.position.ID != "" {
		n := -1
		for j, r := range rows {
			if key(r) == o.position.ID {
				n = j
				break
			}
		}
		if n < 0 {
			return nil, openAPIInvalidCursor()
		}
		rows = rows[n+1:]
	}
	var next string
	if len(rows) > o.limit {
		rows = rows[:o.limit]
		next = key(rows[len(rows)-1])
	}
	if rows == nil {
		rows = []T{}
	}
	return o.page(rows, next, time.Time{}), nil
}

func (o *operationCall) refresh(tx *gorm.DB) error {
	i, e := o.a.authenticateOperation(o.ctx, tx, o.hash, true)
	if e != nil {
		return e
	}
	if !i.allows(o.spec) || i.key.ID != o.key.ID || i.member.StaffID != o.actor || i.op.ID != o.op.ID {
		return organization.ErrForbidden
	}
	o.operationIdentity = i
	return nil
}

var errOperationPreview = errors.New("operation preview: discard transaction")

func (o *operationCall) mutate() (gin.H, error) {
	var result gin.H
	var pending *operationActivity
	fingerprint := o.fingerprint()
	db := o.tx
	err := db.Transaction(func(tx *gorm.DB) error {
		o.tx = tx
		if !o.preview() {
			if e := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", "operator/"+o.businessID).Error; e != nil {
				return e
			}
		}
		if e := o.refresh(tx); e != nil {
			return e
		}
		// Compound operations need the same grants even when replaying a
		// successful receipt after an edit or rotation of the logical key.
		if o.spec.Method == "export.create" && o.p.str("kind") == "financial" && !o.may("report.financial") {
			return organization.ErrForbidden
		}
		if o.spec.Method == "supplierModel.batchSave" && o.p.has("new_connection") {
			if e := o.require("supplier.create"); e != nil {
				return e
			}
		}
		if o.spec.Method == "price.setModel" && o.p.has("billing") && (!o.has("catalog.manage") || !o.may("model.update")) {
			return organization.ErrForbidden
		}
		if !o.preview() {
			var old operationActivity
			e := tx.Take(&old, "key_id=? AND command_id=?", o.key.ID, o.commandID).Error
			if e == nil {
				if old.Fingerprint != fingerprint {
					return partnerIdempotencyConflict()
				}
				if old.Receipt == nil && o.resumableFile() {
					// Document storage persists one immutable object claim per business key.
					// Resume only those claims, never mail, probes or real model calls.
					o.id = old.ID
					result, e = o.invoke()
					if e != nil {
						return e
					}
					result["operation_id"] = old.ID
					result["status"] = "applied"
					pending = &old
					return nil
				}
				if old.Receipt == nil {
					return pendingOperation(old.ID, old.Result)
				}
				d := json.NewDecoder(bytes.NewReader(old.Receipt))
				d.UseNumber()
				if e := d.Decode(&result); e != nil {
					return e
				}
				if o.spec.Method == "export.create" && (result["request_scope"] == "platform" || result["request_scope"] == "subject") && !o.may("request.list") {
					return organization.ErrForbidden
				}
				o.filterImpact(result)
				return nil
			}
			if !errors.Is(e, gorm.ErrRecordNotFound) {
				return e
			}
		}
		affected, e := o.checkImpact()
		if e != nil {
			return e
		}
		result, e = o.invoke()
		if e != nil {
			return e
		}
		if result == nil {
			result = gin.H{}
		}
		if affected != nil {
			result["impact"] = affected
		}
		if o.preview() {
			o.previewReceipt(result)
			result["dry_run"] = true
			if result["status"] != "unchanged" {
				result["status"] = "preview"
			}
			return errOperationPreview
		}
		result["operation_id"] = o.id
		if _, ok := result["status"]; !ok {
			result["status"] = "applied"
		}
		status, _ := result["status"].(string)
		row := o.activity(status)
		row.CommandID = &o.commandID
		row.Fingerprint = fingerprint
		if o.remote != nil {
			row.Result = "unconfirmed"
			pending = &row
		} else {
			row.Receipt = opJSON(result)
		}
		row.Summary = opSummary(result, o.p)
		return tx.Create(&row).Error
	})
	o.tx = db
	if err != nil && o.cleanup != nil {
		o.cleanup()
	}
	if errors.Is(err, errOperationPreview) {
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	if pending != nil {
		if e := o.finishRemote(pending, result); e != nil {
			return nil, e
		}
	}
	// Single-use delivery is deliberately outside the saved receipt.
	for k, v := range o.secret {
		result[k] = v
	}
	return result, nil
}

// Discard identifiers minted in a transaction which is about to roll back.
func (o *operationCall) previewReceipt(result gin.H) {
	delete(result, "plan_id")
	switch o.spec.Method {
	case "group.create":
		delete(result, "group_id")
	case "pool.create", "pool.copy":
		delete(result, "pool_id")
	case "supplierCost.register":
		delete(result, "id")
	case "price.setModel", "price.followPool":
		// Keep the last committed revision. The tentative plan's ID and
		// pending list are not usable, and can be re-read after publishing.
		delete(result, "pending")
		delete(result, "version_id")
		result["price_version"] = o.p.num("expected_version")
	case "price.setPoolMultiplier":
		result["price_version"] = o.p.num("expected_version")
	}
}

func pendingOperation(id, status string) error {
	return &partnerError{Status: 409, Code: "operation_" + status, Message: "请查询原操作记录，确认处理结果。", Details: gin.H{"operation_id": id, "status": status}}
}

func (o *operationCall) finishRemote(row *operationActivity, result gin.H) error {
	extra, err := o.remote()
	status := "unconfirmed"
	var receipt json.RawMessage
	if err == nil {
		for k, v := range extra {
			result[k] = v
		}
		status, _ = result["status"].(string)
		receipt = opJSON(result)
	} else {
		o.details = gin.H{"operation_id": row.ID, "status": status}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(o.ctx), 5*time.Second)
	defer cancel()
	if e := o.a.DB.WithContext(ctx).Model(row).Where("receipt IS NULL").Updates(map[string]any{"summary": opSummary(result, o.p), "result": status, "receipt": receipt}).Error; e != nil {
		return pendingOperation(row.ID, "unconfirmed")
	}
	return err
}

func (o *operationCall) invoke() (gin.H, error) {
	prefix, _, _ := strings.Cut(o.spec.Method, ".")
	switch prefix {
	case "price":
		return o.pricing()
	case "model", "route":
		return o.handleModels()
	case "group", "pool":
		return o.pools()
	case "supplier", "supplierModel":
		return o.suppliers()
	case "restriction", "exit", "takeover":
		return o.transitions()
	case "contract", "appearance", "domain":
		return o.appearance()
	case "operator", "staff", "business":
		return o.organization()
	case "notice", "mail":
		return o.messages()
	case "invoice", "purchaseInvoice", "invoiceFile", "evidence":
		return o.invoices()
	case "ledger", "history", "request", "job":
		return o.records()
	case "partnerKey", "customer":
		return o.customers()
	case "gift", "receipt", "inventory", "supply", "order", "sales", "payout", "promotion", "campaign", "commission":
		return o.atgBusiness()
	case "source", "directory":
		return o.sources()
	case "report", "export", "supplierCost":
		return o.reports()
	case "system", "audit", "overview", "reference":
		return o.workspace()
	}
	return nil, organization.ErrForbidden
}
