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

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

type exportColumn struct{ Key, Label string }

var exportColumns = map[string][]exportColumn{
	"financial":   {{"section", "分类"}, {"metric", "指标"}, {"value", "数值"}, {"unit", "单位"}},
	"orders":      {{"created_at", "创建时间"}, {"legal_name", "实际经营方"}, {"service_operator_name", "当前服务方"}, {"customer_name", "客户"}, {"kind", "业务类型"}, {"status", "状态"}, {"due_money", "应付 清算币种"}, {"paid_atg", "购买 ATG"}, {"gift_atg", "赠送 ATG"}, {"external_allocated_money", "外部收款 清算币种"}, {"internal_money", "清算币种 余额支付"}, {"commission_money", "佣金支付"}, {"completed_at", "交付时间"}, {"id", "记录编号"}},
	"payments":    {{"paid_at", "实际付款时间"}, {"counterparty_name", "客户或采购方"}, {"provider", "收款方式"}, {"currency", "实际币种"}, {"original_amount", "原币收款总额（扣收款方费用前）"}, {"original_fee_amount", "收款方承担的银行／支付通道费（收款原币）"}, {"received_amount", "已登记到账金额"}, {"received_currency", "实际到账币种"}, {"gross_money", "订单金额（含向付款方收取的手续费）"}, {"payment_fee_money", "向付款方收取的手续费（清算币种）"}, {"allocated_money", "已关联 清算币种"}, {"id", "记录编号"}},
	"requests":    {{"accepted_at", "受理时间"}, {"customer_name", "客户"}, {"model_id", "模型"}, {"operation", "调用类型"}, {"source", "来源"}, {"status", "状态"}, {"net_charged_atg", "净扣费 ATG"}, {"net_actual_atg", "实际消耗 ATG"}, {"corrected_charged_atg", "已冲正 ATG"}, {"merchant_shortfall", "经营方承担 ATG"}, {"fulfillment_cost_money", "履约成本 清算币种"}, {"supplier_reference_costs", "供应商参考成本（原币）"}, {"supplier_reported_costs", "供应商报告成本（原币）"}, {"unverified_attempts", "缺少金额证据的尝试"}, {"id", "记录编号"}},
	"procurement": {{"created_at", "创建时间"}, {"supplier_name", "供货方"}, {"buyer_name", "采购方"}, {"name", "报价名称"}, {"status", "状态"}, {"due_money", "应付 清算币种"}, {"allocated_money", "已收款 清算币种"}, {"paid_atg", "购买 ATG"}, {"gift_atg", "赠送 ATG"}, {"completed_at", "交付时间"}, {"id", "记录编号"}},
	"ledger":      {{"created_at", "入账时间"}, {"owner_id", "主体编号"}, {"kind", "账务事项"}, {"purpose", "账户用途"}, {"unit", "单位"}, {"amount", "变动金额"}, {"balance_after", "变动后余额"}, {"journal_id", "账务记录编号"}, {"source_id", "来源记录编号"}},
}

func exportKind(kind string) bool { _, ok := exportColumns[kind]; return ok }

func (d DomainSource) salesExport(ctx context.Context, tx *gorm.DB, operator string, q ExportQuery) ([]json.RawMessage, error) {
	var rows []map[string]any
	var err error
	if q.Kind == "orders" {
		err = tx.WithContext(ctx).Table("commerce_orders o").Select(`o.id,o.customer_id,o.kind,o.status,o.due_money::text,o.paid_atg::text,(o.package_gift_atg+o.merchant_gift_atg+o.kol_gift_atg)::text AS gift_atg,o.external_allocated_money::text,o.internal_money::text,o.commission_money::text,o.created_at,o.completed_at,
 COALESCE(NULLIF(seller.legal_name,''),seller.name) AS legal_name,service.name AS service_operator_name`).
			Joins("JOIN organization_operators seller ON seller.id=o.original_operator_id").
			Joins("JOIN organization_operators service ON service.id=o.operator_id").
			Where("o.original_operator_id=? AND o.created_at>=? AND o.created_at<?", operator, q.From, q.To).Order("o.created_at,o.id").Limit(100001).Find(&rows).Error
	} else {
		err = tx.WithContext(ctx).Table("commerce_receipts r").Select(`r.id,r.provider,r.currency,r.original_amount,r.original_fee_amount::text,r.settlement_net_amount::text AS received_amount,r.settlement_currency AS received_currency,r.gross_money::text,r.payment_fee_money::text,r.allocated_money::text,r.paid_at,
 COALESCE((SELECT string_agg(DISTINCT c.display_name,' / ') FROM commerce_receipt_allocations a JOIN commerce_orders o ON o.id=a.order_id JOIN organization_customers c ON c.id=o.customer_id WHERE a.receipt_id=r.id AND a.operator_id=r.operator_id),
 (SELECT string_agg(DISTINCT b.name,' / ') FROM cooperation_purchase_allocations a JOIN cooperation_purchase_orders o ON o.id=a.order_id JOIN organization_operators b ON b.id=o.buyer_id WHERE a.receipt_id=r.id AND o.supplier_id=r.operator_id),'') AS counterparty_name`).Where("r.operator_id=? AND COALESCE(r.paid_at,r.observed_at)>=? AND COALESCE(r.paid_at,r.observed_at)<?", operator, q.From, q.To).Order("r.created_at,r.id").Limit(100001).Find(&rows).Error
	}
	if err != nil {
		return nil, err
	}
	return jsonCurrencyRows(ctx, tx, rows)
}

func financialExportRows(r FinancialReport) ([]json.RawMessage, error) {
	rows := []map[string]any{}
	add := func(section, metric string, value any, unit string) {
		rows = append(rows, map[string]any{"section": section, "metric": metric, "value": value, "unit": unit})
	}
	add("销售与调用", "套餐销售额", r.Sales.SalesMoney, r.SettlementCurrency)
	add("销售与调用", "套餐销售笔数", r.Sales.CompletedSales, "笔")
	add("销售与调用", "批发销售额", r.Procurement.WholesaleSalesMoney, r.SettlementCurrency)
	add("销售与调用", "批发销售笔数", r.Procurement.WholesaleOrders, "笔")
	add("销售与调用", "支付余额充值", r.Sales.WalletTopUpMoney, r.SettlementCurrency)
	add("销售与调用", "已完成调用", r.Usage.CompletedRequests, "次")
	add("销售与调用", "净扣费", r.Usage.NetChargedATG, "ATG")
	add("销售与调用", "承担的采购差额", r.Procurement.ProcurementShortfallATG, "ATG")
	add("清算币种业务事实", "收入合计", r.Revenue.TotalMoney, r.SettlementCurrency)
	add("清算币种业务事实", "结算币种业务成本", r.Costs.TotalMoney, r.SettlementCurrency)
	add("资金收支", "已核实流入", r.Cash.RecordedInMoney, r.SettlementCurrency)
	add("资金收支", "已核实流出", r.Cash.RecordedOutMoney, r.SettlementCurrency)
	add("清算币种业务事实", "全部履约成本", r.Costs.FulfillmentMoney, r.SettlementCurrency)
	add("清算币种业务事实", "其中赠送履约成本（子集）", r.Costs.RetailGiftSubsetMoney, r.SettlementCurrency)
	add("清算币种业务事实", "推荐佣金成本", r.Costs.CommissionMoney, r.SettlementCurrency)
	add("清算币种业务事实", "已核实收付手续费", r.Costs.PaymentFeesMoney, r.SettlementCurrency)
	add("清算币种业务事实", "有偿调用确认", r.Revenue.PaidInvocationMoney, r.SettlementCurrency)
	add("清算币种业务事实", "购买权益到期确认", r.Revenue.ExpiredUnusedPaidMoney, r.SettlementCurrency)
	add("清算币种业务事实", "已消费供货收入", r.Revenue.WholesaleConsumedMoney, r.SettlementCurrency)
	add("清算币种业务事实", "向付款方收取的手续费", r.Revenue.CollectionFeesMoney, r.SettlementCurrency)
	add("清算币种业务事实", "提现手续费保留", r.Revenue.WithdrawalFeesRetainedMoney, r.SettlementCurrency)
	add("清算币种业务事实", "异常收款与履约损失", r.Costs.ExceptionLossMoney, r.SettlementCurrency)
	add("资金收支", "采购付款", r.Cash.ProcurementPaymentsMoney, r.SettlementCurrency)
	add("资金收支", "佣金提现付款", r.Cash.CommissionPayoutsMoney, r.SettlementCurrency)
	add("资金收支", "通道未结应收", r.Cash.ProviderReceivableMoney, r.SettlementCurrency)
	add("资金收支", "其中接管流入", r.Cash.TakeoverInMoney, r.SettlementCurrency)
	add("资金收支", "其中接管流出", r.Cash.TakeoverOutMoney, r.SettlementCurrency)
	add("期末余额与服务责任", "待服务ATG", r.Liabilities.OutstandingGrantATG, "ATG")
	add("期末余额与服务责任", "客户清算币种余额责任", r.Liabilities.CustomerWalletMoney, r.SettlementCurrency)
	add("期末余额与服务责任", "佣金责任", r.Liabilities.CommissionMoney, r.SettlementCurrency)
	add("期末余额与服务责任", "购买权益剩余成交价值", r.Liabilities.OutstandingGrantPaidMoney, r.SettlementCurrency)
	add("期末余额与服务责任", "未交付订单资金", r.Liabilities.UnfulfilledOrderFundsMoney, r.SettlementCurrency)
	add("期末余额与服务责任", "未履约供货预收款", r.Liabilities.WholesalePrepaymentMoney, r.SettlementCurrency)
	add("期末余额与服务责任", "供货退款待付", r.Liabilities.SupplierPayableMoney, r.SettlementCurrency)
	if r.Costs.PendingSupplierCosts > 0 {
		add("供应商账期证据", "供应商成本缺少金额证据", r.Costs.PendingSupplierCosts, "次尝试")
	}
	add("待处理事项", "待确认手续费", r.Costs.PendingFees, "笔")
	add("待处理事项", "待处理退款", r.Refunds.PendingExecutions, "笔")
	add("待处理事项", "退款差额待处理", r.Refunds.MismatchCount, "笔")
	add("待处理事项", "待核实实际收款", r.Payments.PendingReceiptFacts, "笔")
	add("待处理事项", "待交付客户订单", r.Sales.PendingDeliveries, "笔")

	for _, c := range r.OriginalCurrencyTotals {
		add("原币收支", "已核实原币流入", c.Income, c.Currency)
		add("原币收支", "已核实原币流出（含已知手续费）", c.Expense, c.Currency)
		add("原币收支", "收款方承担的银行／支付通道费", c.ReceiptFees, c.Currency)
		add("原币收支", "已知原币净到账", c.NetReceipts, c.Currency)
		add("原币收支", "收款方费用金额未知", c.PendingReceiptFees, "笔")
		for _, source := range []struct {
			label  string
			amount ledger.Decimal
			count  int64
		}{
			{"供应商报告成本（观察）", c.SupplierReportedCost, c.SupplierReportedCount},
			{"Bifrost 参考成本（观察）", c.SupplierReferenceCost, c.SupplierReferenceCount},
			{"登记实际账单成本", c.SupplierActualCost, c.SupplierActualCount},
			{"订阅实际账单", c.SubscriptionActualCost, c.SubscriptionActualCount},
		} {
			if source.count > 0 || !source.amount.IsZero() {
				add("原币供应商成本", source.label, source.amount, c.Currency)
			}
		}
	}
	add("统计范围", "清算币种", r.SettlementCurrency, "")
	add("统计范围", "开始时间", r.From.Format("2006-01-02T15:04:05Z07:00"), "")
	add("统计范围", "结束时间（不含）", r.To.Format("2006-01-02T15:04:05Z07:00"), "")
	add("统计范围", "生成时间", r.CapturedAt.Format("2006-01-02T15:04:05Z07:00"), "")
	return jsonRows(rows)
}

func buildExportCSV(ctx context.Context, tx *gorm.DB, operator, kind string, raw []json.RawMessage) ([]byte, error) {
	columns, ok := exportColumns[kind]
	if kind != "financial" && kind != "ledger" {
		columns = append(append([]exportColumn{}, columns...), exportColumn{"settlement_currency", "清算币种"})
	}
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
			if err := tx.WithContext(ctx).Raw(`SELECT id::text,name FROM organization_operators WHERE id IN ? AND (id=? OR parent_operator_id=? OR id=(SELECT parent_operator_id FROM organization_operators WHERE id=?)) UNION ALL SELECT c.id::text,c.display_name AS name FROM organization_customers c WHERE c.id IN ? AND (EXISTS(SELECT 1 FROM organization_service_ownerships o WHERE o.customer_id=c.id AND o.operator_id=?) OR EXISTS(SELECT 1 FROM commerce_orders o WHERE o.customer_id=c.id AND (o.operator_id=? OR o.original_operator_id=?)))`, batch, operator, operator, operator, batch, operator, operator, operator).Scan(&found).Error; err != nil {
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
	}
	writer.Flush()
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
	if !strings.Contains("|kind|status|fee_status|operation|purpose|provider|source|", "|"+key+"|") {
		return value
	}
	if key == "provider" {
		value = strings.SplitN(value, ":", 2)[0]
	}
	labels := map[string]string{"pending": "待付款", "awaiting_payment": "待付款", "paid": "已付款待交付", "completed": "已完成", "closed": "已关闭", "confirmed": "已核实", "settled": "已结算", "released": "已释放", "failed": "失败", "unknown": "待核实", "exception": "异常", "manual": "线下人工核实", "stripe": "Stripe", "alipay": "支付宝", "wechat": "微信支付", "topup": "余额充值", "package": "套餐购买", "renewal": "套餐续费", "chat": "文本对话", "responses": "模型响应", "image_generation": "图片生成", "speech": "语音生成", "transcription": "语音转写", "video_generation": "视频生成", "embedding": "文本向量", "customer:money": "客户清算币种余额", "commission:available": "可用佣金", "commission:frozen": "冻结佣金", "procurement:atg": "采购余额", "control:merchant_fees": "收款手续费", "control:provider_receivable": "通道未结应收", "control:external_cash": "资金往来", "order:funds": "订单待交付资金", "wallet_topup": "余额充值", "package_payment": "套餐购买", "external_receipt": "实际收款", "wholesale_sale": "批发销售", "procurement": "采购入库", "commission_payout": "佣金提现", "request_settlement": "调用结算",
		"api":                         "API",
		"playground":                  "网页体验",
		"expired":                     "已过期",
		"grant":                       "权益发放",
		"usage":                       "模型调用扣费",
		"expiry":                      "权益到期",
		"customer:atg:external":       "外部 ATG",
		"external_wallet_credit":      "经营方管理 API 发放",
		"external_wallet_debit":       "经营方管理 API 扣减",
		"external_wallet_waiver":      "外部 ATG 放弃",
		"external_usage_reversal":     "调用扣费冲正",
		"rights_cancellation":         "权益收回",
		"usage_reversal":              "调用扣费冲正",
		"reversal":                    "账务冲正",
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
	translateColumns := map[string]bool{"分类": true, "指标": true, "单位": true, "业务类型": true, "状态": true, "收款方式": true, "手续费状态": true, "调用类型": true, "账务事项": true, "账户用途": true}
	var content bytes.Buffer
	content.WriteString("\ufeff")
	writer := csv.NewWriter(&content)
	headers := append([]string(nil), records[0]...)
	for i, record := range records {
		for j, value := range record {
			if i == 0 || translateColumns[headers[j]] {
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

// Add the configured ISO currency to exported business facts. Internal MONEY
// account units are rendered as that currency, never a hard-coded USD label.
func jsonCurrencyRows[T any](ctx context.Context, tx *gorm.DB, rows []T) ([]json.RawMessage, error) {
	settings, err := ledger.GetMonetary(ctx, tx)
	if err != nil {
		return nil, err
	}
	raw, err := jsonRows(rows)
	if err != nil {
		return nil, err
	}
	for i, b := range raw {
		var row map[string]json.RawMessage
		if err = json.Unmarshal(b, &row); err != nil {
			return nil, err
		}
		currency, _ := json.Marshal(settings.Currency)
		row["settlement_currency"] = currency
		if string(row["unit"]) == "\"MONEY\"" {
			row["unit"] = currency
		}
		raw[i], err = json.Marshal(row)
		if err != nil {
			return nil, err
		}
	}
	return raw, nil
}
