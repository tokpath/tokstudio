"use client";
import Link from "next/link";
import { useState } from "react";
import { Plus, Trash2 } from "lucide-react";
import { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { compareDecimal } from "@/lib/decimal";
import { localDateTime, percent, ratio, SettingsSchema, SupplySchema, type Supply } from "@/lib/atg";
import { ATGField, ATGPage, AmountInput, Done, Pair, fieldClass, useATG } from "./atg-ui";
import { CashFields, FactPanel, Inventory, Party, PartyPicker, ReceiptFields, asText, atgScope, receipt } from "./atg-operator-shared";
import { CustomerDrawer } from "./customer-drawer";
import type { RecordChoice } from "./record-picker";
import { ErrorPanel, Heading, Loading, Money, Notice, Table, When, useCommand } from "./shared";

export function StockScreen({operatorID, inbound,record}:{operatorID:string; inbound:boolean;record?:string}) {
  const {t}=useI18n();
  const [selected,setSelected]=useState<Supply|"new">();
  const [buyer,setBuyer]=useState<RecordChoice>();
  const path=atgScope(operatorID)+(inbound?"/incoming":"/supplies")+(record?"?supply_id="+encodeURIComponent(record):buyer?"?buyer_id="+encodeURIComponent(buyer.value):"");
  return <>
    <Heading title={inbound?t("库存与采购"):t("登记供货")}
      description={inbound?t("线下付款后，由上级登记到账并发放库存。"):t("确认收到线下付款后，按约定发放 ATG。")}
      actions={!inbound && <Button onClick={()=>setSelected("new")}><Plus/>{t("登记收款并供货")}</Button>}/>
    {inbound && <Card className="mb-4"><Inventory operatorID={operatorID}/></Card>}
    <Card>
      {record ? <Link className="mb-4 inline-flex text-sm text-brand-emphasis underline" href={`/manage/${operatorID}/${inbound?"procurement":"supplies"}`}>{t("查看全部记录")}</Link> : inbound ? <h2 className="mb-4 font-semibold">{t("采购记录")}</h2> :
        <div className="mb-4 max-w-sm"><PartyPicker buyers operatorID={operatorID} selected={buyer} change={setBuyer}/></div>}
      <ATGPage path={path} schema={SupplySchema}>{rows=>
        <Table rows={rows} getID={r=>r.id} columns={[
          {label:"收款时间",cell:r=><When value={r.received_at}/>},
          {label:inbound?"供货方":"采购方",cell:r=><Party name={r.party_name} id={inbound?r.supplier_id:r.buyer_id}/>},
          {label:"收款流水号",cell:r=><span className="block max-w-48 truncate" title={r.reference}>{r.reference}</span>},
          {label:"实收金额",cell:r=><Money value={r.amount} unit={r.currency} exact/>,align:"right"},
          {label:"供货数量",cell:r=><Money value={r.quantity} exact/>,align:"right"},
          {label:"状态",cell:r=>r.reversed_at?t("已冲正"):t("已到账")},
          {label:"操作",cell:r=><Button variant="outline" size="sm" onClick={()=>setSelected(r)}>{t("详情")}</Button>}
        ]}/>}</ATGPage>
    </Card>
    {selected==="new" ? <SupplyEditor operatorID={operatorID} buyer={buyer} close={()=>setSelected(undefined)}/> :
      selected && <SupplyDetail operatorID={operatorID} row={selected} inbound={inbound} close={()=>setSelected(undefined)}/>}
  </>;
}

function SupplyEditor({operatorID,buyer,close}:{operatorID:string;buyer?:RecordChoice;close:()=>void}) {
  const {t}=useI18n();
  const [target,setTarget]=useState(buyer);
  const [draft,setDraft]=useState<(ReturnType<typeof receipt> & {quantity:string;buyer_id:string;received_at:string})>();
  const [now]=useState(()=>localDateTime(new Date()));
  const save=useCommand(atgScope(operatorID)+"/supplies",SupplySchema);
  return <CustomerDrawer title={t("登记收款并供货")} close={close} blocked={save.busy}>
    <form hidden={!!draft} onSubmit={e=>{
      e.preventDefault();
      const data=new FormData(e.currentTarget);
      if (target) setDraft({...receipt(data),buyer_id:target.value,quantity:asText(data,"quantity"),received_at:new Date(asText(data,"received_at")).toISOString()});
    }}>
      <div className="grid gap-4">
        <div><p className="mb-2 text-sm font-medium">{t("采购方")}</p>
          <PartyPicker required buyers operatorID={operatorID} selected={target} change={setTarget}/></div>
        <CashFields/>
        <ATGField label="供货数量"><AmountInput unit="ATG" name="quantity"/></ATGField>
        <ATGField label="收款时间"><Input type="datetime-local" name="received_at" required defaultValue={now}/></ATGField>
        <ReceiptFields length={1000}/>
        <Button disabled={!target} type="submit">{t("核对供货信息")}</Button>
      </div>
    </form>
    {draft && <>
      <dl className="mb-5 divide-y divide-hairline">
        <Pair label="采购方">{target?.label}</Pair>
        <Pair label="实收金额"><Money value={draft.amount} unit={draft.currency} exact/></Pair>
        <Pair label="供货数量"><strong><Money value={draft.quantity} exact/></strong></Pair>
        <Pair label="收款时间"><When value={draft.received_at}/></Pair>
        <Pair label="收款流水号">{draft.reference}</Pair>
        <Pair label="备注">{draft.note||"—"}</Pair>
      </dl>
      {!!save.error && <ErrorPanel error={save.error}/>}
      <div className="mt-5 flex gap-2">
        <Button disabled={save.busy} onClick={async()=>{if(await save.run(draft))close();}}>{save.unresolved?t("重试本次操作"):t("确认到账并发放")}</Button>
        <Button variant="outline" disabled={save.busy||save.unresolved} onClick={()=>{save.reset();setDraft(undefined);}}>{t("返回修改")}</Button>
      </div>
    </>}
  </CustomerDrawer>;
}

function SupplyDetail({operatorID,inbound,row,close}:{operatorID:string;inbound:boolean;row:Supply;close:()=>void}) {
  const {t}=useI18n();
  const reverse=useCommand(atgScope(operatorID)+"/reverse",SupplySchema);
  return <CustomerDrawer title={t("供货详情")} close={close} blocked={reverse.busy}>
    <FactPanel name="记录编号" value={row.id} createdAt={row.created_at}>
      <Pair label={inbound?"供货方":"采购方"}>{row.party_name || (inbound?row.supplier_id:row.buyer_id)}</Pair>
      <Pair label="收款流水号">{row.reference}</Pair>
      <Pair label="收款时间"><When value={row.received_at}/></Pair>
      <Pair label="实收金额"><Money value={row.amount} unit={row.currency} exact/></Pair>
      <Pair label="供货数量"><Money value={row.quantity} exact/></Pair>
      {row.note && <Pair label="备注">{row.note}</Pair>}
      {row.reversed_at && <><Pair label="冲正时间"><When value={row.reversed_at}/></Pair><Pair label="冲正原因">{row.reversal_reason}</Pair></>}
    </FactPanel>
    {!inbound && !row.reversed_at && <details className="mt-6 text-sm">
      <summary className="cursor-pointer text-danger">{t("冲正错误登记")}</summary>
      <form className="mt-4 space-y-4" onSubmit={async e=>{
        e.preventDefault();if(await reverse.run({id:row.id,reason:asText(new FormData(e.currentTarget),"reason")}))close();
      }}>
        <Notice>{t("仅限登记错误。采购方可售库存足够时，才可整笔收回。")}</Notice>
        <ATGField label="冲正原因"><Input required name="reason" maxLength={500}/></ATGField>
        {!!reverse.error && <ErrorPanel error={reverse.error}/>}
        <Button variant="destructive" disabled={reverse.busy}>{t("确认冲正")}</Button>
      </form>
    </details>}
  </CustomerDrawer>;
}

export function SalesSettings({operatorID,readOnly}:{operatorID:string;readOnly?:boolean}) {
  const {t}=useI18n();
  const path=atgScope(operatorID)+"/settings";
  const data=useATG(path,SettingsSchema);
  return <>
    <Heading title={t("销售设置")} description={t("所有模型按平台统一服务价扣费。这里调整客户购买 ATG 的价格。")}/>
    {data.isPending?<Loading/>:data.isError?<ErrorPanel error={data.error} retry={data.refetch}/>:<fieldset disabled={readOnly} className="min-w-0"><SettingsEditor key={data.data.version} path={path} initial={data.data}/></fieldset>}
  </>;
}

function SettingsEditor({path,initial}:{path:string;initial:z.infer<typeof SettingsSchema>}) {
  const {t}=useI18n();
  const save=useCommand(path,SettingsSchema);
  const [error,setError]=useState(false);
  const [tiers,setTiers]=useState(()=>initial.tiers.map(v=>({after:v.after_atg,percent:percent(v.rate)})));
  function submit(form: FormData) {
    const rows=tiers.map(v=>({after_atg:v.after,rate:ratio(v.percent)}));
    if(rows.some(({rate,after_atg},i)=>!rate || rate==="0" || compareDecimal(rate,rows[i-1]?.rate || "1")>=0 || compareDecimal(after_atg,rows[i-1]?.after_atg || "0")<=0)) {
      setError(true);return;
    }
    setError(false);
    void save.run({version:initial.version,tiers:rows,currencies:asText(form,"currencies").toUpperCase().split(/[\s,，]+/).filter(Boolean),
      instructions:asText(form,"instructions"),withdrawal_minimum:asText(form,"withdrawal_minimum")});
  }
  return <form onSubmit={e=>{e.preventDefault();submit(new FormData(e.currentTarget));}} className="space-y-5">
    <fieldset className="grid min-w-0 items-start gap-4 lg:grid-cols-2" disabled={save.busy||save.unresolved}>
      <Card className="space-y-4">
        <h2 className="font-semibold">{t("阶梯折扣")}</h2>
        <p className="text-sm leading-6 text-ink-secondary">{t("1 USD = 100 ATG。默认全价，仅超出门槛的部分按对应比例计价。")}</p>
        {tiers.map((tier,i)=><div className="grid grid-cols-[minmax(0,1.2fr)_minmax(0,1fr)_auto] items-end gap-2" key={i}>
          <ATGField label="超过"><AmountInput unit="ATG" value={tier.after} onChange={e=>setTiers(tiers.map((v,j)=>i===j?{...v,after:e.target.value}:v))}/></ATGField>
          <ATGField label="计价比例"><AmountInput unit="%" value={tier.percent} placeholder="90" onChange={e=>setTiers(tiers.map((v,j)=>i===j?{...v,percent:e.target.value}:v))}/></ATGField>
          <Button type="button" size="icon" variant="ghost" aria-label={t("删除档位")} onClick={()=>setTiers(tiers.filter((_,j)=>j!==i))}><Trash2/></Button>
        </div>)}
        <Button type="button" variant="outline" disabled={tiers.length>=32} onClick={()=>setTiers([...tiers,{after:"",percent:""}])}><Plus/>{t("添加档位")}</Button>
        {error && <p role="alert" className="text-sm text-danger">{t("门槛须逐档递增，计价比例须逐档降低且介于 0% 和 100% 之间。")}</p>}
      </Card>
      <Card className="space-y-4">
        <h2 className="font-semibold">{t("收款与提现")}</h2>
        <ATGField label="支持币种" hint={t("使用三位币种代码，以逗号分隔。")}>
          <Input name="currencies" required className="uppercase" placeholder="CNY, USD, JPY" defaultValue={initial.currencies.join(", ")}/>
        </ATGField>
        <ATGField label="付款说明" hint={t("客户下单后可见。留空将暂停新的购买。")}>
          <textarea rows={5} name="instructions" maxLength={2000} className={fieldClass} defaultValue={initial.instructions}/>
        </ATGField>
        <ATGField label="最低提现额度"><AmountInput name="withdrawal_minimum" unit="ATG" defaultValue={initial.withdrawal_minimum}/></ATGField>
      </Card>
    </fieldset>
    <div className="flex flex-wrap items-center gap-3"><Button disabled={save.busy}>{save.unresolved?t("重试本次操作"):t("保存销售设置")}</Button>
      {save.result && <Done/>}</div>
    {!!save.error && <ErrorPanel error={save.error}/>}
  </form>;
}
