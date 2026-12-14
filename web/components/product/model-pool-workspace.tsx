"use client";

import { useCallback,useEffect,useId,useLayoutEffect,useRef,useState,type FormEvent,type ReactNode } from "react";
import { useSearchParams } from "next/navigation";
import { showRecord,hideRecord,setListQuery,useDrawerScroll } from "./list-location";
import { useQuery,useQueryClient } from "@tanstack/react-query";
import { ArrowLeft,ChevronRight,Plus,Settings2,Pencil } from "lucide-react";
import { ForwardingControl } from "./public-model-lifecycle";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { request } from "@/lib/api-client";
import { ResourcePageSchema,type Entity,type Operation,type ResourcePage } from "@/lib/contracts";
import { ModelPoolSchema,PricingPoolSchema,type ModelPool,type PricingPool } from "@/lib/model-pool-contracts";
import { canReadResource,resourceLabel } from "@/lib/navigation";
import { canRunOperatorAction } from "@/lib/operator-transition";
import { useProduct } from "./context";
import { poolModelName,PoolPricingRows,PoolTechnologyRows } from "./model-pool-model-rows";
import { ModelPoolFlagForm,ModelPoolPricingForm,PoolModelPricingDetail } from "./model-pool-pricing";
import { OperationForm } from "./operation-form";
import { OperatorPanel } from "./operator-resources";
import { PublicModelBatchForm } from "./public-model-batch-form";
import { PublicModelCapabilityForm,PublicModelLifecycleForm } from "./public-model-lifecycle";
import { operatorModelPools,resourceViewerKey } from "./resource-page-query";
import { Empty,ErrorPanel,Loading,When,useCommand } from "./shared";
import { z } from "zod";

type WorkspaceResource = "catalog" | "routes" | "pricing";
const PricingPage = ResourcePageSchema.extend({ pricing_pools: z.array(PricingPoolSchema).nullish(), next_pool_cursor: z.string().nullish() });

function workspacePath(operatorID: string, resource: WorkspaceResource, query: Record<string, string>) {
  const search = new URLSearchParams(Object.entries(query).filter(([, value]) => value));
  return `/api/v1/operators/${encodeURIComponent(operatorID)}/${resource}${search.size ? `?${search}` : ""}`;
}

const clearPool={model_q:"",model_after:"",price_status:"",archive:"",pool_action:"",model:""};
function usePoolPage(detail=false) {
  const params=useSearchParams();
  const q=detail?"model_q":"q", after=detail?"model_after":"cursor";
  const query=params?.get(q)||"",cursor=params?.get(after)||"";
  const [history,setHistory]=useState<string[]>(()=>{
    const trail=typeof window==="undefined"?undefined:window.history.state?.trail;
    return cursor&&Array.isArray(trail)&&trail.length&&trail.every(s=>typeof s==="string")?trail:cursor?[""]:[];
  });
  function move(cursor:string,trail:string[]) {
    setHistory(trail);
    setListQuery({[after]:cursor},{trail});
  }
  function next(value:string) {move(value,[...history,cursor]);}
  function previous() {move(history.at(-1)||"",history.slice(0,-1));}
  function search(value:string,extra:Record<string,string>={}) {
    setHistory([]);
    setListQuery({[q]:value,[after]:"",...extra},{trail:[]});
  }
  return {query,cursor,history,next,previous,search};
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

type EntryAction = "multipliers" | "listing" | "authorization";
type PriceStatus = "" | "inherited" | "override" | "missing";
type PoolEntry = { action?:EntryAction; filter?:PriceStatus };
function ModelPoolRow({pool,resource,open,editPrice,manage,childrenAllowed}:{
  pool:PricingPool; resource:WorkspaceResource; open:(button:HTMLButtonElement,entry?:PoolEntry)=>void;
  editPrice:boolean; manage:boolean; childrenAllowed:boolean;
}){
  const {t,locale}=useI18n();
  const pricing=resource==="pricing";
  const rate=pool.targets?.find(item=>!item.buyer_id);
  const listed=pool.listed??pool.listing_enabled;
  const pending=pool.listing_pending_enabled;
  const format=(count?:number)=>count==null?"—":new Intl.NumberFormat(locale).format(count);
  const label=resource==="routes"?t("查看池内路由"):t("查看池内模型");
  const pendingLabel=pending===true?t("上架待生效"):pending===false?t("下架待生效"):undefined;
  return <section aria-label={pool.name} className={pricing?"th-pool-line":"th-pool-line th-pool-technical"}>
    <div className="min-w-0">
      <button type="button" className="min-h-8 max-w-full text-left text-sm font-semibold hover:text-brand-emphasis"
        aria-label={pool.name+" "+label} onClick={event=>open(event.currentTarget)}>{pool.name}</button>
      {pool.description&&<p className="line-clamp-1 text-xs leading-5 text-ink-secondary" title={pool.description}>{pool.description}</p>}
    </div>
    <span className="min-w-0 text-ink-secondary">{pool.group_name||t("未分组")}</span>
    <span className="tabular-nums">
      <span className="mr-1 text-ink-secondary xl:sr-only">{t(pricing ? "已开放" : "模型数")}</span>
      {pricing && <>{format(pool.open_count)} / </>}{format(pool.model_count)}
    </span>
    {pricing?<><div>
      {editPrice?<button className="inline-flex min-h-9 max-w-full items-center gap-1.5 rounded-control bg-brand-soft px-2 font-medium text-brand-emphasis hover:underline" title={t("编辑倍率")}
        onClick={event=>open(event.currentTarget,{action:"multipliers"})}>
        <span>{t("官方价 ×{multiplier}",{multiplier:rate?.multiplier||"1"})}</span> <Pencil aria-hidden className="size-3.5 shrink-0"/><span className="sr-only">{t("编辑倍率")}</span>
      </button>:<span>{t("官方价 ×{multiplier}",{multiplier:rate?.multiplier||"1"})}</span>}
      {rate?.next_multiplier&&<p className="mt-1 text-xs text-hold">×{rate.next_multiplier} · <When value={rate.next_effective_at}/></p>}
    </div>
    <button className="min-h-9 text-left tabular-nums hover:underline" onClick={event=>open(event.currentTarget,{filter:"override"})}>
      <span className="mr-1 xl:sr-only">{t("单独定价")}</span>{format(pool.override_count)}
    </button>
    <button className={`min-h-9 text-left tabular-nums hover:underline ${pool.missing_count?"font-medium text-hold":""}`} onClick={event=>open(event.currentTarget,{filter:"missing"})}>
      <span className="mr-1 xl:sr-only">{t("缺价")}</span>{format(pool.missing_count)}
    </button>
    <div><span className={pendingLabel?"text-hold":listed?"text-success":"text-ink-secondary"}>{pendingLabel||t(listed?"已上架":"尚未上架")}</span>
      {pool.listing_effective_at&&<p className="text-xs"><When value={pool.listing_effective_at}/></p>}
    </div></>:<span className="text-ink-secondary">{t(pool.forwarding==="direct"?"直接转发":"协议转换")}</span>}
    <div className="flex flex-wrap items-center justify-end gap-x-3 text-brand-emphasis">
      <button type="button" className="inline-flex min-h-9 items-center hover:underline" onClick={e=>open(e.currentTarget)}>{t(resource==="routes"?"路由明细":"模型明细")}<ChevronRight size={13}/></button>
      {pricing&&manage&&<>
        {childrenAllowed&&<button className="min-h-9 hover:underline" onClick={e=>open(e.currentTarget,{action:"authorization"})}>{t("授权管理")}</button>}
        <button className="min-h-9 hover:underline" onClick={e=>open(e.currentTarget,{action:"listing"})}>{t(pendingLabel?"上架计划":listed?"下架":"上架")}</button>
      </>}
    </div>
  </section>;
}

export function ModelPoolWorkspace({ operatorID, resource, pricingRecord }: { operatorID: string; resource: WorkspaceResource; pricingRecord?: string }) {
  const { t } = useI18n();
  const { session } = useProduct();
  const workspace = session?.kind === "staff" ? session.workspaces.find(item => item.operator.id === operatorID) : undefined;
  const viewer = resourceViewerKey(session, workspace);
  const page = usePoolPage();
  const trigger = useRef<HTMLButtonElement>(null);
  const params=useSearchParams();
  const selected=params?.get("pool")||"";
  const [savedPool,setSavedPool]=useState<ModelPool>();
  const [linkedModel, setLinkedModel] = useState(pricingRecord);
  const [creating, setCreating] = useState(false);
  const [blocked, setBlocked] = useState(false);
  const pricing = resource === "pricing";
  const pools = useQuery({ ...operatorModelPools(operatorID, viewer, page.query, page.cursor), enabled: !pricing });
  const path = workspacePath(operatorID, "pricing", { summary_only: "true", price_summary: "true", q: page.query, pool_cursor: page.cursor });
  const pricePools = useQuery({
    queryKey: ["resource", path, viewer], enabled: pricing,
    queryFn: ({ signal }) => request(path, PricingPage, { signal }),
    refetchInterval: query => {
     const times=(query.state.data?.pricing_pools??[]).flatMap(pool=>[pool.listing_effective_at,...(pool.targets??[]).flatMap(target=>[target.next_effective_at,target.authorization_effective_at])]).filter(Boolean).map(v=>Date.parse(v!)).filter(Number.isFinite);
     if (!times.length) return false;
     // Refresh just after a scheduled change, then back off if the worker is still processing.
     const wait=Math.min(...times)-Date.now();
     return wait>=0 ? Math.min(2_147_483_647,wait+500) : 30_000;
    },
  });
  const data = pricing ? pricePools : pools;
  const items = pricing ? pricePools.data?.pricing_pools ?? [] : pools.data?.items ?? [];
  const next = pricing ? pricePools.data?.next_pool_cursor : pools.data?.next_cursor;
  const manage = !!workspace && canRunOperatorAction(workspace,path) && workspace.permissions.some(p=>p==="*"||p==="sales.manage");
  const editPrice = manage && workspace?.operator.kind==="platform" && pricePools.data?.can_edit_pricing!==false;
  const mayEditPools = resource === "catalog" && (workspace?.permissions.includes("*") || workspace?.permissions.includes("catalog.manage"));
  const inList=items.find(pool=>pool.id===selected);
  const missing=!!selected&&!inList&&data.isSuccess;
  const exactPool=useQuery({...operatorModelPools(operatorID,viewer,"","",selected),enabled:missing&&!pricing});
  const exactPricePath=workspacePath(operatorID,"pricing",{summary_only:"true",price_summary:"true",pool_id:selected});
  const exactPrice=useQuery({
    queryKey:["resource",exactPricePath,viewer],enabled:missing&&pricing,
    queryFn:({signal})=>request(exactPricePath,PricingPage,{signal})
  });
  const fallback=pricing?exactPrice:exactPool;
  const loaded=inList??(pricing?exactPrice.data?.pricing_pools:exactPool.data?.items)?.find(pool=>pool.id===selected);
  const currentPool=savedPool?.id===selected&&(!loaded||savedPool.version>loaded.version)?savedPool:loaded;
  useDrawerScroll(data.isSuccess,"pool");
  function closeDrawer() {
    if(selected)hideRecord("pool",clearPool);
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
    <div className="max-w-xl"><PoolSearch initialQuery={page.query} label={t("搜索分组、模型池或模型")} onSearch={page.search} /></div>
    {data.isPending ? <Loading /> : data.isError ? <ErrorPanel error={data.error} retry={() => void data.refetch()} /> : <>
      {items.length ? <div className="overflow-hidden rounded-xl border border-hairline bg-canvas-raised">
        <div aria-hidden className={`th-pool-line th-pool-heading ${pricing?"":"th-pool-technical"}`}>
          <span>{t("模型池")}</span><span>{t("分组")}</span><span>{t(pricing?"开放 / 总数":"模型数")}</span>
          {pricing?<><span>{t("整池倍率")}</span><span>{t("单独定价")}</span><span>{t("缺价")}</span><span>{t("上架状态")}</span></>:<span>{t("转发方式")}</span>}
          <span className="text-right">{t("操作")}</span>
        </div>
        <div className="divide-y divide-hairline">
          {items.map(pool => <ModelPoolRow key={pool.id} pool={pool} resource={resource} editPrice={editPrice} manage={manage} childrenAllowed={workspace?.operator.kind!=="channel"} open={(button,entry) => {
            trigger.current = button;
            const query = [pool.name,pool.group_name||""].some(s=>s.toLowerCase().includes(page.query.toLowerCase())) ? "" : page.query;
            showRecord(pool.id,"pool",{...clearPool,model_q:query,pool_action:entry?.action||"",price_status:entry?.filter||""});
          }} />)}
        </div>
      </div> : <Empty title={t(page.query ? "没有匹配的模型池" : "暂无模型池")} />}
      <PoolPages page={page} next={next} count={items.length} />
    </>}
    {missing&&!currentPool&&<OperatorPanel open compactHeader title={t("模型池")} description="" blocked={false} close={closeDrawer}>
      {fallback.isPending?<Loading/>:fallback.isError?<ErrorPanel error={fallback.error} retry={()=>void fallback.refetch()}/>:<Empty title={t("没有匹配的模型池")}/>}
    </OperatorPanel>}
    {currentPool && <PoolModelsDrawer key={`${resource}:${currentPool.id}`} operatorID={operatorID} resource={resource} pool={currentPool}
      allowManage={!!mayEditPools}
      onPoolSaved={pool=>{
        setSavedPool(pool);
        if(pool.id!==currentPool.id)showRecord(pool.id,"pool",clearPool);
      }} close={closeDrawer} />}
    {creating && <OperatorPanel open compactHeader title={t("创建模型池")} description="" blocked={blocked} close={closeDrawer}>
      <PoolMetadataForm mode="create" operatorID={operatorID} onBlockedChange={setBlocked} onSaved={closeDrawer} />
    </OperatorPanel>}
    {linkedModel && <OperatorPanel open compactHeader title={t("计费与价格")} description="" blocked={blocked} close={closePricingRecord}>
      <PoolModelPricingDetail operatorID={operatorID} modelID={linkedModel} viewer={viewer} showModelName
        mayEdit={workspace?.operator.kind==="platform" && canRunOperatorAction(workspace, path) && !!workspace?.permissions.some(permission => ["*", "sales.manage"].includes(permission))}
        onBlockedChange={setBlocked} />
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
  const [group,setGroup]=useState(pool?.group_name||"");
  const [rename,setRename]=useState(false);
  const changingGroup=source.mode==="edit"&&!!pool?.group_name&&!!group.trim()&&pool.group_name!==group.trim();
  const [forwarding,setForwarding]=useState<string>(pool?.forwarding||"standard");
  const [description, setDescription] = useState(pool?.description || "");
  const path = `/api/v1/operators/${encodeURIComponent(operatorID)}/model-pools${copying ? `/${encodeURIComponent(source.pool.id)}/copy` : ""}`;
  const command = useCommand(path, ModelPoolSchema);
  const locked = command.busy || command.unresolved;
  useEffect(() => { onBlockedChange(command.busy); return () => onBlockedChange(false); }, [command.busy, onBlockedChange]);
  async function save(event: FormEvent) {
    event.preventDefault();
    if (!name.trim() || command.busy) return;
    const result = await command.run(command.unresolved ? undefined : {
      name: name.trim(), description, ...(!copying && {group_name:group.trim(),forwarding,...(changingGroup&&rename&&{rename_group:true})}),
      ...(source.mode === "edit" && { id: source.pool.id, expected_version: source.pool.version }),
    });
    if (result) onSaved(result);
  }
  return <form className="max-w-xl space-y-4" onSubmit={event => void save(event)}>
    {copying && <p className="text-sm leading-6 text-ink-secondary">{t("复制未归档模型的技术配置和线路。新池初始未上架，定价和授权单独管理。")}</p>}
    <fieldset className="space-y-4" disabled={locked}>
      <label className="block text-sm font-medium">{t("模型池名称")}<Input autoFocus data-pool-view-autofocus required maxLength={poolNameMaxLength} value={name} onChange={event => setName(event.target.value)} className="mt-2" /></label>
      {!copying && <>
        <label className="block text-sm font-medium">{t("分组名称（可选）")}
          <Input maxLength={80} value={group} onChange={e=>setGroup(e.target.value)} className="mt-2" placeholder={t("同名分组会一起展示")}/>
        </label>
        {changingGroup&&<label className="flex items-start gap-2 text-sm"><input type="checkbox" checked={rename} onChange={e=>setRename(e.target.checked)} className="mt-1"/>{t("同时重命名整个分组「{group}」，更新组内所有池",{group:pool!.group_name!})}</label>}
        <ForwardingControl value={forwarding} change={setForwarding} />
      </>}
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
  const targets = (pool.targets ?? []).filter(target=>!target.buyer_id);
  if (!targets.length) return <p className="text-sm text-ink-secondary">{t("尚未设置池倍率")}</p>;
  return <ul className="divide-y divide-hairline rounded-xl border border-hairline">
    {targets.map(target => <li key={target.buyer_id || "retail"} className="flex flex-wrap justify-between gap-x-3 gap-y-1 px-3 py-2 text-sm">
      <span className="min-w-0 break-words">{t("统一调用价")}</span> <span className="tabular-nums text-ink-secondary">× {target.multiplier}</span>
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

function PoolModelsDrawer({ operatorID, resource, pool, allowManage, onPoolSaved, close }: {
  operatorID: string;
  resource: WorkspaceResource;
  pool: ModelPool | PricingPool;
  allowManage: boolean;
  onPoolSaved: (pool: ModelPool) => void;
  close: () => void;
}) {
  const { t, locale } = useI18n();
  const { session } = useProduct();
  const cache = useQueryClient();
  const workspace = session?.kind === "staff" ? session.workspaces.find(item => item.operator.id === operatorID) : undefined;
  const viewer = resourceViewerKey(session, workspace);
  const page=usePoolPage(true);
  const params=useSearchParams();
  const [view,show]=useState<DrawerView>();
  const restore=useRef(params?.get("pool_action")||"");
  const filter=params?.get("price_status");
  const priceFilter=filter==="inherited"||filter==="override"||filter==="missing"?filter:"";
  const archived=resource==="catalog"&&params?.get("archive")==="1";
  function setView(next:DrawerView|undefined) {
    restore.current="";
    show(next);
    setListQuery({pool_action:next?.kind||"",model:next&&"row" in next?next.row?.id||"":""});
  }
  const [lifecycleFeedback, setLifecycleFeedback] = useState<string>();
  const [blocked, setBlocked] = useState(false);
  const [availabilityLocks, setAvailabilityLocks] = useState<Set<string>>(() => new Set());
  const [showDescription, setShowDescription] = useState(false);
  const descriptionID = useId();
  const returnButton = useRef<HTMLButtonElement>(null);
  const position = useRef<{ trigger: HTMLElement; row: HTMLElement | null; panel: HTMLElement | null; scrollTop: number }>(undefined);
  const pricing = resource === "pricing";
  const pricingPool: PricingPool = pool;
  const allowDownstream = workspace?.operator.kind !== "channel";
  const path = archived
    ? `/api/v1/operators/${encodeURIComponent(operatorID)}/model-pools/${encodeURIComponent(pool.id)}/models?${new URLSearchParams({ archived: "true", q: page.query, cursor: page.cursor })}`
    : workspacePath(operatorID, resource, {
    pool_id: pool.id, q: page.query, cursor: page.cursor,
    ...(pricing && { price_summary: "true", ...(priceFilter && {price_status:priceFilter}) }),
  });
  const queryKey = ["resource", path, viewer] as const;
  const data = useQuery({
    queryKey,
    queryFn: ({ signal }) => request(path, ResourcePageSchema, { signal }),
  });
  // The pool summary tracks scheduled changes to the selected price scope.
  const currentTarget = pricingPool.targets?.find(target => !target.buyer_id);
  const effectivePrice = pricing ? [pricingPool.listed, currentTarget?.multiplier, currentTarget?.authorization_enabled].join("|") : "";
  const previousPrice = useRef({ path, effectivePrice });
  const refetchModels = data.refetch;
  useEffect(() => {
    if (previousPrice.current.path === path && previousPrice.current.effectivePrice !== effectivePrice) void refetchModels();
    previousPrice.current = { path, effectivePrice };
  }, [effectivePrice, path, refetchModels]);

  const permissions = workspace?.permissions ?? [];
  const canSetAvailability = pricing && canRunOperatorAction(workspace, path) && permissions.some(permission => ["*", "sales.manage"].includes(permission));
  const canUpdatePricing=canSetAvailability && workspace?.operator.kind==="platform" && data.data?.can_edit_pricing!==false;
  const canEditTechnology = permissions.some(permission => ["*", "catalog.manage"].includes(permission));
  const canOperate = (operation: Operation) => canRunOperatorAction(workspace, operation.path) &&
    (!operation.permission || permissions.includes("*") || permissions.includes(operation.permission));
  const editOperation = !pricing && canEditTechnology ? data.data?.operations.find(operation => operation.name === "save" && canOperate(operation)) : undefined;
  const canChangeLifecycle = resource === "catalog" && canEditTechnology && canRunOperatorAction(workspace, path);
  const routePath = workspacePath(operatorID, "routes", { pool_id: pool.id });
  const configureCatalogRoute = resource === "catalog" && canEditTechnology && canReadResource(workspace, "routes") && canRunOperatorAction(workspace, routePath);
  const locked = blocked || availabilityLocks.size > 0;
  // Restore only controls still granted in this workspace. Never replay a command.
  useEffect(()=>{
    const action=restore.current;
    if(!action||!data.isSuccess)return;
    restore.current="";
    const id=params?.get("model");
    const row=data.data.items.find(item=>item.id===id);
    if(pricing){
      if(action==="multipliers")show({kind:action});
      if(canSetAvailability&&(action==="listing"||action==="authorization"&&allowDownstream))show({kind:action});
      if(action==="price"&&row)show({kind:action,row});
    }else if(resource==="routes"&&action==="route"&&editOperation&&(!id||row)){
      show({kind:"route",operation:editOperation,row});
    }else if(resource==="catalog"){
      if(allowManage&&(action==="edit-pool"||action==="copy-pool"||action==="add-models"&&!archived))show({kind:action});
      if(!row)return;
      if(action==="catalog-route"&&configureCatalogRoute)show({kind:action,row});
      if(action==="edit-model"&&editOperation&&!archived) show({kind:action,row});
      if(canChangeLifecycle&&(action==="archive-model"&&!archived||action==="restore-model"&&archived))show({kind:action,row});
    }
  },[allowDownstream,allowManage,archived,canChangeLifecycle,canSetAvailability,configureCatalogRoute,data.data,data.isSuccess,editOperation,params,pricing,resource]);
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
    page.search(search,{archive:next?"1":""});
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
    ? <ModelPoolPricingForm operatorID={operatorID} pool={pricingPool} onBlockedChange={setBlocked} />
    : <PoolRateSummary pool={pricingPool} />;
  if (view?.kind === "listing" || view?.kind === "authorization") content = <ModelPoolFlagForm operatorID={operatorID} pool={pool} mode={view.kind} onBlockedChange={setBlocked} />;
  if (view?.kind === "price") content = <PoolModelPricingDetail key={view.row.id} operatorID={operatorID} modelID={view.row.id} viewer={viewer}
    mayEdit={canUpdatePricing}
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
  const settings = allowManage && <details className="relative">
    <summary role="button" className="flex min-h-11 cursor-pointer list-none items-center gap-2 rounded-control px-2 text-sm text-ink-secondary hover:text-ink focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand [&::-webkit-details-marker]:hidden">
      <Settings2 className="size-4 shrink-0" aria-hidden />{t("池设置")}
    </summary>
    <div className="absolute right-0 z-20 mt-1 grid min-w-48 gap-1 rounded-control border border-hairline bg-canvas-raised p-1.5 shadow-panel">
      {allowManage && <Button type="button" variant="ghost" size="sm" disabled={locked} className="justify-start text-left" onClick={event => drill({ kind: "edit-pool" }, event.currentTarget)}>{t("编辑模型池")}</Button>}
      {allowManage && <Button type="button" variant="ghost" size="sm" disabled={locked} className="justify-start text-left" onClick={event => drill({ kind: "copy-pool" }, event.currentTarget)}>{t("复制模型池")}</Button>}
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
        {pricing && <select className="th-filter mt-0 max-w-40" aria-label={t("定价状态")} disabled={locked} value={priceFilter}
          onChange={event=>page.search(page.query,{price_status:event.target.value})}>
          <option value="">{t("全部价格")}</option>
          <option value="inherited">{t("跟随池倍率")}</option>
          <option value="override">{t("单独定价")}</option>
          <option value="missing">{t("缺价")}</option>
        </select>}
        {pricing && <div className="ml-auto flex flex-wrap items-center justify-end gap-1">
         {descriptionControl}
         <Button type="button" size="sm" variant={canUpdatePricing?undefined:"outline"} disabled={locked} onClick={event=>drill({kind:"multipliers"},event.currentTarget)}>{t(canUpdatePricing?"设置池倍率":"查看池倍率")}</Button>
         {canSetAvailability && <>
           <Button type="button" variant="outline" disabled={locked} size="sm" onClick={event=>drill({kind:"listing"},event.currentTarget)}>{t("整池上架 / 下架")}</Button>
           {allowDownstream && <Button type="button" variant="outline" disabled={locked} size="sm" onClick={event=>drill({kind:"authorization"},event.currentTarget)}>{t("整池授权 / 撤销")}</Button>}
         </>}
        </div>}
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
