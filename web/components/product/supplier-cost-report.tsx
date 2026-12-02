import Link from "next/link";
import type { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Card } from "@/components/ui/card";
import type { FinancialReportSchema } from "@/lib/contracts";
import { compareDecimal } from "@/lib/decimal";
import { localeTags } from "@/lib/i18n";
import { Money, Table } from "./shared";
import { auditListHref, supplierEvidenceLabels } from "./request-audit";
import type { ReportRange } from "./report-period";

type Report = z.infer<typeof FinancialReportSchema>;
type CostTotal = Report["supplier_cost_months"][number]["totals"][number];

const costColumns = [
  { label: "供应商参考成本", amount: "supplier_reference_cost", count: "supplier_reference_count", filter: "has_reference", observed: true },
  { label: "供应商报告成本", amount: "supplier_reported_cost", count: "supplier_reported_count", filter: "reported", observed: true },
  { label: "供应商实际账单", amount: "supplier_actual_cost", count: "supplier_actual_count", filter: "api-billed", observed: false },
  { label: "订阅实际账单", amount: "subscription_actual_cost", count: "subscription_actual_count", filter: "subscription-billed", observed: false },
] as const;
type CostColumn = typeof costColumns[number];

function recorded(total: CostTotal, column: CostColumn) {
  const count = total[column.count];
  return count === undefined ? compareDecimal(total[column.amount] ?? "0", "0") !== 0 : count > 0;
}

function monthRange(range: ReportRange, month: string): ReportRange {
  const start = new Date(month);
  const end = Date.UTC(start.getUTCFullYear(), start.getUTCMonth() + 1, 1);
  return {
    from: new Date(Math.max(Date.parse(range.from), start.getTime())).toISOString(),
    to: new Date(Math.min(Date.parse(range.to), end)).toISOString(),
  };
}

export function SupplierCostReport({ operatorID, report, canReview, canReadBills }: { operatorID: string; report: Report; canReview: boolean; canReadBills: boolean }) {
  const { t, locale } = useI18n();
  const monthLabel = new Intl.DateTimeFormat(localeTags[locale], { month: "long", year: "numeric", timeZone: "UTC" });
  const totals = report.original_currency_totals.filter(row => costColumns.some(column => recorded(row, column)));
  const columns = costColumns.filter(column => column.amount !== "subscription_actual_cost" || totals.some(row => recorded(row, column)));
  const amountCell = (row: CostTotal, column: CostColumn) => {
    if (!recorded(row, column)) return <span className="text-ink-mute">{t(column.observed ? "无金额证据" : "无账单记录")}</span>;
    const amount = <Money value={row[column.amount] ?? "0"} unit={row.currency} />;
    if (column.observed ? !canReview : !canReadBills) return amount;
    const links = report.supplier_cost_months.flatMap(period => {
      const subtotal = period.totals.find(item => item.currency === row.currency);
      if (!subtotal || !recorded(subtotal, column) || column.observed && !period.accepted_month) return [];
      const range = monthRange(report, period.month);
      const href = column.observed && period.accepted_month
        ? auditListHref(operatorID, "requests", range, { view: "supplier-costs", status: column.filter, basis: "recorded", currency: row.currency, accepted_month: period.accepted_month.slice(0, 7) })
        : auditListHref(operatorID, "supplier-costs", range, { view: column.filter, currency: row.currency });
      return [{ href, period, amount: subtotal[column.amount] ?? "0" }];
    });
    const linkClass = "text-brand-emphasis underline underline-offset-2";
    if (links.length === 1) return <Link className={linkClass} href={links[0].href}>{amount}</Link>;
    if (!links.length) return amount;
    return <details>
      <summary className="cursor-pointer text-brand-emphasis">{amount}</summary>
      <ul className="mt-2 space-y-2 text-sm">
        {links.map(({ href, period, amount }) => <li key={href}><Link className={linkClass} href={href}>
          {monthLabel.format(new Date(period.month))}{period.accepted_month && period.accepted_month.slice(0, 7) !== period.month.slice(0, 7) && <span> · {t("受理月份 {month}", { month: monthLabel.format(new Date(period.accepted_month)) })}</span>}
          <span className="ml-2"><Money value={amount} unit={row.currency} /></span>
        </Link></li>)}
      </ul>
    </details>;
  };
  return <Card className="min-w-0">
    <h2 className="mb-3 text-lg font-semibold">{t("供应商原币成本")}</h2>
    <p className="mb-4 text-xs leading-6 text-ink-mute">{t("参考和报告金额各按首次记录时间统计，实际账单按登记时间统计。各来源按原币列示。")}</p>
    {totals.length ? <Table rows={totals} getID={row => row.currency} columns={[
      { label: t("币种"), cell: row => row.currency },
      ...columns.map(column => ({ label: t(column.label), align: "right" as const, cell: (row: CostTotal) => amountCell(row, column) })),
    ]} /> : <p className="text-sm text-ink-mute">{t("所选期间没有供应商金额记录。")}</p>}
  </Card>;
}

export function SupplierEvidencePeriods({ operatorID, report, canReview, canReadBills }: { operatorID: string; report: Report; canReview: boolean; canReadBills: boolean }) {
  const { t, locale } = useI18n();
  const monthLabel = new Intl.DateTimeFormat(localeTags[locale], { month: "long", year: "numeric", timeZone: "UTC" });
  const periods = [...report.supplier_evidence_periods].sort((a, b) => Number(b.missing_days > 1) - Number(a.missing_days > 1));
  if (!periods.length) return null;
  type Period = typeof periods[number];
  const statuses = ["missing_evidence", "reference_only", "reported", "awaiting_evidence"] as const;
  const countCell = (row: Period, status: typeof statuses[number]) => {
    const count = row[status];
    if (!count || !canReview) return String(count);
    const href = auditListHref(operatorID, "requests", monthRange(report, row.month), { view: "supplier-costs", status, supplier: row.supplier });
    return <Link className="text-brand-emphasis underline underline-offset-2" href={href} aria-label={`${t(supplierEvidenceLabels[status])} ${t("{count} 次尝试", { count })}`}>{count}</Link>;
  };
  return <Card className="mb-6">
    <h2 className="mb-3 text-lg font-semibold">{t("供应商账期证据")}</h2>
    <p className="mb-4 text-xs leading-6 text-ink-mute">{t("按供应商和请求受理的 UTC 月份汇总尝试。多天缺少金额证据的账期集中核对。")}</p>
    <Table rows={periods} getID={row => row.month + row.supplier} columns={[
      { label: t("供应商"), cell: row => row.supplier_name },
      { label: t("受理月份"), cell: row => monthLabel.format(new Date(row.month)) },
      ...statuses.map(status => ({ label: t(supplierEvidenceLabels[status]), align: "right" as const, cell: (row: Period) => countCell(row, status) })),
      { label: t("账期核对"), cell: row => row.missing_days > 1 ? canReadBills ? <Link className="text-brand-emphasis underline underline-offset-2" href={auditListHref(operatorID, "supplier-costs", monthRange(report, row.month), { supplier: row.supplier, basis: "service" })}>{t("集中核对账单")}</Link> : t("集中核对账单") : "—" },
    ]} />
  </Card>;
}
