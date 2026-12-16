package operations

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"

	"gorm.io/gorm"
)

type exportColumn struct{ Key, Label string }

var exportColumns = map[string][]exportColumn{
	"orders":      {{"created_at", "下单时间"}, {"customer_name", "客户"}, {"quantity", "订购数量 ATG"}, {"paid_atg", "有偿价值 ATG"}, {"commission_atg", "佣金 ATG"}, {"status", "状态"}, {"currency", "币种"}, {"amount", "应付金额"}, {"id", "订单编号"}},
	"payments":    {{"paid_at", "收款时间"}, {"registered_at", "登记时间"}, {"reference", "流水号"}, {"kind", "收款类型"}, {"currency", "原币"}, {"amount", "实收金额"}, {"quantity", "交付 ATG"}, {"id", "关联编号"}},
	"procurement": {{"created_at", "登记时间"}, {"supplier_name", "供货方"}, {"buyer_name", "采购方"}, {"currency", "币种"}, {"amount", "登记金额"}, {"quantity", "采购 ATG"}, {"reversed_at", "纠错时间"}, {"id", "登记编号"}},
	"financial":   {{"group", "分类"}, {"section", "经营方"}, {"operator", "经营方编号"}, {"metric", "项目"}, {"value", "数值"}, {"unit", "单位"}, {"quantity", "关联 ATG"}, {"pool", "模型池"}, {"pool_id", "池编号"}, {"model", "模型"}, {"public_id", "公开模型编号"}, {"starts", "服务开始 UTC"}, {"occurred", "发生或账期结束 UTC"}, {"registered", "登记时间 UTC"}, {"related", "关联单据"}, {"identifier", "记录编号"}, {"reference", "流水号"}, {"supplier", "供应商"}},
	"requests":    {{"accepted_at", "受理时间"}, {"customer_name", "客户"}, {"model_id", "模型"}, {"operation", "调用类型"}, {"source", "来源"}, {"status", "状态"}, {"net_charged_atg", "净扣费 ATG"}, {"net_actual_atg", "实际消耗 ATG"}, {"corrected_charged_atg", "已冲正 ATG"}, {"merchant_shortfall", "经营方承担 ATG"}, {"reason", "核算说明"}, {"id", "记录编号"}},
	"ledger":      {{"created_at", "入账时间"}, {"owner_id", "主体编号"}, {"kind", "账务事项"}, {"purpose", "账户用途"}, {"unit", "单位"}, {"amount", "变动金额"}, {"balance_after", "变动后余额"}, {"journal_id", "账务记录编号"}, {"source_id", "来源记录编号"}},
}

func exportKind(kind string) bool { _, ok := exportColumns[kind]; return ok }

func salesExportSQL(kind string) (query, order string) {
	order = " ORDER BY created_at,id"
	switch kind {
	case "orders":
		query = `SELECT id,created_at,customer_id,quantity::text,paid_atg::text,commission_atg::text,status,currency,amount::text FROM atg_orders WHERE operator_id=@op AND created_at>=@start AND created_at<@end`
	case "payments":
		// Use the same source/time and signed reversals as the financial
		// report. The receipts export is limited to this operator.
		query = `WITH scope AS (SELECT id,kind FROM organization_operators WHERE id=@op)` + movements + `
SELECT source_id AS id,occurred_at AS paid_at,registered_at,reference,kind,currency,amount::text,quantity::text
FROM movements WHERE kind IN('sale','unmatched','supply','supply_reversal','historical_receipt')`
		order = " ORDER BY applied_at,kind,id"
	case "procurement":
		query = `SELECT id,created_at,supplier_id,buyer_id,currency,amount::text,quantity::text,reversed_at FROM atg_supplies WHERE (buyer_id=@op OR supplier_id=@op) AND created_at>=@start AND created_at<@end`
	}
	return query, order
}

func (d DomainSource) salesExport(ctx context.Context, tx *gorm.DB, operator string, q ExportQuery) ([]json.RawMessage, error) {
	var rows []json.RawMessage
	query, order := salesExportSQL(q.Kind)
	if query == "" {
		return nil, ErrInvalid
	}
	result, err := tx.WithContext(ctx).Raw("SELECT row_to_json(r) FROM ("+query+order+" LIMIT @maxRows) r", map[string]any{"maxRows": MaxExportRows + 1, "op": operator, "start": q.From, "end": q.To, "currency": "", "provider": ""}).Rows()
	if err != nil {
		return nil, err
	}
	defer result.Close()
	for result.Next() {
		var b []byte
		if err = result.Scan(&b); err != nil {
			return nil, err
		}
		rows = append(rows, json.RawMessage(b))
	}
	return rows, result.Err()
}

func financialExportRows(r FinancialReport) ([]json.RawMessage, error) {
	rows := []map[string]string{}
	names := map[string]string{}
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
	metric := func(id, name, value, unit string) map[string]string {
		row := map[string]string{"operator": id, "section": names[id], "metric": name, "value": value, "unit": unit}
		rows = append(rows, row)
		return row
	}
	calls := func(id string, c CallMetrics, model *ModelPerformance) {
		first := len(rows)
		for _, v := range []struct {
			label string
			n     int64
		}{
			{"受理请求", c.Requests}, {"成功", c.Successful}, {"失败", c.Errors}, {"失败且扣费", c.BilledFailures},
			{"在途", c.InFlight}, {"未判定", c.Unknown}, {"部分计量", c.Partial}, {"估算", c.Estimated}, {"未计量", c.Unmetered},
		} {
			metric(id, v.label, fmt.Sprint(v.n), "次")
		}
		metric(id, "调用客户", fmt.Sprint(c.ActiveCustomers), "人")
		metric(id, "成功调用客户", fmt.Sprint(c.SuccessfulCustomers), "人")
		metric(id, "调用净扣费", c.ChargedATG.String(), "ATG")
		metric(id, "经营方承担", c.ShortfallATG.String(), "ATG")
		rate := ""
		if c.SuccessRate != nil {
			rate = fmt.Sprintf("%.4f", *c.SuccessRate*100)
		}
		metric(id, "成功率", rate, "%")
		if model != nil {
			for _, row := range rows[first:] {
				row["pool"] = model.PoolName
				row["pool_id"] = model.PoolID
				row["model"] = model.ModelName
				row["public_id"] = model.ModelID
				row["group"] = "分模型"
			}
		}
	}
	for _, p := range append([]Performance{r.Self}, r.Operators...) {
		id := p.OperatorID
		names[id] = p.Name
		metric(id, "当前客户", fmt.Sprint(p.Customers), "人")
		for _, v := range []struct {
			label  string
			amount ledger.Decimal
		}{
			{"售出", p.SoldATG}, {"供货", p.SuppliedATG}, {"采购", p.PurchasedATG}, {"赠送", p.GiftATG},
			{"补偿", p.CompensationATG}, {"管理 API 净发放", p.ExternalATG}, {"佣金", p.CommissionATG},
		} {
			metric(id, v.label, v.amount.String(), "ATG")
		}
		if p.Kind != "platform" {
			metric(id, "当前库存", p.Balance.String(), "ATG")["occurred"] = stamp(r.AsOf)
			metric(id, "当前预留", p.Held.String(), "ATG")["occurred"] = stamp(r.AsOf)
			metric(id, "当前可售", p.Stock.String(), "ATG")["occurred"] = stamp(r.AsOf)
		}
		calls(id, p.CallMetrics, nil)
		var costs int64
		for _, v := range p.Money {
			for _, m := range []struct {
				label  string
				amount ledger.Decimal
			}{
				{"零售收款", v.Retail}, {"供货收款", v.Supply}, {"异常收款", v.Unmatched}, {"采购支出", v.Purchases}, {"佣金付款", v.Payouts},
				{"历史收款", v.HistoricalIn}, {"历史支出", v.HistoricalOut}, {"历史收款手续费", v.HistoricalFees},
			} {
				metric(id, m.label, m.amount.String(), v.Currency)
			}
			if v.Entries > 0 {
				metric(id, "已登记供应商成本", v.Cost.String(), v.Currency)
				costs += v.Entries
			}
		}
		if p.Kind == "platform" && costs == 0 {
			metric(id, "供应商成本", "未登记", "")
		}
	}
	for _, m := range r.Models {
		calls(m.OperatorID, m.CallMetrics, &m)
	}
	for _, v := range r.Movements {
		row := metric(v.OperatorID, movementNames[v.Kind], v.Amount.String(), v.Currency)
		row["group"] = "原币明细"
		row["identifier"], row["related"], row["reference"], row["supplier"] = v.ID, v.SourceID, v.Reference, v.Provider
		row["registered"] = stamp(v.RegisteredAt)
		if v.OccurredAt != nil {
			row["occurred"] = stamp(*v.OccurredAt)
		}
		if v.StartsAt != nil {
			row["starts"] = stamp(*v.StartsAt)
		}
		if v.Quantity != nil {
			row["quantity"] = v.Quantity.String()
		}
	}
	return jsonRows(rows)
}

var movementNames = map[string]string{
	"sale": "零售收款", "unmatched": "异常收款", "supply": "供货收款", "purchase": "采购支出",
	"supply_reversal": "供货冲正", "purchase_reversal": "采购冲正", "payout": "佣金付款", "provider_cost": "供应商成本",
	"historical_receipt": "历史收款", "historical_refund": "历史退款", "historical_payout": "历史提现", "historical_fee": "历史收款手续费",
}

func buildExportCSV(ctx context.Context, tx *gorm.DB, operator, kind string, raw []json.RawMessage) ([]byte, error) {
	columns, ok := exportColumns[kind]
	if !ok {
		return nil, ErrInvalid
	}
	rows := make([]map[string]any, 0, len(raw))
	ids := map[string]bool{}
	for _, b := range raw {
		var r map[string]any
		decoder := json.NewDecoder(bytes.NewReader(b))
		decoder.UseNumber()
		if err := decoder.Decode(&r); err != nil {
			return nil, err
		}
		rows = append(rows, r)
		for _, key := range []string{"customer_id", "buyer_id", "supplier_id"} {
			if id, ok := r[key].(string); ok && validID(id) {
				ids[id] = true
			}
		}
	}
	names := map[string]string{}
	if len(ids) > 0 {
		keys := make([]string, 0, len(ids))
		for id := range ids {
			keys = append(keys, id)
		}
		sort.Strings(keys)
		// Names can only describe parties present in this operator's own facts.
		// No email, account evidence, customer content, or supplier keys are exported.
		for start := 0; start < len(keys); start += 5000 {
			batch := keys[start:min(start+5000, len(keys))]
			var found []struct{ ID, Name string }
			if err := tx.WithContext(ctx).Raw(`SELECT id::text,name FROM organization_operators WHERE id IN ? AND (id=? OR parent_operator_id=? OR id=(SELECT parent_operator_id FROM organization_operators WHERE id=?)) UNION ALL SELECT c.id::text,c.display_name AS name FROM organization_customers c WHERE c.id IN ? AND (EXISTS(SELECT 1 FROM organization_service_ownerships o WHERE o.customer_id=c.id AND o.operator_id=?) OR EXISTS(SELECT 1 FROM history_orders o WHERE o.customer_id=c.id AND (o.operator_id=? OR o.responsible_id=?)))`, batch, operator, operator, operator, batch, operator, operator, operator).Scan(&found).Error; err != nil {
				return nil, err
			}
			for _, r := range found {
				names[r.ID] = r.Name
			}
		}
	}
	var content bytes.Buffer
	writer := csv.NewWriter(&content)
	head := make([]string, len(columns))
	for i, c := range columns {
		head[i] = c.Label
	}
	if err := writer.Write(head); err != nil {
		return nil, err
	}
	for _, r := range rows {
		for key, target := range map[string]string{"customer_id": "customer_name", "buyer_id": "buyer_name", "supplier_id": "supplier_name"} {
			if id, ok := r[key].(string); ok {
				r[target] = names[id]
			}
		}
		cells := make([]string, len(columns))
		for i, c := range columns {
			value := ""
			if r[c.Key] != nil {
				switch v := r[c.Key].(type) {
				case []any:
					parts := []string{}
					for _, item := range v {
						m, ok := item.(map[string]any)
						if !ok {
							return nil, ErrInvalid
						}
						parts = append(parts, fmt.Sprint(m["currency"])+" "+fmt.Sprint(m["amount"]))
					}
					value = strings.Join(parts, "; ")
				default:
					value = fmt.Sprint(v)
				}
			}
			if strings.HasPrefix(value, "map[") {
				return nil, ErrInvalid
			}
			cells[i] = SafeCSVCell(ExportLabel(c.Key, value))
		}
		if err := writer.Write(cells); err != nil {
			return nil, err
		}
		if content.Len() > MaxExportBytes {
			return nil, ErrTooLarge
		}
	}
	writer.Flush()
	if content.Len() > MaxExportBytes {
		return nil, ErrTooLarge
	}
	return content.Bytes(), writer.Error()
}

var csvNumber = regexp.MustCompile(`^-?[0-9]+(?:\.[0-9]+)?$`)

// SafeCSVCell keeps authored values from being interpreted as spreadsheet formulas.
func SafeCSVCell(value string) string {
	trimmed := strings.TrimLeft(value, " \t\r\n")
	if trimmed != "" && (strings.ContainsRune("=+-@", rune(trimmed[0])) || strings.ContainsAny(value[:len(value)-len(trimmed)], "\t\r\n")) && !csvNumber.MatchString(value) {
		return "'" + value
	}
	return value
}

// ExportLabel returns a business label for a known value in a system column.
func ExportLabel(key, value string) string {
	switch key {
	case "kind", "status", "fee_status", "operation", "purpose", "provider", "source":
	default:
		return value
	}
	if key == "kind" && movementNames[value] != "" {
		return movementNames[value]
	}
	if key == "provider" {
		value = strings.SplitN(value, ":", 2)[0]
	}
	labels := map[string]string{"pending": "待付款", "awaiting_payment": "待付款", "paid": "已付款待交付", "completed": "已完成", "closed": "已关闭", "confirmed": "已核实", "settled": "已结算", "released": "已释放", "failed": "失败", "unknown": "待核实", "exception": "异常", "manual": "线下人工核实", "stripe": "Stripe", "alipay": "支付宝", "wechat": "微信支付", "topup": "余额充值", "package": "套餐购买", "renewal": "套餐续费", "chat": "文本对话", "responses": "模型响应", "image_generation": "图片生成", "speech": "语音生成", "transcription": "语音转写", "video_generation": "视频生成", "embedding": "文本向量", "customer:money": "客户清算币种余额", "commission:available": "可用佣金", "commission:frozen": "冻结佣金", "procurement:atg": "采购余额", "control:merchant_fees": "收款手续费", "control:provider_receivable": "通道未结应收", "control:external_cash": "资金往来", "order:funds": "订单待交付资金", "wallet_topup": "余额充值", "package_payment": "套餐购买", "external_receipt": "实际收款", "wholesale_sale": "批发销售", "procurement": "采购入库", "commission_payout": "佣金提现", "request_settlement": "调用结算",
		"api":                     "API",
		"playground":              "网页体验",
		"expired":                 "已过期",
		"grant":                   "权益发放",
		"usage":                   "模型调用扣费",
		"expiry":                  "权益到期",
		"customer:atg:ordinary":   "普通 ATG",
		"customer:atg:external":   "外部 ATG",
		"external_wallet_credit":  "经营方管理 API 发放",
		"external_wallet_debit":   "经营方管理 API 扣减",
		"external_wallet_waiver":  "外部 ATG 放弃",
		"external_usage_reversal": "调用扣费冲正",
		"rights_cancellation":     "权益收回",
		"usage_reversal":          "调用扣费冲正",
		"reversal":                "账务冲正",
		"commission":              "购买分佣", "commission_transfer": "佣金转入调用余额",
		"commission_accrual":          "佣金计提",
		"commission_release":          "佣金解冻",
		"commission_recovery":         "佣金待抵扣结清",
		"commission_correction":       "佣金冲正",
		"external_refund":             "退款付款记账",
		"package_nondelivery_refund":  "未交付套餐退款",
		"external_chargeback":         "外部扣回记账",
		"chargeback_recovery":         "扣回款项追偿",
		"invalid_payment_assets":      "无效付款权益处理",
		"customer_responsibility_in":  "接管客户权益转入",
		"customer_responsibility_out": "接管客户权益转出",
		"correction":                  "账务冲正",
		"balance_payout":              "余额提现付款",
		"commission_withdrawal":       "佣金提现付款",
		"balance_withdrawal":          "余额提现付款",
		"balance_closure_waiver":      "注销时放弃支付余额",
	}
	if key == "fee_status" && value == "pending" {
		return "待核实"
	}
	if label := labels[value]; label != "" {
		return label
	}
	if strings.HasPrefix(value, "customer:atg:") {
		return "客户 ATG 权益"
	}
	return value
}

// Localize CSV system labels only. Authored customer/model names and money
// strings retain their original values; formula-like text remains escaped.
func LocalizeExportCSV(raw []byte, translate func(string) string) ([]byte, error) {
	r := csv.NewReader(bytes.NewReader(raw))
	records, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, ErrInvalid
	}
	translateColumns := map[string]bool{"分类": true, "项目": true, "单位": true, "收款类型": true, "来源": true, "状态": true, "调用类型": true, "账务事项": true, "账户用途": true}
	var content bytes.Buffer
	content.WriteString("\ufeff")
	writer := csv.NewWriter(&content)
	headers := append([]string(nil), records[0]...)
	for i, record := range records {
		for j, value := range record {
			if i == 0 || translateColumns[headers[j]] || (headers[j] == "数值" && value == "未登记") {
				record[j] = SafeCSVCell(translate(value))
			}
		}
		if err := writer.Write(record); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	return content.Bytes(), writer.Error()
}
