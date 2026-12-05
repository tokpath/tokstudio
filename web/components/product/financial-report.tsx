"use client";
import { useState } from "react";
import Link from "next/link";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useI18n } from "@/components/i18n";
import { request } from "@/lib/api-client";
import { FinancialReportSchema } from "@/lib/contracts";
import { canReadResource } from "@/lib/navigation";
import { useProduct } from "./context";
import { Heading, Empty, Loading, ErrorPanel, Stat, Money, When, Table } from "./shared";
import { Card } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { ReportPeriod, monthRange, type ReportRange } from "./report-period";
import { resourceValueText } from "./operator-resources";
import { SupplierCostReport, SupplierEvidencePeriods } from "./supplier-cost-report";

function selectedReportRange(): ReportRange {
  if (typeof window !== "undefined") {
    const params = new URLSearchParams(window.location.search);
    const from = params.get("from"), to = params.get("to");
    if (from && to) {
      const duration = Date.parse(to) - Date.parse(from);
      if (duration > 0 && duration <= 366 * 86_400_000 && Date.parse(to) <= Date.now()) return { from, to };
    }
  }
  return monthRange();
}

export function FinancialReportScreen({ operatorID }: { operatorID: string }) {
  const { t, locale } = useI18n();
  const cache = useQueryClient();
  const { session } = useProduct();
  const ws = session?.kind === "staff" ? session.workspaces.find(w => w.operator.id === operatorID) : undefined;
  const allowed = !!ws && (ws.permissions.includes("*") || ws.permissions.includes("reports.view"));
  const [range, setRange] = useState(selectedReportRange);
  const base = "/manage/" + encodeURIComponent(operatorID);
  const data = useQuery({ queryKey: ["financial-report", operatorID, range], queryFn: ({ signal }) => request("/api/v1/operators/" + encodeURIComponent(operatorID) + "/reports/financial?" + new URLSearchParams(range), FinancialReportSchema, { signal }), enabled: allowed });
  if (!allowed) return <Empty title={t("没有查看权限")}>{t("需要当前经营方财务报表权限。")}</Empty>;
  const report = data.data;
  const pending = report ? [
    { label: "待确认退款手续费", count: report.refunds.pending_fees, path: "refunds", permission: "refunds" },
    { label: "待核实实际收款", count: report.payments?.pending_receipt_facts || 0, path: "payments?section=pending", permission: "payments" },
    { label: "待处理退款", count: report.refunds.pending_executions + report.refunds.mismatch_count, path: "refunds", permission: "refunds" },
    { label: "待交付客户订单", count: report.sales.pending_deliveries, path: "orders", permission: "orders" },
  ].filter(item => item.count > 0) : [];
  const applyRange = (next: ReportRange) => {
    const url = new URL(window.location.href);
    url.searchParams.set("from", next.from);
    url.searchParams.set("to", next.to);
    window.history.replaceState(window.history.state, "", url);
    void cache.invalidateQueries({ queryKey: ["financial-report", operatorID, next], exact: true });
    setRange(next);
  };
  const isPlatform = ws?.operator.kind === "platform";
  const costPermissions = { canReview: canReadResource(ws, "requests"), canReadBills: canReadResource(ws, "supplier-costs") };
  const facts = (items: [string, string | number, string?][]) => <dl className="space-y-4">{items.map(([label, value, unit]) => <div key={label} className="flex flex-wrap items-baseline justify-between gap-3 text-sm"><dt className="text-ink-secondary">{t(label)}</dt><dd className="font-medium">{unit ? <Money value={String(value)} unit={unit} /> : String(value)}</dd></div>)}</dl>;
  return <>
    <Heading title={t("经营报表")} description={t("查看销售、调用和资金收支；不同币种的原始金额分别列示，不计算利润。")} actions={canReadResource(ws, "exports") ? <Button variant="outline" asChild><Link href={base + "/exports?" + new URLSearchParams({ kind: "financial", ...range })}>{t("导出本期数据")}</Link></Button> : undefined} />
    <Card className="mb-6"><ReportPeriod range={range} disabled={data.isFetching} onApply={applyRange} /></Card>
    {data.isPending ? <Loading /> : data.isError ? <ErrorPanel error={data.error} retry={() => void data.refetch()} /> : report && <>
      <p className="mb-4 text-xs text-ink-mute">{t("更新于")} <When value={report.captured_at} /></p>
      <div className={`mb-6 grid gap-4 ${isPlatform ? "xl:grid-cols-[minmax(0,1fr)_minmax(0,1.6fr)]" : ""}`}>
        <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-2">
          <Stat label={t("收入合计")} value={report.revenue.total_money} unit={report.settlement_currency} help={t("按有偿调用、购买额度到期及供货履约确认；销售额、充值和收款不会重复计入收入。")} />
          <Stat label={t("结算币种业务成本")} value={report.costs.total_money} unit={report.settlement_currency} help={t("包含结算币种的履约、佣金、手续费和异常损失；供应商原币成本独立列示。")} />
        </div>
        {isPlatform && <SupplierCostReport operatorID={operatorID} report={report} {...costPermissions} />}
      </div>
      {pending.length > 0 && <Card className="mb-6"><h2 className="mb-4 font-semibold">{t("待处理事项")}</h2><div className="flex flex-wrap gap-x-6 gap-y-3">{pending.map(item => <div key={item.label} className="text-sm">{canReadResource(ws, item.permission) ? <Link className="text-brand-emphasis underline" href={base + "/" + item.path}>{t(item.label)} · {item.count}</Link> : <span>{t(item.label)} · {item.count}</span>}</div>)}</div>{report.payments?.original_money.length ? <div className="mt-3 text-sm">{report.payments.original_money.map(item => <span key={item.currency} className="mr-4"><Money value={item.amount} unit={item.currency} /></span>)}</div> : null}</Card>}
      {isPlatform && <SupplierEvidencePeriods operatorID={operatorID} report={report} {...costPermissions} />}
      <div className="mb-6 grid gap-6 xl:grid-cols-2">
        <Card><h2 className="mb-5 text-lg font-semibold">{t("销售与调用")}</h2>{facts([["套餐销售额", report.sales.sales_money, report.settlement_currency], ["套餐销售笔数", report.sales.completed_sales], ["批发销售额", report.procurement.wholesale_sales_money, report.settlement_currency], ["批发销售笔数", report.procurement.wholesale_orders], ["支付余额充值", report.sales.wallet_top_up_money, report.settlement_currency], ["已完成调用", report.usage.completed_requests], ["净扣费", report.usage.net_charged_atg, "ATG"], ["承担的采购差额", report.procurement.procurement_shortfall_atg, "ATG"]])}<p className="mt-5 text-xs text-ink-mute">{t("销售额按已交付订单统计；销售、充值与确认收入分别展示。")}</p></Card>
        <Card><h2 className="mb-5 text-lg font-semibold">{t("资金收支")}</h2>{facts([["已核实流入", report.cash.recorded_in_money, report.settlement_currency], ["已核实流出", report.cash.recorded_out_money, report.settlement_currency], ["采购付款", report.cash.procurement_payments_money, report.settlement_currency], ["佣金提现付款", report.cash.commission_payouts_money, report.settlement_currency], ["通道未结应收", report.cash.provider_receivable_money, report.settlement_currency]])}</Card>
      </div>
      <details className="mb-6 rounded-card border border-hairline bg-canvas-raised p-5"><summary className="cursor-pointer font-medium">{t("收入与成本明细")}</summary><div className="mt-5 grid gap-8 xl:grid-cols-2">
        <div><h3 className="mb-4 font-semibold">{t("已确认收入")}</h3>{facts([["向付款方收取的手续费",report.revenue.collection_fees_money,report.settlement_currency],["有偿调用确认", report.revenue.paid_invocation_money, report.settlement_currency], ["购买权益到期确认", report.revenue.expired_unused_paid_money, report.settlement_currency], ["已消费供货收入", report.revenue.wholesale_consumed_money, report.settlement_currency], ["提现手续费保留", report.revenue.withdrawal_fees_retained_money, report.settlement_currency]])}</div>
        <div><h3 className="mb-4 font-semibold">{t("已确认成本")}</h3>{facts([["全部履约成本", report.costs.fulfillment_money, report.settlement_currency], ["其中赠送履约成本（子集）", report.costs.retail_gift_subset_money, report.settlement_currency], ["推荐佣金成本", report.costs.commission_money, report.settlement_currency], ["已核实收款与退款通道费", report.costs.payment_fees_money, report.settlement_currency], ["异常收款与履约损失", report.costs.exception_loss_money, report.settlement_currency]])}</div>
      </div></details>
      <details className="mb-6 rounded-card border border-hairline bg-canvas-raised p-5"><summary className="cursor-pointer font-medium">{t("期末余额与服务责任")}</summary><div className="mt-5 max-w-3xl">{facts([["客户结算币种余额责任", report.liabilities.customer_wallet_money, report.settlement_currency], ["购买权益剩余成交价值", report.liabilities.outstanding_grant_paid_money, report.settlement_currency], ["待服务ATG", report.liabilities.outstanding_grant_atg, "ATG"], ["佣金责任", report.liabilities.commission_money, report.settlement_currency], ["未交付订单资金", report.liabilities.unfulfilled_order_funds_money, report.settlement_currency], ["未履约供货预收款", report.liabilities.wholesale_prepayment_money, report.settlement_currency], ["供货退款待付", report.liabilities.supplier_payable_money, report.settlement_currency]])}</div></details>
      <Card className="mb-6"><h2 className="mb-3 text-lg font-semibold">{t("各币种原始收支")}</h2><Table rows={report.original_currency_totals} getID={row => row.currency} columns={[
        { label: t("币种"), cell: row => row.currency },
        { label: t("原币收入"), align: "right", cell: row => <Money value={row.income} unit={row.currency} /> },
        { label: t("原币支出"), align: "right", cell: row => <Money value={row.expense} unit={row.currency} /> },
        { label: "已核实的收款方通道费（原币）", align: "right", cell: row => <div><Money value={row.receipt_fees} unit={row.currency} />{row.pending_receipt_fees > 0 && <p className="mt-2 text-xs text-ink-secondary">{t("收款方费用金额未知")} · {t("{count} 笔", { count: row.pending_receipt_fees })}</p>}</div> },
        { label: t("已核实原币净入账"), align: "right", cell: row => <Money value={row.net_receipts} unit={row.currency} /> },
      ]} /><p className="mt-3 text-xs leading-6 text-ink-mute">{t("人工收款的费用金额未知时，到账暂按登记的收款总额汇总。")}</p></Card>
      {!!report.takeover_flows?.length && <details className="mb-6 rounded-card border border-hairline bg-canvas-raised p-5"><summary className="cursor-pointer font-medium">{t("接管权益变动")}</summary><div className="mt-5"><Table rows={report.takeover_flows} getID={row => row.purpose + ":" + row.kind + ":" + row.unit} columns={[{ label: t("账务事项"), cell: row => resourceValueText(row.purpose, "purpose", locale) + " · " + resourceValueText(row.kind, "kind", locale) }, { label: t("账面增加"), cell: row => <Money value={row.increase} unit={row.unit} /> }, { label: t("账面减少"), cell: row => <Money value={row.decrease} unit={row.unit} /> }]} /></div></details>}
      <p className="text-xs leading-6 text-ink-mute">{t("余额按所选结束时点计算；待核实、退款等事项按本次查询时点列出。")}</p>
    </>}
  </>;
}
