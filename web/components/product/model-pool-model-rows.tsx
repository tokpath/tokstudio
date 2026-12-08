"use client";

import { useEffect, type ReactNode } from "react";
import { ArrowRight, ChevronRight } from "lucide-react";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { CommandResultSchema, type Entity } from "@/lib/contracts";
import { PoolModelPriceSummary, PoolPriceInheritanceNote } from "./model-pool-pricing";
import { billingOperationNames } from "./model-pricing-config";
import { recordTitle } from "./operator-resources";
import { publicModelOperations } from "./public-model-lifecycle";
import { useCommand } from "./shared";

export function poolModelName(row: Entity, resource: string, locale: Parameters<typeof recordTitle>[2]) {
  return typeof row.values.call_name === "string" && row.values.call_name ? row.values.call_name : recordTitle(row, resource, locale);
}

function Availability({ row, operatorID, disabled, showState, onBlockedChange }: {
  row: Entity;
  operatorID: string;
  disabled: boolean;
  showState: boolean;
  onBlockedChange: (id: string, blocked: boolean) => void;
}) {
  const { t } = useI18n();
  const enabled = row.values.enabled === true;
  const command = useCommand(`/api/v1/operators/${encodeURIComponent(operatorID)}/catalog/${encodeURIComponent(row.id)}/availability`, CommandResultSchema);
  const locked = command.busy || command.unresolved;
  useEffect(() => {
    onBlockedChange(row.id, locked);
    return () => onBlockedChange(row.id, false);
  }, [locked, onBlockedChange, row.id]);
  function change() {
    void command.run(command.unresolved ? undefined : { enabled: !enabled, expected_version: row.version ?? 0 });
  }
  return <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
    <button type="button" role="switch" aria-checked={enabled} aria-label={t("开放模型")} disabled={disabled || command.busy || command.unresolved}
      onClick={change} className={`relative h-6 w-10 shrink-0 rounded-full transition-colors before:absolute before:-inset-y-2 before:inset-x-0 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand disabled:opacity-50 ${enabled ? "bg-brand" : "bg-hairline"}`}>
      <span aria-hidden className={`absolute left-0.5 top-0.5 size-5 rounded-full bg-white shadow transition-transform ${enabled ? "translate-x-4" : ""}`} />
    </button>
    {showState && <span className="text-xs text-ink-secondary">{t(enabled ? "已开放" : "未开放")}</span>}
    {command.unresolved && <Button type="button" size="sm" variant="ghost" disabled={command.busy} onClick={change}>{t("重试本次操作")}</Button>}
    {command.error instanceof Error && <span role="alert" className="basis-full break-words text-xs text-danger">{t(command.error.message)}</span>}
  </div>;
}

function OpenState({ enabled }: { enabled: boolean }) {
  const { t } = useI18n();
  return <span className="text-xs text-ink-secondary">{t(enabled ? "已开放" : "未开放")}</span>;
}

const routeStrategyLabels: Record<string, string> = {
  priority: "按列表顺序优先",
  lowest_latency: "最低延迟",
  lowest_cost: "预估最低成本",
};

const columns = "grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1.5 px-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,0.8fr)_minmax(0,0.55fr)] sm:px-4";

export function PoolTechnologyRows({ items, operatorID, resource, blocked, onAvailabilityBlockedChange, edit, configureRoute, changeLifecycle }: {
  items: Entity[];
  operatorID: string;
  resource: "catalog" | "routes";
  blocked: boolean;
  onAvailabilityBlockedChange: (id: string, blocked: boolean) => void;
  edit?: (row: Entity, trigger: HTMLButtonElement) => void;
  configureRoute?: (row: Entity, trigger: HTMLButtonElement) => void;
  changeLifecycle?: (row: Entity, action: "archive" | "restore", trigger: HTMLButtonElement) => void;
}) {
  const { t, locale } = useI18n();
  const catalog = resource === "catalog";
  return <div role="table" aria-label={t("模型")} className="rounded-xl border border-hairline bg-canvas-raised">
    <div role="row" className={`${columns} rounded-t-xl border-b border-hairline bg-canvas/65 py-2 text-xs font-medium text-ink-mute`}>
      <span role="columnheader">{t("模型")}</span>
      <span role="columnheader" className="sr-only sm:not-sr-only">{t(catalog ? "开放模型" : "线路状态")}</span>
      <span role="columnheader" className="text-right"><span className="sr-only">{t("操作")}</span></span>
    </div>
    {items.map(row => {
      const archived = catalog && row.status === "archived";
      const action = archived ? "restore" : "archive";
      const allowAction = catalog && changeLifecycle && (!row.allowed_actions || row.allowed_actions.includes(action));
      const capabilities = catalog ? publicModelOperations(row.values.capabilities) : [];
      const supplierModels = typeof row.values.supplier_models === "string" ? row.values.supplier_models : "";
      const health = typeof row.values.health_summary === "string" ? row.values.health_summary : "";
      const strategy = supplierModels && typeof row.values.strategy === "string" ? routeStrategyLabels[row.values.strategy] : undefined;
      const enabled = row.values.enabled === true;
      const routeMissing = catalog && row.values.route_configured !== true;
      const availability = catalog && !archived && (!routeMissing || enabled) && (edit
        ? <Availability row={row} operatorID={operatorID} disabled={blocked} showState={!routeMissing} onBlockedChange={onAvailabilityBlockedChange} />
        : !routeMissing && <OpenState enabled={enabled} />);
      const routeSetup = routeMissing && (configureRoute
        ? <Button type="button" variant="ghost" size="sm" className="-ml-2 h-auto px-2 text-left text-brand-emphasis hover:text-brand-emphasis"
          disabled={blocked} onClick={event => configureRoute(row, event.currentTarget)}>{t("配置路由")} <ArrowRight aria-hidden /></Button>
        : <span className="text-xs text-ink-secondary">{t("未配置可用线路")}</span>);
      const status: ReactNode = archived ? <span className="text-xs text-ink-secondary">{t("已归档")}</span> : catalog
        ? <div className="flex flex-wrap items-center gap-x-2">{routeSetup}{availability}</div>
        : <div className="flex flex-wrap gap-x-2 gap-y-0.5 text-xs sm:flex-col">
          {health && <span className="text-ink-secondary">{t(health)}</span>}
          {strategy && <span className="text-ink-mute">{t(strategy)}</span>}
        </div>;
      return <div key={row.id} role="row" className={`${columns} border-b border-hairline py-2 last:border-b-0 sm:min-h-14`}>
        <div role="cell" className="min-w-0">
          <p className="text-sm font-semibold [overflow-wrap:anywhere]">{poolModelName(row, resource, locale)}</p>
          {capabilities.length > 0 && <p className="mt-0.5 line-clamp-1 text-xs text-ink-mute">
            {capabilities.map(operation => t(billingOperationNames[operation] || operation)).join(" · ")}
          </p>}
          {supplierModels && <p className="mt-0.5 truncate text-xs text-ink-mute" title={supplierModels}>{supplierModels}</p>}
        </div>
        <div role="cell" className="col-start-1 min-w-0 sm:col-start-2 sm:row-start-1">{status}</div>
        <div role="cell" className="col-start-2 row-start-1 flex max-w-[10rem] flex-wrap justify-end gap-y-1 justify-self-end sm:col-start-3 sm:max-w-full">
          {edit && !archived && <Button type="button" variant="ghost" size="sm" className="px-2" disabled={blocked} onClick={event => edit(row, event.currentTarget)}>{t(catalog ? "编辑模型" : "编辑路由")}</Button>}
          {allowAction && <Button type="button" variant="ghost" size="sm" className="px-2" disabled={blocked} onClick={event => changeLifecycle(row, action, event.currentTarget)}>{t(archived ? "恢复模型" : "归档模型")}</Button>}
        </div>
      </div>;
    })}
  </div>;
}

export function PoolPricingRows({ items, open }: { items: Entity[]; open: (row: Entity, button: HTMLButtonElement) => void }) {
  const { t, locale } = useI18n();
  return <div className="space-y-2">
    <PoolPriceInheritanceNote rows={items} />
    <ul aria-label={t("模型")} className="divide-y divide-hairline overflow-hidden rounded-xl border border-hairline bg-canvas-raised">
      {items.map(row => {
        const name = poolModelName(row, "pricing", locale);
        const exception = row.status === "disabled" ? "已停用" : row.status === "not_listed" ? "尚未上架" : undefined;
        return <li key={row.id} className="group relative grid min-h-14 min-w-0 grid-cols-[minmax(0,1fr)_1rem] items-center gap-x-3 gap-y-1 px-3 py-2.5 hover:bg-brand-soft/35 focus-within:bg-brand-soft/35 sm:grid-cols-[minmax(0,1fr)_minmax(0,1.2fr)_1rem] sm:px-4">
          <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
            <p className="min-w-0 text-sm font-semibold [overflow-wrap:anywhere]">{name}</p>
            {exception && <span className="text-xs text-ink-mute">{t(exception)}</span>}
          </div>
          <div className="col-start-1 row-start-2 min-w-0 sm:col-start-2 sm:row-start-1"><PoolModelPriceSummary row={row} /></div>
          <ChevronRight aria-hidden className="col-start-2 row-start-1 size-4 text-ink-mute group-hover:text-brand-emphasis sm:col-start-3" />
          <button type="button" aria-label={`${name} · ${t("计费与价格")}`} className="absolute inset-0 size-full cursor-pointer rounded-sm outline-none focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-brand"
            onClick={event => open(row, event.currentTarget)} />
        </li>;
      })}
    </ul>
  </div>;
}
