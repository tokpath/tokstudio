package portal

import "strings"

// Ordinary business commands expose explicit fields. JSON editors are reserved
// for verified technical model capabilities and component price rules.
func businessFields(o operation) []field {
	if len(o.Fields) != 1 || o.Fields[0].Name != "configuration" {
		return o.Fields
	}
	parts := strings.Split(strings.SplitN(o.Path, "?", 2)[0], "/")
	resource := ""
	for i, p := range parts {
		if p == "operators" && len(parts) > i+2 {
			resource = parts[i+2]
		}
		if p == "me" && len(parts) > i+1 {
			resource = parts[i+1]
		}
	}
	version := defaultField("expected_version", "当前版本", "hidden", 0)
	switch resource {
	case "operators":
		return []field{selectField("kind", "合作类型", "oem|独立OEM品牌", "channel|同品牌渠道"), f("name", "经营方名称", "text"), f("legal_name", "实际经营主体", "text"), cooperationBrandNameField(), optional("supply_terms", "合作约定说明（可选）", "textarea"), optional("contract_attachment_id", "已上传合作合同（可选）", "text")}
	case "business-status":
		return []field{selectField("feature", "营业项目", "registration|注册", "new_purchase|购买 ATG", "model_usage|模型调用", "activity|营销活动"), f("enabled", "通过真实依赖检查后开放", "boolean"), version}
	case "branding", "channel-themes":
		return []field{version, optional("values.primary_color", "主色（留空继承，#RRGGBB）", "text"), optional("values.background_color", "背景色（留空继承）", "text"), optional("values.text_color", "文字色（留空继承）", "text"), optional("values.logo_url", "Logo", "hidden")}
	case "notifications":
		return []field{f("recipient_id", "本经营范围收件人编号", "text"), selectField("category", "通知类别", "mandatory|必要业务通知", "usage|用量提醒", "marketing|已获授权营销"), notificationSeverityField(), f("title", "标题", "text"), f("body", "通知正文", "textarea"), optional("reference", "关联事项（可选）", "text")}
	case "exports":
		return []field{selectField("kind", "导出内容", "financial|经营报表", "orders|客户订单", "payments|收款记录", "requests|调用明细", "procurement|采购与供货", "ledger|账务明细"), f("from", "开始时间", "datetime"), f("to", "结束时间", "datetime")}
	case "invoices":
		return []field{optional("issuer_id", "原始开票经营方", "hidden"), field{Name: "lines.0.order_id", Label: "购买订单", Kind: "text", Required: true, Help: "开票金额为订单实付金额，由系统确定，无需填写。"}, f("details.title", "发票抬头", "text"), f("details.tax_id", "纳税识别号", "text"), f("details.email", "接收邮箱", "email"), optional("details.address", "发票地址", "text")}
	}
	return o.Fields
}

func cooperationBrandNameField() field {
	v := f("brand_name", "OEM品牌名称", "text")
	v.VisibleWhen = &fieldVisibility{Field: "kind", Values: []string{"oem"}}
	return v
}

func notificationSeverityField() field {
	v := selectField("severity", "级别", "info|一般", "warning|预警", "critical|紧急")
	v.Default = "info"
	return v
}
