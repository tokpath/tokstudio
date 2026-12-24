"use client";
import { KVoucherSetup } from "./kvoucher";
import { HistoryButton } from "./atg-history";
import { useListRecord } from "./list-location";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { newActionKey, request } from "@/lib/api-client";
import { useProduct } from "./context";
import { resourceViewerKey } from "./resource-page-query";
import { Plus, Trash2, ArrowUp, ArrowDown } from "lucide-react";
import { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { compareDecimal } from "@/lib/decimal";
import { percent, ratio, TrialSchema,SettingsSchema, SupplySchema, usdtNetwork, usdtNetworks, type PaymentMethod, type Supply } from "@/lib/atg";
import { localDateTime } from "@/lib/date-time";
import { ATGField, ATGPage, ATGRecord, AmountInput, Done, Pair,QuoteDetails, RecordID, fieldClass, useATG } from "./atg-ui";
import { CashFields, FactPanel, Inventory, Party, PartyPicker, usePartyFilter, ReceiptFields, asText, atgScope, receipt } from "./atg-operator-shared";
import { CustomerDrawer } from "./customer-drawer";
import type { RecordChoice } from "./record-picker";
import { ErrorPanel, Heading, Loading, Money, Notice, Table, When, useCommand } from "./shared";

export function StockScreen({operatorID, inbound}:{operatorID:string;inbound:boolean}) {
  const {t}=useI18n();
  const [selected,setSelected]=useListRecord();
  const collection=inbound?"incoming":"supplies";
  const [buyer,setBuyer]=usePartyFilter(collection,"buyer_id");
  const base=atgScope(operatorID)+"/"+collection;
  const path=base+(!inbound&&buyer?"?buyer_id="+encodeURIComponent(buyer.value):"");
  return <>
    <Heading title={inbound?t("库存与采购"):t("登记供货")}
      description={inbound?t("线下付款后，由上级登记到账并发放库存。"):t("确认收到线下付款后，按约定发放 ATG。")}
      actions={<><HistoryButton base={atgScope(operatorID)} view={inbound?"incoming":"orders"}/>
        {!inbound && <Button onClick={()=>setSelected("new")}><Plus/>{t("登记收款并供货")}</Button>}</>}/>
    {inbound && <Card className="mb-4"><Inventory operatorID={operatorID}/></Card>}
    <Card>
      {inbound ? <h2 className="mb-4 font-semibold">{t("采购记录")}</h2> :
        <div className="mb-4 max-w-sm"><PartyPicker buyers operatorID={operatorID} selected={buyer} change={setBuyer}/></div>}
      <ATGPage path={path} schema={SupplySchema}>{rows=>
        <Table rows={rows} getID={r=>r.id} columns={[
          {label:"收款时间",cell:r=><When value={r.received_at}/>},
          {label:inbound?"供货方":"采购方",cell:r=><Party name={r.party_name} id={inbound?r.supplier_id:r.buyer_id}/>},
          {label:"收款流水号",cell:r=><span className="block max-w-48 truncate" title={r.reference}>{r.reference}</span>},
          {label:"实收金额",cell:r=><Money value={r.amount} unit={r.currency} exact/>,align:"right"},
          {label:"供货数量",cell:r=><Money value={r.quantity} exact/>,align:"right"},
          {label:"状态",cell:r=>r.reversed_at?t("已冲正"):t("已到账")},
          {label:"操作",cell:r=><Button variant="outline" size="sm" onClick={()=>setSelected(r.id)}>{t("详情")}</Button>}
        ]}/>}</ATGPage>
    </Card>
    {!inbound&&selected==="new" ? <SupplyEditor operatorID={operatorID} buyer={buyer} close={()=>setSelected(undefined)}/> :
      selected && <ATGRecord path={base} id={selected} schema={SupplySchema} param="supply_id" close={()=>setSelected()}>
        {row=><SupplyDetail key={row.id} operatorID={operatorID} row={row} inbound={inbound} close={()=>setSelected()}/>}
      </ATGRecord>}
  </>;
}

function SupplyEditor({operatorID,buyer,close}:{operatorID:string;buyer?:RecordChoice;close:()=>void}) {
  const {t}=useI18n();
  const [target,setTarget]=useState(buyer);
  const {session}=useProduct();
  const transfers=session?.kind==="staff"&&session.workspaces.some(w=>w.operator.id===operatorID&&w.operator.kind==="oem");
  const [draft,setDraft]=useState<(ReturnType<typeof receipt> & {quantity:string;buyer_id:string;received_at:string})>();
  const [file,setFile]=useState<File>();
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
        <ATGField label="收款凭证（可选）" hint={t("PDF、PNG 或 JPEG，最大 10 MB。仅本方收款人员可查看。")}><Input type="file" accept="application/pdf,image/png,image/jpeg" onChange={e=>{
          const next=e.target.files?.[0];
          e.target.setCustomValidity(next&&next.size>10*1024*1024?t("文件不能超过 10 MB。"):"");
          setFile(next);
        }}/></ATGField>
        <Button disabled={!target} type="submit">{t("核对供货信息")}</Button>
      </div>
    </form>
    {draft && <>
      <dl className="mb-5 divide-y divide-hairline">
        <Pair label="采购方">{target?.label}</Pair>
        {transfers&&<Pair label="供货方库存变化">− <Money value={draft.quantity} exact/></Pair>}
        <Pair label="实收金额"><Money value={draft.amount} unit={draft.currency} exact/></Pair>
        <Pair label="采购方库存变化"><strong>+ <Money value={draft.quantity} exact/></strong></Pair>
        <Pair label="收款时间"><When value={draft.received_at}/></Pair>
        <Pair label="收款流水号">{draft.reference}</Pair>
        <Pair label="备注">{draft.note||"—"}</Pair>
        {file&&<Pair label="收款凭证">{file.name}</Pair>}
      </dl>
      {!!save.error && <ErrorPanel error={save.error}/>}
      <div className="mt-5 flex gap-2">
        <Button disabled={save.busy} onClick={async()=>{const form=new FormData();
          if(file){form.append("data",JSON.stringify(draft));form.append("file",file);}
          if(await save.run(file?form:draft))close();}}>{save.unresolved?t("重试本次操作"):t("确认到账并发放")}</Button>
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
      {row.staff_id&&<Pair label="登记人"><RecordID value={row.staff_id}/></Pair>}
      {!inbound&&row.supplier_before&&row.supplier_after&&<Pair label="供货方库存变化"><Money value={row.supplier_before} exact/> → <Money value={row.supplier_after} exact/></Pair>}
      {row.stock_before&&row.stock_after&&<Pair label="采购方库存变化"><Money value={row.stock_before} exact/> → <Money value={row.stock_after} exact/></Pair>}
      {!inbound&&row.proof_name&&<Pair label="收款凭证"><a className="text-brand-emphasis underline" download href={atgScope(operatorID)+"/supplies/"+row.id+"/proof"}>{row.proof_name}</a></Pair>}
      {row.reversed_by&&<Pair label="冲正人"><RecordID value={row.reversed_by}/></Pair>}
      {!inbound&&row.supplier_reversal_before&&row.supplier_reversal_after&&<Pair label="供货方冲正前后库存"><Money value={row.supplier_reversal_before} exact/> → <Money value={row.supplier_reversal_after} exact/></Pair>}
      {row.reversal_before&&row.reversal_after&&<Pair label="采购方冲正前后库存"><Money value={row.reversal_before} exact/> → <Money value={row.reversal_after} exact/></Pair>}
      {row.note && <Pair label="备注">{row.note}</Pair>}
      {row.reversed_at && <><Pair label="冲正时间"><When value={row.reversed_at}/></Pair><Pair label="冲正原因">{row.reversal_reason}</Pair></>}
    </FactPanel>
    {!inbound && !row.reversed_at && <details className="mt-6 text-sm">
      <summary className="cursor-pointer text-danger">{t("冲正错误登记")}</summary>
      <form className="mt-4 space-y-4" onSubmit={async e=>{
        e.preventDefault();if(await reverse.run({id:row.id,reason:asText(new FormData(e.currentTarget),"reason")}))close();
      }}>
        <Notice>{t("仅限登记错误。采购方可售库存足够时，才可整笔收回。")}</Notice>
        <dl>
          <Pair label="采购方库存变化">− <Money value={row.quantity} exact/></Pair>
          {row.supplier_after&&<Pair label="供货方库存变化">+ <Money value={row.quantity} exact/></Pair>}
        </dl>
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
    {data.isPending?<Loading/>:data.isError?<ErrorPanel error={data.error} retry={data.refetch}/>:<fieldset disabled={readOnly} className="min-w-0"><SettingsEditor key={data.data.version} path={path} initial={data.data} refresh={data.refetch}/></fieldset>}
  </>;
}

function SettingsEditor({path,initial,refresh}:{path:string;initial:z.infer<typeof SettingsSchema>;refresh:()=>Promise<unknown>}) {
  const {t}=useI18n();
  const save=useCommand(path,SettingsSchema);
  const [error,setError]=useState(false);
  const [codes,setCodes]=useState(initial.currencies.join(", "));
  const currencies=Array.from(new Set(codes.toUpperCase().split(/[\s,，]+/).filter(c=>/^[A-Z]{3}$/.test(c))));
  const [methods,setMethods]=useState(initial.methods);
  function edit(i:number, patch:Partial<PaymentMethod>){
    setMethods(list=>list.map((m,j)=>i===j?{...m,...patch}:m));
  }
  function move(i:number,offset:number){
    setMethods(list=>{const next=list.slice();const [row]=next.splice(i,1);next.splice(i+offset,0,row);return next;});
  }
  const invalid=methods.some(m=>!usdtNetwork(m.provider)&&m.provider!=="kvoucher"&&!m.currencies.some(c=>currencies.includes(c)))||codes.toUpperCase().split(/[\s,，]+/).some(c=>c&&!currencies.includes(c));
  const trialCurrencies=Array.from(new Set([...currencies,...methods.filter(m=>m.provider!=="offline").flatMap(m=>m.currencies)]));
  const [withdrawal,setWithdrawal]=useState(initial.withdrawal_minimum);
  const [tiers,setTiers]=useState(()=>initial.tiers.map(v=>({after:v.after_atg,percent:percent(v.rate)})));
  const rows=tiers.map(v=>({after_atg:v.after,rate:ratio(v.percent)}));
  const dirty=withdrawal!==initial.withdrawal_minimum||codes!==initial.currencies.join(", ")||methods!==initial.methods||JSON.stringify(tiers)!==JSON.stringify(initial.tiers.map(v=>({after:v.after_atg,percent:percent(v.rate)})));
  function submit(form: FormData) {
    if(rows.some(({rate,after_atg},i)=>!rate || rate==="0" || compareDecimal(rate,rows[i-1]?.rate || "1")>=0 || compareDecimal(after_atg,rows[i-1]?.after_atg || "0")<=0)) {
      setError(true);return;
    }
    setError(false);
    if(invalid)return;
    void save.run({version:initial.version,tiers:rows,currencies,
      methods:methods.map(m=>({...m,currencies:usdtNetwork(m.provider)?["USDT"]:m.provider==="kvoucher"?["MYR"]:m.currencies.filter(c=>currencies.includes(c))})),withdrawal_minimum:asText(form,"withdrawal_minimum")});
  }
  return <><form onSubmit={e=>{e.preventDefault();submit(new FormData(e.currentTarget));}} className="space-y-5">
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
        <TrialPrice path={path.replace(/settings$/,"trial-price")} currencies={trialCurrencies} tiers={rows}/>
      </Card>
      <Card className="space-y-4">
        <h2 className="font-semibold">{t("收款与提现")}</h2>
        <ATGField label="支持币种" hint={t("线下收款与提现使用三位币种代码，以逗号分隔。USDT 在下方单独添加。")}>
          <Input name="currencies" required className="uppercase" placeholder="CNY, USD, JPY" value={codes} onChange={e=>setCodes(e.target.value)}/>
        </ATGField>
        <ATGField label="最低提现额度"><AmountInput name="withdrawal_minimum" unit="ATG" value={withdrawal} onChange={e=>setWithdrawal(e.target.value)}/></ATGField>
      </Card>
      <Card className="space-y-3 lg:col-span-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h2 className="font-semibold">{t("收款方式")}</h2>
          <div className="flex flex-wrap gap-2">
            {usdtNetworks.filter(chain=>!methods.some(m=>m.provider===chain.provider)).map(chain=>
              <Button key={chain.provider} type="button" size="sm" variant="outline" disabled={methods.length>=30}
                onClick={()=>setMethods([...methods,{id:"",name:chain.name,enabled:true,instructions:"",provider:chain.provider,currencies:["USDT"],address:""}])}>
                <Plus/>{chain.name}
              </Button>)}
            <Button type="button" size="sm" variant="outline" disabled={methods.length>=30} onClick={()=>setMethods([...methods,{id:"",name:"",enabled:true,instructions:"",currencies,provider:"offline"}])}><Plus/>{t("添加线下方式")}</Button>
          </div>
        </div>
        {!methods.some(m=>m.enabled)&&<Notice>{t("没有启用的收款方式，客户无法新建购买订单。")}</Notice>}
        {methods.map((m,i)=>{
          const chain=usdtNetwork(m.provider);
          return <div key={m.id||m.provider+"-"+i} className="grid min-w-0 gap-3 border-t border-hairline py-4 lg:grid-cols-[minmax(0,1fr)_minmax(0,1.2fr)]">
          <div className="grid gap-3">
            <ATGField label="方式名称"><Input value={m.name} required maxLength={80} onChange={e=>edit(i,{name:e.target.value})}/></ATGField>
            {m.provider==="kvoucher"?<div className="text-sm text-ink-secondary">KVoucher · GKash · MYR</div>:chain ? <div className="text-sm text-ink-secondary">{chain.network} · USDT</div> : <fieldset className="flex flex-wrap gap-3 text-sm"><legend className="mb-2">{t("可用币种")}</legend>
              {currencies.map(c=><label key={c} className="inline-flex items-center gap-2"><input type="checkbox" checked={m.currencies.includes(c)} onChange={e=>edit(i,{currencies:e.target.checked?[...m.currencies,c]:m.currencies.filter(v=>v!==c)})}/>{c}</label>)}
            </fieldset>}
          </div>
          {chain ? <ATGField label={t("{network} 收款地址",{network:chain.network})} hint={t("仅填写主网公开地址，请勿输入私钥或助记词。修改或停用不影响已下单的付款。")}>
              <Input value={m.address||""} className="font-mono text-sm" required autoComplete="off" spellCheck={false}
                autoCapitalize="none" placeholder={chain.prefix} pattern={chain.pattern}
                onChange={e=>edit(i,{address:e.target.value.trim()})}/>
            </ATGField> :
            <ATGField label="付款说明"><textarea name="instructions" maxLength={2000} className={fieldClass} rows={4} required={m.enabled&&m.provider==="offline"} value={m.instructions} onChange={e=>edit(i,{instructions:e.target.value})}/></ATGField>}
          <div className="flex items-center gap-2 lg:col-span-2">
            <label className="mr-auto flex items-center gap-2 text-sm"><input type="checkbox" checked={m.enabled} onChange={e=>edit(i,{enabled:e.target.checked})}/>{t("启用")}</label>
            <Button type="button" size="icon" variant="ghost" aria-label={t("上移")} disabled={!i} onClick={()=>move(i,-1)}><ArrowUp/></Button>
            <Button type="button" size="icon" variant="ghost" aria-label={t("下移")} disabled={i===methods.length-1} onClick={()=>move(i,1)}><ArrowDown/></Button>
            {!m.id&&<Button type="button" size="icon" variant="ghost" aria-label={t("移除")} onClick={()=>setMethods(methods.filter((_,j)=>j!==i))}><Trash2/></Button>}
          </div>
        </div>})}
        {invalid&&<p role="alert" className="text-sm text-danger">{t("请核对三位币种代码，并为每种收款方式至少选一个支持的币种。")}</p>}
      </Card>
    </fieldset>
    <div className="flex flex-wrap items-center gap-3"><Button disabled={save.busy}>{save.unresolved?t("重试本次操作"):t("保存销售设置")}</Button>
      {save.result && <Done/>}</div>
    {!!save.error && <ErrorPanel error={save.error}/>}
  </form>
    <KVoucherSetup path={path.replace(/settings$/,"kvoucher")} version={initial.version}
      connected={initial.methods.some(m=>m.provider==="kvoucher")} dirty={dirty||save.busy||save.unresolved} refresh={refresh}/>
  </>;
}

function TrialPrice({path,currencies,tiers}:{
  path:string; currencies:string[]; tiers:{after_atg:string;rate?:string}[];
}) {
  const {t}=useI18n();
  const {session}=useProduct();
  const [quantity,setQuantity]=useState("1000");
  const [selected,select]=useState("");
  const currency=currencies.includes(selected)?selected:currencies[0]||"";
  const payload={currency,quantity,tiers};
  const workspace=session?.kind==="staff"?session.workspaces.find(w=>path===atgScope(w.operator.id)+"/trial-price"):undefined;
  const trial=useQuery({
    queryKey:["trial",path,resourceViewerKey(session,workspace),payload],
    enabled:false,gcTime:0,retry:false,
    queryFn:({signal})=>request(path,TrialSchema,{method:"POST",actionKey:newActionKey(),body:payload,signal}),
  });
  const ready=!!currency&&!!quantity&&tiers.every(v=>v.after_atg&&v.rate);
  return <div className="space-y-2 border-t border-hairline pt-4">
    <p className="text-sm font-medium">{t("按当前档位试算")}</p>
    <div className="flex flex-wrap items-center gap-2">
      <Input className="min-w-24 flex-1 basis-28 tabular-nums" aria-label={t("试算数量")} value={quantity}
       maxLength={39} inputMode="decimal" onChange={e=>setQuantity(e.target.value)}
       onKeyDown={e=>{if(e.key==="Enter"){e.preventDefault();if(ready&&!trial.isFetching)void trial.refetch()}}}/>
      <span className="text-xs">ATG</span>
      <select className="h-11 rounded-control border border-hairline bg-canvas-raised px-2 text-sm" value={currency}
        aria-label={t("支付币种")} onChange={e=>select(e.target.value)}>
        {currencies.map(c=><option key={c}>{c}</option>)}
      </select>
      <Button variant="secondary" type="button" disabled={!ready||trial.isFetching} onClick={()=>void trial.refetch()}>{t("试算")}</Button>
    </div>
    <p className="text-xs text-ink-secondary">{t("不含推广活动，不预留库存。")}</p>
    {trial.isFetching?<Loading/>:trial.isError?<ErrorPanel error={trial.error}/>:trial.data&&<QuoteDetails quote={trial.data}/>}
  </div>;
}
