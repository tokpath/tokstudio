"use client";
import Link from "next/link";
import { useState } from "react";
import { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { compareDecimal } from "@/lib/decimal";
import { ExceptionSchema,OrderSchema,ReceiptSchema,PayoutSchema,saleStatus,type Order,type Payout } from "@/lib/atg";
import { ATGField,ATGPage,Conversion,Done,Pair,QuoteDetails,RecordID,Segments,fieldClass,payoutLabels,saleLabels,useATG } from "./atg-ui";
import { CashFields,FactPanel,Party,PartyPicker,ReceiptFields,asText,atgScope,receipt } from "./atg-operator-shared";
import { CustomerDrawer } from "./customer-drawer";
import { useOrderDeadlineClock } from "./customer-ui";
import type { RecordChoice } from "./record-picker";
import { ErrorPanel,Heading,Loading,Money,Notice,Status,Table,When,useCommand } from "./shared";

export function OperatorOrders({operatorID,record,finance}:{operatorID:string;record?:string;finance:boolean}) {
  const {t}=useI18n();
  const [customer,setCustomer]=useState<RecordChoice>();
  const [status,setStatus]=useState("");
  const [query,setQuery]=useState(record||"");
  const [orderID,setOrderID]=useState(query);
  const [selected,setSelected]=useState<Order>();
  const path=atgScope(operatorID)+"/orders?"+new URLSearchParams({order_id:orderID,status,customer:customer?.value||""});
  return <>
    <Heading title={t("订单与收款")} description={t("客户完成转账后，按订单登记实收。金额和币种一致且订单有效时立即发放。")}/>
    <Card>
      <form className="mb-5 grid gap-3 md:grid-cols-[1fr_1fr_auto_auto]" onSubmit={e=>{e.preventDefault();setOrderID(query.trim());}}>
        <Input aria-label={t("订单编号")} placeholder={t("订单编号")} type="search" value={query} onChange={e=>{setQuery(e.target.value);if(!e.target.value)setOrderID("");}}/>
        <PartyPicker operatorID={operatorID} selected={customer} change={setCustomer}/>
        <select aria-label={t("状态")} className={fieldClass} value={status} onChange={e=>setStatus(e.target.value)}>
          <option value="">{t("全部")}</option>{Object.entries(saleLabels).map(([k,v])=><option key={k} value={k}>{t(v)}</option>)}
        </select>
        <Button variant="outline">{t("查询")}</Button>
      </form>
      <ATGPage path={path} schema={OrderSchema}>{rows=><OrderTable rows={rows} select={setSelected}/>}</ATGPage>
    </Card>
    {selected && <ReceiptDrawer operatorID={operatorID} order={selected} finance={finance} close={()=>setSelected(undefined)}/>}
  </>;
}

function OrderTable({rows,select}:{rows:Order[];select:(row:Order)=>void}) {
  const {t}=useI18n();
  const now=useOrderDeadlineClock(rows.map(row=>row.status==="pending"?row.expires_at:null));
  return <Table rows={rows} getID={r=>r.id} columns={[
    {label:"订单编号",cell:r=><><RecordID value={r.id}/><div className="text-xs text-ink-mute"><When value={r.created_at}/></div></>},
    {label:"客户",cell:r=><Party id={r.customer_id} name={r.party_name}/>},
    {label:"应付金额",cell:r=><Money value={r.amount} unit={r.currency} exact/>,align:"right"},
    {label:"到账额度",cell:r=><Money value={r.quantity}/>,align:"right"},
    {label:"状态",cell:r=><Status labels={saleLabels} value={saleStatus(r,now)}/>},
    {label:"操作",cell:r=><Button variant="outline" size="sm" onClick={()=>select(r)}>{t("详情")}</Button>}
  ]}/>;
}

function ReceiptDrawer({operatorID,order:o,close,finance}:{operatorID:string;order:Order;close:()=>void;finance:boolean}) {
  const {t}=useI18n();
  const now=useOrderDeadlineClock([o.expires_at]);
  const status=saleStatus(o,now);
  const cmd=useCommand(atgScope(operatorID)+"/receive",ReceiptSchema);
  const [draft,setDraft]=useState<ReturnType<typeof receipt>>();
  const abnormal=status!=="pending" || !!draft && (o.currency!==draft.currency||compareDecimal(o.amount,draft.amount)!==0);
  return <CustomerDrawer title={t("订单详情")} close={close} blocked={cmd.busy}>
    <FactPanel name="订单编号" value={o.id} createdAt={o.created_at}>
      <Pair label="客户"><Party name={o.party_name} id={o.customer_id}/></Pair>
      <Pair label="状态"><Status value={cmd.result?.order.status||status} labels={saleLabels}/></Pair>
      <Pair label="付款期限"><When value={o.expires_at} seconds/></Pair>
      {o.reference && <Pair label="收款流水号">{o.reference}</Pair>}
      {o.note && <Pair label="备注">{o.note}</Pair>}
      {o.commission_atg && <Pair label="佣金"><Money value={o.commission_atg}/></Pair>}
    </FactPanel>
    {o.quote && <QuoteDetails quote={o.quote}/>}
    {cmd.result ? <div className="mt-4">{cmd.result.exception ?
      <Notice>{t("已记入异常收款，未发放 ATG。")} <Link className="underline" href={`/manage/${operatorID}/payments`}>{t("异常收款")}</Link></Notice> :
      <Done message="已确认收款并发放 ATG"/>}</div> : finance &&
      <details open={status==="pending"} className="mt-4 border-t border-hairline pt-4">
        <summary className="cursor-pointer text-sm font-medium">{status==="pending"?t("登记线下收款"):t("登记迟到或重复收款")}</summary>
        <form hidden={!!draft} onSubmit={e=>{e.preventDefault();setDraft(receipt(new FormData(e.currentTarget)));}}>
          <div className="mt-4 grid gap-4">
            <CashFields currency={o.currency} amount={o.amount}/><ReceiptFields/>
            <Button type="submit">{t("核对收款信息")}</Button>
          </div>
        </form>
        {draft && <div className="mt-4 space-y-4">
          <dl><Pair label="实收金额"><Money value={draft.amount} unit={draft.currency} exact/></Pair><Pair label="收款流水号">{draft.reference}</Pair></dl>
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
export function ReceiptExceptions({operatorID}:{operatorID:string}) {
  const {t}=useI18n();
  const [filter,setFilter]=useState<"pending"|"">("pending");
  const [selected,setSelected]=useState<Exception>();
  const path=atgScope(operatorID);
  const resolve=useCommand(path+"/resolve",z.object({id:z.string(),status:z.literal("resolved")}));
  const close=()=>{setSelected(undefined);resolve.reset();};
  return <>
    <Heading title={t("异常收款")} description={t("仅登记迟到、重复或金额不符的收款。线下处理后在此记录结果。")}/>
    <Card><div className="mb-4"><Segments value={filter} change={setFilter} choices={[["pending","待处理"],["","全部"]]}/></div>
      <ATGPage path={path+"/exceptions?status="+filter} schema={ExceptionSchema}>{rows=>
        <Table rows={rows} getID={r=>r.id} columns={[
          {label:"登记时间",cell:r=><When value={r.created_at}/>},
          {label:"订单编号",cell:r=><Link className="text-brand-emphasis" href={`/manage/${operatorID}/orders?record=${r.order_id}`}>{r.order_id.slice(0,8)}…</Link>},
          {label:"收款流水号",cell:r=>r.reference},
          {label:"实收金额",cell:r=><Money value={r.amount} unit={r.currency} exact/>},
          {label:"状态",cell:r=>t(r.resolved_at?"已处理":"待处理")},
          {label:"操作",cell:r=><Button size="sm" variant="outline" onClick={()=>setSelected(r)}>{t("详情")}</Button>}
        ]}/>}</ATGPage>
    </Card>
    {selected && <CustomerDrawer title={t("异常收款")} close={close} blocked={resolve.busy}>
      <FactPanel name="订单编号" value={selected.order_id} createdAt={selected.created_at}>
        <Pair label="收款流水号">{selected.reference}</Pair>
        <Pair label="实收金额"><Money value={selected.amount} unit={selected.currency} exact/></Pair>
        <Pair label="备注">{selected.note||"—"}</Pair>
      </FactPanel>
      {selected.resolved_at ? <dl><Pair label="处理结果">{selected.resolution}</Pair></dl> :
        <form className="space-y-4" onSubmit={async e=>{
          e.preventDefault();if(await resolve.run({id:selected.id,reason:asText(new FormData(e.currentTarget),"reason")}))close();
        }}>
          <ATGField label="处理结果"><textarea className={fieldClass} maxLength={500} rows={3} required name="reason"/></ATGField>
          {!!resolve.error && <ErrorPanel error={resolve.error}/>}
          <Button disabled={resolve.busy}>{t("登记处理结果")}</Button>
        </form>}
    </CustomerDrawer>}
  </>;
}

export function StaffPayouts({operatorID,readOnly}:{operatorID:string;readOnly?:boolean}) {
  const {t}=useI18n();
  const [filter,setFilter]=useState("pending");
  const [row,setRow]=useState<Payout>();
  return <>
    <Heading title={t("佣金提现")}/>
    <Card>
      <div className="mb-4">
        <select aria-label={t("状态")} className={fieldClass+" max-w-48"} value={filter} onChange={e=>setFilter(e.target.value)}>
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
          {label:"操作",cell:r=><Button size="sm" variant="outline" onClick={()=>setRow(r)}>{t(r.status==="pending"?"办理":"详情")}</Button>}
        ]}/>}</ATGPage>
    </Card>
    {row && <PayoutDrawer readOnly={readOnly} operatorID={operatorID} row={row} close={()=>setRow(undefined)}/>}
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
