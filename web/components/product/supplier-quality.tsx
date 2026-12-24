"use client";

import { recordedPoolName } from "@/lib/pool-text";
import { type ReactNode, useMemo, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ArrowRight, RefreshCw, Search } from "lucide-react";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { request } from "@/lib/api-client";
import { SupplierQualitySchema, type SupplierQualityRow as Row } from "@/lib/contracts";
import { localeTags, type Translator } from "@/lib/i18n";
import { useProduct } from "./context";
import { CustomerDrawer } from "./customer-drawer";
import { fieldClass, Pair, Segments } from "./atg-ui";
import { billingOperationNames } from "./model-pricing-config";
import { resourceViewerKey } from "./resource-page-query";
import { Empty, ErrorPanel, Heading, Loading, Table, When } from "./shared";

const periods = [["24h","近 24 小时"],["7d","近 7 天"],["30d","近 30 天"]] as const;
const rowKey = (r: Row) => JSON.stringify([r.route_id, r.connection_id, r.model_name, r.upstream_model, r.operation, r.streaming]);
const issues = (r: Row) => r.estimated + r.partial + r.unmetered;
const metrics = {
  attempts: (r: Row) => r.attempts,
  success: (r: Row) => r.succeeded / r.attempts,
  duration: (r: Row) => r.duration_p50_ms,
  first: (r: Row) => r.first_p50_ms,
  speed: (r: Row) => r.effective_tps,
  issues: (r: Row) => r.succeeded ? issues(r) / r.succeeded : null,
};
type Metric = keyof typeof metrics;
function compare(a: Row,b: Row,metric: Metric,asc: boolean) {
  const x = metrics[metric](a), y = metrics[metric](b);
  if (x === y) return b.attempts - a.attempts;
  if (x === null) return 1;
  if (y === null) return -1;
  return asc ? x-y : y-x;
}
function connection(row: Row, t: Translator) {
  return row.connection_name || t("历史连接 {id}", {id:row.connection_id.slice(-8)});
}
function operation(row: Row, t: Translator) {
  const label = billingOperationNames[row.operation];
  return [label ? t(label) : row.operation, row.streaming ? t("流式") : t("非流式")].join(" · ");
}

function formatters(tag: string) {
  const number = new Intl.NumberFormat(tag,{maximumFractionDigits:2});
  const pct = new Intl.NumberFormat(tag,{style:"percent",maximumFractionDigits:2});
  const ms = (v: number|null) => v === null ? "—" : v < 1000 ? number.format(v)+" ms" : number.format(v/1000)+" s";
  const speed = (v: number|null) => v === null ? "—" : number.format(v)+" t/s";
  const rate = (v: number|null) => v === null ? "—" : pct.format(v);
  return {ms,speed,rate,n:number.format};
}
const pageSize = 30;

export function SupplierQualityScreen({operatorID}:{operatorID:string}) {
  const {session} = useProduct();
  const {t} = useI18n();
  const workspace = session?.kind === "staff" ? session.workspaces.find(w=>w.operator.id===operatorID) : undefined;
  const [period,setPeriod] = useState<(typeof periods)[number][0]>("7d");
  const data = useQuery({
    queryKey:["supplier-quality",operatorID,resourceViewerKey(session,workspace),period],
    queryFn:({signal}) => request("/api/v1/operators/"+encodeURIComponent(operatorID)+"/reports/supplier-quality?period="+period,SupplierQualitySchema,{signal}),
    staleTime:60000, refetchOnWindowFocus:false,
  });
  return <>
    <Heading title="供应商质量" description="按真实调用比较同一模型的不同线路。每次上游尝试单独统计，重试也计入。" actions={<>
      <Segments choices={periods} value={period} change={setPeriod}/>
      <Button variant="outline" size="sm" disabled={data.isFetching} onClick={()=>void data.refetch()}>
        <RefreshCw aria-hidden="true" className={data.isFetching?"animate-spin motion-reduce:animate-none":""}/>{t("刷新")}
      </Button>
    </>}/>
    <QualityTable key={operatorID} report={data.isError ? undefined : data.data}
      fallback={data.isError ? <ErrorPanel error={data.error} retry={data.refetch}/> : <Loading/>}/>
  </>;
}

function QualityTable({report,fallback}:{report?:{rows:Row[];from:string;to:string};fallback:ReactNode}) {
  const {t,locale} = useI18n();
  const {n,rate,ms,speed} = useMemo(()=>formatters(localeTags[locale]),[locale]);
  const [search,setSearch] = useState("");
  const [model,setModel] = useState("");
  const [supplier,setSupplier] = useState({id:"",name:""});
  const [capability,setCapability] = useState("");
  const [mode,setMode] = useState("");
  const [sort,setSort] = useState<{metric:Metric;asc:boolean}>({metric:"attempts",asc:false});
  const [page,setPage] = useState(0);
  const [selected,setSelected] = useState("");
  const trigger = useRef<HTMLButtonElement|null>(null);
  // Keep the same comparison when switching periods, even if one has no traffic.
  if (!report) return fallback;
  const {rows,from,to} = report;
  const detail = rows.find(r=>rowKey(r)===selected);
  const connections = new Map(rows.map(r=>[r.connection_id,connection(r,t)]));
  if (supplier.id && !connections.has(supplier.id)) connections.set(supplier.id,supplier.name);
  const models = [...new Set([model,...rows.map(r=>r.model_name)].filter(Boolean))].sort();
  const capabilities = [...new Set([capability,...rows.map(r=>r.operation)].filter(Boolean))].sort();
  const query = search.trim().toLowerCase();
  const visible = rows.filter(r=>
    (!model || r.model_name===model) && (!supplier.id || r.connection_id===supplier.id) &&
    (!capability || r.operation===capability) && (!mode || r.streaming===(mode==="stream")) &&
    (!query || [connection(r,t),r.model_name,r.pool_name,recordedPoolName(r,locale),r.upstream_model].some(s=>s.toLowerCase().includes(query)))
  ).sort((a,b)=>compare(a,b,sort.metric,sort.asc));
  const last = Math.max(0,Math.ceil(visible.length/pageSize)-1);
  const current = Math.min(last,page);
  const count = visible.reduce((sum,r)=>sum+r.attempts,0);
  const filter = (set:(next:string)=>void,value:string) => {set(value);setPage(0);};
  const order = (metric:Metric) => ({
    direction:sort.metric!==metric?undefined:sort.asc?"ascending" as const:"descending" as const,
    change:()=>{setSort({metric,asc:sort.metric===metric?!sort.asc:metric==="first"||metric==="duration"});setPage(0);},
  });
  const breakdown = (main:string,sub:string) => <div className="whitespace-nowrap tabular-nums">
    <div className="font-medium">{main}</div>
    <div className="text-xs text-ink-secondary">{sub}</div>
  </div>;
  const latency = (p50:number|null,p95:number|null) => p50===null ? "—" : breakdown(ms(p50),"P95 "+ms(p95));
  return <div className="th-quality min-w-0 space-y-4">
    <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1 text-xs text-ink-secondary">
      <span><When value={from}/> – <When value={to}/></span>
      <span aria-live="polite">{t("{groups} 组对比数据 · {count} 次上游尝试",{groups:n(visible.length),count:n(count)})}</span>
    </div>
    {!rows.length ? <Empty title={t("这段时间没有已结束的上游调用")}>{t("可延长时间范围，或在产生真实调用后刷新。")}</Empty> : <>
      <div className="th-quality-filters">
        <label className="relative col-span-2 min-w-0">
          <Search aria-hidden="true" size={16} className="absolute left-3 top-3.5 text-ink-mute"/>
          <Input type="search" aria-label={t("搜索供应商、模型或池")} placeholder={t("搜索供应商、模型或池")} value={search}
            onChange={e=>filter(setSearch,e.target.value)} className="min-h-11 pl-9"/>
        </label>
        <select className={fieldClass+" min-w-0"} value={model} aria-label={t("公开模型")} onChange={e=>filter(setModel,e.target.value)}>
          <option value="">{t("全部模型")}</option>
          {models.map(name=><option key={name} value={name}>{name}</option>)}
        </select>
        <select className={fieldClass+" min-w-0"} value={supplier.id} aria-label={t("供应商连接")} onChange={e=>{
          const id=e.target.value;
          setSupplier({id,name:connections.get(id) ?? ""}); setPage(0);
        }}>
          <option value="">{t("全部供应商连接")}</option>
          {[...connections].sort((a,b)=>a[1].localeCompare(b[1])).map(([id,name])=><option key={id} value={id}>{name}</option>)}
        </select>
        <select className={fieldClass+" min-w-0"} value={capability} aria-label={t("调用能力")} onChange={e=>filter(setCapability,e.target.value)}>
          <option value="">{t("全部能力")}</option>
          {capabilities.map(op=><option key={op} value={op}>{billingOperationNames[op]?t(billingOperationNames[op]):op}</option>)}
        </select>
        <select className={fieldClass+" min-w-0"} value={mode} aria-label={t("响应方式")} onChange={e=>filter(setMode,e.target.value)}>
          <option value="">{t("全部响应方式")}</option><option value="stream">{t("流式")}</option><option value="standard">{t("非流式")}</option>
        </select>
      </div>
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1 text-xs text-ink-secondary">
        <span>{t("耗时与速率默认显示中位数。少于 10 次的样本仅供参考。")}</span>
        {(search||model||supplier.id||capability||mode) && <Button variant="link" size="sm" onClick={()=>{
          setSearch("");setModel("");setSupplier({id:"",name:""});setCapability("");setMode("");setPage(0);
        }}>{t("清除筛选")}</Button>}
      </div>
      {!visible.length ? <Empty title={t("没有匹配的线路")}/> :
        <Table<Row> compact rows={visible.slice(current*pageSize,(current+1)*pageSize)} getID={rowKey} columns={[
          {label:"供应商连接",cell:r=><div className="max-w-56">
            <span className="font-medium">{connection(r,t)}</span>
            <p className="mt-1 text-xs text-ink-secondary">{r.upstream_model}</p>
          </div>},
          {label:"公开模型",cell:r=><div className="max-w-64">
            <button type="button" className="text-left font-medium text-brand-emphasis hover:underline [overflow-wrap:anywhere]"
              title={t("比较同名模型")} onClick={()=>{setSearch("");setSupplier({id:"",name:""});filter(setModel,r.model_name);}}>
              {r.model_name}
            </button>
            <p className="mt-1 text-xs text-ink-secondary">{[recordedPoolName(r,locale),operation(r,t)].filter(Boolean).join(" · ")}</p>
          </div>},
          {label:"样本量",align:"right",sort:order("attempts"),cell:r=><>
            {breakdown(n(r.attempts),r.attempts<10?t("样本少"):"")}
            {r.retries>0 && <div className="text-xs text-ink-secondary">
              {r.retries===r.attempts?t("仅重试"):t("重试 {count} 次",{count:n(r.retries)})}
            </div>}
          </>},
          {label:"成功率",align:"right",sort:order("success"),cell:r=>breakdown(rate(metrics.success(r)),n(r.succeeded)+" / "+n(r.attempts))},
          {label:"首个输出",align:"right",sort:order("first"),cell:r=>latency(r.first_p50_ms,r.first_p95_ms)},
          {label:"总耗时",align:"right",sort:order("duration"),cell:r=>latency(r.duration_p50_ms,r.duration_p95_ms)},
          {label:"有效速率",align:"right",sort:order("speed"),cell:r=><span className="whitespace-nowrap tabular-nums">{speed(r.effective_tps)}</span>},
          {label:"计量异常率",align:"right",sort:order("issues"),cell:r=>r.succeeded?breakdown(rate(metrics.issues(r)),n(issues(r))+" / "+n(r.succeeded)):"—"},
          {label:"操作",align:"right",cell:r=><Button size="sm" variant="outline" onClick={e=>{trigger.current=e.currentTarget;setSelected(rowKey(r));}}>
            {t("详情")}<ArrowRight aria-hidden="true"/>
          </Button>},
        ]}/>}
      {last>0 && <div className="flex flex-wrap items-center justify-end gap-2 text-sm">
        <Button variant="outline" size="sm" disabled={!current} onClick={()=>setPage(current-1)}>{t("上一页")}</Button>
        <span>{current+1} / {last+1}</span>
        <Button variant="outline" size="sm" disabled={current===last} onClick={()=>setPage(current+1)}>{t("下一页")}</Button>
      </div>}
      <details className="th-help-inline">
        <summary>{t("统计口径")}</summary>
        <div className="max-w-4xl space-y-2 py-1 leading-6">
          <p>{t("按请求受理时间筛选。每条线路的成功率按成功次数除以已结束的尝试次数计算。请求拒绝也计入失败，请结合详情判断原因。")}</p>
          <p>{t("耗时只统计成功调用。P95 表示 95% 的样本不超过这个耗时。首个输出从发起流式调用计至收到首段文本、推理或工具参数。")}</p>
          <p>{t("有效速率为确认的输出 Token 数除以总耗时，包含等待时间。计量异常率为成功调用中估算、部分计量或缺少用量的比例。")}</p>
          <p>{t("点击模型名可跨池比较。— 表示没有适用的样本。")}</p>
        </div>
      </details>
    </>}
    {detail && <QualityDetail row={detail} close={()=>setSelected("")} returnFocus={()=>trigger.current}/>}
  </div>;
}

function QualityDetail({row:r,close,returnFocus}:{row:Row;close:()=>void;returnFocus:()=>HTMLElement|null}) {
  const {t,locale} = useI18n();
  const {ms,speed,n,rate} = formatters(localeTags[locale]);
  const failureRows:[string,number][] = [
    ["超时",r.timeouts], ["限流",r.limited], ["鉴权、权限或余额",r.access_errors],
    ["其他请求拒绝（4xx）",r.rejections], ["其他上游错误（5xx）",r.server_errors],
    ["平台处理异常",r.local_errors], ["请求取消",r.cancelled], ["其他或结果未知",r.other_errors],
  ];
  const sample = (value:string,count:number) => count ? <>{value}<span className="ml-2 text-xs text-ink-secondary">{t("{count} 次",{count:n(count)})}</span></> : "—";
  const success = (ok:number,all:number) => all ? rate(ok/all)+" · "+n(ok)+" / "+n(all) : "—";
  return <CustomerDrawer title={connection(r,t)} description={[recordedPoolName(r,locale),r.model_name,operation(r,t)].filter(Boolean).join(" · ")}
    close={close} closeLabel={t("关闭详情")} returnFocus={returnFocus}>
    <dl className="divide-y divide-hairline">
      <Pair label="供应商模型">{r.upstream_model||"—"}</Pair>
      <Pair label="线路 ID">{r.route_id}</Pair>
      <Pair label="成功率">{success(r.succeeded,r.attempts)}</Pair>
      {r.retries>0 && <>
        <Pair label="首次尝试成功率">{success(r.succeeded-r.retry_succeeded,r.attempts-r.retries)}</Pair>
        <Pair label="重试成功率">{success(r.retry_succeeded,r.retries)}</Pair>
      </>}
    </dl>
    {r.retries>0 && <p className="mt-2 text-xs leading-5 text-ink-secondary">
      {t("重试样本来自此前已在其他线路失败的请求。相同参数可能被多条线路拒绝，请结合失败原因比较。")}
    </p>}
    {r.attempts<10 && <p className="mt-2 text-xs text-ink-secondary">{t("样本少于 10 次，请谨慎比较。")}</p>}
    <h3 className="mb-2 mt-6 font-semibold">{t("耗时与速率")}</h3>
    <dl className="divide-y divide-hairline">
      <Pair label="首个输出 · P50 / P95">{sample(ms(r.first_p50_ms)+" / "+ms(r.first_p95_ms),r.first_samples)}</Pair>
      <Pair label="总耗时 · P50 / P95">{sample(ms(r.duration_p50_ms)+" / "+ms(r.duration_p95_ms),r.duration_samples)}</Pair>
      <Pair label="有效速率 · P50">{sample(speed(r.effective_tps),r.rate_samples)}</Pair>
      {r.streaming && <Pair label="流式生成速率 · P50">{sample(speed(r.stream_tps),r.stream_samples)}</Pair>}
    </dl>
    <p className="mt-2 text-xs leading-5 text-ink-secondary">{t("有效速率包含等待时间。只使用完整计量的文本输出 Token，可能包含推理用量。")}
      {r.streaming && <> {t("流式生成速率按首末输出间隔和输出 Token 数减一估算，单段输出不计。")}</>}
    </p>
    <h3 className="mb-2 mt-6 font-semibold">{t("未成功的尝试")} · {n(r.attempts-r.succeeded)}</h3>
    {r.attempts>r.succeeded && <dl className="divide-y divide-hairline">
      {failureRows.filter(([,v])=>v>0).map(([label,value])=><Pair label={label} key={label}>{n(value)}</Pair>)}
    </dl>}
    <h3 className="mb-2 mt-6 font-semibold">{t("成功调用中的计量异常")} · {rate(metrics.issues(r))}</h3>
    <dl className="divide-y divide-hairline">
      <Pair label="估算扣费">{n(r.estimated)}</Pair>
      <Pair label="部分计量">{n(r.partial)}</Pair>
      <Pair label="缺少用量">{n(r.unmetered)}</Pair>
    </dl>
  </CustomerDrawer>;
}
