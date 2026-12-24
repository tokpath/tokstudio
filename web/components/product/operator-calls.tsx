"use client";

import { recordedPoolName } from "@/lib/pool-text";
import { useState } from "react";
import { useSearchParams } from "next/navigation";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { request } from "@/lib/api-client";
import { OperatorCallsSchema, type OperatorCall } from "@/lib/contracts";
import { customerRequestReason, pendingRequestStatuses } from "@/lib/customer-request";
import { localDateTime } from "@/lib/date-time";
import { localizeNumberText } from "@/lib/i18n";
import { useProduct } from "./context";
import { PartyPicker } from "./atg-operator-shared";
import { CopyButton, DetailPairs } from "./customer-ui";
import { CustomerDrawer } from "./customer-drawer";
import { CallCharges, CursorControls, useCursor } from "./customer-records";
import { capabilityLabels, modelTerm } from "./customer-models";
import { useDrawerScroll, useListRecord } from "./list-location";
import { requestStatuses } from "./request-audit";
import { resourceViewerKey } from "./resource-page-query";
import { Empty, ErrorPanel, Heading, Loading, Money, Notice, Status, Table, When, statusLabels } from "./shared";
import type { RecordChoice } from "./record-picker";

const fields = ["from","to","model","pool","key","status","source","customer","q"] as const;
const selectClass = "mt-1 block min-h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3 text-sm";
function duration(row:OperatorCall) {
  if (!row.completed_at) return "—";
  const ms = Date.parse(row.completed_at)-Date.parse(row.accepted_at);
  return ms < 0 ? "—" : ms < 1000 ? ms+" ms" : (ms/1000).toFixed(2)+" s";
}
function localTime(value:string) {
  const date = new Date(value);
  return Number.isFinite(date.getTime()) ? localDateTime(date) : "";
}

export function OperatorCalls({operatorID}:{operatorID:string}) {
  const {session}=useProduct();
  const {t,locale}=useI18n();
  const scope=session?.kind==="staff"?session.workspaces.find(w=>w.operator.id===operatorID):undefined;
  const viewer=resourceViewerKey(session,scope);
  const url=useSearchParams();
  const page=useCursor("calls",operatorID);
  const [selected,open]=useListRecord();
  const [customer,choose]=useState<RecordChoice|undefined>(()=> {
    const value=url?.get("customer");
    return value ? {value,label:value} : undefined;
  });
  const [reset,setReset]=useState(0);
  const cache=useQueryClient();
  const [rangeError,setRangeError]=useState(false);
  const [more,setMore]=useState(false);
  const filter=new URLSearchParams();
  for(const k of fields) { const v=url?.get(k); if(v) filter.set(k,v); }
  // Next updates search params after the click. Remount uncontrolled fields
  // with the applied filters, not the previous URL or a pagination cursor.
  const formKey = filter.toString() || String(reset);
  if(page.cursor)filter.set("cursor",page.cursor);
  const base="/api/v1/operators/"+encodeURIComponent(operatorID)+"/reports/calls";
  const list=useQuery({
    queryKey:["calls",operatorID,page.cursor,page.search,viewer,filter.toString()],
    queryFn:({signal})=>request(base+"?"+filter,OperatorCallsSchema,{signal}),
  });
  const details=useQuery({
    queryKey:["operator-call",operatorID,viewer,selected],enabled:!!selected,staleTime:0,
    queryFn:({signal})=>request(base+"?record="+encodeURIComponent(selected!),OperatorCallsSchema,{signal}),
  });
  useDrawerScroll(!!list.data);
  function search(values?:FormData) {
    const next:Record<string,string>={};
    for(const key of fields) next[key]=String(values?.get(key)??"").trim();
    if (values) next.customer=customer?.value??"";
    for(const key of ["from","to"]) if(next[key])next[key]=new Date(next[key]).toISOString();
    if(next.from && next.to && next.from>=next.to && !next.q){setRangeError(true);return;}
    setRangeError(false);
    void cache.invalidateQueries({queryKey:["calls",operatorID],refetchType:"none"});
    page.setSearch(next.q,next);
    if(fields.every(k=>next[k]===(filter.get(k)||""))&&!page.cursor)void list.refetch();
  }
  const row=details.data?.items[0];
  const source=(r:OperatorCall)=>t(r.source==="playground"?"网页体验":"API 调用");
  const model=(r:OperatorCall)=>r.model_call_name||r.model_id;
  const name=(r:OperatorCall)=>r.customer_name||r.customer_id;
  const label="block min-w-0 text-xs text-ink-secondary";
  const extra = more ? label : label+" max-sm:hidden";
  const applied = ["key","pool","status","source","from","to"].filter(key=>filter.has(key)).length;
  return <>
    <Heading title={t("调用记录")} description={t("仅显示本方客户的调用，默认查询最近一个日历月。输入完整模型请求编号可查更早记录。")}/>
    <form key={formKey} className="mb-5 grid gap-3 sm:grid-cols-2 xl:grid-cols-5" role="search" onSubmit={ev=>{
      ev.preventDefault();
      const draft = ev.currentTarget.querySelector<HTMLInputElement>("[data-record-picker-draft]");
      if (draft) { draft.focus(); return; }
      search(new FormData(ev.currentTarget));
    }}>
      <div className="min-w-0"><div className="mb-1 text-xs text-ink-secondary">{t("客户")}</div><PartyPicker operatorID={operatorID} selected={customer} change={choose}/></div>
      {([["key","Key 名称或编号"],["pool","模型池"],["model","模型调用名"],["q","模型请求编号"]] as const).map(([key,text])=>
        <label key={key} className={key==="key"||key==="pool"?extra:label}>{t(text)}<Input className="mt-1" name={key} maxLength={180} defaultValue={filter.get(key)??""}/></label>)}
      {(["from","to"] as const).map(key=><label key={key} className={extra}>{t(key==="from"?"开始时间":"结束时间")}
        <Input type="datetime-local" className="mt-1" name={key} defaultValue={localTime(filter.get(key)||"")}/></label>)}
      <label className={extra}>{t("调用来源")}<select name="source" className={selectClass} defaultValue={filter.get("source")||""}>
        <option value="">{t("全部")}</option><option value="api">{t("API 调用")}</option><option value="playground">{t("网页体验")}</option>
      </select></label>
      <label className={extra}>{t("请求状态")}<select name="status" className={selectClass} defaultValue={filter.get("status")||""}>
        <option value="">{t("全部")}</option>{requestStatuses.map(s=><option key={s} value={s}>{t(statusLabels[s]||s)}</option>)}
      </select></label>
      <div className="flex flex-wrap items-end gap-2"><Button type="submit" disabled={list.isFetching}>{t("查询")}</Button>
        <Button type="button" variant="outline" onClick={()=>{choose(undefined);setReset(n=>n+1);search();}}>{t("重置筛选")}</Button>
        <Button type="button" variant="ghost" className="sm:hidden" aria-expanded={more} onClick={()=>setMore(!more)}>
          {t(more?"收起筛选":"更多筛选")}{!more&&applied>0?" ("+applied+")":""}
        </Button>
      </div>
    </form>
    {rangeError&&<Notice>{t("结束时间应晚于开始时间。")}</Notice>}
    {list.isPending?<Loading/>:list.isError?<ErrorPanel error={list.error} retry={()=>void list.refetch()}/>:<>
      <Table rows={list.data.items} getID={r=>r.id} compact emptyTitle={t("未找到记录")}
        empty={page.search?t("请核对模型请求编号。HTTP 追踪编号和受理前被拒绝的请求不会出现在这里。"):undefined}
        columns={[
          {label:t("受理时间"),cell:r=><button className="text-left text-brand-emphasis hover:underline" onClick={()=>open(r.id)}><When value={r.accepted_at}/></button>},
          {label:t("客户"),cell:r=><div className="max-w-40"><div className="truncate" title={name(r)}>{name(r)}</div><div className="truncate text-xs text-ink-mute">{r.key_name||r.key_id}</div></div>},
          {label:t("模型 / 模型池"),cell:r=><div className="max-w-56"><div className="break-all font-medium">{model(r)}</div><div className="truncate text-xs text-ink-mute" title={r.pool_name}>{recordedPoolName(r,locale)}</div></div>},
          {label:t("调用方式"),cell:r=><>{t(capabilityLabels[r.operation]||r.operation)}<div className="text-xs text-ink-mute">{source(r)}{r.streaming?" · "+t("流式"):""}</div></>},
          {label:t("用量"),cell:r=>r.measurements?.length?<div className="text-xs tabular-nums">{r.measurements.slice(0,2).map(m=><div key={m.component}>{modelTerm(m.component,t)} {localizeNumberText(m.quantity,locale)} {modelTerm(m.unit,t)}</div>)}{r.measurements.length>2&&<span>+{r.measurements.length-2}</span>}</div>:"—"},
          {label:t("实际净扣费"),align:"right",cell:r=>pendingRequestStatuses.includes(r.status)?"—":<Money value={r.net_charged_atg}/>},
          {label:t("耗时"),align:"right",cell:duration},
          {label:t("状态"),cell:r=><Status value={r.status}/>},
          {label:t("详情"),cell:r=><Button type="button" size="sm" variant="ghost" onClick={()=>open(r.id)}>{t("查看详情")}</Button>},
        ]}/>
      <CursorControls paging={page} next={list.data.next_cursor}/>
    </>}
    {selected&&<CustomerDrawer title={t("调用详情")} close={()=>open()} closeLabel={t("收起详情")}>
      {details.isPending?<Loading/>:details.isError?<ErrorPanel error={details.error} retry={()=>void details.refetch()}/>:!row?<Empty title={t("未找到记录")}/>:<div className="space-y-5">
        <div className="flex flex-wrap items-center justify-between gap-2"><Status value={row.status}/>{row.metering&&<Status value={row.metering}/>}<CopyButton value={row.id} label={t("复制请求编号")}/></div>
        <DetailPairs items={[
          {label:t("模型请求编号"),value:row.id},{label:t("受理时间"),value:<When value={row.accepted_at}/>},
          {label:t("客户"),value:<>{row.customer_name}<div>{row.customer_id}</div></>},{label:t("使用 Key"),value:<>{row.key_name}<div>{row.key_id}</div></>},
          {label:t("模型池"),value:recordedPoolName(row,locale)||"—"},{label:t("模型调用名"),value:model(row)},
          {label:t("调用方式"),value:source(row)+" · "+t(capabilityLabels[row.operation]||row.operation)+(row.streaming?" · "+t("流式"):"")},{label:t("耗时"),value:duration(row)},
          {label:t("实际用量计价"),value:<Money value={row.actual_atg}/>},{label:t("原扣费"),value:<Money value={row.charged_atg}/>},
          {label:t("已返还 ATG"),value:<Money value={row.corrected_charged_atg}/>},{label:t("实际净扣费"),value:<Money value={row.net_charged_atg}/>},
        ]}/>
        {(row.reason||row.status==="failed")&&<Notice>{t(customerRequestReason(row.reason,row.status))}</Notice>}
        {!!row.unmeasured?.length&&<Notice>{t("部分用量无法确认，仅收取可核实部分的费用。")}</Notice>}
        <CallCharges item={row}/>
      </div>}
    </CustomerDrawer>}
  </>;
}
