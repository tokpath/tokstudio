package portal

import (
	"fmt"
	"runtime/debug"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func (a *Application) modelSettingsResource(c *gin.Context, p gin.H, base string) {
	ctx := c.Request.Context()
	settings, e := a.ModelPricing.Settings(ctx)
	if e != nil {
		handleError(c, e)
		return
	}
	directory, e := a.ModelPricing.DirectorySettings(ctx)
	if e != nil {
		handleError(c, e)
		return
	}
	p["title"] = "模型目录与参考价格"
	p["description"] = "models.dev 提供原厂模型、输入输出类型和公开价格。Bifrost 提供供应商成本与选路的参考价格。可分别设置自动同步间隔，失败时保留上次成功的数据。"
	p["summary"] = []gin.H{{"label": "Bifrost Core", "value": bifrostDependencyVersion("core")}, {"label": "成本计算组件", "value": bifrostDependencyVersion("framework")}}
	bifrost := entity("platform", modelReferenceStatus(settings.SyncRequested, settings.LastSuccessAt, settings.LastError), int64(settings.Version), settings)
	modelFeedPresentation(bifrost, "Bifrost", "https://getbifrost.ai/datasheet", settings.SheetVersion, "sync", "set_sync_interval")
	modelsDev := entity("models.dev", modelReferenceStatus(directory.SyncRequested, directory.LastSuccessAt, directory.LastError), 0, directory)
	modelFeedPresentation(modelsDev, "models.dev", modelpricing.ModelsDevSourceURL, directory.Version, "sync_directory", "set_directory_interval")
	p["items"] = []any{bifrost, modelsDev}
	p["columns"] = []gin.H{
		col("last_success_at", "上次成功同步", "datetime"),
		col("last_attempt_at", "最近尝试", "datetime"),
		col("sync_interval_hours", "自动同步间隔（小时）", "text"),
		col("version_label", "数据版本", "text"),
		col("sync_note", "同步提示", "text"),
	}
	p["row_operations"] = []operation{
		{Name: "sync", Label: "立即同步", Method: "POST", Path: base, Fields: []field{defaultField("action", "操作", "hidden", "sync")}, Description: "提交后，后台更新 Bifrost 供应商成本参考价目。"},
		{Name: "sync_directory", Label: "同步 models.dev 目录", Method: "POST", Path: base, Fields: []field{defaultField("action", "操作", "hidden", "sync_directory")}, Description: "提交后，后台更新 models.dev 原厂模型参考目录。"},
		modelSyncIntervalOperation(base, "set_sync_interval", settings.SyncIntervalHours, settings.SyncSettingsVersion),
		modelSyncIntervalOperation(base, "set_directory_interval", directory.SyncIntervalHours, directory.SyncSettingsVersion),
	}
	a.resourceResponse(c, p)
}

func modelFeedPresentation(row gin.H, name, sourceURL, version string, actions ...string) {
	row["allowed_actions"] = actions
	fields := row["values"].(gin.H)
	fields["name"], fields["identity"], fields["source_url"] = name, sourceURL, sourceURL
	fields["version_label"] = version[:min(len(version), 12)]
	fields["sync_note"] = fields["last_error"]
}

func modelSyncIntervalOperation(path, action string, hours int, version uint64) operation {
	interval := defaultField("interval_hours", "自动同步间隔（小时）", "integer", hours)
	interval.Help = "填写 1 至 720 的整数。修改间隔后也可以手动立即同步。"
	return operation{Name: action, Label: "设置同步间隔", Method: "POST", Path: path, Permission: "catalog.manage",
		Fields: []field{defaultField("action", "操作", "hidden", action), interval,
			defaultField("expected_version", "配置版本", "hidden", version)}}
}

func modelReferenceStatus(requested bool, lastSuccess *time.Time, lastError string) string {
	switch {
	case requested:
		return "pending"
	case lastError != "":
		return "failed"
	case lastSuccess != nil:
		return "succeeded"
	default:
		return "not_synced"
	}
}

func (a *Application) modelSettingsCommand(c *gin.Context, op organization.Operator, actor string) {
	var in struct {
		Action   string  `json:"action"`
		Hours    int     `json:"interval_hours"`
		Expected *uint64 `json:"expected_version"`
	}
	if !body(c, &in) {
		return
	}
	raw, e := a.command(c, "model-settings:"+op.ID, in, func(tx *gorm.DB) (any, error) {
		service := *a.ModelPricing
		service.DB = tx
		switch in.Action {
		case "sync":
			return commandResult("platform", "pending"), service.RequestSync(c.Request.Context())
		case "sync_directory":
			return commandResult("models.dev", "pending"), service.RequestDirectorySync(c.Request.Context())
		case "set_sync_interval", "set_directory_interval":
			if in.Expected == nil {
				return nil, modelpricing.ErrInput
			}
			if in.Action == "set_directory_interval" {
				return commandResult("models.dev", "saved"), service.SetDirectorySyncInterval(c.Request.Context(), in.Hours, *in.Expected)
			}
			return commandResult("platform", "saved"), service.SetSyncInterval(c.Request.Context(), in.Hours, *in.Expected)
		}
		return nil, modelpricing.ErrInput
	})
	jsonResponse(c, raw, e)
}
func (a *Application) actualCostResource(c *gin.Context, op organization.Operator, actor string, p gin.H, base string) {
	cursor, e := a.readAuditCursor(c, op.ID, actor, "supplier-costs")
	if e != nil {
		handleError(c, e)
		return
	}
	filter := modelpricing.ActualCostFilter{ID: c.Query("record"), Kind: c.Query("view"), Currency: c.Query("currency"), Supplier: c.Query("supplier"), Limit: auditPageSize + 1}
	basis := c.Query("basis")
	filter.ServicePeriod = basis == "service"
	if len(filter.Supplier) > 128 || filter.Currency != "" && !auditCurrency.MatchString(filter.Currency) || basis != "" && !filter.ServicePeriod {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	filter.To = cursor.AsOf
	if filter.ServicePeriod || c.Query("from") != "" || c.Query("to") != "" {
		filter.From, filter.To, e = auditRange(c, cursor.AsOf, true)
		if e != nil {
			handleError(c, e)
			return
		}
	}
	if filter.ID != "" {
		filter.From, filter.To = time.Time{}, time.Time{}
		filter.ServicePeriod = false
	}
	filter.RegisteredBefore = cursor.AsOf
	if cursor.Before != nil {
		filter.Before, filter.BeforeID = cursor.Before.At, cursor.Before.ID
	}
	rows, e := a.ModelPricing.ActualsPage(c.Request.Context(), filter)
	if e != nil {
		handleError(c, e)
		return
	}
	if len(rows) > auditPageSize {
		rows = rows[:auditPageSize]
		last := rows[auditPageSize-1]
		p["next_cursor"] = a.nextAuditCursor(cursor, last.CreatedAt, last.ID)
	}
	items := []any{}
	credentials, e := a.Catalog.AdminCredentials(c.Request.Context(), a.Installation.OperatorID)
	if e != nil {
		handleError(c, e)
		return
	}
	names := map[string]string{}
	for _, credential := range credentials {
		if names[credential.ProviderID] == "" {
			names[credential.ProviderID] = credential.Name
		}
	}
	models, e := a.Catalog.AdminSupplierModels(c.Request.Context(), a.Installation.OperatorID)
	if e != nil {
		handleError(c, e)
		return
	}
	modelNames := map[string]string{}
	for _, model := range models {
		modelNames[model.ID] = model.Model
	}

	for _, row := range rows {
		item := entity(row.ID, "recorded", int64(row.Version), row)
		values := item["values"].(gin.H)
		providerName := names[row.ProviderID]
		if providerName == "" {
			providerName = row.ProviderID
		}
		values["provider_name"] = providerName
		if row.SubscriptionKind != "" {
			values["model_name"] = "订阅计费"
		} else if row.SupplierModelID == "" {
			values["model_name"] = "供应商整体"
		} else {
			name := modelNames[row.SupplierModelID]
			if name == "" {
				name = row.SupplierModelID
			}
			values["model_name"] = name
		}
		item["presentation"] = gin.H{"title": humanJoin(providerName, fmt.Sprint(values["model_name"]))}
		if filter.ID != "" && row.SubscriptionKind == "" {
			observations, err := a.Usage.SupplierStatementEvidence(c.Request.Context(), op.ID, row.ProviderID, row.SupplierModelID, row.StartsAt, row.EndsAt)
			if err != nil {
				handleError(c, err)
				return
			}
			if observations.ReferenceAmount != nil {
				values["reference_currency"], values["reference_amount"] = "USD", *observations.ReferenceAmount
			}
			if len(observations.ReportedCosts) > 0 {
				values["supplier_reported_costs"] = observations.ReportedCosts
			}
			values["pending_count"] = observations.MissingEvidence
		}
		items = append(items, item)
	}
	p["title"] = "真实上游成本"
	p["description"] = "按账单原币登记供应商实际费用。按量线路可对照 Bifrost 参考成本，订阅账号池按服务期间登记实际账单。"
	p["views"] = []gin.H{{"value": "all", "label": "全部账单"}, {"value": "api-billed", "label": "按量账单"}, {"value": "subscription-billed", "label": "订阅账单"}}
	p["items"] = items
	p["columns"] = []gin.H{col("provider_name", "供应商", "text"), col("model_name", "供应商模型", "text"), col("starts_at", "期间开始", "datetime"), col("ends_at", "期间结束", "datetime"), col("reference_currency", "参考币种", "text"), col("reference_amount", "Bifrost 参考成本", "decimal"), col("currency", "账单币种", "text"), col("amount", "登记实际成本", "decimal"), col("pending_count", "未取得核算金额的调用", "text"), col("statement_reference", "订阅账单编号", "text"), col("account_coverage", "覆盖账号", "text"), col("note", "备注", "text")}
	supplier := f("provider_id", "供应商", "text")
	supplier.LookupURL = "/api/v1/operators/" + c.Param("operatorId") + "/references/cost-suppliers"
	model := optional("supplier_model_id", "供应商模型（留空表示供应商整体）", "text")
	model.LookupURL = "/api/v1/operators/" + c.Param("operatorId") + "/references/cost-models"
	subscriptionKinds := []string{"codex", "claude", "grok", "gemini", "antigravity"}
	model.VisibleWhen = &fieldVisibility{Field: "subscription_kind", Values: subscriptionKinds, Not: true}
	statement := f("statement_reference", "订阅账单编号", "text")
	statement.VisibleWhen = &fieldVisibility{Field: "subscription_kind", Values: subscriptionKinds}
	coverage := optional("account_coverage", "覆盖账号", "text")
	coverage.VisibleWhen = statement.VisibleWhen
	coverage.Help = "填写账单覆盖的账号名称。空白代表整个账号池。"
	fields := []field{supplier, optional("subscription_kind", "订阅计费", "hidden"), model, statement, coverage, f("starts_at", "期间开始", "datetime"), f("ends_at", "期间结束", "datetime"), f("currency", "账单原币币种", "text"), f("amount", "账单原币实际费用", "decimal"), optional("note", "备注", "textarea")}
	p["row_operations"] = []operation{{Name: "edit", Label: "修改登记", Method: "POST", Path: base, Fields: append([]field{optional("id", "记录", "hidden"), defaultField("expected_version", "当前版本", "hidden", 0)}, fields...)}}
	p["operations"] = []operation{{Name: "record", Label: "登记实际费用", Method: "POST", Path: base, Fields: fields}}
	a.resourceResponse(c, p)
}
func (a *Application) actualCostCommand(c *gin.Context, op organization.Operator, actor string) {
	var in struct {
		modelpricing.ActualCost
		Expected uint64 `json:"expected_version"`
	}
	if !body(c, &in) {
		return
	}
	raw, e := a.command(c, "model-actual-cost:"+op.ID, in, func(tx *gorm.DB) (any, error) {
		if in.Expected == 0 {
			in.ID = uuid.NewString()
		}
		service := *a.ModelPricing
		service.DB = tx
		return commandResult(in.ID, "recorded"), service.SaveActual(c.Request.Context(), in.ActualCost, in.Expected)
	})
	jsonResponse(c, raw, e)
}

func bifrostDependencyVersion(module string) string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == "github.com/maximhq/bifrost/"+module {
				return dep.Version
			}
		}
	}
	return "unknown"
}
