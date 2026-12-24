"use client";
import { KVAmounts } from "./kvoucher";
import Link from "next/link";
import { useState } from "react";
import { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { compareDecimal } from "@/lib/decimal";
import { ExceptionSchema,OrderSchema,ReceiptSchema,PayoutSchema,saleStatus,usdtNetwork,type Order,type Payout } from "@/lib/atg";
import { ATGField,ATGPage,ATGRecord,Conversion,Done,Pair,QuoteDetails,RecordID,Segments,fieldClass,payoutLabels,saleLabels,paymentLabels,deliveryLabels,useATG } from "./atg-ui";
import { CashFields,FactPanel,Party,PartyPicker,usePartyFilter,ReceiptFields,asText,atgScope,receipt } from "./atg-operator-shared";
import { CustomerDrawer } from "./customer-drawer";
import { useOrderDeadlineClock } from "./customer-ui";
import { useSearchParams } from "next/navigation";
import { useListRecord,setListQuery } from "./list-location";
import { HistoryButton } from "./atg-history";
import { ErrorPanel,Heading,Loading,Money,Notice,Status,Table,When,useCommand } from "./shared";

export function OperatorOrders({operatorID,finance}:{operatorID:string;finance:boolean}) {
  const {t}=useI18n();
  const [customer,setCustomer]=usePartyFilter("orders");
  const filters=useSearchParams();
  const status=filters?.get("status")||"";
  const payment=filters?.get("payment_status")||"";
  const delivery=filters?.get("delivery_status")||"";
  const orderID=filters?.get("order_id")||"";
  const [query,setQuery]=useState(orderID);
  const setFilter=(key:string,value:string)=>setListQuery({[key]:value,orders_page:""});
  const [selected,select]=useListRecord();
  const path=atgScope(operatorID)+"/orders?"+new URLSearchParams({order_id:orderID,status,payment_status:payment,delivery_status:delivery,customer:customer?.value||""});
  return <>
    <Heading title={t("订单与收款")} actions={<HistoryButton base={atgScope(operatorID)} view="orders"/>} description={t("线上收款自动交付。线下转账请核对实际到账时间、流水和金额后登记。")}/>
    <Card>
      <form className="mb-5 grid grid-cols-2 items-center gap-2 md:grid-cols-3 xl:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto_auto_auto_auto]" onSubmit={e=>{e.preventDefault();setFilter("order_id",query.trim());}}>
        <Input aria-label={t("订单编号")} placeholder={t("订单编号")} type="search" value={query} onChange={e=>{setQuery(e.target.value);if(!e.target.value)setFilter("order_id","");}}/>
        <PartyPicker operatorID={operatorID} selected={customer} change={setCustomer}/>
        <select aria-label={t("状态")} className={fieldClass} value={status} onChange={e=>setFilter("status",e.target.value)}>
          <option value="">{t("全部")}</option>{Object.entries(saleLabels).map(([k,v])=><option key={k} value={k}>{t(v)}</option>)}
        </select>
        <select aria-label={t("收款状态")} className={fieldClass} value={payment} onChange={e=>setFilter("payment_status",e.target.value)}>
          <option value="">{t("收款状态")}</option><option value="offline_pending">{t("待确认线下收款")}</option>{Object.entries(paymentLabels).map(([k,v])=><option key={k} value={k}>{t(v)}</option>)}
        </select>
        <select aria-label={t("交付进度")} className={fieldClass} value={delivery} onChange={e=>setFilter("delivery_status",e.target.value)}>
          <option value="">{t("交付进度")}</option>{Object.entries(deliveryLabels).map(([k,v])=><option key={k} value={k}>{t(v)}</option>)}
        </select>
        <Button variant="outline">{t("查询")}</Button>
      </form>
      <ATGPage path={path} schema={OrderSchema}>{rows=><OrderTable rows={rows} select={row=>select(row.id)}/>}</ATGPage>
    </Card>
    {selected && <ATGRecord path={atgScope(operatorID)+"/orders"} id={selected} param="order_id" schema={OrderSchema} close={()=>select()}>
      {order=><ReceiptDrawer key={order.id} operatorID={operatorID} order={order} finance={finance} close={()=>select()}/>}
    </ATGRecord>}
  </>;
}

function OrderTable({rows,select}:{rows:Order[];select:(row:Order)=>void}) {
  const {t}=useI18n();
  const now=useOrderDeadlineClock(rows.map(row=>row.status==="pending"?row.expires_at:null));
  return <Table compact rows={rows} getID={r=>r.id} columns={[
    {label:"订单编号",cell:r=><><RecordID value={r.id}/><div className="text-xs text-ink-mute"><When value={r.created_at}/></div></>},
    {label:"客户",cell:r=><Party id={r.customer_id} name={r.party_name}/>},
    {label:"应付金额",cell:r=><Money value={r.amount} unit={r.currency} exact/>,align:"right"},
    {label:"到账额度",cell:r=><Money value={r.quantity}/>,align:"right"},
    {label:"收款状态",cell:r=><><Status labels={paymentLabels} value={r.payment_status||"unpaid"}/><div className="text-xs text-ink-mute">{r.quote?.method_name}</div></>},
    {label:"交付进度",cell:r=>saleStatus(r,now)==="expired"&&!r.completed_at?<Status labels={saleLabels} value="expired"/>:<Status labels={deliveryLabels} value={r.delivery_status||"waiting"}/>},
    {label:"操作",cell:r=><Button variant="outline" size="sm" onClick={()=>select(r)}>{t("详情")}</Button>}
  ]}/>;
}

function ReceiptDrawer({operatorID,order:o,close,finance}:{operatorID:string;order:Order;close:()=>void;finance:boolean}) {
  const {t}=useI18n();
  const now=useOrderDeadlineClock([o.expires_at]);
  const status=saleStatus(o,now);
  const cmd=useCommand(atgScope(operatorID)+"/receive",ReceiptSchema);
  const [draft,setDraft]=useState<ReturnType<typeof receipt>&{paid_at:string}>();
  // The receipt may arrive before the background order refresh.
  const payment = cmd.result?.payment;
  const receipts = o.receipts || [];
  const pendingRefresh = payment && !receipts.some(row=>row.id===payment.id);
  const latest = pendingRefresh && cmd.result && !cmd.result.exception ? cmd.result.order : undefined;
  const completed = o.completed_at || latest?.completed_at;
  const paymentStatus = latest ? "paid" : pendingRefresh && o.payment_status!=="paid" ? "exception" : o.payment_status;
  const deliveryStatus = latest ? (completed ? "delivered" : "processing") : o.delivery_status;
  const abnormal=status!=="pending" || o.payment_status==="paid" || !!draft &&
    (o.currency!==draft.currency||compareDecimal(o.amount,draft.amount)!==0||Date.parse(draft.paid_at)>Date.parse(o.expires_at));
  return <CustomerDrawer title={t("订单详情")} close={close} blocked={cmd.busy}>
    <FactPanel name="订单编号" value={o.id} createdAt={o.created_at}>
      <Pair label="客户"><Party name={o.party_name} id={o.customer_id}/></Pair>
      <Pair label="状态"><Status value={latest?.status||status} labels={saleLabels}/></Pair>
      {paymentStatus&&<Pair label="收款状态"><Status labels={paymentLabels} value={paymentStatus}/></Pair>}
      {finance&&o.transaction_id&&<Pair label="链上交易编号"><RecordID value={o.transaction_id}/></Pair>}
      <Pair label="付款期限"><When value={o.expires_at} seconds/></Pair>
      {completed&&<Pair label="到账时间"><When value={completed} seconds/></Pair>}
      {deliveryStatus&&<Pair label="交付进度"><Status labels={deliveryLabels} value={deliveryStatus}/></Pair>}
      {o.commission_atg && <Pair label="佣金"><Money value={o.commission_atg}/></Pair>}
    </FactPanel>
    {o.quote && <QuoteDetails quote={o.quote}/>}
    <KVAmounts order={o}/>
    {o.kvoucher&&["review","confirming"].includes(o.kvoucher.state)&&<Notice>{t("渠道付款信息尚未核实，请根据 KVoucher 订单号核对。")}</Notice>}
    {finance && pendingRefresh && <ReceiptFact row={payment}/>}
    {finance && receipts.map(row=><ReceiptFact key={row.id} row={row}/>)}
    {cmd.result ? <div className="mt-4">{cmd.result.exception ?
      <Notice>{t("已记入异常收款，未发放 ATG。")} <Link className="underline" href={`/manage/${operatorID}/payments`}>{t("异常收款")}</Link></Notice> :
      completed?<Done message="已确认收款并发放 ATG"/>:<Notice>{t("已确认收款，正在交付 ATG，请勿重复付款。")}</Notice>}</div> : finance && o.quote?.provider==="offline" &&
      <details open={status==="pending"&&o.payment_status==="unpaid"} className="mt-4 border-t border-hairline pt-4">
        <summary className="cursor-pointer text-sm font-medium">{status==="pending"?t("登记线下收款"):t("登记迟到或重复收款")}</summary>
        <form hidden={!!draft} onSubmit={e=>{e.preventDefault();const data=new FormData(e.currentTarget);setDraft({...receipt(data),paid_at:new Date(asText(data,"paid_at")).toISOString()});}}>
          <div className="mt-4 grid gap-4">
            <CashFields currency={o.currency} amount={o.amount}/>
            <ATGField label="实际到账时间"><Input type="datetime-local" name="paid_at" step={1} required/></ATGField>
            <ReceiptFields/>
            <Button type="submit">{t("核对收款信息")}</Button>
          </div>
        </form>
        {draft && <div className="mt-4 space-y-4">
          <dl><Pair label="实收金额"><Money value={draft.amount} unit={draft.currency} exact/></Pair><Pair label="收款流水号">{draft.reference}</Pair><Pair label="实际到账时间"><When value={draft.paid_at} seconds/></Pair></dl>
          {abnormal && <Notice>{t("订单已结束或实收与订单不符。仅登记异常，不发放 ATG。")}</Notice>}
          {!!cmd.error && <ErrorPanel compact error={cmd.error}/>}
          <div className="flex flex-wrap gap-2">
            <Button disabled={cmd.busy} onClick={()=>void cmd.run({...draft,order_id:o.id})}>{cmd.unresolved?t("重试本次操作"):abnormal?t("确认登记异常"):t("确认到账并发放")}</Button>
            <Button variant="outline" disabled={cmd.busy||cmd.unresolved} onClick={()=>{cmd.reset();setDraft(undefined);}}>{t("返回修改")}</Button>
          </div>
        </div>}
      </details>}
  </CustomerDrawer>;
}

type Exception = z.infer<typeof ExceptionSchema>;
const exceptionLabels:Record<string,string>={channel_refunded:"渠道已退款",closed:"关单后确认",delivery_timeout:"交付超时",mismatch:"金额或币种不符",duplicate:"重复付款",before_order:"付款早于下单",late:"逾期付款",unmatched:"未匹配到订单",legacy:"历史异常收款"};
function ReceiptFact({row}:{row:Exception}){
  const {t}=useI18n();
  const chain=usdtNetwork(row.provider);
  return <dl className="mt-4 border-t border-hairline py-3">
    {chain && <Pair label="收款网络">{chain.network}</Pair>}
    {row.receiving_address && <Pair label="收款地址"><code className="select-all break-all">{row.receiving_address}</code></Pair>}
    <Pair label="收款流水号">{row.reference}</Pair>
    <Pair label="实收金额"><Money value={row.amount} unit={row.currency} exact/></Pair>
    <Pair label="实际到账时间">{row.paid_at?<When value={row.paid_at} seconds/>:"—"}</Pair>
    {row.notified_at&&<Pair label="通知时间"><When value={row.notified_at} seconds/></Pair>}
    <Pair label="登记时间"><When value={row.created_at} seconds/></Pair>
    {row.staff_id&&<Pair label="登记人"><RecordID value={row.staff_id}/></Pair>}
    {row.note&&<Pair label="备注">{row.note}</Pair>}
    {row.exception_code&&<Pair label="异常原因">{t(exceptionLabels[row.exception_code]||"异常收款")}</Pair>}
    {row.resolved_at&&<><Pair label="处理结果">{row.supplied&&t("已补交付")} {row.resolution}</Pair>
      <Pair label="处理时间"><When value={row.resolved_at} seconds/></Pair>
      {row.resolved_by&&<Pair label="处理人"><RecordID value={row.resolved_by}/></Pair>}</>}
  </dl>;
}

export function ReceiptExceptions({operatorID}:{operatorID:string}) {
  const {t}=useI18n();
  const filter=useSearchParams()?.get("status")==="all"?"":"pending";
  const [selected,select]=useListRecord();
  const path=atgScope(operatorID);
  return <>
    <Heading title={t("异常收款")} actions={<HistoryButton base={path} view="receipts"/>} description={t("按时到账但未交付的款项可核实后补交付。迟付、重复或金额不符的款项只登记处理结果。")}/>
    <Card><div className="mb-4"><Segments value={filter} change={status=>setListQuery({status:status||"all",exceptions_page:""})} choices={[["pending","待处理"],["","全部"]]}/></div>
      <ATGPage path={path+"/exceptions?status="+filter} schema={ExceptionSchema}>{rows=>
        <Table rows={rows} getID={r=>r.id} columns={[
          {label:"登记时间",cell:r=><When value={r.created_at}/>},
          {label:"订单编号",cell:r=>r.order_id?<Link className="text-brand-emphasis" href={`/manage/${operatorID}/orders?record=${r.order_id}`}>{r.order_id.slice(0,8)}…</Link>:t("未匹配到订单")},
          {label:"收款流水号",cell:r=><span className="block max-w-56 truncate" title={r.reference}>{r.reference}</span>},
          {label:"实收金额",cell:r=><Money value={r.amount} unit={r.currency} exact/>},
          {label:"状态",cell:r=>t(r.resolved_at?"已处理":"待处理")},
          {label:"操作",cell:r=><Button size="sm" variant="outline" onClick={()=>select(r.id)}>{t("详情")}</Button>}
        ]}/>}</ATGPage>
    </Card>
    {selected && <ATGRecord path={path+"/exceptions"} id={selected} schema={ExceptionSchema} close={()=>select()}>
      {row=><ExceptionDrawer key={row.id} path={path} selected={row} close={()=>select()}/>}
    </ATGRecord>}
  </>;
}

function ExceptionDrawer({path,selected,close}:{path:string;selected:Exception;close:()=>void}){
  const {t}=useI18n();
  const resolve=useCommand(path+"/resolve",z.object({id:z.string(),status:z.literal("resolved")}));
  const supplement=useCommand(path+"/supplement",ReceiptSchema);
  const [action,setAction]=useState<"record"|"supplement">("record");
  const busy=resolve.busy||supplement.busy;
  const impact=selected.impact;
  const short=!!impact&&compareDecimal(impact.after,"0")<0;
  return <CustomerDrawer title={t("异常收款")} close={close} blocked={busy}>
      {selected.order_id && <Pair label="订单编号"><RecordID value={selected.order_id}/></Pair>}
      <ReceiptFact row={selected}/>
      {!selected.resolved_at &&
        <form className="space-y-4" onSubmit={async e=>{
          e.preventDefault();if(await (action==="record"?resolve:supplement).run({id:selected.id,reason:asText(new FormData(e.currentTarget),"reason")}))close();
        }}>
          <fieldset className="space-y-3" disabled={busy||resolve.unresolved||supplement.unresolved}>
            {impact&&
              <Segments value={action} change={setAction} choices={[["record","线下已处理"],["supplement","补交付 ATG"]]}/>}
            {action==="supplement"&&impact&&<>
              <dl className="divide-y divide-hairline">
                <Pair label="客户到账"><Money value={impact.quantity} exact/></Pair>
                <Pair label="佣金"><Money value={impact.commission} exact/></Pair>
                <Pair label="本次出库"><Money value={impact.required} exact/></Pair>
                <Pair label="可售库存"><Money value={impact.available} exact/></Pair>
                <Pair label={short?"库存缺口":"交付后可售"}><Money value={impact.after.replace(/^-/,"")} exact/></Pair>
              </dl>
              <Notice>{t(short?"可售库存不足，暂时无法补交付。":"请确认流水真实、按时付清且未另行处理。系统将按原订单重新检查库存、活动和交付记录。")}</Notice>
            </>}
            <ATGField label={action==="record"?"处理结果":"核实依据"}><textarea className={fieldClass} maxLength={500} rows={3} required name="reason"/></ATGField>
          </fieldset>
          {!!(resolve.error||supplement.error) && <ErrorPanel error={resolve.error||supplement.error}/>}
          <Button disabled={busy||action==="supplement"&&(!impact||short)}>{t(action==="record"?"登记处理结果":"核实并补交付")}</Button>
        </form>}
    </CustomerDrawer>;
}

export function StaffPayouts({operatorID,readOnly}:{operatorID:string;readOnly?:boolean}) {
  const {t}=useI18n();
  const status=useSearchParams()?.get("status")||"pending";
  const filter=status==="all"?"":status;
  const [selected,select]=useListRecord();
  return <>
    <Heading title={t("佣金提现")} actions={<HistoryButton base={atgScope(operatorID)} view="payouts"/>}/>
    <Card>
      <div className="mb-4">
        <select aria-label={t("状态")} className={fieldClass+" max-w-48"} value={filter} onChange={e=>setListQuery({status:e.target.value||"all",payouts_page:""})}>
          <option value="">{t("全部")}</option>{Object.entries(payoutLabels).map(([k,v])=><option key={k} value={k}>{t(v)}</option>)}
        </select>
      </div>
      <ATGPage path={atgScope(operatorID)+"/payouts?status="+filter} schema={PayoutSchema}>{rows=>
        <Table rows={rows} getID={r=>r.id} columns={[
          {label:"申请时间",cell:r=><When value={r.created_at}/>},
          {label:"客户",cell:r=><Party name={r.party_name} id={r.customer_id}/>},
          {label:"佣金",cell:r=><Money value={r.quantity}/>},
          {label:"到账金额",cell:r=><Money value={r.amount} unit={r.currency} exact/>},
          {label:"状态",cell:r=><Status labels={payoutLabels} value={r.status}/>},
          {label:"操作",cell:r=><Button size="sm" variant="outline" onClick={()=>select(r.id)}>{t(r.status==="pending"?"办理":"详情")}</Button>}
        ]}/>}</ATGPage>
    </Card>
    {selected && <ATGRecord path={atgScope(operatorID)+"/payouts"} id={selected} schema={PayoutSchema} close={()=>select()}>
      {row=><PayoutDrawer key={row.id} readOnly={readOnly} operatorID={operatorID} row={row} close={()=>select()}/>}
    </ATGRecord>}
  </>;
}

function PayoutDrawer({operatorID,row,close,readOnly}:{operatorID:string;row:Payout;close:()=>void;readOnly?:boolean}) {
  const {t}=useI18n();
  const path=atgScope(operatorID)+"/payouts";
  const [decision,setDecision]=useState<"paid"|"declined">("paid");
  const save=useCommand(path,PayoutSchema);
  const destination=useATG(path+"/"+encodeURIComponent(row.id)+"/destination",z.object({destination:z.string()}),!readOnly && row.status==="pending");
  return <CustomerDrawer title={t("佣金提现")} close={close} blocked={save.busy}>
    <FactPanel name="申请编号" value={row.id} createdAt={row.created_at}>
      <Pair label="客户"><Party name={row.party_name} id={row.customer_id}/></Pair>
      <Pair label="佣金"><Money value={row.quantity}/></Pair>
      <Conversion value={row}/>
      <Pair label="到账金额"><Money value={row.amount} unit={row.currency} exact/></Pair>
      {row.note && <Pair label="办理说明">{row.note}</Pair>}
    </FactPanel>
    {!readOnly && row.status==="pending" && (destination.isPending?<Loading/>:destination.isError?<ErrorPanel error={destination.error} retry={destination.refetch}/>:
      <form className="space-y-5" onSubmit={async e=>{
        e.preventDefault();if(await save.run({id:row.id,status:decision,note:asText(new FormData(e.currentTarget),"note")}))close();
      }}>
        <div className="whitespace-pre-wrap break-words rounded-control bg-canvas p-3 text-sm">{destination.data.destination}</div>
        <fieldset disabled={save.busy||save.unresolved} className="grid min-w-0 gap-4">
          <Segments choices={[["paid","已付款"],["declined","拒绝申请"]]} value={decision} change={setDecision}/>
          <ATGField label={decision==="paid"?"付款凭证或流水号":"拒绝原因"} hint={t("客户可见，请勿填写敏感信息。")}>
            <Input required name="note" maxLength={500}/>
          </ATGField>
        </fieldset>
        {!!save.error && <ErrorPanel error={save.error}/>}
        <Button disabled={save.busy} variant={decision==="paid"?"default":"destructive"}>{save.unresolved?t("重试本次操作"):decision==="paid"?t("确认已付款"):t("拒绝并释放佣金")}</Button>
      </form>)}
  </CustomerDrawer>;
}
