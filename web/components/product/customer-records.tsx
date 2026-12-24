"use client";
import { recordedPoolName } from "@/lib/pool-text";
import { billingLabel } from "@/lib/model-billing";
import { useI18n } from "@/components/i18n";
import { localizeNumberText } from "@/lib/i18n";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { useEffect,useId,useRef,useState } from "react";
import { useIsFetching,useQuery,useQueryClient } from "@tanstack/react-query";
import { ArrowRight,Search } from "lucide-react";
import { downloadCSV,request } from "@/lib/api-client";
import { statementPage, dayRange, dayValue } from "./customer-statement";
import { RequestSchema } from "@/lib/contracts";
import { compareDecimal } from "@/lib/decimal";
import { customerRequestReason,pendingRequestStatuses as inFlight } from "@/lib/customer-request";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Empty,ErrorPanel,Heading,Loading,Money,Notice,Status,statusLabels,Table,When } from "./shared";
import { ContextHelp,CopyButton,DetailPairs } from "./customer-ui";
import { CustomerDrawer } from "./customer-drawer";
import { useProduct } from "./context";
import { modelTerm } from "./customer-models";
import { CustomerRequestResult } from "./customer-request-result";
import { ReportPeriod,monthRange,type ReportRange } from "./report-period";
import { resourceViewerKey,customerKeyList } from "./resource-page-query";

import { setListQuery, useListRecord, useDrawerScroll } from "./list-location";

export function useCursor(namespace: string, operatorID?: string) {
  const params=useSearchParams();
  const cursor=params?.get("cursor")||"", search=params?.get("q")||"";
  const [history,setHistory]=useState<string[]>(()=>cursor&&typeof window!=="undefined"&&Array.isArray(window.history.state?.trail)?window.history.state.trail:[]);
  const scope=operatorID?[namespace,operatorID]:[namespace];
  const refreshing=useIsFetching({queryKey:[...scope,cursor,search]})>0;
  return {cursor,history,search,refreshing,setSearch:(q:string,extra:Record<string,string>={})=>{
    setHistory([]);setListQuery({...extra,q,cursor:"",record:""},{trail:[]});
  },path:(base:string)=>{
    const args=new URLSearchParams();
    if(cursor)args.set("cursor",cursor);
    if(search)args.set("q",search);
    return base+(args.size?"?"+args:"");
  }, next:(value:string)=>{
    const trail=[...history,cursor];setHistory(trail);setListQuery({cursor:value,record:""},{trail});
  },previous:()=>{
    const prev=[...history];setListQuery({cursor:prev.pop()||"",record:""},{trail:prev});setHistory(prev);
  }};
}
export function RecordSearch({ paging, placeholder = "搜索业务编号、模型或关联记录", statuses, statusNames, hint }: { paging: ReturnType<typeof useCursor>; placeholder?: string; statuses?: string[]; statusNames?: Record<string, string>; hint?: string }) {
  const { t } = useI18n();
  const [value, setValue] = useState(paging.search);
  const hintID = useId();
  useEffect(() => { setValue(paging.search); }, [paging.search]);
  return <div className="mb-5"><form role="search" className="flex flex-wrap gap-3" onSubmit={event => { event.preventDefault(); paging.setSearch(value.trim()); }}><div className="relative min-w-0 flex-1 sm:max-w-xl"><Search aria-hidden="true" className="absolute left-3 top-3.5 h-4 w-4 text-ink-mute" /><Input type="search" aria-label={t("搜索明细")} aria-describedby={hint ? hintID : undefined} placeholder={t(placeholder)} className="pl-10" maxLength={200} value={value} onChange={event => setValue(event.target.value)} /></div><Button type="submit" variant="outline" aria-busy={paging.refreshing}>{t("查询")}</Button>{statuses && <select aria-label={t("快捷查询状态")} className="h-11 max-w-full rounded-control border border-hairline bg-canvas-raised px-3 text-sm" value={statuses.includes(paging.search) ? paging.search : ""} onChange={event => paging.setSearch(event.target.value)}><option value="">{t("快捷查询状态")}</option>{statuses.map(status => <option key={status} value={status}>{t(statusNames?.[status] || statusLabels[status] || status)}</option>)}</select>}{(paging.search || value) && <Button type="button" variant="ghost" onClick={() => { setValue(""); paging.setSearch(""); }}>{t("清除")}</Button>}</form>{hint && <p id={hintID} className="mt-2 text-xs leading-6 text-ink-mute">{t(hint)}</p>}</div>;
}
export function CursorControls({ paging, next }: { paging: ReturnType<typeof useCursor>; next?: string | null }) {
  const { t } = useI18n();
  return paging.history.length || paging.cursor || next ? <div className="mt-5 flex items-center justify-end gap-3"><span className="text-xs text-ink-mute">{t("第 {page} 页", { page: paging.history.length + 1 })}</span>{(!!paging.history.length||!!paging.cursor) && <Button variant="outline" onClick={paging.previous}>{t("上一页")}</Button>}{next && <Button variant="outline" onClick={() => paging.next(next)}>{t("下一页")}</Button>}</div> : null;
}
export const useCustomerRecord=useListRecord;
const creditSourceLabels: Record<string, string> = { ordinary_atg:"普通余额",commission: "佣金转入调用余额", external_atg: "外部 ATG", paid: "购买额度", purchase: "购买额度", purchased: "购买额度", package_gift: "套餐赠送", plan_gift: "套餐赠送", merchant_gift: "经营方赠送", operator_gift: "经营方赠送", kol_gift: "KOL 赠送", registration_gift: "注册赠送", manual_gift: "独立赠送", gift: "赠送额度" };
function CustomerStatement() {
  const { t } = useI18n();
  const [range] = useState(monthRange);
  const [busy, setBusy] = useState(false), [error, setError] = useState<unknown>();
  async function download(period: ReportRange) {
    setBusy(true);
    setError(undefined);
    try {
      await downloadCSV("/api/v1/me/statement?" + new URLSearchParams(period), "statement.csv");
    } catch (error) {
      setError(error);
    } finally {
      setBusy(false);
    }
  }
  return <details className="mb-5 rounded-card border border-hairline bg-canvas-raised p-4">
    <summary className="cursor-pointer font-medium">{t("下载对账单")}</summary>
    <div className="mt-4">
      <ReportPeriod range={range} autoApply={false} label="下载对账单" disabled={busy} onApply={download} />
      {!!error && <ErrorPanel error={error} />}
    </div>
  </details>;
}
export function CustomerRequests() {
  const { t, locale } = useI18n();
  const { session } = useProduct();
  const viewer = resourceViewerKey(session);
  const paging = useCursor("requests"), [selected, setSelected] = useCustomerRecord();
  const cache = useQueryClient();
  const listHeading = useRef<HTMLDivElement>(null);
  const detailTrigger = useRef<{ id: string; button: HTMLButtonElement }>(null);
  const params=useSearchParams();
  const [now]=useState(()=>new Date());
  const from=params?.get("from")||dayValue(new Date(now.getFullYear(),now.getMonth(),now.getDate()-29));
  const through=params?.get("through")||dayValue(now);
  const range=dayRange(from,through);
  const query=new URLSearchParams(range);
  for(const key of ["cursor","q","model","key_id","status","charge"]){
    const v=params?.get(key);if(v)query.set(key,v);
  }
  const keys=useQuery(customerKeyList(session));
  const latest=!paging.cursor&&through===dayValue(now);
  const detail = useQuery({ queryKey: ["request-detail", selected, viewer], queryFn: ({ signal }) => request(`/api/v1/me/requests/${encodeURIComponent(selected || "")}`, RequestSchema, { signal }), enabled: !!selected, refetchInterval: query => query.state.data && inFlight.includes(query.state.data.status) ? 3000 : false });
  const data = useQuery({ queryKey: ["requests", paging.cursor, paging.search,viewer,query.toString()], enabled:!!range, queryFn: ({signal}) => request("/api/v1/me/requests?"+query, statementPage, {signal}), refetchInterval: query => latest && query.state.data?.items.some(item => (item.id !== selected || detail.isError) && inFlight.includes(item.status)) ? 5000 : false });
  useDrawerScroll(!!data.data);
  useEffect(() => {
    const current = detail.data;
    if (!current || inFlight.includes(current.status)) return;
    if (data.data?.items.some(item => item.id === current.id && inFlight.includes(item.status))) {
      void cache.invalidateQueries({ queryKey: ["requests"] }, { cancelRefetch: false });
    }
  }, [cache, data.data, detail.data]);
  return <><div ref={listHeading} tabIndex={-1}><Heading title={t("使用记录")} actions={<Button variant="outline" onClick={() => void data.refetch()} disabled={data.isFetching}>{t("刷新记录")}</Button>} /></div>
    <div className="mb-4 flex flex-wrap gap-x-6 gap-y-1 text-sm text-ink-secondary" aria-live="polite">
      <span>{t("请求数")} <b className="text-ink">{data.data?.totals?.requests??"—"}</b></span>
      <span>{t("失败")} <b className="text-ink">{data.data?.totals?.failed??"—"}</b></span>
      <span>{t("实际净扣费")} {data.data?.totals?<Money value={data.data.totals.charged_atg}/>:"—"}</span>
      <span className="text-xs">{Intl.DateTimeFormat().resolvedOptions().timeZone}</span>
    </div>
    <form key={JSON.stringify([from,through,...["q","model","status","key_id","charge"].map(k=>params?.get(k))])}
      className="mb-4 grid items-end gap-2 text-xs text-ink-secondary sm:grid-cols-2 xl:grid-cols-4"
      onSubmit={event=>{
        event.preventDefault();
        const values=new FormData(event.currentTarget);
        const next=Object.fromEntries(Array.from(values).map(([k,v])=>[k,String(v).trim()]));
        if(!paging.cursor&&range&&next.from===from&&next.through===through&&["q","key_id","status","model","charge"].every(k=>next[k]===(params?.get(k)||""))){
          void data.refetch();
          return;
        }
        paging.setSearch(next.q,next);
      }}>
      <label>{t("开始日期")}<Input className="mt-1" required type="date" name="from" defaultValue={from}/></label>
      <label>{t("结束日期")}<Input className="mt-1" required type="date" name="through" defaultValue={through}/></label>
      <label>{t("模型")}<Input className="mt-1" name="model" maxLength={200} defaultValue={params?.get("model")||""}/></label>
      <label>API Key<select className="th-filter" name="key_id" defaultValue={params?.get("key_id")||""} key={keys.data?.items.length}>
        <option value="">{t("全部")}</option>{keys.data?.items.map(k=><option key={k.id} value={k.id}>{k.name}</option>)}
      </select></label>
      <label>{t("调用状态")}<select className="th-filter" name="status" defaultValue={params?.get("status")||""}>
        <option value="">{t("全部")}</option><option value="completed">{t("已完成")}</option><option value="failed">{t("失败")}</option><option value="pending">{t("进行中")}</option>
      </select></label>
      <label>{t("扣费")}<select className="th-filter" name="charge" defaultValue={params?.get("charge")||""}>
        <option value="">{t("全部")}</option><option value="charged">{t("已扣费")}</option><option value="uncharged">{t("未扣费")}</option><option value="corrected">{t("已冲正")}</option>
      </select></label>
      <label>{t("请求编号")}<Input className="mt-1" name="q" maxLength={200} defaultValue={paging.search}/></label>
      <div className="flex gap-2"><Button type="submit">{t("查询")}</Button><Button type="button" variant="outline" onClick={event=>{event.currentTarget.form?.reset();paging.setSearch("",{status:"",charge:"",model:"",key_id:"",from:"",through:""})}}>{t("重置筛选")}</Button></div>
    </form>
    {!range&&<Notice>{t("请选择不超过 31 天的有效日期范围。")}</Notice>}
    <CustomerStatement />
    {selected && <CustomerDrawer title={t("本次请求如何计费")} close={() => setSelected()} closeLabel={t("收起详情")}
      returnFocus={() => {
        const trigger = detailTrigger.current;
        detailTrigger.current = null;
        return trigger?.id === selected && trigger.button.isConnected ? trigger.button : listHeading.current;
      }}>
      {detail.isPending ? <Loading /> : detail.isError ? <ErrorPanel error={detail.error} requestIdLabel="HTTP 追踪编号" retry={() => void detail.refetch()} /> : <RequestDetail key={JSON.stringify([viewer, detail.data.id])} item={detail.data} />}
    </CustomerDrawer>}
    {!range ? null : data.isPending ? <Loading /> : data.isError ? <ErrorPanel error={data.error} requestIdLabel="HTTP 追踪编号" retry={() => void data.refetch()} /> : !data.data.items.length ? <Empty title={paging.search ? t("没有找到匹配请求") : t("还没有模型调用")}>{paging.search ? t("检查请求编号或清除搜索后重试。") : <div className="mt-4 flex flex-wrap justify-center gap-3"><Button asChild variant="outline"><Link href="/workspace/models">{t("接入应用")}</Link></Button><Button asChild><Link href="/workspace/playground">{t("体验模型")}</Link></Button></div>}</Empty> : <Card className="divide-y divide-hairline !py-0">
        {data.data.items.map(item => <article key={item.id} className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-4 gap-y-2 py-3 text-sm lg:grid-cols-[minmax(0,1fr)_minmax(6rem,auto)_minmax(7rem,auto)_auto]">
          <div className="min-w-0">
            <h2 className="break-all font-medium">{item.model_id}</h2>
            <p className="mt-1 break-words text-xs text-ink-secondary">
             {item.pool_name&&<>{recordedPoolName(item,locale)} · </>}{item.key_name} · {item.source && <>{t(item.source === "playground" ? "网页体验" : "API 调用")} · </>}<When value={item.created_at}/>
            </p>
            <p className="mt-1 break-all font-mono text-[11px] text-ink-mute">{item.id}</p>
          </div>
          <div className="text-right lg:text-left"><Status value={item.status}/></div>
          <div className="min-w-0 tabular-nums lg:text-right">
            <p className="mb-1 text-xs text-ink-mute">{t("实际净扣费")}</p>
            <Money value={item.net_charged_atg ?? item.charged_atg}/>
            {compareDecimal(item.held_atg,"0")>0 && <p className="mt-1 text-xs text-hold">{t("在途预占")} <Money value={item.held_atg}/></p>}
          </div>
          <Button size="sm" variant="outline" className="max-w-40 justify-self-end" onClick={event => { detailTrigger.current = { id: item.id, button: event.currentTarget }; setSelected(item.id); }}>{t("费用明细与结果")}<ArrowRight /></Button>
          {(item.reason || item.status === "failed") && <p className="col-span-full text-xs leading-5 text-hold">{t(customerRequestReason(item.reason, item.status))}</p>}
        </article>)}
      </Card>}
   <CursorControls paging={paging} next={data.data?.next_cursor} /><div className="mt-6"><ContextHelp title={t("预占、实际费用与内容保留")}><p>{t("预占是请求执行中的临时占用，实际结算后释放差额；重复查询或取得同一结果不会新增调用费。模型价格在受理时锁定，账单保留元数据及纠正关联。")}</p><p>{t("不提供长期会话或请求内容存储。暂存结果请在显示期限内取得，到期清理不会撤销已正确发生的费用。")}</p></ContextHelp></div></>;
}
const cacheWritePriceBasisLabels = {
  cache_write_unified: "统一缓存写入价",
  cache_write_highest_tier: "最高缓存写入档价",
  cache_write_input: "普通输入价",
};

function RequestDetail({ item }: { item: ReturnType<typeof RequestSchema.parse> }) {
  const { t, locale } = useI18n();
  const corrected = item.corrected_atg !== undefined && compareDecimal(item.corrected_atg, "0") > 0;
  return <div className="space-y-6"><div className="flex flex-wrap items-center justify-between gap-3"><Status value={item.status} /><CopyButton value={item.id} label={t("复制请求编号")} /></div><DetailPairs items={[{ label: t("请求编号"), value: <code className="break-all text-xs">{item.id}</code> }, { label: t("受理时间"), value: <When value={item.created_at} /> }, { label: t("公开模型"), value: item.model_id }, { label: t("使用 Key"), value: item.key_name }, ...(item.source ? [{ label: t("调用来源"), value: t(item.source === "playground" ? "网页体验" : "API 调用") }] : [])]} />{(item.reason || item.status === "failed") && <Notice>{t(customerRequestReason(item.reason, item.status))}</Notice>}
    <div className="grid gap-4 rounded-control bg-canvas p-5 sm:grid-cols-3"><div><p className="mb-2 text-xs text-ink-mute">{t("实际净扣费")}</p><p className="text-lg font-semibold"><Money value={item.net_charged_atg ?? item.charged_atg} /></p></div><div><p className="mb-2 text-xs text-ink-mute">{t("在途预占")}</p><Money value={item.held_atg} /></div><div><p className="mb-2 text-xs text-ink-mute">{t("实际用量计价")}</p>{item.net_actual_atg !== undefined || item.actual_atg !== undefined ? <Money value={item.net_actual_atg ?? item.actual_atg!} /> : <span className="text-sm text-ink-mute">{t("尚未结算")}</span>}</div></div>
    {item.reserved_atg!==undefined&&<div className="flex flex-wrap gap-x-6 gap-y-2 text-sm text-ink-secondary">
      <span>{t("受理时预占")} <Money value={item.reserved_atg} exact/></span>
      {item.released_atg!==undefined&&<span>{t("未扣部分已释放")} <Money value={item.released_atg} exact/></span>}
    </div>}
    {item.status==="failed"&&compareDecimal(item.charged_atg,"0")>0&&<Notice>{t("本次调用失败。服务商已提供用量，费用按下列计量记录结算。")}</Notice>}
    {!!item.unmeasured?.length&&<Notice>{t("部分用量无法确认，仅收取可核实部分的费用。")}</Notice>}
    {item.merchant_shortfall_atg !== undefined && compareDecimal(item.merchant_shortfall_atg, "0") > 0 && <Notice>{t("实际用量超出可扣服务额度的部分，由经营方承担")} <Money value={item.merchant_shortfall_atg} />{t("，此部分未从你的其他资产扣除。")}</Notice>}
    {corrected && <ContextHelp title={t("此请求有费用纠正，查看原始与净额")}><DetailPairs items={[{ label: t("原始用量计价"), value: <Money value={item.actual_atg || "0"} /> }, { label: t("原始实扣"), value: <Money value={item.charged_atg} /> }, { label: t("已纠正计价"), value: <Money value={item.corrected_atg!} /> }, { label: t("已返还实扣"), value: <Money value={item.corrected_charged_atg || "0"} /> }]} /><p>{t("以下明细保留原始受理和扣减事实，纠正不会覆盖原记录。")}</p></ContextHelp>}
    <CallCharges item={item}/>
    <section><h3 className="mb-3 text-sm font-semibold">{t("扣减了哪些额度")}</h3>{item.allocations?.length ? <div className="space-y-3">{item.allocations.map((allocation, index) => { const orderID = allocation.source_name.startsWith("订单 ") ? allocation.source_name.slice(3) : undefined; return <div key={`${allocation.source_name}:${index}`} className="rounded-control border border-hairline p-4"><div className="flex flex-wrap justify-between gap-3"><p className="break-all text-sm">{orderID || allocation.source_name==="外部 ATG" || allocation.source_name.startsWith("权益来源 ") ? t(allocation.source_name) : allocation.source_name}</p><Money value={allocation.amount_atg} /></div><div className="mt-3 flex flex-wrap gap-x-5 gap-y-2 text-xs text-ink-secondary">{allocation.sources?.length ? allocation.sources.map((source, i) => <span key={i}>{t(creditSourceLabels[source.kind] || source.kind)} <Money value={source.amount_atg} /></span>) : <span>{allocation.kind.split(" + ").map(kind => t(creditSourceLabels[kind] || kind)).join(" + ")}</span>}</div>{orderID && <Link href={`/workspace/orders?record=${encodeURIComponent(orderID)}`} className="mt-3 inline-block text-xs text-brand-emphasis underline">{t("查看来源订单与交付")}</Link>}</div>; })}</div> : <p className="text-sm text-ink-mute">{t("尚无额度扣减来源记录。")}</p>}</section>
    {(item.result_url || item.result_expires_at || ["completed", "succeeded"].includes(item.status)) && <CustomerRequestResult requestID={item.id} resultURL={item.result_url} expiresAt={item.result_expires_at} />}
  </div>;
}

export function CallCharges({item}:{item:Pick<ReturnType<typeof RequestSchema.parse>, "status"|"meter_source"|"reason"|"unmeasured"|"components">}) {
  const { t, locale } = useI18n();
  return <section>
      <h3 className="mb-3 flex flex-wrap items-center gap-2 text-sm font-semibold">{t("价格快照与计量")}
        {(item.meter_source==="estimated_output"||item.reason==="estimated_usage")&&<Status value="estimated_usage"/>}
        {!!item.unmeasured?.length&&<Status value="partial_usage"/>}
      </h3>
      {item.components?.length ? <Table rows={item.components} getID={component => component.component} columns={[
        { label: t("计量组成"), cell: component => component.component === "precision_carry" ? t("累计精度调整") : component.label ? billingLabel(component.label, t, component.component) : modelTerm(component.component, t) },
        { label: t("实际用量"), cell: component => `${localizeNumberText(component.quantity, locale)} ${modelTerm(component.unit, t)}` },
        { label: t("受理时单价"), cell: component => {
          const rate = component.price_description ? t(component.price_description) : component.price_atg ? <Money value={component.price_atg} /> : t("未提供");
          if (!component.price_basis) return rate;
          const basis = t(cacheWritePriceBasisLabels[component.price_basis]);
          const pricedBy = component.price_component && billingLabel(component.price_label || component.price_component, t, component.price_component);
          return <div className="space-y-1"><div>{rate}</div><div className="text-xs text-ink-secondary">{pricedBy ? `${basis} · ${pricedBy}` : basis}</div></div>;
        } },
        { label: t("金额"), cell: component => <Money value={component.amount_atg} /> },
      ]} /> : <p className="text-sm text-ink-mute">{inFlight.includes(item.status) ? t("请求仍在处理，结算后展示计量及价格依据。") : t("该请求尚无计量明细。")}</p>}
    </section>;
}
