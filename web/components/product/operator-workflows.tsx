"use client";
import { useI18n } from "@/components/i18n";

import Link from "next/link";
import { useEffect,useState,type ComponentType,type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { z } from "zod";
import { ArrowRight } from "lucide-react";
import { request } from "@/lib/api-client";
import { EntitySchema,OperationSchema,ResourcePageSchema,SignedDecimal,type Entity } from "@/lib/contracts";
import { canReadResource,operatorResourcePath,resourceLabel } from "@/lib/navigation";
import { useProduct } from "./context";
import { ResourceCollection,ResourceScreen,OperatorPanel,OperatorPage,ReadFacts } from "./operator-resources";
import { Heading,Empty,ErrorPanel,Loading,Notice,Stat,Status,When } from "./shared";
import { Card } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { subjectURL,subjectReturnURL } from "./operator-list-state";
import { GiftDrawer } from "./atg-marketing";
import { SupplierModelSetup } from "./supplier-model-setup";
import { ModelPoolWorkspace } from "./model-pool-workspace";
import { ChannelInvitationCard } from "./channel-invitation";
import { OperatorInvoicesScreen } from "./operator-invoices";
import { CustomerContextFilters,emptyCustomerContextFilters,type CustomerContextFilterValues } from "./customer-context-filters";
import { resourceViewerKey } from "./resource-page-query";

export function OperatorWorkflowScreen({ operatorID, resource, record }: { operatorID: string; resource: string; record?: string }) {
  const { t } = useI18n();
  const [subject, setSubject] = useState<{ resource: "customers"; row: Entity } | undefined>(() => record && resource === "customers" ? { resource, row: { id: record, values: {} } } : undefined);
  const { session } = useProduct();
  const workspace = session?.kind === "staff" ? session.workspaces.find(item => item.operator.id === operatorID) : undefined;
  useEffect(() => { setSubject(record && resource === "customers" ? { resource, row: { id: record, values: {} } } : undefined); }, [record, resource]);
  useEffect(() => { const restore = () => { const id = new URLSearchParams(window.location.search).get("record"); setSubject(id && resource === "customers" ? { resource, row: { id, values: {} } } : undefined); }; window.addEventListener("popstate", restore); return () => window.removeEventListener("popstate", restore); }, [resource]);
  if (resource === "invoices" || resource === "procurement-invoices") return <OperatorInvoicesScreen operatorID={operatorID} received={resource === "procurement-invoices"} />;
  if (!canReadResource(workspace, resource)) return <Empty title={t("没有查看权限")}>{t("此页面需要当前经营方明确授予相应权限。")}</Empty>;
  if (resource === "pricing" || !record && (resource === "catalog" || resource === "routes")) {
    return <ModelPoolWorkspace key={`${operatorID}:${resource}:${record || ""}`} operatorID={operatorID} resource={resource} pricingRecord={resource === "pricing" ? record : undefined} />;
  }
  const close = () => { const target = subjectReturnURL(operatorID, resource); if (target.split("?")[0] === window.location.pathname && !new URL(target, window.location.origin).searchParams.has("record")) { window.history.pushState(window.history.state, "", target); setSubject(undefined); } else { window.location.assign(target); } };
  return <>
    <div hidden={!!subject}>
    {["providers","customers"].includes(resource) && <Heading title={t(resourceLabel(resource))}/>}
      {resource === "providers" && workspace?.operator.kind === "platform" && session?.kind === "staff" && (workspace.permissions.includes("*") || workspace.permissions.includes("catalog.manage")) &&
        <SupplierModelSetup key={operatorID} operatorID={operatorID} />}
      {resource === "customers" && <ChannelInvitationCard operatorID={operatorID} />}
      <ResourceScreen key={`${operatorID}:${resource}`} operatorID={operatorID} resource={resource} record={resource === "customers" ? undefined : record} embedded={["providers","customers"].includes(resource)} inspectionLinks onInspect={(name, row) => { if (name === "customers") { const returnTo = window.location.pathname + window.location.search; window.history.pushState(window.history.state, "", subjectURL(operatorID, name, row.id, returnTo)); setSubject({ resource: name, row }); } }} />
    </div>
    {subject && <OperatorSubjectContent key={`${subject.resource}:${subject.row.id}`} operatorID={operatorID} resource={subject.resource} row={subject.row} close={close} fullPage />}
  </>;
}

export function OperatorOverview({ operatorID }: { operatorID: string }) {
  const { t } = useI18n();
  const { session } = useProduct();
  const workspace = session?.kind === "staff" ? session.workspaces.find(item => item.operator.id === operatorID) : undefined;
  const isPlatform = workspace?.operator.kind === "platform";
  const overview=useQuery({queryKey:["operator-home",operatorID,"overview",resourceViewerKey(session,workspace)],queryFn:({signal})=>request(`/api/v1/operators/${encodeURIComponent(operatorID)}/overview`,ResourcePageSchema,{signal}),enabled:canReadResource(workspace,"overview")});
  const metrics:Record<string,string>=Object.fromEntries((overview.data?.items || []).flatMap(item=>typeof item.values.metric==="string" && SignedDecimal.safeParse(item.values.value).success ? [[item.values.metric, item.values.value as string]]:[]));
  const tiles: [string,string,string,string?][]=[
    ["active_customers","有效客户","customers"],["listed_pools","已上架模型池","pricing"],
    ["oems","运营中的 OEM","operators"],["channels","直属渠道","operators"],["supplied_atg","本月供货","supplies","ATG"],
    ["stock_atg","可售库存","procurement","ATG"],["stock_held_atg","订单预留","orders","ATG"],
    ["month_requests","本月调用","requests"],["month_charged_atg","本月调用扣费","reports","ATG"]
  ];
  const tasks:[string,string,string][]=[
    ["pending_receipt_exceptions","异常收款","payments"],["pending_order_work","待付款订单","orders"],
    ["pending_commission_withdrawal_work","待办提现","withdrawals"],["usage_estimates","本月用量估算或缺失","requests"],["pending_usage","本月用量待核实","requests"]
  ];
  const links=(isPlatform?["reports","supplies","operators","catalog","providers","pricing"]:["reports","procurement","sales","pricing","customers","business-status"]).filter(r=>canReadResource(workspace,r));
  return <>
    <Heading eyebrow={workspace?.operator.name} title={t("工作台")}/>
    {overview.isPending?<Loading/>:overview.isError?<ErrorPanel error={overview.error} retry={()=>void overview.refetch()}/>:<>
      <div className="grid grid-cols-2 gap-3 xl:grid-cols-3">{tiles.filter(([key])=>key in metrics).map(([key,label,resource,unit])=>{
        const stat=<Stat label={t(label)} value={metrics[key]} unit={unit}/>;
        return canReadResource(workspace,resource)?<Link className="min-w-0 rounded-panel hover:ring-1 hover:ring-brand" key={key} href={operatorResourcePath(operatorID,resource)}>{stat}</Link>:<div className="min-w-0" key={key}>{stat}</div>;
      })}</div>
      <div className="mt-5 grid items-start gap-4 lg:grid-cols-2">
        {!!links.length && <Card><h2 className="mb-3 font-medium">{t("常用操作")}</h2><div className="grid grid-cols-2 gap-2">{links.map(r=><Button asChild key={r} variant="outline"><Link href={operatorResourcePath(operatorID,r)}>{t(resourceLabel(r))}</Link></Button>)}</div></Card>}
        {tasks.some(([key,,r])=>key in metrics && canReadResource(workspace,r)) && <Card><h2 className="mb-1 font-medium">{t("需要关注")}</h2>
        {tasks.filter(([key,,r])=>key in metrics && canReadResource(workspace,r)).map(([key,label,r])=>
          <Link key={key} className="flex items-center gap-2 border-b border-hairline py-3 text-sm last:border-none hover:text-brand-emphasis" href={operatorResourcePath(operatorID,r)+(key==="pending_usage"?"?status=awaiting_usage":key==="usage_estimates"?"?status=metering_exception":"")}>
            <span className="flex-1">{t(label)}</span><strong className={metrics[key]==="0"?"text-ink-mute":"text-brand-emphasis"}>{metrics[key]}</strong><ArrowRight size={14}/>
          </Link>)}</Card>}
      </div>
    </>}
  </>
}

const SubjectContextSchema = z.object({ subject: EntitySchema, sections: z.array(z.object({
  resource: z.string(), title: z.string(), page: ResourcePageSchema,
  filters: z.object({ statuses: z.array(z.string()).optional(), units: z.array(z.string()).optional() }).optional(),
  manual_kol_granted_at: z.string().optional(),
})), next_actions: z.array(z.string()).optional(), subject_operations: z.array(OperationSchema).optional() });
type SectionListState = { filters: CustomerContextFilterValues; query: string; cursor: string; history: string[] };
const emptySectionList: SectionListState = { filters: emptyCustomerContextFilters, query: "", cursor: "", history: [] };

export function OperatorSubjectPanel(props: { operatorID: string; resource: "customers"; row: Entity; close: () => void }) { return <OperatorSubjectContent {...props} />; }
function OperatorSubjectContent({ operatorID, row, close, fullPage = false }: { operatorID: string; resource: "customers"; row: Entity; close: () => void; fullPage?: boolean }) {
  const { t } = useI18n();
  const [active, setActive] = useState("");
  const [lists, setLists] = useState<Record<string, SectionListState>>({});
  const [blocked, setBlocked] = useState(false);
  const endpoint = `/api/v1/operators/${encodeURIComponent(operatorID)}/customer-context/${encodeURIComponent(row.id)}`;
  const data = useQuery({ queryKey: ["operator-subject", endpoint], queryFn: ({ signal }) => request(endpoint, SubjectContextSchema, { signal }) });
  const subject = data.data?.subject || row;
  const sections = data.data?.sections || [];
  const currentSection = sections.find(item => item.resource === active) || sections[0];
  const currentResource = currentSection?.resource || "";
  const list = lists[currentResource] || emptySectionList;
  const params = new URLSearchParams(list.query);
  params.set("section", currentResource);
  if (list.cursor) params.set("cursor", list.cursor);
  const hasSectionQuery = !!currentResource && !!(list.query || list.cursor);
  const paged = useQuery({ queryKey: ["operator-subject-page", endpoint, params.toString()], queryFn: ({ signal }) => request(`${endpoint}?${params}`, SubjectContextSchema, { signal }), enabled: hasSectionQuery });
  const section = hasSectionQuery ? paged.data?.sections.find(item => item.resource === currentResource) : currentSection;
  const updateList = (update: (previous: SectionListState) => SectionListState) => {
    setLists(previous => ({ ...previous, [currentResource]: update(previous[currentResource] || emptySectionList) }));
  };
  const title = String(subject.values.name || subject.values.display_name || t("客户工作台"));
  const [gift,setGift]=useState(false);
  const {session}=useProduct();
  const workspace=session?.kind==="staff"?session.workspaces.find(w=>w.operator.id===operatorID):undefined;
  const Container = (fullPage ? OperatorPage : OperatorPanel) as ComponentType<{ open?: boolean; title: string; description: string; close: () => void; onBlockedChange: (blocked: boolean) => void; children: ReactNode }>;
  return <Container open title={title} description={t("{subject} {id} · 仅查看当前经营范围内明确授权的关联记录", { subject: t("客户"), id: row.id })} close={close} onBlockedChange={setBlocked}>
    {data.isPending ? <Loading /> : data.isError ? <ErrorPanel error={data.error} retry={() => void data.refetch()} /> : <>
      <Card className="mb-6">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div>
            <h3 className="font-semibold">{String(subject.values.email || t("客户资料"))}
            </h3><>
              {subject.values.email && subject.values.email_verified === false && <p className="mt-1 text-xs text-ink-mute">{t("未核验的联系邮箱")}</p>}
              {typeof subject.values.external_user_id === "string" && <p className="mt-1 break-all text-xs text-ink-mute">{t("外部用户 ID")} {subject.values.external_user_id}</p>}
              <p className="mt-2 text-xs text-ink-mute">{t("注册于")} <When value={typeof subject.values.registered_at === "string" ? subject.values.registered_at : undefined} /></p>
            </>
          </div>{subject.status && <Status value={subject.status} />}
        </div>
          {!workspace?.transition && canReadResource(workspace,"gifts") && <Button size="sm" className="mt-3" disabled={blocked} onClick={()=>setGift(true)}>{t("发放 ATG")}</Button>}
          {gift && <GiftDrawer operatorID={operatorID} customer={{value:row.id,label:title}} close={()=>setGift(false)}/>}
        <details className="mt-5 border-t border-hairline pt-4">
          <summary className="cursor-pointer text-sm text-brand-emphasis">{t("客户归属与保存资料")}
          </summary>
          <div className="mt-4">
            <ReadFacts value={subject.values} />
          </div>
        </details>
      </Card>
      {!!data.data?.next_actions?.length && <div className="mb-6">
        <Notice>
          <p className="font-medium text-ink">{t("下一步办理")}</p>
          <ul className="mt-2 list-disc space-y-1 pl-4">{data.data.next_actions.map((action, index) => <li key={index}>{t(action)}
          </li>)}
          </ul>
        </Notice>
      </div>}
      {sections.length ? <>
        <div className="mb-5 flex flex-wrap gap-2" role="tablist" aria-label={t("客户关联业务")}>{sections.map(item => <button key={item.resource} type="button" role="tab" disabled={blocked} aria-selected={currentResource === item.resource} onClick={() => {
          setActive(item.resource);
          if (!item.filters) setLists(previous => ({ ...previous, [item.resource]: emptySectionList }));
        }} className={`rounded-control border px-3 py-2 text-sm disabled:cursor-not-allowed disabled:opacity-60 ${currentResource === item.resource ? "border-brand bg-brand-soft text-brand-emphasis" : "border-hairline bg-canvas-raised text-ink-secondary"}`}>{t(item.title)}
        </button>)}
        </div>{currentSection && <div role="tabpanel" aria-label={t(currentSection.title)}>
          <div className="mb-4">
            <h3 className="font-semibold">{t(currentSection.title)}
            </h3>
            <p className="mt-1 text-xs leading-6 text-ink-mute">{t(currentSection.page.description)}
            </p>
            {section?.manual_kol_granted_at && <p className="mt-2 flex flex-wrap gap-x-3 text-sm text-ink-secondary">
              <span>{t("经营方已授予 KOL 资格")}</span>
              <span>{t("生效时间")} <When value={section.manual_kol_granted_at} /></span>
            </p>}
          </div>
          {currentSection.filters && <CustomerContextFilters key={`${endpoint}:${currentResource}`} resource={currentResource} choices={currentSection.filters} value={list.filters} disabled={blocked} fetching={hasSectionQuery && paged.isFetching} onApply={(filters, query) => {
            if (query === list.query && !list.cursor) {
              void (query ? paged.refetch() : data.refetch());
            }
            updateList(() => ({ ...emptySectionList, filters, query }));
          }} />}
          {hasSectionQuery && paged.isPending ? <Loading /> : hasSectionQuery && paged.isError ? <ErrorPanel error={paged.error} retry={() => void paged.refetch()} /> : section ? <ResourceCollection key={`${row.id}:${section.resource}`} page={section.page} operatorID={operatorID} resource={section.resource} embedded inspectionLinks /> : <Empty title={t("暂无可查看的关联业务")}>{t("当前授权范围内没有其他业务记录。")}</Empty>}
          <div className="mt-5 flex justify-end gap-2">{!!list.history.length && <Button variant="outline" size="sm" disabled={blocked} onClick={() => updateList(previous => ({ ...previous, cursor: previous.history.at(-1) || "", history: previous.history.slice(0, -1) }))}>{t("上一页关联记录")}</Button>}{section?.page.next_cursor && <Button variant="outline" size="sm" disabled={blocked} onClick={() => updateList(previous => ({ ...previous, history: [...previous.history, previous.cursor], cursor: section.page.next_cursor || "" }))}>{t("下一页关联记录")}</Button>}
          </div>
        </div>}</> : <Empty title={t("暂无可查看的关联业务")}>{t("当前授权范围内没有其他业务记录。")}</Empty>}
    </>}
  </Container>;
}
