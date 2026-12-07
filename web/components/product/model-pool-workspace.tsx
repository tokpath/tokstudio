"use client";

import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { request } from "@/lib/api-client";
import { ResourcePageSchema, type Entity } from "@/lib/contracts";
import { ModelPoolSchema, PricingPoolSchema, type ModelPool, type PricingPool } from "@/lib/model-pool-contracts";
import { canRunOperatorAction } from "@/lib/operator-transition";
import { useProduct } from "./context";
import { ModelPoolFlagForm, ModelPoolPricingForm, PoolModelPricingDetail } from "./model-pool-pricing";
import { OperatorPanel, ResourceCollection, recordTitle, resourceFilterStatusLabel } from "./operator-resources";
import { pricingRefetchInterval } from "./pricing-refresh";
import { PublicModelBatchForm } from "./public-model-batch-form";
import { operatorModelPools, resourceViewerKey } from "./resource-page-query";
import { Empty, ErrorPanel, Loading, Status, When, useCommand } from "./shared";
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

function PoolSearch({ initialQuery, label, onSearch }: { initialQuery: string; label: string; onSearch: (text: string) => void }) {
  const { t } = useI18n();
  const [draft, setDraft] = useState(initialQuery);
  return <form role="search" className="flex min-w-0 flex-1 gap-2" onSubmit={event => { event.preventDefault(); onSearch(draft.trim()); }}>
    <Input className="min-w-0 flex-1" type="search" maxLength={200} aria-label={label} placeholder={label} value={draft} onChange={event => setDraft(event.target.value)} />
    <Button type="submit" variant="outline">{t("搜索")}</Button>
  </form>;
}

function PoolPages({ page, next, count }: { page: ReturnType<typeof usePoolPage>; next?: string | null; count: number }) {
  const { t } = useI18n();
  return <div className="flex flex-wrap items-center justify-between gap-3">
    <p className="text-xs text-ink-mute">{t("当前页 {count} 条", { count })}</p>
    <div className="flex gap-2">
      {page.history.length > 0 && <Button type="button" variant="outline" size="sm" onClick={page.previous}>{t("上一页")}</Button>}
      {next && <Button type="button" variant="outline" size="sm" onClick={() => page.next(next)}>{t("下一页")}</Button>}
    </div>
  </div>;
}

export function ModelPoolWorkspace({ operatorID, resource }: { operatorID: string; resource: WorkspaceResource }) {
  const { t } = useI18n();
  const { session } = useProduct();
  const workspace = session?.kind === "staff" ? session.workspaces.find(item => item.operator.id === operatorID) : undefined;
  const viewer = resourceViewerKey(session, workspace);
  const page = usePoolPage();
  const [openPool, setOpenPool] = useState<ModelPool | PricingPool>();
  const [editor, setEditor] = useState<ModelPool | null>();
  const [blocked, setBlocked] = useState(false);
  const pricing = resource === "pricing";
  const pools = useQuery({ ...operatorModelPools(operatorID, viewer, page.query, page.cursor), enabled: !pricing });
  const path = workspacePath(operatorID, "pricing", { summary_only: "true", q: page.query, pool_cursor: page.cursor });
  const pricePools = useQuery({
    queryKey: ["resource", path, viewer], enabled: pricing,
    queryFn: ({ signal }) => request(path, PricingPage, { signal }),
    refetchInterval: query => query.state.data?.pricing_pools?.some(pool => pool.listing_effective_at || pool.targets?.some(target => target.next_effective_at)) ? 3000 : false,
  });
  const data = pricing ? pricePools : pools;
  const items = pricing ? pricePools.data?.pricing_pools ?? [] : pools.data?.items ?? [];
  const next = pricing ? pricePools.data?.next_pool_cursor : pools.data?.next_cursor;
  const mayEditPools = resource === "catalog" && (workspace?.permissions.includes("*") || workspace?.permissions.includes("catalog.manage"));
  const currentPool = openPool && (items.find(pool => pool.id === openPool.id) ?? openPool);

  return <div className="space-y-5">
    <div className="flex flex-wrap items-center justify-between gap-3">
      <PoolSearch initialQuery={page.query} label={t("搜索模型池或公开模型")} onSearch={page.search} />
      {mayEditPools && <Button onClick={() => setEditor(null)}>{t("创建模型池")}</Button>}
    </div>
    {data.isPending ? <Loading /> : data.isError ? <ErrorPanel error={data.error} retry={() => void data.refetch()} /> : <>
      {items.length ? <div className="grid gap-4 xl:grid-cols-2">{items.map(pool => <Card key={pool.id} className="flex min-w-0 flex-col justify-between gap-4">
        <div><h2 className="break-words text-lg font-semibold">{pool.name}</h2>
          <p className="mt-1 text-sm text-ink-secondary">{t("{count} 个公开模型", { count: pool.model_count })}
            {pricing && <> · {t(pool.listing_pending_enabled === true ? "上架待生效" : pool.listing_pending_enabled === false ? "下架待生效" : (pool as PricingPool).listed || pool.listing_enabled ? "已上架" : "尚未上架")}</>}</p>
          {pricing && pool.listing_effective_at && <p className="mt-1 text-xs text-ink-secondary">{t("预计生效时间")} <When value={pool.listing_effective_at} /> · {t("生效后列表自动更新")}</p>}
          {pool.description && <p className="mt-3 whitespace-pre-wrap break-words text-sm text-ink-secondary">{pool.description}</p>}
          {pricing && <PoolRateSummary pool={pool as PricingPool} compact />}
        </div>
        <div className="flex flex-wrap gap-2">
          <Button type="button" size="sm" variant="outline" onClick={() => setOpenPool(pool)}>{t(resource === "routes" ? "查看池内路由" : "查看池内模型")}</Button>
          {mayEditPools && <Button type="button" size="sm" variant="ghost" onClick={() => setEditor(pool)}>{t("编辑模型池")}</Button>}
        </div>
      </Card>)}</div> : <Empty title={t(page.query ? "没有匹配的模型池" : "暂无模型池")} />}
      <PoolPages page={page} next={next} count={items.length} />
    </>}
    {currentPool && <PoolModelsDrawer key={`${resource}:${currentPool.id}`} operatorID={operatorID} resource={resource} pool={currentPool} query={currentPool.name.toLowerCase().includes(page.query.toLowerCase()) ? "" : page.query}
      allowManage={!!mayEditPools} close={() => setOpenPool(undefined)} />}
    {editor !== undefined && <OperatorPanel open title={t(editor ? "编辑模型池" : "创建模型池")} description={editor?.name || ""} blocked={blocked} close={() => setEditor(undefined)}>
      <EditPool operatorID={operatorID} pool={editor ?? undefined} onBlockedChange={setBlocked} onSaved={() => setEditor(undefined)} />
    </OperatorPanel>}
  </div>;
}

function EditPool({ operatorID, pool, onBlockedChange, onSaved }: { operatorID: string; pool?: ModelPool; onBlockedChange: (blocked: boolean) => void; onSaved: () => void }) {
  const { t } = useI18n();
  const [name, setName] = useState(pool?.name || "");
  const [description, setDescription] = useState(pool?.description || "");
  const path = `/api/v1/operators/${encodeURIComponent(operatorID)}/model-pools`;
  const command = useCommand(path, ModelPoolSchema);
  const locked = command.busy || command.unresolved;
  useEffect(() => { onBlockedChange(locked); return () => onBlockedChange(false); }, [locked, onBlockedChange]);
  async function save(event: FormEvent) {
    event.preventDefault();
    if (!name.trim() || command.busy) return;
    const result = await command.run(command.unresolved ? undefined : { name: name.trim(), description, ...(pool && { id: pool.id, expected_version: pool.version }) });
    if (result) onSaved();
  }
  return <form className="max-w-xl space-y-4" onSubmit={event => void save(event)}>
    <fieldset className="space-y-4" disabled={command.busy || command.unresolved}>
      <label className="block text-sm font-medium">{t("模型池名称")}<Input autoFocus required maxLength={200} value={name} onChange={event => setName(event.target.value)} className="mt-2" /></label>
      <label className="block text-sm font-medium">{t("模型池简介（可选）")}
        <textarea value={description} maxLength={1000} onChange={event => setDescription(event.target.value)} className="mt-2 min-h-28 w-full rounded-control border border-hairline bg-canvas-raised p-3 text-sm" />
      </label>
    </fieldset>
    {!!command.error && <ErrorPanel error={command.error} />}
    <Button type="submit" disabled={command.busy || !name.trim()}>{t(command.unresolved ? "重试本次操作" : "保存")}</Button>
  </form>;
}

function PoolRateSummary({ pool, compact = false }: { pool: PricingPool; compact?: boolean }) {
  const { t, locale } = useI18n();
  const targets = pool.targets ?? [];
  if (!targets.length) return <p className="mt-3 text-xs text-ink-mute">{t("尚未设置池倍率")}</p>;
  const visible = compact ? targets.slice(0, 2) : targets;
  return <ul className="mt-3 flex flex-wrap gap-x-4 gap-y-1 text-sm text-ink-secondary">
    {visible.map(target => <li key={target.buyer_id || "retail"}>{target.buyer_id ? target.name : t("客户零售价")} × {target.multiplier}
      {target.next_multiplier && target.next_effective_at && <span className="ml-2 text-xs text-ink-mute">{t("待生效")} × {target.next_multiplier} · <When value={target.next_effective_at} /></span>}
    </li>)}
    {targets.length > visible.length && <li className="text-ink-mute">+{new Intl.NumberFormat(locale).format(targets.length - visible.length)}</li>}
  </ul>;
}

function PoolModelsDrawer({ operatorID, resource, pool, query, allowManage, close }: { operatorID: string; resource: WorkspaceResource; pool: ModelPool | PricingPool; query: string; allowManage: boolean; close: () => void }) {
  const { t, locale } = useI18n();
  const { session } = useProduct();
  const workspace = session?.kind === "staff" ? session.workspaces.find(item => item.operator.id === operatorID) : undefined;
  const viewer = resourceViewerKey(session, workspace);
  const page = usePoolPage(query);
  const [mode, setMode] = useState<"listing" | "authorization" | "prices">();
  const [model, setModel] = useState<Entity>();
  const [blocked, setBlocked] = useState(false);
  const pricing = resource === "pricing";
  const path = workspacePath(operatorID, resource, { pool_id: pool.id, q: page.query, cursor: page.cursor });
  const data = useQuery({
    queryKey: ["resource", path, viewer],
    queryFn: ({ signal }) => request(path, ResourcePageSchema, { signal }),
    refetchInterval: query => pricing ? pricingRefetchInterval(query.state.data) : false,
  });
  const canUpdatePricing = pricing && canRunOperatorAction(workspace, path)
    && (workspace?.permissions.includes("*") || workspace?.permissions.includes("sales.manage"));
  const allowDownstream = workspace?.operator.kind !== "channel";
  const pricingPool = pool as PricingPool;
  let tool: ReactNode;
  if (mode === "prices") tool = <ModelPoolPricingForm operatorID={operatorID} pool={pricingPool} allowDownstream={allowDownstream} onBlockedChange={setBlocked} />;
  if (mode === "listing" || mode === "authorization") tool = <ModelPoolFlagForm operatorID={operatorID} pool={pool} mode={mode} onBlockedChange={setBlocked} />;
  return <OperatorPanel open title={pool.name} description={t("{count} 个公开模型", { count: pool.model_count })} blocked={blocked} close={close}>
    <div className="space-y-5">
      {pool.description && <p className="whitespace-pre-wrap break-words text-sm text-ink-secondary">{pool.description}</p>}
      {pricing && <PoolRateSummary pool={pricingPool} />}
      {tool ? <>
        <Button type="button" variant="outline" disabled={blocked} onClick={() => setMode(undefined)}>{t("返回池内模型")}</Button>
        {tool}
      </> : <>
        <div className="flex flex-wrap gap-2">
          {allowManage && <PublicModelBatchForm operatorID={operatorID} pool={pool} />}
          {canUpdatePricing && <>
            <Button type="button" onClick={() => setMode("prices")}>{t("设置池倍率")}</Button>
            <Button type="button" variant="outline" onClick={() => setMode("listing")}>{t("整池上架 / 下架")}</Button>
            {allowDownstream && <Button type="button" variant="outline" onClick={() => setMode("authorization")}>{t("整池授权 / 撤销")}</Button>}
          </>}
        </div>
        <PoolSearch initialQuery={query} label={t("搜索池内模型")} onSearch={page.search} />
        {data.isPending ? <Loading /> : data.isError ? <ErrorPanel error={data.error} retry={() => void data.refetch()} /> : <>
          {pricing ? <ul className="divide-y divide-hairline rounded-control border border-hairline">
            {data.data.items.map(row => <li key={row.id} className="flex flex-wrap items-center justify-between gap-3 p-3">
              <div><p className="break-words font-medium">{recordTitle(row, resource, locale)}</p>
                {row.status && <Status value={row.status} labels={{ [row.status]: resourceFilterStatusLabel(resource, row.status) }} />}</div>
              <Button type="button" variant="outline" size="sm" onClick={() => setModel(row)}>{t("计费与价格")}</Button>
            </li>)}
          </ul> : <ResourceCollection page={data.data} operatorID={operatorID} resource={resource} embedded routingPoolID={pool.id} />}
          {pricing && !data.data.items.length && <Empty>{t("当前筛选下没有记录。")}</Empty>}
          <PoolPages page={page} next={data.data.next_cursor} count={data.data.items.length} />
        </>}
      </>}
    </div>
    {model && <PoolModelPricingDetail key={model.id} operatorID={operatorID} pool={pricingPool} model={model} viewer={viewer}
      mayEdit={!!canUpdatePricing} allowDownstream={allowDownstream} allowFollow={workspace?.operator.kind !== "platform"} close={() => setModel(undefined)} />}
  </OperatorPanel>;
}
