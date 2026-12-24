"use client";
import { recordedPoolName } from "@/lib/pool-text";
import { useState } from "react";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { useQuery } from "@tanstack/react-query";
import { useI18n } from "@/components/i18n";
import { request } from "@/lib/api-client";
import { FinancialReportSchema, type FinancialReport, type PerformanceRow } from "@/lib/contracts";
import { canReadResource } from "@/lib/navigation";
import { Card } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { useProduct } from "./context";
import { Heading, Empty, Loading, ErrorPanel, Money, Table, When } from "./shared";
import { ReportPeriod, monthRange, type ReportRange } from "./report-period";
import { CustomerDrawer } from "./customer-drawer";
import { Pair, RecordID, Segments, fieldClass } from "./atg-ui";
import { setListQuery, useDrawerScroll, useListRecord } from "./list-location";
import { resourceViewerKey } from "./resource-page-query";

type Movement=FinancialReport["movements"][number];
type ModelRow=FinancialReport["models"][number];
const cashLabels:Record<string,string>={
  sale:"零售收款",unmatched:"异常收款",supply:"供货收款",purchase:"采购支出",supply_reversal:"供货冲正",purchase_reversal:"采购冲正",
  payout:"佣金付款",provider_cost:"供应商成本",historical_receipt:"历史收款",historical_refund:"历史退款",historical_payout:"历史提现",historical_fee:"历史收款手续费"
};
const movementID=(m:Movement)=>[m.operator_id,m.kind,m.id].join("/");
const modelKey=(m:ModelRow)=>[m.operator_id,m.pool_id,m.model_id].join("/");
const rate=(n:number|null)=>n===null?"—":(100*n).toFixed(2)+"%";
function validRange(from?:string|null,to?:string|null):ReportRange|undefined{
  if(!from||!to)return;
  const duration=Date.parse(to)-Date.parse(from);
  if(duration>0&&duration<=366*86400000)return {from,to};
}

export function FinancialReportScreen({operatorID}:{operatorID:string}) {
  const {t,locale}=useI18n();
  const {session}=useProduct();
  const workspace=session?.kind==="staff"?session.workspaces.find(w=>w.operator.id===operatorID):undefined;
  const params=useSearchParams();
  const [fallback]=useState(monthRange);
  const range=validRange(params?.get("from"),params?.get("to"))||fallback;
  const tab=params?.get("tab")||"overview";
  const [selected,select]=useListRecord();
  const fields=["subject_id","pool_id","model_id","currency","provider"] as const;
  const filter=Object.fromEntries(fields.map(k=>[k,params?.get(k)||""]).filter(([,value])=>value));
  const exportQuery=new URLSearchParams({...range,...filter});
  const offset=Number(params?.get("offset"))||0;
  const query=new URLSearchParams(exportQuery);
  if(offset>0)query.set("offset",String(offset));
  const base="/manage/"+encodeURIComponent(operatorID);
  const allowed=canReadResource(workspace,"reports");
  const data=useQuery({queryKey:["financial-report",resourceViewerKey(session,workspace),operatorID,query.toString()],enabled:allowed,queryFn:({signal})=>
    request("/api/v1/operators/"+encodeURIComponent(operatorID)+"/reports/financial?"+query,FinancialReportSchema,{signal})});
  const r=data.data;
  useDrawerScroll(!!r);
  const row=r?.self;
  const names=new Map(r?.subjects.map(o=>[o.operator_id,o.name]));
  const change=(args:Record<string,string>,push=false)=>setListQuery({...range,offset:"",record:"",...args},{push});
  const reset=()=>change({subject_id:"",pool_id:"",model_id:"",currency:"",provider:""});
  const [needle,setNeedle]=useState("");
  const shown=r?.operators.filter(v=>v.name.toLowerCase().includes(needle.trim().toLowerCase()))??[];
  if (!allowed) return <Empty title={t("没有查看权限")}/>;
  const detail=r?.operators.find(v=>v.operator_id===selected);
  const movement=r?.movements.find(v=>movementID(v)===selected);
  const model=r?.models.find(v=>modelKey(v)===selected);
  const exportable=canReadResource(workspace,"exports")&&(workspace?.permissions.includes("*")||workspace?.permissions.includes("reports.view"));
  return <>
    <Heading title={t("经营报表")} description={t("收付按原币列示。库存和客户数显示当前值，其余按所选期间统计。")}
      actions={<>{canReadResource(workspace,"supplier-costs") && <Button asChild variant="outline"><Link href={base+"/supplier-costs"}>{t("登记供应商成本")}</Link></Button>}
        {exportable && <Button asChild variant="outline"><Link href={base+"/exports?kind=financial&"+exportQuery}>{t("导出本期数据")}</Link></Button>}</>}/>
    <div className="mb-4 flex flex-wrap items-end justify-between gap-3">
      <ReportPeriod range={range} onApply={next=>{if(next.from===range.from&&next.to===range.to)void data.refetch();else change(next);}}/>
      {!!r&&r.subjects.length>1&&<select className={fieldClass+" max-w-64"} value={filter.subject_id||""} aria-label={t("经营方")} onChange={e=>change({subject_id:e.target.value,provider:""})}>
        <option value="">{t("全部经营方")}</option>{r.subjects.map(o=><option value={o.operator_id} key={o.operator_id}>{o.name}</option>)}
      </select>}
    </div>
    <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
      <Segments choices={[[ "overview","经营概览"],["models","模型调用"],["cash","原币流水"]]} value={tab} change={v=>change({tab:v},true)}/>
      {Object.keys(filter).length>0&&<Button size="sm" variant="ghost" onClick={reset}>{t("清除筛选")}</Button>}
    </div>
    {data.isPending?<Loading/>:data.isError?<ErrorPanel error={data.error} retry={data.refetch}/>:r&&row&&<>
      {tab==="models"?<ModelTable report={r} names={names} select={select} change={change} filter={filter}/>:
        tab==="cash"?<CashTable report={r} offset={offset} change={change} filter={filter} names={names} select={select}/>:
        <div className="space-y-4">
          {r.operators.length>0 && <Card>
            <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
              <h2 className="font-semibold">{t("下级经营情况")}</h2>
              <Input type="search" value={needle} onChange={e=>setNeedle(e.target.value)} className="max-w-xs" aria-label={t("搜索经营方")} placeholder={t("搜索经营方")}/>
            </div>
            <Table rows={shown} getID={v=>v.operator_id} columns={[
              {label:"经营方",cell:v=><button className="text-brand-emphasis hover:underline" onClick={()=>select(v.operator_id)}>{v.name}</button>},
              {label:"可售库存",align:"right",cell:v=><Money value={v.stock}/>},
              {label:"采购",align:"right",cell:v=><Money value={v.purchased_atg}/>},
              {label:"售出",align:"right",cell:v=><Money value={v.sold_atg}/>},
              {label:"活跃客户",align:"right",cell:v=>v.active_customers},
              {label:"成功率",align:"right",cell:v=>rate(v.success_rate)},
              {label:"净扣费",align:"right",cell:v=><Money value={v.charged_atg}/>},
              {label:"操作",cell:v=><Button variant="outline" size="sm" onClick={()=>select(v.operator_id)}>{t("详情")}</Button>}
            ]}/>
          </Card>}
          <PerformanceSummary row={row} change={change}/>
        </div>}
      {selected&&<CustomerDrawer title={detail?.name||model?.model_name||(movement&&t(cashLabels[movement.kind]))||t("详情")} close={()=>select()}>
        {detail?<PerformanceSummary row={detail} change={change}/>:movement?<MovementDetail row={movement} name={names.get(movement.operator_id)||""} base={base} own={operatorID===movement.operator_id} can={key=>canReadResource(workspace,key)}/>:model?
          <><p className="mb-4 text-sm text-ink-secondary">{names.get(model.operator_id)} · {recordedPoolName(model,locale)} · {model.model_name}</p>{model.operator_id===operatorID&&canReadResource(workspace,"calls")&&<Link className="mb-4 inline-block text-sm text-brand-emphasis hover:underline" href={base+"/calls?"+new URLSearchParams({...range,model:model.model_id,pool:model.pool_id})}>{t("调用记录")}</Link>}<CallDetails row={model}/></>:<Empty title={t("未找到记录")}/>}
      </CustomerDrawer>}
    </>}
  </>;
}

type Change=(args:Record<string,string>,push?:boolean)=>void;
type DetailTable={ report:FinancialReport;names:Map<string,string>;filter:Record<string,string>;select:(id:string)=>void;change:Change };

function PerformanceSummary({row:r,change}:{row:PerformanceRow;change:Change}) {
  const {t}=useI18n();
  const platform=r.kind==="platform";
  return <div className="space-y-4">
    <Card>
      <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
        <h2 className="font-semibold">{r.name} · {t("原币收支")}</h2>
        <Button variant="outline" size="sm" onClick={()=>change({subject_id:r.operator_id,tab:"cash",provider:""},true)}>{t("查看流水")}</Button>
      </div>
      <Table rows={r.money} getID={v=>v.currency} emptyTitle={t("本期暂无收付记录")} columns={[
        {label:"币种",cell:v=><b>{v.currency}</b>},
        {label:"零售收款",align:"right",cell:v=><Money value={v.retail} unit={v.currency} exact/>},
        {label:"供货收款",align:"right",cell:v=><Money value={v.supply} unit={v.currency} exact/>},
        ...(platform?[{label:"供应商成本",align:"right" as const,cell:(v:PerformanceRow["money"][number])=>v.cost_entries?<Money value={v.cost} unit={v.currency} exact/>:t("未登记")}]:[
          {label:"采购支出",align:"right" as const,cell:(v:PerformanceRow["money"][number])=><Money value={v.purchases} unit={v.currency} exact/>},
          {label:"佣金提现",align:"right" as const,cell:(v:PerformanceRow["money"][number])=><Money value={v.payouts} unit={v.currency} exact/>}
        ]),
        {label:"异常收款",align:"right",cell:v=><Money value={v.unmatched} unit={v.currency} exact/>}
      ]}/>
      {r.money.some(m=>[m.historical_in,m.historical_out,m.historical_fees].some(n=>n!=="0"))&&<>
        <h3 className="mb-2 mt-4 text-sm font-medium">{t("历史业务")}</h3>
        <Table rows={r.money.filter(m=>[m.historical_in,m.historical_out,m.historical_fees].some(n=>n!=="0"))} getID={v=>v.currency} columns={[
          {label:"币种",cell:v=>v.currency},
          {label:"历史收款",align:"right",cell:v=><Money value={v.historical_in} unit={v.currency} exact/>},
          {label:"历史支出",align:"right",cell:v=><Money value={v.historical_out} unit={v.currency} exact/>},
          {label:"历史收款手续费",align:"right",cell:v=><Money value={v.historical_fees} unit={v.currency} exact/>}
        ]}/>
      </>}
      {platform&&<p className="mt-3 text-xs leading-5 text-ink-secondary">
        {!r.money.some(v=>v.cost_entries>0)&&<strong className="mr-2">{t("供应商成本")} · {t("未登记")}</strong>}
        {t("供应商账单仅计入服务期最后一刻所在的区间。")}
      </p>}
    </Card>
    <Card className="grid gap-x-8 gap-y-5 xl:grid-cols-2">
      <section>
        <h2 className="mb-3 font-semibold">{t("ATG 流转")}</h2>
        <dl className="divide-y divide-hairline">
          {r.kind!=="channel" && <Pair label="对下级供货"><Money value={r.supplied_atg}/></Pair>}
          {!platform&&<>
            <Pair label="采购"><Money value={r.purchased_atg}/></Pair>
            <Pair label="售出 ATG"><Money value={r.sold_atg}/></Pair>
            <Pair label="赠送"><Money value={r.gift_atg}/></Pair>
            <Pair label="服务补偿"><Money value={r.compensation_atg}/></Pair>
            <Pair label="外部净发放"><Money value={r.external_atg}/></Pair>
            <Pair label="购买分佣"><Money value={r.commission_atg}/></Pair>
            <Pair label="当前库存"><Money value={r.balance}/></Pair>
            <Pair label="待交付预留"><Money value={r.held}/></Pair>
            <Pair label="可售库存"><Money value={r.stock}/></Pair>
          </>}
        </dl>
      </section>
      <section>
        <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
          <h2 className="font-semibold">{t("模型调用")}</h2>
          <Button size="sm" variant="outline" onClick={()=>change({subject_id:r.operator_id,tab:"models",provider:""},true)}>{t("按模型查看")}</Button>
        </div>
        <CallDetails row={r}/>
      </section>
    </Card>
  </div>;
}
function CallDetails({row:r}:{row:PerformanceRow|ModelRow}){
  const {t}=useI18n();
  return <>
    <dl className="divide-y divide-hairline text-right tabular-nums">
      {"customers" in r&&<Pair label="当前客户">{r.customers}</Pair>}
      <Pair label="活跃客户">{r.active_customers}</Pair>
      <Pair label="成功调用客户">{r.successful_customers}</Pair>
      <Pair label="受理请求">{r.requests}</Pair>
      <Pair label="成功率">{r.success_rate==null?t("暂无数据"):rate(r.success_rate)}</Pair>
      <Pair label="成功 / 失败 / 在途">{r.successful} / {r.errors} / {r.in_flight}</Pair>
      {!!r.unknown&&<Pair label="结果未判定">{r.unknown}</Pair>}
      <Pair label="失败且扣费">{r.billed_failures}</Pair>
      <Pair label="部分计量 / 估算 / 无法计量">{r.partial} / {r.estimated} / {r.unmetered}</Pair>
      <Pair label="调用净扣费"><Money value={r.charged_atg} exact/></Pair>
      <Pair label="经营方承担"><Money value={r.shortfall_atg} exact/></Pair>
    </dl>
    <p className="mt-3 text-xs leading-5 text-ink-secondary">{t("成功率按成功与失败请求计算。客户按受理请求去重，鉴权拒绝和线路重试不计入。")}</p>
  </>;
}

function ModelTable({report,names,filter,change,select}:DetailTable){
  const {t,locale}=useI18n();
  const [q,setQ]=useState("");
  const pools=new Map(report.models.map(m=>[m.pool_id,recordedPoolName(m,locale)]));
  const models=new Map(report.models.map(m=>[m.model_id,[recordedPoolName(m,locale),m.model_name].filter(Boolean).join(" · ")]));
  const rows=report.models.filter(m=>[m.pool_name,recordedPoolName(m,locale),m.model_name,names.get(m.operator_id)].join(" ").toLowerCase().includes(q.trim().toLowerCase()));
  return <Card>
    <div className="mb-4 grid gap-3 md:grid-cols-3">
      <select className={fieldClass} aria-label={t("模型池")} value={filter.pool_id||""} onChange={e=>change({pool_id:e.target.value,model_id:""})}><option value="">{t("全部模型池")}</option>{Array.from(pools).map(([id,name])=>id&&<option key={id} value={id}>{name||id}</option>)}</select>
      <select className={fieldClass} aria-label={t("模型")} value={filter.model_id||""} onChange={e=>change({model_id:e.target.value})}><option value="">{t("全部模型")}</option>{Array.from(models).map(([id,name])=><option key={id} value={id}>{name}</option>)}</select>
      <Input type="search" placeholder={t("搜索经营方、模型或池")} aria-label={t("搜索经营方、模型或池")} value={q} onChange={e=>setQ(e.target.value)}/>
    </div>
    <Table rows={rows} getID={modelKey} emptyTitle={t("暂无调用记录")} columns={[
      {label:"模型 / 模型池",cell:v=><button onClick={()=>select(modelKey(v))} className="text-left text-brand-emphasis hover:underline">{v.model_name}<span className="block text-xs text-ink-secondary">{recordedPoolName(v,locale)||t("历史未记录")}</span></button>},
      {label:"经营方",cell:v=>names.get(v.operator_id)},
      {label:"受理请求",align:"right",cell:v=>v.requests},
      {label:"成功率",align:"right",cell:v=>v.success_rate===null?t("暂无数据"):rate(v.success_rate)},
      {label:"失败 / 在途",align:"right",cell:v=><span className="whitespace-nowrap">{v.errors} / {v.in_flight}</span>},
      {label:"净扣费",align:"right",cell:v=><Money value={v.charged_atg} exact/>},
      {label:"操作",cell:v=><Button variant="outline" size="sm" onClick={()=>select(modelKey(v))}>{t("详情")}</Button>}
    ]}/>
  </Card>;
}

function CashTable({report:r,names,filter,offset,change,select}:DetailTable&{offset:number}){
  const {t}=useI18n();
  const currencies=new Set([r.self,...r.operators].flatMap(v=>v.money.map(m=>m.currency)));
  return <Card>
    <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
      <h2 className="font-semibold">{t("原币流水")}</h2>
      <select className={fieldClass+" max-w-52"} value={filter.currency||""} onChange={e=>change({currency:e.target.value})} aria-label={t("币种")}>
        <option value="">{t("全部币种")}</option>
        {Array.from(currencies).sort().map(c=><option key={c}>{c}</option>)}
      </select>
    </div>
    <Table rows={r.movements} getID={movementID} emptyTitle={t("本期暂无收付记录")} columns={[
      {label:"发生时间",cell:v=>v.occurred_at?<When value={v.occurred_at}/>:t("历史未记录")},
      {label:"经营方",cell:v=>names.get(v.operator_id)},
      {label:"收支类型",cell:v=><span>{t(cashLabels[v.kind])}{v.kind==="provider_cost"&&<span className="block text-xs text-ink-secondary">{v.provider}</span>}</span>},
      {label:"原币金额",cell:v=><Money value={v.amount} unit={v.currency} exact/>,align:"right"},
      {label:"关联 ATG",cell:v=>v.quantity?<Money value={v.quantity}/>:"—",align:"right"},
      {label:"操作",cell:v=><Button size="sm" variant="outline" onClick={()=>select(movementID(v))}>{t("详情")}</Button>}
    ]}/>
    {(r.has_more||offset>0)&&<div className="mt-4 flex items-center justify-end gap-3">
      <Button disabled={!offset} size="sm" variant="outline" onClick={()=>change({offset:String(Math.max(0,offset-30))})}>{t("上一页")}</Button>
      <span className="text-xs tabular-nums">{Math.floor(offset/30)+1}</span>
      <Button disabled={!r.has_more} size="sm" variant="outline" onClick={()=>change({offset:String(offset+30)})}>{t("下一页")}</Button>
    </div>}
  </Card>;
}

function MovementDetail({row:m,name,base,own,can}:{row:Movement;name:string;base:string;own:boolean;can:(key:string)=>boolean}){
  const {t}=useI18n();
  const target=({sale:"orders",unmatched:"orders",supply:"supplies",supply_reversal:"supplies",purchase:"procurement",purchase_reversal:"procurement",provider_cost:"supplier-costs",payout:"withdrawals"} as Record<string,string>)[m.kind];
  return <>
    <dl className="divide-y divide-hairline">
      <Pair label="经营方">{name}</Pair>
      <Pair label="原币金额"><Money value={m.amount} unit={m.currency} exact/></Pair>
      {m.quantity&&<Pair label="关联 ATG"><Money value={m.quantity} exact/></Pair>}
      {m.provider&&<Pair label={m.kind==="provider_cost"?"供应商":"收款方式"}>{m.provider==="offline"?t("线下转账"):m.provider}</Pair>}
      {m.starts_at&&<Pair label="期间开始"><When seconds value={m.starts_at}/></Pair>}
      <Pair label={m.starts_at?"期间结束":"发生时间"}>{m.occurred_at?<When seconds value={m.occurred_at}/>:t("历史未记录")}</Pair>
      <Pair label="登记时间"><When seconds value={m.registered_at}/></Pair>
      {m.reference&&<Pair label="流水号">{m.reference}</Pair>}
      {m.id!==m.source_id&&<Pair label="记录编号"><RecordID value={m.id}/></Pair>}
      {m.source_id&&<Pair label="关联单据"><RecordID value={m.source_id}/></Pair>}
    </dl>
    {own&&m.source_id&&target&&can(target)&&<Button asChild className="mt-5" variant="outline"><Link href={base+"/"+target+"?record="+encodeURIComponent(m.source_id)}>{t("查看关联单据")}</Link></Button>}
  </>;
}
