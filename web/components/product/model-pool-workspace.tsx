"use client";

import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowLeft, ChevronRight, Plus, Settings2 } from "lucide-react";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { request } from "@/lib/api-client";
import { ResourcePageSchema, type Entity, type Operation, type ResourcePage } from "@/lib/contracts";
import { compareDecimal } from "@/lib/decimal";
import { ModelPoolSchema, PricingPoolSchema, type ModelPool, type PricingPool } from "@/lib/model-pool-contracts";
import { canReadResource, resourceLabel } from "@/lib/navigation";
import { canRunOperatorAction } from "@/lib/operator-transition";
import { useProduct } from "./context";
import { poolModelName, PoolPricingRows, PoolTechnologyRows } from "./model-pool-model-rows";
import { ModelPoolFlagForm, ModelPoolPricingForm, PoolModelPricingDetail } from "./model-pool-pricing";
import { OperationForm } from "./operation-form";
import { OperatorPanel } from "./operator-resources";
import { PublicModelBatchForm } from "./public-model-batch-form";
import { PublicModelCapabilityForm, PublicModelLifecycleForm } from "./public-model-lifecycle";
import { operatorModelPools, resourceViewerKey } from "./resource-page-query";
import { Empty, ErrorPanel, Loading, When, useCommand } from "./shared";
import { z } from "zod";

type WorkspaceResource = "catalog" | "routes" | "pricing";
const PricingPage = ResourcePageSchema.extend({ pricing_pools: z.array(PricingPoolSchema).nullish(), next_pool_cursor: z.string().nullish() });

function workspacePath(operatorID: string, resource: WorkspaceResource, query: Record<string, string>) {
  const search = new URLSearchParams(Object.entries(query).filter(([, value]) => value));
  return `/api/v1/operators/${encodeURIComponent(operatorID)}/${resource}${search.size ? `?${search}` : ""}`;
}

function usePoolPage(initialQuery = "") {
  const [filter, setFilter] = useState({ query: initialQuery, cursor: "", history: [] as string[] });
  function next(cursor: string) {
    setFilter(current => ({ ...current, cursor, history: [...current.history, current.cursor] }));
  }
  function previous() {
    setFilter(current => ({ ...current, cursor: current.history.at(-1) || "", history: current.history.slice(0, -1) }));
  }
  function search(query: string) { setFilter({ query, cursor: "", history: [] }); }
  return { ...filter, next, previous, search };
}

function PoolSearch({ initialQuery, label, onSearch, disabled = false }: { initialQuery: string; label: string; onSearch: (text: string) => void; disabled?: boolean }) {
  const { t } = useI18n();
  const [draft, setDraft] = useState(initialQuery);
  return <form role="search" className="flex min-w-0 flex-1 gap-2" onSubmit={event => { event.preventDefault(); onSearch(draft.trim()); }}>
    <Input className="min-w-0 flex-1" type="search" maxLength={200} disabled={disabled} aria-label={label} placeholder={label} value={draft} onChange={event => setDraft(event.target.value)} />
    <Button type="submit" variant="outline" disabled={disabled}>{t("搜索")}</Button>
  </form>;
}

function PoolPages({ page, next, count, disabled = false }: { page: ReturnType<typeof usePoolPage>; next?: string | null; count: number; disabled?: boolean }) {
  const { t } = useI18n();
  if (!page.history.length && !next) return null;
  return <div className="flex flex-wrap items-center justify-between gap-3">
    <p className="text-xs text-ink-mute">{t("当前页 {count} 条", { count })}</p>
    <div className="flex gap-2">
      {page.history.length > 0 && <Button type="button" variant="outline" size="sm" disabled={disabled} onClick={page.previous}>{t("上一页")}</Button>}
      {next && <Button type="button" variant="outline" size="sm" disabled={disabled} onClick={() => page.next(next)}>{t("下一页")}</Button>}
    </div>
  </div>;
}

const poolColumns = "grid min-w-0 grid-cols-[minmax(0,1fr)_4rem_1rem] items-center gap-x-3 px-3 sm:gap-x-5 sm:px-5";
const technologyPoolColumns = "sm:grid-cols-[minmax(0,1fr)_6rem_1rem]";
const pricingPoolColumns = "sm:grid-cols-[minmax(0,1fr)_5rem_minmax(5rem,0.65fr)_minmax(5rem,0.55fr)_1rem]";

function PoolMultipliers({ pool }: { pool: PricingPool }) {
  const { t } = useI18n();
  const targets = pool.targets ?? [];
  const retail = targets.find(target => !target.buyer_id);
  const wholesale = targets.flatMap(target => target.buyer_id ? [target.multiplier] : []).sort(compareDecimal);
  const lowest = wholesale[0];
  const highest = wholesale.at(-1);
  return <div className="min-w-0 text-xs leading-5 tabular-nums text-ink-secondary [overflow-wrap:anywhere]">
    <span className="block">{t("零售 ×{multiplier}", { multiplier: retail?.multiplier ?? "1" })}</span>
    {lowest && highest && <span className="block">{t("供货 ×{multiplier}", { multiplier: compareDecimal(lowest, highest) === 0 ? lowest : `${lowest}–${highest}` })}</span>}
  </div>;
}

function ModelPoolRow({ pool, resource, open }: { pool: ModelPool | PricingPool; resource: WorkspaceResource; open: (button: HTMLButtonElement) => void }) {
  const { t, locale } = useI18n();
  const labelID = useId();
  const nameID = useId();
  const countID = useId();
  const pricing = resource === "pricing";
  const listed = ("listed" in pool && pool.listed) || pool.listing_enabled;
  const pending = pool.listing_pending_enabled;
  const count = new Intl.NumberFormat(locale).format(pool.model_count);
  return <section className="th-card group relative">
    <div className={`${poolColumns} ${pricing ? pricingPoolColumns : technologyPoolColumns} min-h-16 gap-y-1 py-3 group-hover:bg-brand-soft/35 group-focus-within:bg-brand-soft/35 sm:min-h-[4.25rem]`}>
      <div className="min-w-0">
        <h2 id={nameID} className="text-sm font-semibold leading-5 text-ink [overflow-wrap:anywhere]">{pool.name}</h2>
        {pool.description && <p className="mt-0.5 line-clamp-2 whitespace-pre-line text-xs leading-5 text-ink-secondary [overflow-wrap:anywhere] sm:line-clamp-1">{pool.description}</p>}
      </div>
      <span className="text-right text-sm tabular-nums text-ink-secondary sm:text-left"><span aria-hidden>{count}</span><span id={countID} className="sr-only">{t("{count} 个公开模型", { count })}</span></span>
      {pricing && <div className="col-start-1 row-start-2 sm:col-start-3 sm:row-start-1"><PoolMultipliers pool={pool} /></div>}
      {pricing && <div className="col-start-2 col-end-4 row-start-2 min-w-0 text-right sm:col-start-4 sm:col-end-auto sm:row-start-1 sm:text-left">
        <span className="inline-flex items-center gap-1.5 text-xs leading-5 text-ink-secondary">
          <span aria-hidden className={`size-1.5 shrink-0 rounded-full ${pending !== undefined ? "bg-hold" : listed ? "bg-success" : "bg-ink-mute/50"}`} />
          {t(pending === true ? "上架待生效" : pending === false ? "下架待生效" : listed ? "已上架" : "尚未上架")}
        </span>
        {pool.listing_effective_at && <span className="block text-xs text-ink-mute">
          <span className="sr-only">{t("预计生效时间")} </span><When value={pool.listing_effective_at} />
        </span>}
      </div>}
      <ChevronRight aria-hidden className={`col-start-3 row-start-1 size-4 text-ink-mute group-hover:text-brand-emphasis ${pricing ? "sm:col-start-5" : ""}`} />
    </div>
    <button type="button" aria-labelledby={`${nameID} ${labelID}`} aria-describedby={countID}
      className="absolute inset-0 z-[1] size-full cursor-pointer rounded-sm outline-none focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-brand"
      onClick={event => open(event.currentTarget)}>
      <span id={labelID} className="sr-only">{t(resource === "routes" ? "查看池内路由" : "查看池内模型")}</span>
    </button>
  </section>;
}

export function ModelPoolWorkspace({ operatorID, resource, pricingRecord }: { operatorID: string; resource: WorkspaceResource; pricingRecord?: string }) {
  const { t } = useI18n();
  const { session } = useProduct();
  const workspace = session?.kind === "staff" ? session.workspaces.find(item => item.operator.id === operatorID) : undefined;
  const viewer = resourceViewerKey(session, workspace);
  const page = usePoolPage();
  const trigger = useRef<HTMLButtonElement>(null);
  const [openPool, setOpenPool] = useState<{ pool: ModelPool; query: string }>();
  const [linkedModel, setLinkedModel] = useState(pricingRecord);
  const [creating, setCreating] = useState(false);
  const [blocked, setBlocked] = useState(false);
  const pricing = resource === "pricing";
  const pools = useQuery({ ...operatorModelPools(operatorID, viewer, page.query, page.cursor), enabled: !pricing });
  const path = workspacePath(operatorID, "pricing", { summary_only: "true", q: page.query, pool_cursor: page.cursor });
  const pricePools = useQuery({
    queryKey: ["resource", path, viewer], enabled: pricing,
    queryFn: ({ signal }) => request(path, PricingPage, { signal }),
    refetchInterval: query => query.state.data?.pricing_pools?.some(pool => pool.listing_effective_at || pool.targets?.some(target => target.next_effective_at || target.authorization_effective_at)) ? 3000 : false,
  });
  const data = pricing ? pricePools : pools;
  const items = pricing ? pricePools.data?.pricing_pools ?? [] : pools.data?.items ?? [];
  const next = pricing ? pricePools.data?.next_pool_cursor : pools.data?.next_cursor;
  const mayEditPools = resource === "catalog" && (workspace?.permissions.includes("*") || workspace?.permissions.includes("catalog.manage"));
  const refreshedPool = openPool && items.find(pool => pool.id === openPool.pool.id);
  const currentPool = openPool && refreshedPool && refreshedPool.version >= openPool.pool.version ? refreshedPool : openPool?.pool;
  function closeDrawer() {
    setOpenPool(undefined);
    setCreating(false);
    requestAnimationFrame(() => trigger.current?.focus({ preventScroll: true }));
  }
  function closePricingRecord() {
    if (blocked) return;
    setLinkedModel(undefined);
    const url = new URL(window.location.href);
    url.searchParams.delete("record");
    window.history.replaceState(window.history.state, "", url);
  }

  return <div className="space-y-4">
    <div className="flex flex-wrap items-center justify-between gap-3">
      <h1 className="text-2xl font-semibold tracking-tight sm:text-[28px]">{t(resourceLabel(resource))}</h1>
      {mayEditPools && <Button onClick={event => { trigger.current = event.currentTarget; setCreating(true); }}><Plus aria-hidden />{t("创建模型池")}</Button>}
    </div>
    <div className="max-w-xl"><PoolSearch initialQuery={page.query} label={t("搜索模型池或公开模型")} onSearch={page.search} /></div>
    {data.isPending ? <Loading /> : data.isError ? <ErrorPanel error={data.error} retry={() => void data.refetch()} /> : <>
      {items.length ? <div className="overflow-hidden rounded-xl border border-hairline bg-canvas-raised">
        <div aria-hidden className={`${poolColumns} ${pricing ? pricingPoolColumns : technologyPoolColumns} border-b border-hairline bg-canvas/60 py-2 text-xs font-medium text-ink-mute`}>
          <span>{t("模型池")}</span><span className="text-right sm:text-left">{t("模型数")}</span>
          {pricing && <><span className="hidden sm:inline">{t("价格倍率")}</span><span className="hidden sm:inline">{t("状态")}</span></>}
        </div>
        <div className="divide-y divide-hairline">
          {items.map(pool => <ModelPoolRow key={pool.id} pool={pool} resource={resource} open={button => {
            trigger.current = button;
            const query = pool.name.toLowerCase().includes(page.query.toLowerCase()) ? "" : page.query;
            setOpenPool({ pool, query });
          }} />)}
        </div>
      </div> : <Empty title={t(page.query ? "没有匹配的模型池" : "暂无模型池")} />}
      <PoolPages page={page} next={next} count={items.length} />
    </>}
    {currentPool && openPool && <PoolModelsDrawer key={`${resource}:${currentPool.id}`} operatorID={operatorID} resource={resource} pool={currentPool}
      query={openPool.query} allowManage={!!mayEditPools}
      onPoolSaved={pool => setOpenPool({ pool, query: pool.id === currentPool.id ? openPool.query : "" })} close={closeDrawer} />}
    {creating && <OperatorPanel open compactHeader title={t("创建模型池")} description="" blocked={blocked} close={closeDrawer}>
      <PoolMetadataForm mode="create" operatorID={operatorID} onBlockedChange={setBlocked} onSaved={closeDrawer} />
    </OperatorPanel>}
    {linkedModel && <OperatorPanel open compactHeader title={t("计费与价格")} description="" blocked={blocked} close={closePricingRecord}>
      <PoolModelPricingDetail operatorID={operatorID} modelID={linkedModel} viewer={viewer} showModelName
        mayEdit={canRunOperatorAction(workspace, path) && !!workspace?.permissions.some(permission => ["*", "sales.manage"].includes(permission))}
        allowDownstream={workspace?.operator.kind !== "channel"} allowFollow={workspace?.operator.kind !== "platform"} onBlockedChange={setBlocked} />
    </OperatorPanel>}
  </div>;
}

const poolNameMaxLength = 200;

function PoolMetadataForm({ operatorID, onBlockedChange, onSaved, ...source }: {
  operatorID: string;
  onBlockedChange: (blocked: boolean) => void;
  onSaved: (pool: ModelPool) => void;
} & ({ mode: "create" } | { mode: "edit" | "copy"; pool: ModelPool })) {
  const { t } = useI18n();
  const pool = source.mode === "create" ? undefined : source.pool;
  const copying = source.mode === "copy";
  const [name, setName] = useState(() => {
    if (!copying) return pool?.name || "";
    const copyLabelLength = t("{name} 副本", { name: "" }).length;
    const sourceName = source.pool.name.slice(0, poolNameMaxLength - copyLabelLength).replace(/[\uD800-\uDBFF]$/, "").trimEnd();
    return t("{name} 副本", { name: sourceName });
  });
  const [description, setDescription] = useState(pool?.description || "");
  const path = `/api/v1/operators/${encodeURIComponent(operatorID)}/model-pools${copying ? `/${encodeURIComponent(source.pool.id)}/copy` : ""}`;
  const command = useCommand(path, ModelPoolSchema);
  const locked = command.busy || command.unresolved;
  useEffect(() => { onBlockedChange(locked); return () => onBlockedChange(false); }, [locked, onBlockedChange]);
  async function save(event: FormEvent) {
    event.preventDefault();
    if (!name.trim() || command.busy) return;
    const result = await command.run(command.unresolved ? undefined : {
      name: name.trim(), description,
      ...(source.mode === "edit" && { id: source.pool.id, expected_version: source.pool.version }),
    });
    if (result) onSaved(result);
  }
  return <form className="max-w-xl space-y-4" onSubmit={event => void save(event)}>
    {copying && <p className="text-sm leading-6 text-ink-secondary">{t("复制未归档模型的技术配置和线路。新池初始未上架，定价和授权单独管理。")}</p>}
    <fieldset className="space-y-4" disabled={locked}>
      <label className="block text-sm font-medium">{t("模型池名称")}<Input autoFocus data-pool-view-autofocus required maxLength={poolNameMaxLength} value={name} onChange={event => setName(event.target.value)} className="mt-2" /></label>
      <label className="block text-sm font-medium">{t("模型池简介（可选）")}
        <textarea value={description} maxLength={1000} onChange={event => setDescription(event.target.value)} className="mt-2 min-h-28 w-full rounded-control border border-hairline bg-canvas-raised p-3 text-sm" />
      </label>
    </fieldset>
    {!!command.error && <ErrorPanel error={command.error} />}
    <Button type="submit" disabled={command.busy || !name.trim()}>{t(command.unresolved ? "重试本次操作" : "保存")}</Button>
  </form>;
}

function PoolRateSummary({ pool }: { pool: PricingPool }) {
  const { t } = useI18n();
  const targets = pool.targets ?? [];
  if (!targets.length) return <p className="text-sm text-ink-secondary">{t("尚未设置池倍率")}</p>;
  return <ul className="divide-y divide-hairline rounded-xl border border-hairline">
    {targets.map(target => <li key={target.buyer_id || "retail"} className="flex flex-wrap justify-between gap-x-3 gap-y-1 px-3 py-2 text-sm">
      <span className="min-w-0 break-words">{target.buyer_id ? target.name : t("客户零售价")}</span> <span className="tabular-nums text-ink-secondary">× {target.multiplier}</span>
      {target.next_multiplier && target.next_effective_at && <span className="w-full text-xs text-ink-mute">{t("待生效")} × {target.next_multiplier} · <When value={target.next_effective_at} /></span>}
    </li>)}
  </ul>;
}

type DrawerView =
  | { kind: "add-models" | "edit-pool" | "copy-pool" | "multipliers" | "listing" | "authorization" }
  | { kind: "price" | "edit-model" | "archive-model" | "restore-model"; row: Entity }
  | { kind: "route"; operation: Operation; row?: Entity }
  | { kind: "catalog-route"; row: Entity };

const viewLabels: Record<DrawerView["kind"], string> = {
  "add-models": "批量添加公开模型",
  "edit-pool": "编辑模型池", "copy-pool": "复制模型池", multipliers: "设置池倍率", listing: "整池上架 / 下架", authorization: "整池授权 / 撤销",
  price: "计费与价格", "edit-model": "编辑模型", "archive-model": "归档模型", "restore-model": "恢复模型", route: "配置路由", "catalog-route": "配置路由",
};

function PoolModelsDrawer({ operatorID, resource, pool, query, allowManage, onPoolSaved, close }: {
  operatorID: string;
  resource: WorkspaceResource;
  pool: ModelPool | PricingPool;
  query: string;
  allowManage: boolean;
  onPoolSaved: (pool: ModelPool) => void;
  close: () => void;
}) {
  const { t, locale } = useI18n();
  const { session } = useProduct();
  const cache = useQueryClient();
  const workspace = session?.kind === "staff" ? session.workspaces.find(item => item.operator.id === operatorID) : undefined;
  const viewer = resourceViewerKey(session, workspace);
  const page = usePoolPage(query);
  const [view, setView] = useState<DrawerView>();
  const [archived, setArchived] = useState(false);
  const [lifecycleFeedback, setLifecycleFeedback] = useState<string>();
  const [blocked, setBlocked] = useState(false);
  const [availabilityLocks, setAvailabilityLocks] = useState<Set<string>>(() => new Set());
  const [selectedBuyerID, setSelectedBuyerID] = useState("");
  const [showDescription, setShowDescription] = useState(false);
  const descriptionID = useId();
  const returnButton = useRef<HTMLButtonElement>(null);
  const position = useRef<{ trigger: HTMLElement; row: HTMLElement | null; panel: HTMLElement | null; scrollTop: number }>(undefined);
  const pricing = resource === "pricing";
  const pricingPool: PricingPool = pool;
  const allowDownstream = workspace?.operator.kind !== "channel";
  const buyerTargets = allowDownstream ? (pricingPool.targets ?? []).filter(target => target.buyer_id) : [];
  const buyerID = buyerTargets.some(target => target.buyer_id === selectedBuyerID) ? selectedBuyerID : "";
  const path = archived
    ? `/api/v1/operators/${encodeURIComponent(operatorID)}/model-pools/${encodeURIComponent(pool.id)}/models?${new URLSearchParams({ archived: "true", q: page.query, cursor: page.cursor })}`
    : workspacePath(operatorID, resource, {
    pool_id: pool.id, q: page.query, cursor: page.cursor,
    ...(pricing && { price_summary: "true", buyer_id: buyerID }),
  });
  const queryKey = ["resource", path, viewer] as const;
  const data = useQuery({
    queryKey,
    queryFn: ({ signal }) => request(path, ResourcePageSchema, { signal }),
  });
  // The pool summary tracks scheduled changes to the selected price scope.
  const currentTarget = pricingPool.targets?.find(target => (target.buyer_id || "") === buyerID);
  const effectivePrice = pricing ? [pricingPool.listed, currentTarget?.multiplier, currentTarget?.authorization_enabled].join("|") : "";
  const previousPrice = useRef({ path, effectivePrice });
  const refetchModels = data.refetch;
  useEffect(() => {
    if (previousPrice.current.path === path && previousPrice.current.effectivePrice !== effectivePrice) void refetchModels();
    previousPrice.current = { path, effectivePrice };
  }, [effectivePrice, path, refetchModels]);

  const permissions = workspace?.permissions ?? [];
  const canUpdatePricing = pricing && canRunOperatorAction(workspace, path) && permissions.some(permission => ["*", "sales.manage"].includes(permission));
  const canEditTechnology = permissions.some(permission => ["*", "catalog.manage"].includes(permission));
  const canOperate = (operation: Operation) => canRunOperatorAction(workspace, operation.path) &&
    (!operation.permission || permissions.includes("*") || permissions.includes(operation.permission));
  const editOperation = !pricing && canEditTechnology ? data.data?.operations.find(operation => operation.name === "save" && canOperate(operation)) : undefined;
  const canChangeLifecycle = resource === "catalog" && canEditTechnology && canRunOperatorAction(workspace, path);
  const routePath = workspacePath(operatorID, "routes", { pool_id: pool.id });
  const configureCatalogRoute = resource === "catalog" && canEditTechnology && canReadResource(workspace, "routes") && canRunOperatorAction(workspace, routePath);
  const mayChooseBuyer = pricing && buyerTargets.length > 0;
  const locked = blocked || availabilityLocks.size > 0;
  const availabilityBlock = useCallback((id: string, next: boolean) => setAvailabilityLocks(current => {
    if (current.has(id) === next) return current;
    const flags = new Set(current);
    if (next) flags.add(id); else flags.delete(id);
    return flags;
  }), []);

  function drill(next: DrawerView, button: HTMLButtonElement) {
    if (locked) return;
    const menu = button.closest("details");
    const panel = button.closest<HTMLElement>('[role="dialog"]');
    position.current = {
      trigger: menu?.querySelector("summary") ?? button,
      row: button.closest<HTMLElement>('[role="row"], li'),
      panel,
      scrollTop: panel?.scrollTop ?? 0,
    };
    if (menu) menu.open = false;
    setView(next);
  }
  function back() {
    if (!locked) setView(undefined);
  }
  function switchArchive(next: boolean, search = page.query) {
    if (locked || next === archived) return;
    setArchived(next);
    page.search(search);
    setLifecycleFeedback(undefined);
  }
  function savedLifecycle(row: Entity, wasArchived: boolean) {
    cache.setQueryData<ResourcePage>(queryKey, previous => previous && { ...previous, items: previous.items.filter(item => item.id !== row.id) });
    setLifecycleFeedback(wasArchived ? "模型已恢复，仍未开放" : "模型已归档");
    setBlocked(false);
    setView(undefined);
  }
  useLayoutEffect(() => {
    if (view) {
      const panel = returnButton.current?.closest('[role="dialog"]');
      if (panel) panel.scrollTop = 0;
      const autoFocused = panel?.querySelector<HTMLElement>("[data-pool-view-autofocus]");
      (autoFocused ?? returnButton.current)?.focus({ preventScroll: true });
    } else if (position.current) {
      const { trigger, row, panel, scrollTop } = position.current;
      if (panel) panel.scrollTop = scrollTop;
      const fallback = row?.isConnected ? row.querySelector<HTMLElement>("button:not(:disabled)") : undefined;
      const focus = trigger.isConnected ? trigger : fallback ?? panel?.querySelector<HTMLElement>('input[type="search"]');
      focus?.focus({ preventScroll: true });
      position.current = undefined;
    }
  }, [view]);

  const viewLabel = view && t(view.kind === "route" && view.row ? "编辑路由"
    : view.kind === "multipliers" && !canUpdatePricing ? "查看池倍率" : viewLabels[view.kind]);
  const title = view?.kind === "price" ? poolModelName(view.row, "pricing", locale) : viewLabel ?? pool.name;
  const subject = view && "row" in view && view.row && view.kind !== "price" ? poolModelName(view.row, resource, locale) : undefined;
  const dialogDescription = view ? [pool.name, subject].filter(Boolean).join(" · ") : t("{count} 个公开模型", { count: pool.model_count });

  let content: ReactNode;
  if (view?.kind === "add-models") content = <PublicModelBatchForm operatorID={operatorID} poolID={pool.id} onBlockedChange={setBlocked}
    onArchivedModel={name => { switchArchive(true, name); back(); }} />;
  if (view?.kind === "edit-pool" || view?.kind === "copy-pool") content = <PoolMetadataForm mode={view.kind === "copy-pool" ? "copy" : "edit"}
    operatorID={operatorID} pool={pool} onBlockedChange={setBlocked}
    onSaved={saved => { onPoolSaved(saved); setBlocked(false); setView(undefined); }} />;
  if (view?.kind === "multipliers") content = canUpdatePricing
    ? <ModelPoolPricingForm operatorID={operatorID} pool={pricingPool} allowDownstream={allowDownstream} officialBasis={workspace?.operator.kind === "platform"} onBlockedChange={setBlocked} />
    : <PoolRateSummary pool={pricingPool} />;
  if (view?.kind === "listing" || view?.kind === "authorization") content = <ModelPoolFlagForm operatorID={operatorID} pool={pool} mode={view.kind} onBlockedChange={setBlocked} />;
  if (view?.kind === "price") content = <PoolModelPricingDetail key={view.row.id} operatorID={operatorID} modelID={view.row.id} viewer={viewer}
    mayEdit={canUpdatePricing} allowDownstream={allowDownstream} allowFollow={workspace?.operator.kind !== "platform"} buyerID={buyerID}
    onBlockedChange={setBlocked} />;
  if (view?.kind === "edit-model") content = <PublicModelCapabilityForm operatorID={operatorID} model={view.row} onBlockedChange={setBlocked} />;
  if (view?.kind === "archive-model" || view?.kind === "restore-model") {
    const row = view.row;
    const restoring = view.kind === "restore-model";
    content = <PublicModelLifecycleForm key={view.kind} action={restoring ? "restore" : "archive"} operatorID={operatorID} model={row}
      onBlockedChange={setBlocked} onSaved={() => savedLifecycle(row, restoring)} />;
  }
  if (view?.kind === "route") content = <OperationForm operation={{ ...view.operation, label: viewLabel! }}
    row={view.row} operatorID={operatorID} routingPoolID={pool.id} embedded onBlockedChange={setBlocked} onAbandon={back} />;
  if (view?.kind === "catalog-route") content = <CatalogPoolRoute operatorID={operatorID} poolID={pool.id} row={view.row} viewer={viewer}
    onBlockedChange={setBlocked} onClose={back} permissions={permissions} />;

  const descriptionControl = pool.description && <Button type="button" size="sm" variant="ghost" className="px-2"
    aria-expanded={showDescription} aria-controls={descriptionID} onClick={() => setShowDescription(current => !current)}>
    {t("模型池简介")}
  </Button>;
  const settings = (allowManage || pricing) && <details className="relative">
    <summary role="button" className="flex min-h-11 cursor-pointer list-none items-center gap-2 rounded-control px-2 text-sm text-ink-secondary hover:text-ink focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand [&::-webkit-details-marker]:hidden">
      <Settings2 className="size-4 shrink-0" aria-hidden />{t("池设置")}
    </summary>
    <div className="absolute right-0 z-20 mt-1 grid min-w-48 gap-1 rounded-control border border-hairline bg-canvas-raised p-1.5 shadow-panel">
      {allowManage && <Button type="button" variant="ghost" size="sm" disabled={locked} className="justify-start text-left" onClick={event => drill({ kind: "edit-pool" }, event.currentTarget)}>{t("编辑模型池")}</Button>}
      {allowManage && <Button type="button" variant="ghost" size="sm" disabled={locked} className="justify-start text-left" onClick={event => drill({ kind: "copy-pool" }, event.currentTarget)}>{t("复制模型池")}</Button>}
      {pricing && <Button type="button" variant="ghost" size="sm" disabled={locked} className="justify-start text-left" onClick={event => drill({ kind: "multipliers" }, event.currentTarget)}>{t(canUpdatePricing ? "设置池倍率" : "查看池倍率")}</Button>}
      {canUpdatePricing && <>
        <Button type="button" variant="ghost" size="sm" className="justify-start text-left" onClick={event => drill({ kind: "listing" }, event.currentTarget)}>{t("整池上架 / 下架")}</Button>
        {allowDownstream && <Button type="button" variant="ghost" size="sm" className="justify-start text-left" onClick={event => drill({ kind: "authorization" }, event.currentTarget)}>{t("整池授权 / 撤销")}</Button>}
      </>}
    </div>
  </details>;

  const escapeBack = view && ["add-models", "copy-pool", "edit-model", "archive-model", "restore-model"].includes(view.kind);
  return <OperatorPanel open compactHeader title={title} description={dialogDescription} blocked={locked} close={close} onEscape={escapeBack ? back : undefined}>
    <div hidden={!!view} className="space-y-4">
      {!pricing && (allowManage || editOperation && resource === "routes" || pool.description) && <div className="flex flex-wrap items-center gap-2">
        {allowManage && !archived && <Button type="button" disabled={locked} onClick={event => drill({ kind: "add-models" }, event.currentTarget)}>
          {t("批量添加公开模型")}
        </Button>}
        {resource === "routes" && editOperation && <Button type="button" variant="secondary" disabled={locked} onClick={event => drill({ kind: "route", operation: editOperation }, event.currentTarget)}>
          {t("配置路由")}
        </Button>}
        <div className="ml-auto flex flex-wrap items-center justify-end gap-1">{descriptionControl}{settings}</div>
      </div>}
      <div className="flex flex-wrap items-center gap-2">
        {resource === "catalog" && <div role="group" aria-label={t("公开模型")} className="flex flex-wrap gap-1">
          <Button type="button" size="sm" variant={archived ? "ghost" : "secondary"} aria-pressed={!archived} disabled={locked} onClick={() => switchArchive(false)}>{t("池内模型")}</Button>
          <Button type="button" size="sm" variant={archived ? "secondary" : "ghost"} aria-pressed={archived} disabled={locked} onClick={() => switchArchive(true)}>{t("已归档")}</Button>
        </div>}
        <div className="w-full min-w-0 sm:min-w-48 sm:flex-1">
          <PoolSearch key={archived ? "archived" : "current"} initialQuery={page.query} label={t("搜索池内模型")} onSearch={page.search} disabled={locked} />
        </div>
        {mayChooseBuyer && <select aria-label={t("售价对象")} value={buyerID}
          className="min-h-11 min-w-0 flex-1 rounded-control border border-hairline bg-canvas-raised px-3 text-sm text-ink sm:max-w-48 sm:flex-none"
          onChange={event => { setSelectedBuyerID(event.target.value); page.search(page.query); }}>
          <option value="">{t("客户零售价")}</option>
          {buyerTargets.map(target => <option key={target.buyer_id} value={target.buyer_id ?? ""}>{target.name}</option>)}
        </select>}
        {pricing && <div className="ml-auto flex flex-wrap items-center justify-end gap-1">{descriptionControl}{settings}</div>}
      </div>
      {pool.description && <p id={descriptionID} hidden={!showDescription}
        className="max-h-52 overflow-y-auto whitespace-pre-wrap border-l-2 border-hairline pl-3 text-sm text-ink-secondary [overflow-wrap:anywhere]">{pool.description}</p>}
      {lifecycleFeedback && <p role="status" className="text-sm text-success">{t(lifecycleFeedback)}</p>}
      {data.isPending ? <Loading /> : data.isError ? <ErrorPanel error={data.error} retry={() => void data.refetch()} /> : <>
        {!data.data.items.length ? <Empty>{t(archived && !page.query ? "此池暂无已归档模型" : "当前筛选下没有记录。")}</Empty> : pricing
          ? <PoolPricingRows items={data.data.items} open={(row, button) => drill({ kind: "price", row }, button)} />
          : <PoolTechnologyRows items={data.data.items} operatorID={operatorID} resource={resource}
          blocked={locked} onAvailabilityBlockedChange={availabilityBlock}
          edit={editOperation && ((row, button) => drill(resource === "routes" ? { kind: "route", operation: editOperation, row } : { kind: "edit-model", row }, button))}
          changeLifecycle={canChangeLifecycle ? (row, action, button) => drill({ kind: action === "archive" ? "archive-model" : "restore-model", row }, button) : undefined}
          configureRoute={configureCatalogRoute ? (row, button) => drill({ kind: "catalog-route", row }, button) : undefined} />}
        <PoolPages page={page} next={data.data.next_cursor} count={data.data.items.length} disabled={locked} />
      </>}
    </div>
    {view && <div className="space-y-4">
      <Button ref={returnButton} type="button" variant="ghost" size="sm" className="-ml-2 px-2" disabled={locked} onClick={back}>
        <ArrowLeft aria-hidden />{t("返回池内模型")}
      </Button>
      {content}
    </div>}
  </OperatorPanel>;
}

function CatalogPoolRoute({ operatorID, poolID, row, viewer, onBlockedChange, onClose, permissions }: {
  operatorID: string;
  poolID: string;
  row: Entity;
  viewer: ReturnType<typeof resourceViewerKey>;
  onBlockedChange: (blocked: boolean) => void;
  onClose: () => void;
  permissions: string[];
}) {
  const { t } = useI18n();
  const path = workspacePath(operatorID, "routes", { pool_id: poolID, q: typeof row.values.call_name === "string" ? row.values.call_name : "" });
  const routes = useQuery({ queryKey: ["resource", path, viewer], queryFn: ({ signal }) => request(path, ResourcePageSchema, { signal }) });
  if (routes.isPending) return <Loading />;
  if (routes.isError) return <ErrorPanel error={routes.error} retry={() => void routes.refetch()} />;
  const operation = routes.data.operations.find(operation => operation.name === "save" && (!operation.permission || permissions.includes("*") || permissions.includes(operation.permission)));
  if (!operation) return <Empty title={t("没有查看权限")} />;
  return <OperationForm operation={operation} row={row} operatorID={operatorID} routingPoolID={poolID}
    embedded onBlockedChange={onBlockedChange} onAbandon={onClose} />;
}
