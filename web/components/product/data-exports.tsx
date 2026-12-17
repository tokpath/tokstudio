"use client";
import { useEffect, useState } from "react";
import Link from "next/link";
import { useQuery } from "@tanstack/react-query";
import { useI18n } from "@/components/i18n";
import { z } from "zod";
import { RefreshCw } from "lucide-react";
import { request, newActionKey } from "@/lib/api-client";
import { localeNames, type Locale } from "@/lib/i18n";
import { CommandResultSchema, ResourcePageSchema, type Entity } from "@/lib/contracts";
import { useProduct } from "./context";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Empty, ErrorPanel, Heading, Loading, Table, When, useCommand } from "./shared";
import { dateRange, localDay, monthRange, rangeDays, ReportPeriod, type ReportRange } from "./report-period";

const previewSchema = z.object({
  kind: z.string(),
  from: z.string(),
  to: z.string(),
  record_count: z.number().int().nonnegative(),
  request_count: z.number().int().nonnegative().default(0),
  movement_count: z.number().int().nonnegative().default(0),
  row_count: z.number().int().nonnegative(),
  limit: z.number().int().positive(),
  over_limit: z.boolean(),
  can_export: z.boolean(),
  request_scope: z.enum(["self", "platform", "subject"]).optional(),
  locale: z.string().optional(),
});
const exportKinds: Record<string, string> = {
  financial: "经营报表",
  orders: "客户订单",
  payments: "收款记录",
  requests: "调用明细",
  procurement: "采购与供货",
  ledger: "账务明细",
};
const states: Record<string, string> = {
  pending: "排队中",
  processing: "生成中",
  ready: "可下载",
  failed: "生成失败",
  expired: "已过期",
  forbidden: "没有查看权限",
};
export function DataExportsScreen({ operatorID }: { operatorID: string }) {
  const { t, locale } = useI18n();
  const { session } = useProduct();
  const workspace =
    session?.kind === "staff" ? session.workspaces.find((w) => w.operator.id === operatorID) : undefined;
  const has = (permission: string) =>
    !!workspace && (workspace.permissions.includes("*") || workspace.permissions.includes(permission));
  const platform = workspace?.operator.kind === "platform";
  const [kind, setKind] = useState(platform ? "procurement" : "orders"),
    [range, setRange] = useState<ReportRange>(monthRange);
  const [valid, setValid] = useState(true);
  const [ready, setReady] = useState(false);
  const [filters, setFilters] = useState<Record<string, string>>({});
  const [subject, setSubject] = useState("");
  const platformAudit = platform && has("platform.manage");
  const path = `/api/v1/operators/${encodeURIComponent(operatorID)}/exports`;
  const command = useCommand(path, CommandResultSchema);
  const [pollStarted, setPollStarted] = useState(0);
  const data = useQuery({
    queryKey: ["data-exports", operatorID, session?.kind === "staff" ? session.staff.id : ""],
    queryFn: ({ signal }) => request(path, ResourcePageSchema, { signal }),
    enabled: has("reports.export"),
    refetchInterval: (query) => {
      if (!pollStarted || query.state.status === "error") return false;
      const elapsed = Date.now() - pollStarted;
      return elapsed < 15_000 ? 2000 : elapsed < 45_000 ? 5000 : elapsed < 120_000 ? 10_000 : false;
    },
  });
  // A later export gets its own wait window, even after a long visit to this page.
  const pending = (data.data?.items ?? [])
    .filter((row) => row.status === "pending" || row.status === "processing")
    .map((row) => row.id)
    .sort()
    .join(",");
  useEffect(() => {
    setPollStarted(pending ? Date.now() : 0);
  }, [pending]);
  useEffect(() => {
    const params = new URLSearchParams(window.location.search),
      k = params.get("kind"),
      from = params.get("from"),
      to = params.get("to");
    if (k && Object.hasOwn(exportKinds, k)) setKind(k);
    setSubject(k === "requests" ? params.get("subject_id") || "" : "");
    setFilters(
      Object.fromEntries(
        ["subject_id", "model_id", "pool_id", "currency", "provider"].flatMap((key) =>
          params.get(key) ? [[key, params.get(key)!]] : [],
        ),
      ),
    );
    if (
      from &&
      to &&
      Number.isFinite(Date.parse(from)) &&
      Number.isFinite(Date.parse(to)) &&
      Date.parse(to) > Date.parse(from)
    )
      setRange({ from, to });
    setReady(true);
  }, [operatorID]);
  const available = Object.entries(exportKinds).filter(
    ([key]) => (!platform || !["orders", "payments"].includes(key)) && (key !== "financial" || has("reports.view")),
  );
  const selected = available.some(([key]) => key === kind) ? kind : available[0][0],
    blocked = command.busy || command.unresolved;
  const subjects = data.data?.request_subjects || [];
  const subjectName = (id: string) => subjects.find((s) => s.operator_id === id)?.name || id;
  const payload = {
    kind: selected,
    ...range,
    ...(selected === "financial" && Object.keys(filters).length ? { filter: filters } : {}),
    ...(selected === "requests" && platformAudit && subject ? { filter: { subject_id: subject } } : {}),
  };
  const preview = useQuery({
    queryKey: ["export-preview", operatorID, session?.kind === "staff" ? session.staff.id : "", locale, payload],
    enabled: ready && valid && has("reports.export"),
    retry: false,
    staleTime: 0,
    refetchOnWindowFocus: false,
    queryFn: ({ signal }) =>
      request(path + "/preview", previewSchema, { method: "POST", signal, body: payload, actionKey: newActionKey() }),
  });
  if (!has("reports.export")) return <Empty title={t("没有导出权限")}>{t("需要当前经营方的数据导出权限。")}</Empty>;
  const count = ready && valid && !preview.isFetching && !preview.isError ? preview.data : undefined;
  const draft = (next: ReportRange | null) => {
    command.reset();
    setValid(!!next);
    if (next) setRange(next);
  };
  const refresh = () => {
    const now = new Date();
    if (rangeDays(range).to === localDay(now) && Date.parse(range.from) < now.getTime()) {
      draft({ ...range, to: now.toISOString() });
    } else void preview.refetch();
  };
  const create = async () => {
    if (!blocked && count?.can_export) await command.run(payload);
  };
  const retry = async (row: Entity) => {
    command.reset();
    const next = { from: String(row.values.from_at), to: String(row.values.to_at) };
    const filter =
      row.values.filter && typeof row.values.filter === "object"
        ? (row.values.filter as Record<string, string>)
        : {};
    setFilters(row.values.kind === "financial" ? filter : {});
    // Old jobs without request_scope predate the platform audit export.
    setSubject(row.values.kind === "requests" && row.values.request_scope !== "platform" ? filter.subject_id || operatorID : "");
    setKind(String(row.values.kind));
    draft(next);
    window.scrollTo({ top: 0, behavior: "smooth" });
  };
  const details = (row: Entity) => {
    if (row.status === "forbidden") return null;
    const scope = row.values.request_scope;
    const name = row.values.kind !== "requests" ? "" : scope === "platform" ? t("全部经营空间") :
      scope === "subject" ? subjectName(String((row.values.filter as Record<string, unknown>)?.subject_id || "")) : t("本经营空间");
    const language = localeNames[row.values.locale as Locale];
    return <p className="mt-1 text-xs text-ink-mute">{[name, language].filter(Boolean).join(" · ")}</p>;
  };
  const period = (row: Entity) => {
    if (row.status === "forbidden") return "—";
    const days = rangeDays({ from: String(row.values.from_at), to: String(row.values.to_at) });
    return (
      <span className="inline-flex flex-wrap gap-x-1.5 tabular-nums">
        <time dateTime={days.from} className="whitespace-nowrap">
          {days.from}
        </time>
        {days.to !== days.from && (
          <span className="whitespace-nowrap">
            — <time dateTime={days.to}>{days.to}</time>
          </span>
        )}
      </span>
    );
  };
  const status = (row: Entity) => (
    <div>
      <span className="inline-block whitespace-nowrap rounded-full bg-canvas px-2 py-1 text-xs">
        {t(states[row.status || ""] || "待处理")}
      </span>
      {row.status === "failed" && (
        <p className="mt-2 max-w-60 text-xs text-danger">
          {t(
            row.values.error_code === "range_too_large"
              ? "数据较多，请缩小日期范围后重新生成。"
              : row.values.error_code === "format_changed"
                ? "导出格式已更新，请重新生成。"
                : "生成失败，请重新生成或稍后再试。",
          )}
        </p>
      )}
    </div>
  );
  const action = (row: Entity) =>
    row.status === "ready" &&
    (row.values.kind !== "financial" || has("reports.view")) &&
    typeof row.values.download_url === "string" ? (
      <div>
        <Button asChild size="sm" variant="outline">
          <a href={row.values.download_url} download>
            {t("下载 CSV")}
          </a>
        </Button>
        <p className="mt-2 text-xs text-ink-mute">
          {t("下载有效期至")} <When value={String(row.values.expires_at)} />
        </p>
      </div>
    ) : row.status === "forbidden" ? (
      <span className="text-ink-mute">—</span>
    ) : ["failed", "expired"].includes(row.status || "") ? (
      <Button
        variant="ghost"
        size="sm"
        disabled={blocked || (row.values.kind === "financial" && !has("reports.view"))}
        onClick={() => retry(row)}
      >
        {t("按原条件预览")}
      </Button>
    ) : (
      <span className="text-sm text-ink-mute">{t(row.status === "ready" ? "没有查看权限" : "生成中")}</span>
    );
  const rows = data.data?.items || [];
  return (
    <>
      <Heading
        title={t("数据导出")}
        description={t("选择内容和日期，生成可用表格软件打开的 CSV。仅包含当前经营方有权查看的数据。")}
      />
      <Card className="mb-6">
        <div className="mb-4 grid max-w-3xl gap-4 sm:grid-cols-2">
        <label className="block min-w-0 text-sm">
          {t("导出内容")}
          <select
            value={selected}
            disabled={blocked}
            onChange={(e) => {
              command.reset();
              setKind(e.target.value);
            }}
            className="mt-2 min-h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3"
          >
            {available.map(([value, label]) => (
              <option key={value} value={value}>
                {t(label)}
              </option>
            ))}
          </select>
        </label>
        {selected === "requests" && platformAudit && (
          <label className="block min-w-0 text-sm">
            {t("调用所属经营方")}
            <select
              value={subject}
              disabled={blocked}
              onChange={(event) => { command.reset(); setSubject(event.target.value); }}
              className="mt-2 min-h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3"
            >
              <option value="">{t("全部经营空间")}</option>
              {subject && !subjects.some((item) => item.operator_id === subject) && <option value={subject}>{subject}</option>}
              {subjects.map((item) => <option key={item.operator_id} value={item.operator_id}>{item.name}</option>)}
            </select>
          </label>
        )}
        </div>
        {selected === "financial" && Object.keys(filters).length > 0 && (
          <div className="mb-4 flex flex-wrap items-center gap-2 break-all text-sm text-ink-secondary">
            <span>{t("沿用报表筛选")}</span>
            {Object.entries(filters).map(([k, v]) => (
              <span key={k}>
                {t(
                  (
                    {
                      subject_id: "经营方",
                      model_id: "模型",
                      pool_id: "模型池",
                      currency: "币种",
                      provider: "供应商",
                    } as Record<string, string>
                  )[k],
                )}{" "}
                · {v}
              </span>
            ))}
            <Button size="sm" variant="ghost" disabled={blocked} onClick={() => setFilters({})}>
              {t("清除筛选")}
            </Button>
          </div>
        )}
        <ReportPeriod
          range={range}
          onApply={create}
          onDraft={draft}
          disableApply={!count?.can_export}
          label={command.busy ? "正在提交" : "生成 CSV"}
          disabled={blocked}
          autoApply={false}
          preserveRange
        />
        <div
          className="mt-4 flex flex-wrap items-center justify-between gap-3 border-t border-hairline pt-4 text-sm"
          aria-live="polite"
        >
          {!valid ? null : preview.isError ? (
            <div className="text-danger">{t("统计失败，请重新统计。")}</div>
          ) : !count ? (
            <span className="text-ink-mute">{t("正在统计…")}</span>
          ) : (
            <div className="space-y-1">
              {count.over_limit ? (
                <strong className="text-danger">{t("超过 100,000 行，请缩短日期范围。")}</strong>
              ) : (
                <div className="flex flex-wrap gap-x-5 gap-y-1 tabular-nums">
                  {selected === "financial" ? (
                    <>
                      <span>
                        {t("调用次数")}{" "}
                        <strong className="text-lg">{count.request_count.toLocaleString(locale)}</strong>
                      </span>
                      <span>
                        {t("原币流水")}{" "}
                        <strong className="text-lg">{count.movement_count.toLocaleString(locale)}</strong>
                      </span>
                      <span>
                        {t("预计 CSV 数据行")}{" "}
                        <strong className="text-lg">{count.row_count.toLocaleString(locale)}</strong>
                      </span>
                    </>
                  ) : (
                    <span>
                      {t("记录数")} <strong className="text-lg">{count.record_count.toLocaleString(locale)}</strong>
                    </span>
                  )}
                </div>
              )}
              {!count.can_export && !count.over_limit && <p>{t("所选期间没有可导出的记录。")}</p>}
              {count.can_export && selected === "financial" && !count.record_count && (
                <p>{t("没有调用或收支，仍可导出库存等汇总。")}</p>
              )}
              <p className="text-xs text-ink-mute">
                {t("统计截止")} <When value={range.to} /> · {t("生成前若有新记录，行数可能变化。")}
              </p>
              <p className="text-xs text-ink-mute">
                {selected === "requests" && count.request_scope === "self" && <>{t("本经营空间")} · </>}
                {t("文件语言")} {localeNames[count.locale as Locale] || localeNames[locale]} · {t("生成后切换语言不影响此文件。")}
              </p>
            </div>
          )}
          {valid && (
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={!ready || blocked || preview.isFetching}
              onClick={refresh}
            >
              <RefreshCw aria-hidden className="size-4" />
              {t("重新统计")}
            </Button>
          )}
        </div>
        {!!command.error && (
          <div className="mt-4">
            <ErrorPanel error={command.error} retry={() => void command.run(payload)} />
            {command.unresolved && (
              <p className="mt-2 text-sm text-ink-mute">{t("提交结果待确认，请重试原操作，避免重复生成。")}</p>
            )}
          </div>
        )}
        {command.result && (
          <p role="status" className="mt-4 text-sm text-brand-emphasis">
            {t("导出已提交，生成后可在下方下载。")}
          </p>
        )}
      </Card>
      <div className="mb-4 flex items-center justify-between">
        <h2 className="text-lg font-semibold">{t("导出记录")}</h2>
        {pending && (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            disabled={data.isFetching}
            onClick={() => void data.refetch()}
          >
            <RefreshCw aria-hidden size={14} /> {t("刷新")}
          </Button>
        )}
      </div>
      {data.isPending ? (
        <Loading />
      ) : data.isError ? (
        <ErrorPanel error={data.error} retry={() => void data.refetch()} />
      ) : !rows.length ? (
        <Empty>{t("暂无导出记录，选择内容和日期即可生成。")}</Empty>
      ) : (
        <>
          <div className="space-y-4 md:hidden">
            {rows.map((row) => (
              <Card key={row.id}>
                <div className="mb-3 flex items-start justify-between gap-3">
                  <p className="font-medium">{t(exportKinds[String(row.values.kind)] || "数据导出")}</p>
                  {status(row)}
                </div>
                {details(row)}
                <p className="mb-2 text-sm">{period(row)}</p>
                <p className="mb-4 text-xs text-ink-mute">
                  <When value={String(row.values.created_at)} />
                  {row.status === "ready" && (
                    <>
                      {" "}
                      · {t("CSV 数据行")} {String(row.values.row_count)}
                    </>
                  )}
                </p>
                {action(row)}
              </Card>
            ))}
          </div>
          <div className="hidden md:block">
            <Table
              compact
              rows={rows}
              getID={(row) => row.id}
              columns={[
                {
                  label: t("导出内容"),
                  cell: (row) => (
                    <div>
                      <p className="font-medium">{t(exportKinds[String(row.values.kind)] || "数据导出")}</p>
                      {details(row)}
                      <p className="mt-1 text-xs text-ink-mute">
                        <When value={String(row.values.created_at)} />
                      </p>
                    </div>
                  ),
                },
                { label: t("日期范围"), cell: period },
                {
                  label: t("CSV 数据行"),
                  cell: (row) => (row.status === "ready" ? String(row.values.row_count) : "—"),
                },
                { label: t("状态"), cell: status },
                { label: t("下载"), cell: action },
              ]}
            />
          </div>
        </>
      )}
      {has("reports.view") && (
        <div className="mt-6">
          <Link href={`/manage/${encodeURIComponent(operatorID)}/reports`} className="text-sm text-brand-emphasis">
            {t("查看经营报表")}
          </Link>
        </div>
      )}
    </>
  );
}
