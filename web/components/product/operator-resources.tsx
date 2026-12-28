"use client";
import { ExternalSources } from "./external-sources";
import { RequestAttempts } from "./request-attempts";
import { recordPickerEvent } from "./record-picker";
import { SettingHistory } from "./setting-history";
import { MailTestButton } from "./mail-test";
import { canRunOperatorAction } from "@/lib/operator-transition";
import { LedgerCollection } from "./ledger-workspace";
import { BusinessSettings } from "./business-settings";
import { LanguageControl,useI18n } from "@/components/i18n";
import { translate,type Locale } from "@/lib/i18n";

import { createContext,useCallback,useContext,useEffect,useId,useLayoutEffect,useRef,useState,type ReactNode } from "react";
import Link from "next/link";
import { usePathname } from "next/navigation";
import { useListRecord, useDrawerScroll } from "./list-location";
import * as Dialog from "@radix-ui/react-dialog";
import { useQuery,useQueryClient } from "@tanstack/react-query";
import { X,ArrowUpRight,Search,SlidersHorizontal } from "lucide-react";
import { CommandResultSchema,type Entity,type Operation,type JSONValue,type ResourcePage } from "@/lib/contracts";
import { canReadResource,operatorResourcePath,resourceLabel } from "@/lib/navigation";
import { useNavigationBlock } from "@/lib/navigation-guard";
import { useProduct } from "./context";
import { InvoiceFiles } from "./invoice-files";
import { AppearanceForm,AppearanceCard,DomainCard } from "./branding";
import { OperationForm } from "./operation-form";
import { Empty,ErrorPanel,Heading,Loading,Money,Notice,Stat,Status,Table,useCommand,When,statusLabels,type TableColumnSort } from "./shared";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { FinanceEvidenceLinks } from "./finance-evidence";
import { PublicModelCapabilityForm } from "./public-model-lifecycle";
import { SupplierCredentialDeleteForm } from "./supplier-credential-delete";
import { Card } from "@/components/ui/card";
import { arrivingListState,isForeignResourceList,resourceListPage,updateResourceListURL,subjectReturnURL,subjectURL,isSupplierModelSortKey,type ResourceFilter,type SupplierModelSortKey } from "./operator-list-state";
import { FieldHelp } from "./field-help";
import { businessFieldHelp } from "./business-field-help";
import { readableResourceValue,resourceColumnVisible } from "@/lib/resource-presentation";
import { notificationMailLabel, OperatorNotificationGroups } from "./operator-notifications";
import { resourcePageQuery,resourceViewerKey } from "./resource-page-query";
import { isAuditList,requestStatuses } from "./request-audit";

export type InspectResource = (resource: string, row: Entity) => void;

function TaskRecoveryForm({ operatorID, row, operation, onBlockedChange, onComplete }: { operatorID: string; row: Entity; operation: Operation; onBlockedChange: (blocked: boolean) => void; onComplete: () => void }) {
  const { t } = useI18n();
  const command = useCommand(`/api/v1/operators/${encodeURIComponent(operatorID)}/jobs/${encodeURIComponent(row.id)}/redrive`, CommandResultSchema);
  useParentPanelLock(command.busy);
  useEffect(() => { onBlockedChange(command.busy); return () => onBlockedChange(false); }, [command.busy, onBlockedChange]);
  return <div className="space-y-5">
    <p className="text-sm leading-7 text-ink-secondary">{t(operation.confirmation || "")}</p>
    {!!command.error && <ErrorPanel error={command.error} />}
    <Button type="button" disabled={command.busy} onClick={() => { void command.run({}).then(result => { if (result) onComplete(); }); }}>{command.busy ? t("正在提交，请稍候…") : t("恢复任务")}</Button>
  </div>;
}

const PanelLockContext = createContext<((id: string, blocked: boolean) => void) | undefined>(undefined);

// A nested operation must also keep every owning panel mounted while its
// original financial attempt is in flight or awaiting a reliable result.
function useParentPanelLock(blocked: boolean) {
  const update = useContext(PanelLockContext);
  const id = useId();
  useEffect(() => { update?.(id, blocked); return () => update?.(id, false); }, [update, id, blocked]);
}

type ResourceOptions = {
  operatorID?: string;
  resource: string;
  customer?: boolean;
  embedded?: boolean;
  layout?: "table" | "cards";
  onInspect?: InspectResource;
  record?: string;
  inspectionLinks?: boolean;
  businessView?: string;
};

export function ResourceScreen({ operatorID, resource, customer = false, embedded = false, layout = "table", onInspect, record, inspectionLinks }: ResourceOptions) {
  const { t } = useI18n();
  const cache = useQueryClient();
  const { session } = useProduct();
  const owner = resourceListPage(operatorID, resource, customer);
  const routerPath = usePathname();
  // Next may commit the new pathname after this render. Do not copy the previous list filters.
  const initialPath = typeof window === "undefined" ? "" : window.location.pathname;
  const carried = useRef(isForeignResourceList(initialPath, owner));
  const [loadedLocation, setLoadedLocation] = useState(initialPath);
  const [filters, setFilters] = useState(() => arrivingListState(resource, carried.current));
  const [query, setQuery] = useState(filters.q);
  const [auditDates, setAuditDates] = useState({ from: filters.from || "", to: filters.to || "",model:filters.model||"" });
  const [appliedLocation, setAppliedLocation] = useState("");
  const searchDescription = useId();
  const resourceName = resource.split("/")[0];
  const auditList = isAuditList(resourceName);
  const supplierModels = resourceName === "providers";
  useLayoutEffect(() => {
    if (typeof window === "undefined") return;
    const address = window.location.pathname;
    if (isForeignResourceList(address, owner)) return;
    if (address !== loadedLocation || carried.current) {
      const next = arrivingListState(resource, carried.current && !auditList);
      carried.current = false;
      setLoadedLocation(address);
      setFilters(next);
      setQuery(next.q);
      setAuditDates({ from: next.from || "", to: next.to || "",model:next.model||"" });
      return;
    }
    if (appliedLocation !== address) setAppliedLocation(address);
  }, [appliedLocation, auditList, filters, loadedLocation, owner, resource, routerPath]);
  useEffect(() => {
    const restore = () => {
      if (window.location.pathname !== owner) return;
      const next = arrivingListState(resource, false);
      setFilters(next);
      setQuery(next.q);
      setAuditDates({ from: next.from || "", to: next.to || "",model:next.model||"" });
    };
    window.addEventListener("popstate", restore);
    return () => window.removeEventListener("popstate", restore);
  }, [auditList, owner, resource, supplierModels]);
  useLayoutEffect(() => {
    // Write only after the address and filters belong to this page. Doing it
    // in the same pass as a path correction would copy the previous search.
    if (typeof window === "undefined" || carried.current) return;
    if (window.location.pathname !== owner || owner !== loadedLocation) return;
    updateResourceListURL(filters, resourceName);
  }, [filters, loadedLocation, owner, resourceName]);
  const workspace = session?.kind === "staff" ? session.workspaces.find(item => item.operator.id === operatorID) : undefined;
  const canRead = customer ? session?.kind === "customer" : canReadResource(workspace, resourceName);
  const viewer = resourceViewerKey(session, workspace);
  const data = useQuery({
    ...resourcePageQuery(operatorID, resource, filters, viewer, record),
    enabled: canRead && appliedLocation !== "" && appliedLocation === loadedLocation,
    refetchInterval: query => {
      if (resourceName === "bifrost") return query.state.dataUpdateCount < 40 && query.state.data?.items.some(row => row.values.sync_requested === true) ? 3000 : false;
      return ["domains", "jobs"].includes(resourceName) ? 15_000 : false;
    },
  });
  if (!canRead) return <Empty title={t("没有查看权限")}>{t("此页面需要当前经营方明确授予相应权限。")}</Empty>;
  if (data.isPending) return <Loading />;
  if (data.isError) return <ErrorPanel error={data.error} retry={() => void data.refetch()} />;
  const page=data.data;
  const serverSearch = page.search_supported === true;
  const statusFilter = page.status_supported === true;
  const apply = (next: Partial<ResourceFilter>) => {
    const updated = { ...filters, ...next, cursor: "", history: [] };
    // Explicit searches must read again, including unchanged conditions and a
    // previously cached target page. Invalidate only that target, not old filters.
    void cache.invalidateQueries({ queryKey: resourcePageQuery(operatorID, resource, updated, viewer, record).queryKey, exact: true });
    setFilters(updated);
  };
  const statuses = resourceName === "requests" ? requestStatuses : [...new Set([...(resourceFilterStatuses[resourceName] || []),...page.items.flatMap(row=>row.status?[row.status]:[])])];
  const statusOptions = page.status_options ?? statuses.map(value => ({ value, label: resourceFilterStatusLabel(resourceName, value) }));
  const clearAuditFilters = { from: undefined, to: undefined, supplier: undefined, currency: undefined, basis: undefined, accepted_month: undefined,model:undefined };
  const switchView = (view: string) => {
    if (auditList) {
      setQuery("");
      setAuditDates({ from: "", to: "",model:"" });
      apply({ ...clearAuditFilters, view, status: "", q: "" });
      return;
    }
    apply({view});
  };
  const changeStatus = (status: string) => apply({status,...(auditList?{...auditDates,q:query.trim()}:{})});
  const hasAuditFilters = auditList && (filters.from || filters.to || filters.supplier || filters.currency || filters.basis ||filters.model);
  const searchPlaceholder = resourceName === "requests" ? "请求编号" : resourceName === "notifications" ? "搜索通知标题、正文或关联事项" : resourceName === "customers" ? "搜索姓名、邮箱、客户号或外部用户 ID" : resourceName === "procurement-invoices" ? "搜索供货方、发票编号或采购订单编号" : resourceName === "invoices" ? customer ? "搜索发票编号或购买订单编号" : "搜索申请人、邮箱、发票编号或购买订单编号" : resourceName === "gifts" ? "搜索赠送编号、客户邮箱、客户名称或赠送说明" : resourceName === "ledger" ? "搜索主体名称、邮箱、账户用途或单位" : "搜索业务编号、名称或关联记录";
  const modelSort = supplierModels && !record ? {
    key: filters.sort || "name",
    direction: filters.direction || "asc",
    change: (key: SupplierModelSortKey) => apply({ sort: key, direction: key === (filters.sort || "name") && (filters.direction || "asc") === "asc" ? "desc" : "asc" }),
  } as const : undefined;
  const count = supplierModels ? page.items.filter(item => item.values.record_kind === "supplier_model").length
    : page.items.length;
  const pagination = <div className="mt-5 flex items-center justify-between gap-3">
    <p className="text-xs text-ink-mute">{t("当前页 {count} 条", { count })}{page.next_cursor ? t(" · 还有后续记录") : ""}</p>
    <div className="flex gap-2">
      {filters.history.length > 0 && <Button variant="outline" onClick={() => setFilters(current => { const history = [...current.history]; return { ...current, cursor: history.pop() || "", history }; })}>{t("上一页")}</Button>}
      {page.next_cursor && <Button variant="outline" onClick={() => setFilters(current => ({ ...current, history: [...current.history, current.cursor], cursor: page.next_cursor || "" }))}>{t("下一页")}</Button>}
    </div>
  </div>;
  return <>
    {record && <div className="mb-5"><Notice><div className="flex flex-wrap items-center justify-between gap-3"><span>{t("正在办理关联事项")}</span><Link className="text-brand-emphasis underline" href={operatorID ? auditList || supplierModels ? subjectReturnURL(operatorID, resource) : operatorResourcePath(operatorID, resource) : `/workspace/${resource}`}>{t("返回全部记录")}</Link></div></Notice></div>}
    {page.views && <div aria-label={t("业务视图")} className="mb-5 flex flex-wrap gap-2">{page.views.map(item => <Button key={item.value} variant={(filters.view || page.views?.[0]?.value) === item.value ? "default" : "outline"} onClick={() => switchView(item.value)}>{t(item.label)}</Button>)}</div>}
    <ResourceCollection preserveDetails page={page} operatorID={operatorID} resource={resource} customer={customer} embedded={embedded} layout={layout} onInspect={onInspect} inspectionLinks={inspectionLinks} businessView={filters.view || page.views?.[0]?.value} record={record} supplierModelSort={modelSort} supplierModelPagination={supplierModels && !record ? pagination : undefined} toolbar={serverSearch || statusFilter || auditList ? <div className="min-w-0 flex-1 basis-[32rem]"><form onSubmit={event => { event.preventDefault(); apply({ q: query.trim(), ...(auditList ? auditDates : {}) }); }}>
      <div className="flex flex-wrap items-center gap-2">{serverSearch && <div className="relative min-w-48 flex-1"><Search size={15} aria-hidden className="absolute left-3 top-3.5 text-ink-mute" /><Input aria-label={t("搜索记录")} aria-describedby={searchDescription} placeholder={t(searchPlaceholder)} value={query} onChange={event => setQuery(event.target.value)} className="pl-9" /></div>}
      {resourceName==="requests"&&!record&&<Input className="w-full sm:max-w-56" aria-label={t("模型调用名")} placeholder={t("模型调用名")} maxLength={200} value={auditDates.model} onChange={e=>setAuditDates(prev=>({...prev,model:e.target.value}))}/>}
      {auditList && !record && !query.trim() && (["from", "to"] as const).map(key => <label key={key} className="text-xs text-ink-secondary">{t(key === "from" ? "开始时间" : "结束时间（不含）")} (UTC)
        <Input type="datetime-local" value={auditDates[key].slice(0, 16)} min={key === "to" ? auditDates.from.slice(0, 16) : undefined} max={key === "from" && auditDates.to ? auditDates.to.slice(0, 16) : new Date().toISOString().slice(0, 16)} onChange={event => {
          const value = event.currentTarget.value;
          setAuditDates(current => ({ ...current, [key]: value ? value + ":00Z" : "" }));
        }} /></label>)}
      {resourceName === "ledger" && filters.view !== "journals" && <label className="flex min-h-11 items-center gap-2 text-sm"><input type="checkbox" checked={filters.include_auxiliary === "true"} onChange={event => apply({ include_auxiliary: event.target.checked ? "true" : "" })} />{t("包含记账辅助账户")}</label>}
      {statusFilter && <label className="flex w-full min-w-0 max-w-full items-center gap-2 text-xs text-ink-secondary sm:w-auto">
        <span className="shrink-0">{t("状态")}</span>
        <select className="min-h-11 min-w-0 flex-1 rounded-control border border-hairline bg-canvas-raised px-3 text-sm sm:flex-initial" aria-label={t("筛选状态")} value={filters.status} onChange={event => changeStatus(event.target.value)}>
          <option value="">{t("全部状态")}</option>
          {statusOptions.map(({ value, label }) => <option key={value} value={value}>{t(label)}</option>)}
        </select>
      </label>}
      {(serverSearch || auditList) && !record && <Button variant="outline" type="submit" disabled={data.isPending} aria-busy={data.isFetching}>{t("查询")}</Button>}{(serverSearch && filters.q || statusFilter && filters.status || hasAuditFilters) && <Button variant="ghost" type="button" onClick={() => { setQuery(""); setAuditDates({from:"", to:"",model:""}); apply({ ...clearAuditFilters, q: "", status: "" }); }}>{t("清除")}</Button>}</div>
      {auditList && <div className="mt-2 flex flex-wrap gap-x-3 text-xs text-ink-secondary">
        <span>{t(filters.basis === "recorded" ? "按金额记录时间查询" : filters.basis === "service" ? "按账单服务期间查询" : resourceName === "supplier-costs" ? "按账单登记时间查询" : "按请求受理时间查询")}</span>
        {filters.accepted_month && <span>{t("受理月份 {month}", { month: filters.accepted_month })}</span>}
        {filters.currency && <span>{filters.currency}</span>}
        {filters.supplier && <span>{t("已按供应商筛选")}</span>}
      </div>}
      {serverSearch && <p id={searchDescription} className="mt-2 text-xs leading-6 text-ink-mute">{t("在当前权限范围内检索记录，结果按当前列表规则分页。")}</p>}
    </form></div> : undefined} />
    {!supplierModels && !["business-status","branding","channel-themes","domains","bifrost"].includes(resourceName) && pagination}
  </>;
}


// Stable choices come from persisted domain enums, so a status remains
// selectable when every matching record is beyond the currently loaded page.
const resourceFilterStatuses: Record<string, readonly string[]> = {
  customers: ["active", "stopped", "closing", "closed", "anonymized", "suspended"],
  notifications: ["pending", "processing", "accepted", "needs_attention", "suppressed"],
  invoices: ["requested", "issued", "rejected", "review_required", "voided"],
  "procurement-invoices": ["requested", "issued", "rejected", "review_required", "voided"],
  ledger: ["open"],
};
const invoiceStatusLabels: Record<string,string> = {issued:"已开具"};
function recordStatusLabels(resource: string) {
  if (["invoices","procurement-invoices"].includes(resource)) return invoiceStatusLabels;
  return undefined;
}
export function resourceFilterStatusLabel(resource: string, status: string): string {
  if (resource === "notifications") return notificationMailLabel(status) || status;
  if (resource === "pricing" && status === "not_listed") return "尚未上架";
  if (["invoices","procurement-invoices"].includes(resource) && invoiceStatusLabels[status]) return invoiceStatusLabels[status];
  if (resource === "customers" && status === "suspended") return "已暂停账号";
  return ({ partial: "部分付款", anonymized: "已匿名", open: "正常" } as Record<string, string>)[status] || statusLabels[status] || status;
}

const publicCapabilityOrder = ["chat", "responses", "embedding", "image_generation", "image_edit", "speech", "transcription", "video_generation"];
const publicCapabilityLabels: Record<string, string> = { chat: "对话", responses: "Responses", embedding: "向量", image_generation: "图片生成", image_edit: "图片编辑", speech: "语音生成", transcription: "语音转写", video_generation: "视频生成" };
function PublicModelCapabilities({ value }: { value: JSONValue | undefined }) {
  const { t } = useI18n();
  const selected = new Set<string>();
  if (Array.isArray(value)) for (const item of value) {
    const operation = item && typeof item === "object" && !Array.isArray(item) && typeof item.operation === "string" ? item.operation : typeof item === "string" ? item : "";
    if (operation) selected.add(operation);
  }
  const labels = [...publicCapabilityOrder.filter(operation => selected.has(operation)), ...[...selected].filter(operation => !publicCapabilityOrder.includes(operation))].map(operation => t(publicCapabilityLabels[operation] || operation));
  return labels.length ? <span>{labels.join("、")}</span> : <span className="text-ink-mute">—</span>;
}

function PublicModelSwitch({ row, operatorID }: { row: Entity; operatorID: string }) {
  const { t } = useI18n();
  const saved = row.values.enabled === true;
  const [pending, setPending] = useState<boolean>();
  const open = pending ?? saved;
  const routed = row.values.route_configured === true;
  const blocked = !open && !routed;
  const command = useCommand(`/api/v1/operators/${encodeURIComponent(operatorID)}/catalog/${encodeURIComponent(row.id)}/availability`, CommandResultSchema);
  const message = command.error instanceof Error ? command.error.message : "";
  useEffect(() => { setPending(undefined); }, [saved, row.version]);
  return <div className="flex min-w-0 flex-col items-start gap-1">
    <button type="button" role="switch" aria-checked={open} aria-label={t("开放模型")} disabled={blocked || command.busy} title={blocked ? t("还没有配置路由，不能开放") : undefined} onClick={() => { const next = !open; setPending(next); void command.run({ enabled: next, expected_version: row.version ?? 0 }).then(result => { if (!result) setPending(undefined); }); }} className={`relative h-6 w-11 shrink-0 rounded-full transition-colors disabled:cursor-not-allowed disabled:opacity-40 ${open ? "bg-brand" : "bg-hairline"}`}>
      <span aria-hidden className={`absolute top-0.5 left-0.5 size-5 rounded-full bg-white shadow transition-transform ${open ? "translate-x-5" : ""}`} />
    </button>
    {blocked && <span className="max-w-40 text-xs leading-5 text-ink-mute">{t("还没有配置路由，不能开放")}</span>}
    {!!message && <span role="alert" className="max-w-48 text-xs leading-5 text-danger">{t(message)}</span>}
  </div>;
}

type SupplierModelSort = { key: SupplierModelSortKey; direction: "asc" | "desc"; change: (key: SupplierModelSortKey) => void };
export function ResourceCollection({ page, operatorID, resource, customer = false, embedded = false, layout = "table", onInspect, toolbar, initialValues, actionsOnly = false, inspectionLinks, businessView, supplierModelSort, supplierModelPagination, routingPoolID,preserveDetails=false }: ResourceOptions & { preserveDetails?: boolean; page: ResourcePage; supplierModelSort?: SupplierModelSort; supplierModelPagination?: ReactNode; toolbar?: ReactNode; initialValues?: Record<string, JSONValue>; actionsOnly?: boolean; routingPoolID?: string }) {
  const { t, locale } = useI18n();
  const { session } = useProduct();
  const workspace = session?.kind === "staff" ? session.workspaces.find(item => item.operator.id === operatorID) : undefined;
  const [selection, setSelection] = useState<{operation:Operation;row?:Entity}>();
  const [blocked, setBlocked] = useState(false), [invoiceID, setInvoiceID] = useState(""), [inspectedRow, setFacts] = useState<Entity>();
  const [recordKind, setRecordKind] = useState("");
  const [deletedCredential, setDeletedCredential] = useState<string>();
  const resourceName = resource.split("/")[0];
  // "record" can scope the entire server-side list. "detail" selects one
  // row in that list without changing its cursor, status or audit window.
  const [detail,openDetail]=useListRecord("detail");
  const canLink=preserveDetails&&!["ledger","customers","catalog","providers","branding","channel-themes","domains","jobs","business-status","notifications"].includes(resourceName);
  useDrawerScroll(canLink,"detail");
  const facts = canLink ? page.items.find(row=>row.id===detail) : inspectedRow;
  const closeFacts=()=>canLink?openDetail():setFacts(undefined);
  if (resourceName === "ledger") return <LedgerCollection operatorID={operatorID} page={page} view={businessView || "accounts"} toolbar={toolbar} />;
  const canOperate = (operation: Operation) => canRunOperatorAction(workspace,operation.path) && (!operation.permission || !!workspace?.permissions.includes("*") || !!workspace?.permissions.includes(operation.permission));
  const operations=page.operations.filter(canOperate);
  const primaryOperations=operations.filter(op=>!(resourceName==="catalog" && op.name==="save"));
  const editable = editableOperations[resourceName];
  const editOperation = editable && operations.find(operation => operation.name === editable.name);
  const rowOperations = (row: Entity, details = false) => page.row_operations.filter(operation => {
    if ((!details && operation.detail_only) || resourceName === "domains" && operation.name === "verify" || !canOperate(operation)) return false;
    if (operation.name === "delete_credential") {
      return resourceName === "providers" && canReadResource(workspace, resourceName) && row.values.record_kind === "credential"
        && row.allowed_actions?.includes(operation.name);
    }
    return !row.allowed_actions || row.allowed_actions.includes(operation.name);
  });
  const closeOperation = () => { if (!blocked) setSelection(undefined); };
  const selectOperation = (operation: Operation, row?: Entity) => setSelection({ operation, row: row || (currentRecordOperations[resourceName]?.includes(operation.name) ? page.items[0] : undefined) });
  let formOperation = selection?.operation;
  const deletingCredential = formOperation?.name === "delete_credential";
  const lockedValues=initialValues;
  const savedValues: Record<string, JSONValue> = selection?.row && ["branding", "channel-themes"].includes(resourceName) ? { values: selection.row.values } : {};
  const scope = operatorID ? `/api/v1/operators/${encodeURIComponent(operatorID)}` : "/api/v1/me";
  const inspect = (row: Entity) => onInspect && ["customers", "orders"].includes(resourceName) ? onInspect(resourceName, row) : canLink ? openDetail(row.id) : setFacts(row);
  const showInspect = !["catalog", "providers", "branding", "channel-themes", "domains", "jobs"].includes(resourceName);
  const inspectLabel = resourceName === "customers" ? t("客户工作台") : resourceName === "orders" ? t("查看并办理") : t("查看详情");
  const kinds = [...new Set(page.items.map(row => row.values.record_kind).filter((value): value is string => typeof value === "string"))];
  const rows = recordKind ? page.items.filter(row=>row.values.record_kind===recordKind) : page.items;
  const columnsFor = (items: Entity[], sortable = false) => page.columns.filter(({ key }) => {
    if (!resourceColumnVisible(key, resourceName) || ["id", "status", "name", "display_name", "record_kind"].includes(key)) return false;
    return sortable && isSupplierModelSortKey(key) || items.some(row =>
      hasResourceValue(row.values[key]) || resourceName === "providers" && (key === "key_preview" || key === "effective_base_url" && row.values.record_kind === "supplier_model"));
  });
  const populatedColumns = columnsFor(rows);
  const identity = (row: Entity) => <div className="min-w-32"><p className="font-medium">{recordTitle(row, resourceName, locale)}</p>{row.presentation?.subtitle && <p className="mt-1 text-xs text-ink-mute">{row.presentation.subtitle}</p>}</div>;
  const renderValue = (row: Entity, column: ResourcePage["columns"][number]) => {
    if (resourceName === "catalog" && column.key === "capabilities") return <PublicModelCapabilities value={row.values.capabilities} />;
    if (resourceName === "catalog" && column.key === "enabled" && operatorID) return <PublicModelSwitch row={row} operatorID={operatorID} />;
    if (resourceName === "providers" && (column.key === "effective_base_url" || column.key === "key_preview")) {
      const value = row.values[column.key];
      return <div className={column.key === "effective_base_url" ? "min-w-36 max-w-64" : undefined}>
        {typeof value === "string" && value ? <code className="whitespace-pre-line break-all text-xs">{value}</code> : <span className="text-ink-mute">—</span>}
        {column.key === "effective_base_url" && row.values.credential_mismatch === true && <p className="mt-1 text-xs text-hold">{t("与凭据地址不匹配")}</p>}
      </div>;
    }
    const value = <ResourceValue value={readableResourceValue(row, column.key, locale)} kind={column.kind} field={column.key} currency={recordCurrency(row)} />;
    if (resourceName === "customers" && column.key === "email" && row.values.email && row.values.email_verified === false) {
      return <div>{value}<p className="mt-1 text-xs text-ink-mute">{t("未核验的联系邮箱")}</p></div>;
    }
    return value;
  };
  const statusColumn = {
    label: t("状态"),
    cell: (row: Entity) => row.status ? <Status value={row.status} labels={recordStatusLabels(resourceName)} /> : <span>—</span>,
  };
  const sortableColumn = (key: string, sortable?: boolean): TableColumnSort | undefined => {
    if (!sortable || !supplierModelSort || !isSupplierModelSortKey(key)) return undefined;
    return {
      direction: supplierModelSort.key === key ? supplierModelSort.direction === "asc" ? "ascending" : "descending" : undefined,
      change: () => supplierModelSort.change(key),
    };
  };
  const renderTable = (items: Entity[], sortable = false) => resourceName === "jobs" ? <Table rows={items} getID={row => row.id} emptyTitle="当前没有后台任务异常" empty={t("需要人工关注的失败任务会显示在这里，恢复成功后自动移除。")} columns={[
    { label: "任务名称", cell: row => <span className="font-medium">{recordTitle(row, resourceName, locale)}</span> },
    { label: "影响对象", cell: row => row.values.impact_name ? String(row.values.impact_name) : t(String(row.values.impact_scope || "关联业务")) },
    { label: "失败原因", cell: row => <p className="min-w-48 max-w-md text-sm leading-6">{t(String(row.values.failure_reason || ""))}</p> },
    { label: "最近失败时间", cell: row => <When value={String(row.values.last_failed_at)} /> },
    { label: "操作", cell: row => row.values.recovery_note ? <span className="text-sm text-ink-secondary">{t(String(row.values.recovery_note))}</span> : actions(row) },
  ]} /> : resourceName === "supplier-costs" ? <Table rows={items} getID={row => row.id} columns={[
    {label:"供应商与期间",cell:row=><div className="min-w-48 max-w-72"><p className="font-medium">{String(row.values.provider_name || "")}</p><p className="mt-2 text-xs text-ink-mute"><When value={String(row.values.starts_at)} /> — <When value={String(row.values.ends_at)} /></p>{row.values.note && <p className="mt-2 line-clamp-2 text-xs leading-5 text-ink-secondary">{String(row.values.note)}</p>}</div>},
    {label:t("供应商实际账单"),align:"right",cell:(row:Entity)=><Money value={String(row.values.amount || "0")} unit={String(row.values.currency || "")} />},
    {label:t("登记时间"),cell:row=><When value={String(row.values.created_at)} />},
    {label:"办理",cell:row=><div className="min-w-28">{actions(row)}</div>},
  ]} /> : <Table rows={items} getID={row => row.id} empty="当前筛选下没有记录。" columns={[
    { label: "名称与事项", cell: identity, sort: sortableColumn("name", sortable) },
    ...columnsFor(items, sortable).filter(column => column.key !== "state").map(column => ({ label: column.label, sort: sortableColumn(column.key, sortable), help: businessFieldHelp(`${resourceName}.${column.key}`, column.help), align: ["money", "atg", "decimal"].includes(column.kind) ? "right" as const : undefined, cell: (row: Entity) => renderValue(row, column) })),
    statusColumn,
    { label: t("办理"), cell: (row: Entity) => actions(row) },
  ]} />;
  const actions = (row: Entity) => <div className="flex flex-wrap items-center gap-1 text-brand-emphasis">
    {showInspect && (inspectionLinks && operatorID && ["customers", "orders"].includes(resourceName) ? <Button asChild variant="ghost" size="sm"><Link href={subjectURL(operatorID, resourceName, row.id, typeof window !== "undefined" ? window.location.pathname + window.location.search : undefined)} onClick={event => { if (onInspect && !event.ctrlKey && !event.metaKey && !event.shiftKey && event.button === 0) { event.preventDefault(); inspect(row); } }}>{inspectLabel}<ArrowUpRight size={13} aria-hidden className="ml-1" /></Link></Button> : <Button type="button" variant="ghost" size="sm" onClick={() => inspect(row)}>{inspectLabel}<ArrowUpRight size={13} aria-hidden className="ml-1" /></Button>)}{editOperation && (!row.allowed_actions || row.allowed_actions.includes(editOperation.name)) && <Button type="button" variant="ghost" size="sm" onClick={() => selectOperation({ ...editOperation, label: editable.label }, row)}>{t(editable.label)}
    </Button>}{rowOperations(row).map(operation => <Button key={operation.name} type="button" variant="ghost" size="sm" className={operation.name === "delete_credential" ? "text-danger hover:text-danger" : undefined} onClick={() => selectOperation(operation, row)}>{t(operation.label)}
    </Button>)}{(customer || resourceName === "procurement-invoices") && ["invoices", "procurement-invoices"].includes(resourceName) && ["issued", "review_required", "voided"].includes(row.status || "") && <Button type="button" variant="ghost" size="sm" onClick={() => setInvoiceID(row.id)}>{t("文件与下载")}</Button>}
  </div>;
  const heading = !embedded && <Heading
    title={page.title === resourceName ? resourceLabel(resourceName) : page.title}
    description={resourceName === "business-status" ? undefined : page.description} />;
  if (resourceName === "business-status" && operatorID) return <>{heading}<BusinessSettings operatorID={operatorID} row={page.items[0]} /></>;
  return <>
    {heading}
    {page.summary && resourceName !== "bifrost" && resourceName !== "invoices" && <div className="mb-6 grid gap-4 sm:grid-cols-2 xl:grid-cols-3">{page.summary.map((item, index) => <div key={index}>{resourceName === "procurement-invoices" ? <Card><p className="font-medium">{item.label}</p><p className="mt-2 text-sm leading-6 text-ink-secondary">{t(item.value)}</p>{item.detail && <p className="mt-2 text-sm leading-6">{t(item.detail)}</p>}</Card> : <Stat {...item} detail={undefined} help={item.detail} />}</div>)}
    </div>}
    {page.availability?.filter(item => !item.enabled).map(item => <div key={item.capability} className="mb-4">
      <Notice>{t(item.reason || "相应业务暂未开放")}{item.next_action && <p>{t(item.next_action)}
      </p>}
      </Notice>
    </div>)}
    {resourceName !== "providers" && (toolbar || primaryOperations.length > 0) && <div className="th-toolbar">{toolbar}
      <div className="flex flex-wrap items-center gap-2">{primaryOperations.map((operation, index) => resourceName === "mail" && operation.name === "test" ? <MailTestButton key={operation.name} path={operation.path} /> : <Button key={operation.name} type="button" variant={index === 0 && operation.name !== "instructions" ? "default" : "outline"} onClick={() => selectOperation(operation)}>{t(operation.label)}
      </Button>)}
      </div>
    </div>}
    {resourceName === "providers" && toolbar && <div className="th-toolbar">{toolbar}</div>}
    {deletedCredential !== undefined && <div className="mb-5" role="status"><Notice>{t("已删除供应商密钥 {name}。", { name: deletedCredential })}</Notice></div>}
    {kinds.length > 1 && resourceName!=="providers" && <div className="mb-5 flex flex-wrap items-center gap-2 text-xs text-ink-mute">
      <SlidersHorizontal size={14} aria-hidden />
      <span>{t("本页类型")}</span>{["", ...kinds].map(kind => <Button key={kind} size="sm" variant={recordKind === kind ? "default" : "ghost"} onClick={() => setRecordKind(kind)}>{kind ? recordKindLabel(kind, locale) : t("全部")}
      </Button>)}
    </div>}
    {actionsOnly ? <div className="flex flex-wrap gap-2">{rows.flatMap(row => rowOperations(row).map(operation => <Button key={`${row.id}:${operation.name}`} type="button" variant="outline" onClick={() => setSelection({ operation, row })}>{t(operation.label)}
    </Button>))}
    </div> : resourceName==="bifrost" ? <ExternalSources page={page} actions={rowOperations} open={selectOperation}/> : ["branding","channel-themes","domains"].includes(resourceName) ? <div className="space-y-5">{rows.map(row => resourceName === "domains" ? <DomainCard key={row.id} row={row} verify={page.row_operations.find(operation=>operation.name==="verify"&&canOperate(operation))}>{actions(row)}</DomainCard> : <AppearanceCard key={row.id} row={row}>{actions(row)}</AppearanceCard>)}{!rows.length && <Empty>{t("尚未登记域名。")}</Empty>}</div> : resourceName === "providers" ? <div className="space-y-10">
      {([
        ["credential", "供应商密钥", "密钥加密保存，页面不再显示原文。更换时留空表示继续用原来的密钥。"],
        ["supplier_model", "供应商模型", "核对供应商地址、协议和实际调用名。"],
      ] as const).map(([kind, title, detail]) => {
        const modelSection = kind === "supplier_model";
        return <section key={kind} aria-label={t(title)}>
          <div className="mb-4 flex flex-wrap items-end justify-between gap-3">
            <div><h2 className="text-lg font-semibold">{t(title)}</h2><p className="mt-1 max-w-3xl text-sm leading-6 text-ink-mute">{t(detail)}</p></div>
          </div>
          {renderTable(page.items.filter(row => row.values.record_kind === kind), modelSection && !!supplierModelSort)}
          {modelSection && supplierModelPagination}
        </section>;
      })}
    </div> : resourceName === "notifications" && operatorID ? <OperatorNotificationGroups operatorID={operatorID} page={{ ...page, items: rows }} showEvents={recordKind !== "personal"} /> : layout === "cards" ? <div className="grid gap-4 xl:grid-cols-2">{rows.map(row => <Card key={row.id} className="min-w-0">
      <div className="mb-5 flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <h3 className="text-base font-semibold">{recordTitle(row, resourceName, locale)}
          </h3>
          {row.presentation?.subtitle && <p className="mt-1 text-xs text-ink-mute">{row.presentation.subtitle}</p>}
        </div>{row.status && <Status value={row.status} labels={recordStatusLabels(resourceName)} />}
      </div>
      <dl className="mb-5 grid gap-x-5 gap-y-4 sm:grid-cols-2">{populatedColumns.filter(column => hasResourceValue(row.values[column.key])).slice(0, 6).map(column => <div key={column.key} className="min-w-0">
        <dt className="mb-1 text-xs text-ink-mute">{t(column.label)}{businessFieldHelp(`${resourceName}.${column.key}`, column.help) && <FieldHelp title={t(column.label)}>{t(businessFieldHelp(`${resourceName}.${column.key}`, column.help)!)}</FieldHelp>}
        </dt>
        <dd className="min-w-0 text-sm">
          <ResourceValue value={readableResourceValue(row, column.key, locale)} kind={column.kind} field={column.key} currency={recordCurrency(row)} />
        </dd>
      </div>)}
      </dl>{actions(row)}
    </Card>)}{!rows.length && <div className="xl:col-span-2">
      <Empty>{t("当前筛选下没有记录。")}</Empty>
    </div>}
    </div> : renderTable(rows)}
    {selection && formOperation && <OperatorPanel title={t(formOperation.label)} description={deletingCredential ? t("请核对这把密钥和删除影响。") : selection.row ? recordTitle(selection.row, resourceName, locale) : customer ? t("在当前客户范围内办理") : t("在当前经营范围内办理")} open blocked={blocked} close={closeOperation}>
      {selection.row && !customer && /\/invoices\/\{id\}\/register$/.test(selection.operation.path) && <InvoiceFiles embedded scope={selection.operation.path.replace(/\/\{id\}\/register$/, "")} invoiceID={selection.row.id} upload={selection.operation.name === "register"} />}
      {deletingCredential ? selection.row && <SupplierCredentialDeleteForm key={selection.row.id} operation={formOperation} row={selection.row} onBlockedChange={setBlocked} onCancel={() => setSelection(undefined)}
        onDeleted={name => { setDeletedCredential(name); setBlocked(false); setSelection(undefined); }} />
        : resourceName === "catalog" && formOperation.name === "save" && operatorID && selection.row
        ? <PublicModelCapabilityForm operatorID={operatorID} model={selection.row} onBlockedChange={setBlocked} />
        : resourceName === "jobs" && operatorID && selection.row ? <TaskRecoveryForm operatorID={operatorID} row={selection.row} operation={formOperation} onBlockedChange={setBlocked} onComplete={() => { setBlocked(false); setSelection(undefined); }} /> : formOperation.name === "theme" && operatorID && selection.row ? <AppearanceForm key={selection.row.id} operation={formOperation} row={selection.row} operatorID={operatorID} onBlockedChange={setBlocked} /> : <OperationForm key={`${formOperation.name}:${selection.row?.id || "new"}`} operation={formOperation} row={selection.row} operatorID={operatorID} routingPoolID={routingPoolID} embedded initialValues={{ ...savedValues, ...lockedValues }} lockedFields={Object.keys(lockedValues || {})} onBlockedChange={setBlocked} onAbandon={() => setSelection(undefined)} />}
    </OperatorPanel>}
    {invoiceID && <InvoiceFiles scope={`${scope}/${resourceName}`} invoiceID={invoiceID} upload={!customer && resourceName === "invoices"} close={() => setInvoiceID("")} />}
    {canLink && detail && !facts && <OperatorPanel open title={t("查看详情")} description={t("记录 {id}", { id: detail })} close={closeFacts}>
      <Empty>{t("此记录不在当前列表中，请关闭详情后重新查询。")}</Empty>
    </OperatorPanel>}
    {facts && !selection && <OperatorPanel open title={recordTitle(facts, resourceName, locale)} description={t("记录 {id}", { id: facts.id })} close={closeFacts}>
      <div className="mb-5 space-y-3"><OriginalRecordID id={facts.id} />{facts.status && <Status value={facts.status} labels={recordStatusLabels(resourceName)} />}
      </div>
      <dl className="grid gap-5 sm:grid-cols-2">{page.columns.filter(column => column.key !== "id" && (column.key === "status" || hasResourceValue(facts.values[column.key]))).map(column => <div key={column.key} className="min-w-0">
        <dt className="mb-2 text-xs text-ink-mute">{t(column.label)}{businessFieldHelp(`${resourceName}.${column.key}`, column.help) && <FieldHelp title={t(column.label)}>{t(businessFieldHelp(`${resourceName}.${column.key}`, column.help)!)}</FieldHelp>}
        </dt>
        <dd>
          <ResourceValue value={column.key === "status" ? facts.status : readableResourceValue(facts, column.key, locale)} kind={column.kind} field={column.key} currency={recordCurrency(facts)} />
        </dd>
      </div>)}
      </dl>
      {resourceName==="requests" && operatorID && session?.kind==="staff" && workspace?.permissions.includes("catalog.manage") && <RequestAttempts operatorID={operatorID} id={facts.id} />}
      <SettingHistory value={facts.values.change_history}/>
      {["invoices", "procurement-invoices"].includes(resourceName) && <InvoiceFiles embedded scope={`${scope}/${resourceName}`} invoiceID={facts.id} upload={false} />}
      <details className="mt-7 border-t border-hairline pt-5">
        <summary className="cursor-pointer text-sm text-brand-emphasis">{t("完整保存记录与证据")}</summary>
        <div className="mt-4">
          <FinanceEvidenceLinks value={facts.values} operatorID={operatorID} />
          <ReadFacts value={facts.values}/>
        </div>
      </details>
      <div className="mt-6 flex flex-wrap gap-2">{rowOperations(facts, true).map(operation => <Button key={operation.name} variant="outline" onClick={() => { if (!canLink) setFacts(undefined); setSelection({ operation, row: facts }); }}>{t(operation.label)}
      </Button>)}
      </div>
    </OperatorPanel>}
  </>;
}

function OriginalRecordID({ id }: { id: string }) {
  const { t } = useI18n();
  const [copied, setCopied] = useState(false);
  return <div className="flex flex-wrap items-center gap-2 text-xs"><span className="text-ink-mute">{t("原始记录编号")}</span><code className="break-all">{id}</code><Button type="button" variant="outline" size="sm" onClick={async () => { try { await navigator.clipboard.writeText(id); setCopied(true); } catch { setCopied(false); } }}>{t(copied ? "已复制" : "复制编号")}</Button></div>;
}

export function OperatorPage({ title, description, close, children, onBlockedChange }: { title: string; description: string; close: () => void; children: ReactNode; onBlockedChange?: (blocked: boolean) => void }) {
  const { t } = useI18n();
  const [locks, setLocks] = useState<Set<string>>(() => new Set());
  const updateLock = useCallback((id: string, locked: boolean) => setLocks(current => { const next = new Set(current); if (locked) next.add(id); else next.delete(id); return next; }), []);
  const locked = locks.size > 0;
  const navigationBlocked = useNavigationBlock(locked);
  useEffect(() => { onBlockedChange?.(locked); }, [locked, onBlockedChange]);
  return <PanelLockContext.Provider value={updateLock}><div><div className="mb-5 flex items-center justify-between gap-3"><Button variant="outline" disabled={locked} onClick={close}>{t("返回原列表与筛选")}</Button><LanguageControl /></div><Heading title={title} description={description} />{navigationBlocked && <div className="mb-5"><Notice>{t("本次办理尚未取得确定结果，请保持此面板并重试原操作；确认完成后再离开。")}</Notice></div>}{children}</div></PanelLockContext.Provider>;
}

function hasResourceValue(value: JSONValue | undefined) { return value !== undefined && value !== null && value !== "" && (!Array.isArray(value) || value.length > 0); }
export function OperatorPanel({ title, description, open, close, blocked = false, compactHeader = false, children, onBlockedChange, onEscape }: {
  title: string;
  description: string;
  open: boolean;
  close: () => void;
  blocked?: boolean;
  compactHeader?: boolean;
  children: ReactNode;
  onBlockedChange?: (blocked: boolean) => void;
  onEscape?: () => void;
}) {
  const { t } = useI18n();
  const titleRef = useRef<HTMLHeadingElement>(null);
  const [childLocks, setChildLocks] = useState<Set<string>>(() => new Set());
  const updateLock = useCallback((id: string, locked: boolean) => setChildLocks(current => {
    if (current.has(id) === locked) return current;
    const next = new Set(current);
    if (locked) next.add(id); else next.delete(id);
    return next;
  }), []);
  const locked = blocked || childLocks.size > 0;
  const navigationBlocked = useNavigationBlock(locked);
  useParentPanelLock(locked);
  useEffect(() => { onBlockedChange?.(locked); }, [locked, onBlockedChange]);
  return <PanelLockContext.Provider value={updateLock}><Dialog.Root open={open} onOpenChange={value => { if (!value && !locked) close(); }}>
    <Dialog.Portal>
      <Dialog.Overlay className="fixed inset-0 z-40 bg-scrim backdrop-blur-[3px]" />
      <Dialog.Content className={`th-operation-panel fixed inset-y-0 right-0 z-50 w-full overflow-y-auto border-l border-hairline focus:outline-none sm:max-w-4xl ${compactHeader ? "px-5 pb-5 sm:px-8 sm:pb-8" : "p-5 sm:p-8"}`}
        onOpenAutoFocus={event => {
          if (compactHeader && titleRef.current) {
            event.preventDefault();
            const panel = titleRef.current.closest('[role="dialog"]');
            const initialField = panel?.querySelector<HTMLElement>("[data-pool-view-autofocus]");
            (initialField ?? titleRef.current).focus({ preventScroll: true });
          }
        }}
        onEscapeKeyDown={event => {
          if (locked || (event.target instanceof Element && event.target.hasAttribute("data-record-picker-escape"))) {
            event.preventDefault();
          } else if (onEscape) {
            event.preventDefault();
            onEscape();
          }
        }}
        onPointerDownOutside={event => { if (locked || recordPickerEvent(event)) event.preventDefault(); }} onInteractOutside={event => { if (locked || recordPickerEvent(event)) event.preventDefault(); }}>
        <div className={compactHeader ? "sticky top-0 z-10 -mx-5 mb-4 flex items-center justify-between gap-3 border-b border-hairline bg-canvas-raised px-5 py-3 sm:-mx-8 sm:px-8" : "mb-6 flex items-start justify-between gap-5 border-b border-hairline pb-5"}>
          <div className="min-w-0">
            <Dialog.Title ref={titleRef} tabIndex={compactHeader ? -1 : undefined} className={compactHeader ? "break-words text-xl font-semibold tracking-tight outline-none" : "text-2xl font-semibold tracking-tight"}>{title}
            </Dialog.Title>
            <Dialog.Description className={compactHeader ? (description ? "mt-0.5 break-words text-sm text-ink-secondary" : "sr-only") : "mt-2 break-words text-sm leading-6 text-ink-mute"}>{description}
            </Dialog.Description>
          </div>
          <div className="flex shrink-0 items-center gap-1">
            <LanguageControl compact={compactHeader} />
          <Button variant="ghost" size="icon" aria-label={t("关闭办理面板")} disabled={locked} onClick={close}>
            <X size={20} />
          </Button>
          </div>
        </div>{navigationBlocked && <div className="mb-5"><Notice>{t("本次办理尚未取得确定结果，请保持此面板并重试原操作；确认完成后再离开。")}</Notice></div>}{children}
      </Dialog.Content>
    </Dialog.Portal>
  </Dialog.Root></PanelLockContext.Provider>;
}

function recordCurrency(row: Entity): string | undefined {
  if (typeof row.values.currency==="string" && row.values.currency) return row.values.currency;
  const snapshot = row.values.monetary_snapshot;
  return snapshot && typeof snapshot === "object" && !Array.isArray(snapshot) && typeof snapshot.currency === "string" ? snapshot.currency : undefined;
}

export function ResourceValue({ value, kind = "text", field, currency }: { value?: JSONValue; kind?: string; field?: string; currency?: string }) {
  const { t, locale } = useI18n();
  if (field === "unit" && value === "MONEY") return <span>{t("历史记账单位")}</span>;
  if (value === null || value === undefined) return <span className="text-ink-mute">—</span>;
  if (field === "record_kind" && typeof value === "string") return <span>{recordKindLabel(value, locale)}</span>;
  if (kind === "link" && typeof value === "string" && (value.startsWith("/manage/") || value.startsWith("/api/v1/operators/"))) return <a className="text-brand-emphasis underline" href={value}>{field === "contract_url" ? t("查看私有合同") : value.includes("download") || value.endsWith("/content") ? t("下载私有文件") : t("进入业务办理")}
  </a>;
  if (kind === "details" || typeof value === "object") return <details>
    <summary className="cursor-pointer text-brand-emphasis">{t("查看明细与证据")}</summary>
    <div className="mt-3">
      <ReadFacts value={value} />
    </div>
  </details>;
  if (kind === "money" || kind === "atg") return <Money value={String(value)} unit={kind === "money" ? currency || "—" : "ATG"} />;
  if (kind === "datetime" || typeof value === "string" && isFactDate(field, value)) return <When value={String(value)} />;
  if (kind === "status") return <Status value={String(value)} />;
  if (kind === "boolean") return <span className={value ? "text-success" : "text-ink-mute"}>{value ? t("已开启") : t("未开启")}
  </span>;
  return <span className="whitespace-pre-wrap break-words">{resourceValueText(value, field, locale)}
  </span>;
}

export function ReadFacts({ value, field }: { value: JSONValue; field?: string }) {
  const { t, locale } = useI18n();
  if (field === "unit" && value === "MONEY") return <span>{t("历史记账单位")}</span>;
  field = field ? normalizeFactKey(field) : undefined;
  if (value !== null && typeof value === "object") return <dl className="space-y-3">{Object.entries(value).map(([key, item]) => <div key={key} className="min-w-0 border-l border-hairline pl-3">
    <dt className="text-xs text-ink-mute">{factLabel(key, locale)}
    </dt>
    <dd className="mt-1 break-words text-xs leading-6">
      <ReadFacts value={item} field={key} />
    </dd>
  </div>)}
  </dl>;
  if (typeof value === "string" && isFactDate(field, value)) return <When value={value} />;
  return <span className="whitespace-pre-wrap">{typeof value === "boolean" ? value ? t("是") : t("否") : value === null ? t("未记录") : resourceValueText(value, field, locale)}
  </span>;
}

export function recordTitle(row: Entity, resource: string, locale: Locale = "zh") {
  if (["catalog", "pricing", "routes"].includes(resource) && typeof row.values.call_name === "string" && row.values.call_name) return row.values.call_name;
  if (resource === "jobs" && typeof row.values.name === "string") return translate(locale, row.values.name);
  if (row.presentation?.title) {
    const title = row.presentation.title, prefix = row.presentation.title_kind;
    return prefix && title.startsWith(prefix) ? translate(locale,prefix) + title.slice(prefix.length) : title;
  }
  for (const key of ["name", "display_name", "title", "filename", "hostname", "invoice_reference", "provider_receipt_id", "model", "provider", "kind", "record_kind", "purpose"]) {
    const value = row.values[key];
    if (typeof value === "string" && value) return key === "record_kind" ? recordKindLabel(value, locale) : ["kind", "purpose"].includes(key) ? resourceValueText(value, key, locale) : value;
  }
  return translate(locale, resourceLabel(resource));
}
function recordKindLabel(kind: string, locale: Locale = "zh") { return translate(locale, ({ personal: "发给我的通知", event: "通知事件", order: "订单", credential: "供应商密钥", supplier_model: "供应商模型" } as Record<string, string>)[kind] || kind); }
const factLabels: Record<string,string> = {
  customer:"客户",customer_id:"客户编号",order_id:"订单编号",provider:"供应商",currency:"币种",
  original_amount:"原币金额",paid_atg:"有偿购买价值",balance:"账面余额",held:"占用",purpose:"用途",unit:"单位",
  created_at:"创建时间",paid_at:"付款时间",completed_at:"完成时间",expires_at:"到期时间",evidence:"依据",
  status:"状态",state:"状态",commission_atg:"ATG 佣金",threshold_atg:"KOL 达标门槛",amount_atg:"ATG 数量",
};

const editableOperations: Record<string, { name: string; label: string }> = { catalog: {name:"save",label:"编辑模型"},routes:{name:"save",label:"编辑路由"} };
const currentRecordOperations: Record<string,string[]> = {branding:["theme"],"channel-themes":["theme"]};

// Only system enum fields are translated; business names and evidence stay verbatim.
export function resourceValueText(value: JSONValue | undefined, field: string | undefined, locale: Locale): string {
  if (typeof value === "boolean") return translate(locale, value ? "是" : "否");
  if (typeof value !== "string") return String(value ?? "—");
  if (field === "record_kind") return recordKindLabel(value, locale);
  if (field === "readiness_note") return value.split("、").map(part=>translate(locale,part)).join(locale==="zh"?"、":", ");
  if (field && ["mode_label", "configuration_note", "scope_label", "metric_name", "direction_name", "api_entry_note", "reserved_note", "payment_hold", "applicant_kind", "sync_note"].includes(field)) return translate(locale,value);
  if (field === "action") return translate(locale, ({registration:"注册",new_purchase:"新购",model_usage:"模型调用",activity:"营销活动",withdrawal:"佣金提现",customer_login:"登录",all_new_business:"所有新增业务"} as Record<string,string>)[value] || value);
  if (field && enumLabelsByField[field]?.[value]) return translate(locale, enumLabelsByField[field][value]);
  if (field && ["status", "state", "fee_status", "request_status"].includes(field)) return translate(locale, statusLabels[value] || value);
  if (field === "purpose" && value.startsWith("customer:atg:")) return `${translate(locale, "客户 ATG 权益")} · ${value.slice("customer:atg:".length)}`;
  if (field && ["status", "state", "fee_status", "kind", "purpose", "method", "mode", "metric", "type", "capability", "reason"].includes(field)) return translate(locale, systemValueLabels[value] || factLabels[value] || value);
  return value;
}
function normalizeFactKey(key: string): string {
  return key.replace(/([A-Z]+)([A-Z][a-z])/g, "$1_$2").replace(/([a-z0-9])([A-Z])/g, "$1_$2").toLowerCase();
}
export function factLabel(key: string, locale: Locale): string {
  const normalized = normalizeFactKey(key);
  return translate(locale, factLabels[normalized] || savedFactLabels[normalized] || key);
}

const savedFactLabels: Record<string, string> = {
  applicant:"申请人", applicant_kind:"申请类型", issuer_name:"实际供货开票方", buyer_operator_id:"采购经营方",
  "name": "名称",
  "kind": "业务类型",
  "primary_color": "独立主色",
  "background_color": "独立背景",
  "logo_url": "独立Logo",
  "file": "Logo PNG/JPEG/WebP（不超过2MiB）",
  "id": "编号",
  "display_name": "显示名称",
  "identity": "事实身份",
  "capabilities": "验证能力",
  "enabled": "启用",
  "provider_id": "供应商",
  "secret": "供应商密钥",
  "expected_version": "当前版本（首次0）",
  "public_model_id": "公开模型",
  "provider": "协议",
  "model": "上游模型",
  "credential_id": "凭据引用",
  "priority": "优先级",
  "healthy": "健康",
  "routing.failure_threshold": "连续失败次数",
  "routing.unknown_usage_threshold": "用量无法核实次数",
  "routing.recovery_successes": "恢复所需成功次数",
  "routing.cooldown_seconds": "故障暂停时长（秒）",
  "resource_id": "模型/资源",
  "effective_at": "计划生效",
  "announced_at": "实际通知",
  "applied_at": "实际应用",
  "error_code": "待复核原因",
  "prices": "精确组件价格",
  "required": "已承诺服务所需覆盖 ATG",
  "pending": "待交付所需覆盖 ATG",
  "space": "剩余销售承载空间",
  "warning": "预警缓冲 ATG",
  "provider_case_id": "外部争议编号",
  "reason": "原因",
  "created_at": "登记时间",
  "evidence": "核实依据",
  "classification": "事实归类",
  "operator_name": "品牌经营方",
  "hostname": "域名",
  "tls_ready": "有效TLS",
  "provider_status": "域名供应商状态",
  "tls_status": "证书状态",
  "provider_instructions": "实际DNS步骤",
  "failure_reason": "失败原因",
  "checked_at": "检查时间",
  "target_operator_id": "目标品牌经营方",
  "filename": "原文件名",
  "content_type": "格式",
  "created_by": "创建人编号",
  "download_url": "授权下载",
  "record_kind": "记录类型",
  "buyer_id": "采购方编号",
  "supplier_id": "供货方编号",
  "action": "办理类型",
  "mode": "办理方式",
  "quantity": "采购库存 ATG",
  "period": "有效期",
  "timezone": "经营时区",
  "legal_name": "法定名称",
  "brand_name": "OEM品牌名称",
  "api_base_url": "OEM API入口",
  "direct_rate": "直接推荐分佣比例（0到1）",
  "indirect_rate": "间接推荐分佣比例（0到1）",
  "invitee_atg": "受邀人注册赠送 ATG",
  "inviter_atg": "邀请人注册赠送 ATG",
  "kol_cross_activity_limit": "KOL跨活动限制次数",
  "campaign_id": "现有活动编号（新建留空）",
  "starts_at": "开始时间",
  "ends_at": "结束时间",
  "feature": "营业项目",
  "evidence_reference": "检查及授权依据",
  "text_color": "文字色（留空继承）",
  "recipient_id": "本经营范围收件人编号",
  "category": "通知类别",
  "severity": "级别",
  "title": "标题",
  "body": "内容",
  "reference": "业务关联依据",
  "owner_id": "限定主体编号（留空当前范围）",
  "from": "起始时间",
  "to": "截至时间",
  "verification_evidence": "收款说明或凭证（可选）",
  "paid_at": "真实付款时刻",
  "observed_at": "核实时刻",
  "issuer_id": "原始开票经营方",
  "details.title": "发票抬头",
  "details.tax_id": "纳税识别号",
  "details.email": "接收邮箱",
  "details.address": "发票地址",
  "amount": "实际币种金额",
  "occurred_at": "实际发生时间",
  "operator_id": "经营方编号",
  "invoice_reference": "发票凭证编号",
  "host": "SMTP服务器",
  "port": "端口",
  "security": "传输安全",
  "password_set": "密码已配置",
  "available": "通过配置预检",
  "source": "配置来源",
  "username": "SMTP认证用户名",
  "password": "新密码（留空保留）",
  "grant_id": "独立权益来源",
  "value": "精确值",
  "notification_id": "通知",
  "attempts": "尝试次数",
  "next_attempt_at": "下次尝试",
  "domain": "领域",
  "expected": "应有",
  "actual": "实际",
  "adjustment": "真实冲正/修复记录",
  "row_count": "记录数",
  "party_kind": "办理对象",
  "maximum_ratio": "最高原收款比例（0到1）",
  "valid_until": "报价截止时间",
  "consent_reference": "独立自动付款授权凭证",
  "result": "执行方已核实终态",
  "verified_at": "真实核实时刻",
  "money": "已实际收到原币",
  "history": "已封存授权历史",
  "decision": "审核决定",
  "configuration": "配置 JSON",
  "total": "总额",
  "consumed": "已消费",
  "expired": "已过期",
  "cancelled": "已取消",
  "email": "邮箱",
  "brand_id": "品牌身份范围",
  "current_password": "当前密码",
  "new_email": "新邮箱",
  "waiver_evidence": "本人明确放弃购买与赠送ATG的确认",
  "registered_at": "注册时间",
  "Currency": "币种",
  "Source": "来源依据",
  "ExpiresAt": "有效截止",
  "release_blocked": "可疑审查：暂缓解冻与新使用",
  "merchant_campaign_id": "经营方活动",
  "kol_campaign_id": "KOL活动",
  "registration": "注册",
  "new_purchase": "新购",
  "model_usage": "调用",
  "activity": "营销",
  "settlement": "结算",
  "staff_id": "人员编号",
  "role": "角色",
  "scope_kind": "范围",
  "scope_id": "主体",
  "explanation": "对客户说明",
  "review_due_at": "复核到期",
  "subject_id": "关联主体",
  "actor_id": "实际操作者",
  "before": "变更前记录",
  "after": "变更后记录",
  "data": "原始业务事实",
  "requested_by": "申请人",
  "workspace": "进入原业务复核",
  "estimate_atg": "预估占用",
  "actual_atg": "实际用量计价",
  "charged_atg": "实扣ATG",
  "supplier_model": "供应商模型",
  "accepted_at": "受理时间",
  "usage_deadline": "到期时间",
  "opened_at": "本次风险开始",
  "last_notified_at": "最近通知",
  "policy": "实际策略版本",
  "health": "候选路由健康与占用",
  "strategy": "选择策略",
  "grants": "自定义权限",
  "queue": "队列",
  "business_key": "业务操作编号",
  "max_attempts": "重试上限",
  "last_error": "上次错误",
  "available_at": "可执行时间",
  "until": "保护截止时间",
  "model_id": "公开模型",
  "operation": "调用类型",
  "net_charged_atg": "冲正后净扣费",
  "hop": "邀请层级",
  "account_id": "账户编号",
  "channel_id": "渠道编号",
  "brand_operator_id": "品牌经营方编号",
  "cost": "供应商成本",
  "version": "版本",
  "service_atg": "承接服务 ATG",
  "remaining": "剩余采购库存 ATG",
  "fingerprint": "记录指纹",
  "delivered_at": "交付时间",
  "coverage": "覆盖与责任计算",
  "procurement": "采购库存原始头寸",
  "customers": "完整客户范围",
  "assets": "资产明细",
  "type": "类型",
  "method": "合同作价方式",
  "subject": "主题",
  "snapshot": "原始快照",
  "source_id": "来源编号",
  "updated_by": "更新人编号",
  "updated_at": "更新时间",
};

const enumLabelsByField: Record<string, Record<string, string>> = {
  "domain": { ledger: "账本", commerce: "订单与交付", cooperation: "采购与供货" },
  "period": {
    "lifetime": "不限期",
    "month": "月",
    "quarter": "季",
    "year": "年"
  },
  "kind": {
    "account_balance": "余额",
    "account_held": "占用",
    "journal_balance": "借贷平衡",
    "supply": "供货采购",
    "oem": "独立OEM品牌",
    "channel": "同品牌渠道",
    "ledger": "账本",
    "requests": "请求",
    "procurement": "采购"
  },
  "feature": {
    "registration": "注册",
    "new_purchase": "新购",
    "model_usage": "模型调用",
    "activity": "营销活动",
    "settlement": "结算"
  },
  "category": {
    "mandatory": "必要业务通知",
    "usage": "用量提醒",
    "marketing": "已获授权营销"
  },
  "severity": {
    "info": "一般",
    "warning": "预警",
    "critical": "紧急"
  },
  "security": {
    "starttls": "STARTTLS",
    "tls": "TLS",
    "plain": "明文（仅隔离测试）"
  },
  "state": {
    "issued": "已开具",
    "rejected": "不予办理",
    "voided": "已作废"
  },
  "result": {
    "failed": "实际失败",
    "cancelled": "执行方已取消"
  },
  "status": {
    "active": "启用",
    "suspended": "停用",
    "terminated": "永久终止本人后续分佣，不可恢复"
  },
  "role": {
    "owner": "负责人",
    "operations": "运营",
    "finance": "财务",
    "support": "客服",
    "readonly": "只读",
    "custom": "明确自定义"
  },
  "scope_kind": {
    "operator": "本经营方",
    "brand": "本品牌（仅品牌负责人）",
    "customer": "当前服务归属客户"
  },
  "action": {
    "registration": "注册",
    "new_purchase": "新购",
    "model_usage": "模型调用",
    "activity": "营销活动",
    "withdrawal": "佣金提现",
    "customer_login": "登录",
    "all_new_business": "所有新增业务"
  },
  "strategy": {
    "priority": "固定优先级",
    "lowest_latency": "已验证最低延迟",
  }
};

const systemValueLabels: Record<string, string> = {
  "customer:atg":"客户 ATG 权益","customer:atg:external":"外部 ATG","customer:commission_atg":"ATG 佣金",
  "procurement:atg":"可售库存",grant:"权益发放",usage:"模型调用扣费",commission:"ATG 佣金",
  registration_gift:"注册赠送",manual_gift:"定向赠送",compensation:"服务补偿",
};

function isFactDate(field: string | undefined, value: string): boolean {
  const key = field ? normalizeFactKey(field) : "";
  return /(?:_at|_from|_until)$/.test(key) || ["from", "to", "date", "timestamp"].includes(key) ? /^\d{4}-\d{2}-\d{2}T/.test(value) : false;
}
