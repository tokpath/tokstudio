package portal

import (
	"encoding/json"
	"fmt"
	"github.com/gin-gonic/gin"
	"strings"
)

func (a *Application) resourceResponse(c *gin.Context, p gin.H) {
	resource := c.Param("resource")
	if err := a.projectResourceLabels(c, p, resource); err != nil {
		handleError(c, err)
		return
	}
	a.prepareResourcePage(c, p, resource)
	if resource == "providers" {
		if err := a.pageSupplierModels(c, p); err != nil {
			handleError(c, err)
			return
		}
	}
	c.JSON(200, p)
}
func (a *Application) prepareResourcePage(c *gin.Context, p gin.H, resource string) {
	prepareResourceFilters(c, p, resource)
	scope := "/api/v1/me"
	if c.Param("operatorId") != "" {
		scope = "/api/v1/operators/" + c.Param("operatorId")
	}
	version := int64(0)
	if rows, ok := p["items"].([]any); ok && len(rows) > 0 {
		if row, ok := rows[0].(gin.H); ok {
			if v, ok := row["version"].(int64); ok {
				version = v
			}
		}
	}
	for _, key := range []string{"operations", "row_operations"} {
		ops, ok := p[key].([]operation)
		if !ok {
			continue
		}
		ops = filterTransitionOperations(c, ops)
		p[key] = ops
		for i := range ops {
			if c.Param("operatorId") != "" && ops[i].Permission == "" {
				ops[i].Permission = operationPermission(resource, ops[i].Name)
			}
			ops[i].Fields = businessFields(ops[i])
			if (resource == "invoices" || resource == "procurement-invoices") && ops[i].Name == "replacement" {
				details := []field{}
				for _, f := range ops[i].Fields {
					if strings.HasPrefix(f.Name, "details.") {
						details = append(details, f)
					}
				}
				ops[i].Fields = details
			}
			for j := range ops[i].Fields {
				f := &ops[i].Fields[j]
				if f.Name == "delivery_mode" && !a.operatorMailAvailable(c) {
					options := []gin.H{}
					for _, option := range f.Options {
						if option["value"] == "manual" {
							options = append(options, option)
						}
					}
					f.Options = options
					f.Help = "当前未配置邮件服务，请手动交付登录信息或邀请链接。"
				}
				if f.Name == "action" && f.Kind == "text" && f.Default != nil {
					f.Kind = "hidden"
				}
				if f.Name == "expected_version" || f.Name == "version" || strings.HasSuffix(f.Name, "_version") {
					f.Kind = "hidden"
					if f.Default == nil {
						f.Default = 0
					}
					// Nested configuration fields already carry their own policy CAS;
					// the first business record is not that configuration's version.
					if (f.Name == "expected_version" || f.Name == "version") && key == "operations" && contains([]string{"business-status", "branding", "channel-themes"}, resource) {
						f.Default = version
					}
				}
				lookup := ""
				switch f.Name {
				case "recipient_id":
					lookup = "recipients"
				case "contract_attachment_id":
					lookup = "contracts"
				case "target_operator_id":
					lookup = "branding-brands"
				case "scope_id":
					lookup = "scope-subjects"
				case "customer_id":
					lookup = "customers"
				case "lines.0.order_id":
					lookup = "invoice-orders"
				case "buyer_id", "channel_id":
					lookup = "buyers"
				case "supplier_id":
					lookup = "suppliers"
				case "id":
					if resource == "providers" {
						lookup = "credentials"
					}
				}
				if lookup != "" && f.Kind != "hidden" {
					f.LookupURL = scope + "/references/" + lookup
					f.Label = strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(f.Label, " ID", ""), "ID", ""), "编号", "")

				}
			}
		}
		p[key] = ops
	}
}

func operationPermission(resource, action string) string {
	// Reading one's own notices is membership, not notification management.
	// An empty permission keeps the button visible to every staff member who can open the page.
	if resource == "notifications" && action == "read_all" {
		return ""
	}
	if resource == "domains" && (action == "enable" || action == "disable") {
		return "domains.manage"
	}
	switch resource {
	case "operators":
		return "organization.create"
	case "staff":
		return "staff.manage"
	case "branding", "channel-themes":
		return "branding.manage"
	case "domains":
		return "organization.read"
	}
	return permissionFor(resource)
}
func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

type fieldVisibility struct {
	Not            bool     `json:"not,omitempty"`
	FallbackFields []string `json:"fallback_fields,omitempty"`
	Field          string   `json:"field"`
	Values         []string `json:"values"`
}

// These sources load their complete authorized scope. Filtering them here is
// equivalent to a database predicate before pagination. Bounded or paged sources
// must declare their own capabilities only after applying predicates in SQL.
func prepareResourceFilters(c *gin.Context, p gin.H, resource string) {
	complete := c.Param("operatorId") != "" && contains([]string{"operators", "business-status", "staff", "catalog", "providers", "routes", "pricing", "mail", "branding", "channel-themes", "domains", "overview"}, resource)
	if _, exists := p["search_supported"]; !exists {
		p["search_supported"] = complete
	}
	if _, exists := p["status_supported"]; !exists {
		p["status_supported"] = complete
	}
	if !complete {
		return
	}
	rows, ok := p["items"].([]any)
	if !ok {
		return
	}
	query, status := strings.ToLower(strings.TrimSpace(c.Query("q"))), strings.TrimSpace(c.Query("status"))
	if query == "" && status == "" {
		return
	}
	filtered := make([]any, 0, len(rows))
	for _, raw := range rows {
		row, ok := raw.(gin.H)
		if !ok {
			continue
		}
		if status != "" && fmt.Sprint(row["status"]) != status {
			continue
		}
		encoded, err := json.Marshal(row)
		if query != "" && (err != nil || !strings.Contains(strings.ToLower(string(encoded)), query)) {
			continue
		}
		filtered = append(filtered, raw)
	}
	p["items"] = filtered
}
