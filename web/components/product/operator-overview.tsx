"use client";
import Link from "next/link";
import { useQuery } from "@tanstack/react-query";
import { ArrowRight } from "lucide-react";
import { useI18n } from "@/components/i18n";
import { request } from "@/lib/api-client";
import { ResourcePageSchema,SignedDecimal,type Entity } from "@/lib/contracts";
import { canReadResource,operatorResourcePath,resourceLabel } from "@/lib/navigation";
import { Card } from "@/components/ui/card";
import { useProduct } from "./context";
import { Heading,ErrorPanel,Loading,Money,Table } from "./shared";
import { resourceViewerKey } from "./resource-page-query";

type Tile = [metric:string,label:string,resource:string,filter?:string];
const attention:Tile[]=[
  ["pending_receipt_exceptions","异常收款","payments"],
  ["pending_order_work","待确认线下收款","orders","payment_status=offline_pending"],
  ["delivering_orders","已收款待交付","orders","delivery_status=processing"],
  ["pending_commission_withdrawal_work","待办提现","withdrawals"],
  ["usage_estimates","本月计量异常","requests","status=metering_exception"],
  ["pending_usage","本月用量待核实","requests","status=awaiting_usage"],
  ["open_routes","暂停中的线路","routes"],
  ["task_exceptions","后台任务异常","jobs"],
];
const inventory:Tile=["stock_atg","可售库存","procurement"];
const customers:Tile=["active_customers","有效客户","customers"];
const usage:Tile=["month_requests","本月调用","reports","tab=models"];
const teams:Tile=["channels","直属渠道","operators"];
const sold:Tile=["today_sold_atg","今日销售","reports"];
const supply:Tile=["supplied_atg","本月供货","reports"];
const platformTiles:Tile[]=[supply,["public_models","公开模型","catalog"],["month_requests","本月调用","requests"],["failed_requests","本月失败","requests","status=failed"]];
const directTiles:Tile[]=[inventory,["external_atg","本月外部净发放","reports"],usage,["active_partner_keys","有效管理 Key","partner-keys"]];
const retailTiles:Tile[]=[sold,inventory,customers,usage];

export function OperatorOverview({ operatorID }: { operatorID: string }) {
  const { t }=useI18n();
  const { session }=useProduct();
  const workspace=session?.kind==="staff"?session.workspaces.find(item=>item.operator.id===operatorID):undefined;
  const platform=workspace?.operator.kind==="platform";
  const direct=!!workspace?.operator.partner_api;
  const overview=useQuery({queryKey:["operator-home",operatorID,"overview",resourceViewerKey(session,workspace)],
    queryFn:({signal})=>request("/api/v1/operators/"+encodeURIComponent(operatorID)+"/overview",ResourcePageSchema,{signal}),
    enabled:canReadResource(workspace,"overview")});
  const items=overview.data?.items||[];
  const fields=new Map(items.filter(row=>typeof row.values.metric==="string"&&SignedDecimal.safeParse(row.values.value).success).map(row=>[row.id,row.values]));
  const children=items.filter(row=>row.status==="inventory");
  const routes=items.filter(row=>row.status==="open_route");
  const simple=!fields.has("month_requests");
  const tiles:Tile[]=simple?[customers,["listed_pools","已上架模型池","pricing"]]:platform?platformTiles:direct?directTiles:retailTiles;
  const visible=tiles.filter(([key])=>fields.has(key));
  const tasks=attention.filter(([key,,r])=>fields.has(key)&&canReadResource(workspace,r));
  const shortcuts=platform?["supplies","pricing","operators","requests","providers","reports"]:
    direct?["partner-keys","customers","procurement","reports","pricing","business-status"]:
    ["orders","sales","customers",workspace?.operator.kind==="oem"?"supplies":"activities","procurement","reports"];
  const links=shortcuts.filter(r=>canReadResource(workspace,r));
  function target([key,,resource,query]:Tile,subject?:string) {
    const row=fields.get(key);
    if (key==="month_requests" && !platform && !subject && canReadResource(workspace,"calls")) {
      resource="calls";
      query="";
    }
    const params=new URLSearchParams(query);
    if((resource==="reports"||resource==="requests"||resource==="calls")&&row?.review_from&&row.review_to) {
      params.set("from",String(row.review_from));
      params.set("to",String(row.review_to));
      if(subject)params.set("subject_id",subject);
    }
    return operatorResourcePath(operatorID,resource)+(params.size?"?"+params:"");
  }
  return <>
    <Heading eyebrow={workspace?.operator.name} title={t("工作台")} actions={!simple?<span className="text-xs text-ink-mute">{t("统计时区")} · UTC</span>:undefined}/>
    {overview.isPending?<Loading/>:overview.isError?<ErrorPanel error={overview.error} retry={()=>void overview.refetch()}/>:<>
      <div className={"th-metrics"+(visible.length===2?" lg:!grid-cols-2":visible.length===3?" lg:!grid-cols-3":"")}>
        {visible.map(tile=>{
          const [key,label,resource]=tile;
          const value=String(fields.get(key)?.value);
          const active=canReadResource(workspace,resource);
          const stat=<><small>{t(label)}{active&&<ArrowRight size={13} aria-hidden/>}</small>
            <strong className="tabular-nums">{key.endsWith("_atg")?<Money exact value={value}/>:value}</strong></>;
          return active?<Link key={key} href={target(tile)}>{stat}</Link>:<div key={key}>{stat}</div>;
        })}
      </div>
      <div className={"grid items-start gap-4"+(links.length&&tasks.length?" lg:grid-cols-2":"")}>
        {!!tasks.length&&<Card className="min-w-0"><h2 className="mb-1 font-medium">{t("需要关注")}</h2>
        {tasks.map(tile=>{
          const [key,label]=tile;
          const value=String(fields.get(key)?.value);
          return <Link key={key} className="flex items-center gap-2 border-b border-hairline py-2.5 text-sm last:border-none hover:text-brand-emphasis" href={target(tile)}>
            <span className="flex-1">{t(label)}</span><strong className={value==="0"?"text-ink-mute":"text-danger"}>{value}</strong><ArrowRight size={14} aria-hidden/>
          </Link>})}
          {routes.map(r=><Link className="flex items-center gap-2 py-2 text-sm text-brand-emphasis" key={r.id} href={operatorResourcePath(operatorID,"routes")+"?"+new URLSearchParams({pool:String(r.values.pool_id),model_q:String(r.values.model)})}>
            <span className="min-w-0 flex-1 break-words">{String(r.values.pool)} · {String(r.values.model)}</span><ArrowRight size={14} aria-hidden/>
          </Link>)}
        </Card>}
        {!!links.length&&<Card className="min-w-0"><h2 className="mb-3 font-medium">{t("常用操作")}</h2>
          <div className="grid grid-cols-2 gap-2">{links.map(r=><Link className="flex min-h-10 items-center justify-between gap-2 rounded-control bg-canvas px-3 py-2 text-sm hover:text-brand-emphasis" key={r} href={operatorResourcePath(operatorID,r)}>
            <span className="min-w-0 break-words">{t(resourceLabel(r))}</span><ArrowRight className="shrink-0" size={14} aria-hidden/></Link>)}</div>
        </Card>}
      </div>
      {!!children.length&&<section className="mt-5">
        <div className="mb-3 flex flex-wrap items-center gap-3">
         <h2 className="mr-auto font-medium">{t("下级库存与采购")}</h2>
         {([["oems","运营中的 OEM","operators"],teams] as Tile[]).map(([key,label])=>fields.has(key)?<span key={key} className="text-xs text-ink-secondary">{t(label)} · {String(fields.get(key)?.value)}</span>:null)}
        </div>
        <Table<Entity> rows={children} getID={row=>row.id} columns={[
          {label:"经营方",cell:row=><Link className="font-medium text-brand-emphasis" href={target(supply,row.id)}>{String(row.values.name)}</Link>},
          {label:"类型",cell:row=>row.values.kind==="oem"?"OEM":t("渠道")},
          {label:"可售库存",align:"right",cell:row=><Money exact value={String(row.values.stock)}/>},
          {label:"订单预留",align:"right",cell:row=><Money exact value={String(row.values.held)}/>},
          {label:"本月采购",align:"right",cell:row=><Money exact value={String(row.values.purchased_atg)}/>},
        ]}/>
      </section>}
    </>}
  </>;
}
