"use client";
import { useEffect, useState, type ReactNode } from "react";
import { useSearchParams } from "next/navigation";
import { setListQuery } from "./list-location";
import { useInfiniteQuery } from "@tanstack/react-query";
import { useI18n } from "@/components/i18n";
import { request } from "@/lib/api-client";
import { Input } from "@/components/ui/input";
import { ErrorPanel, Loading, Money, When } from "./shared";
import { ATGField, AmountInput, Pair, RecordID, useATG } from "./atg-ui";
import { RecordPicker, ReferenceSchema, type RecordChoice } from "./record-picker";
import { StockSchema } from "@/lib/atg";
import { useProduct } from "./context";

function partyScope(operatorID:string) { return "/api/v1/operators/"+encodeURIComponent(operatorID); }
export function atgScope(operatorID:string) { return partyScope(operatorID)+"/atg"; }

export function Party({id, name}:{id:string;name?:string}) {
  return <div className="min-w-0"><span className="block max-w-56 truncate" title={name}>{name}</span><RecordID value={id}/></div>;
}
// Only the scoped identifier belongs in the URL. Labels can contain email.
export function usePartyFilter(section:string,key="customer"){
  const id=useSearchParams()?.get(key);
  const [choice,setChoice]=useState<RecordChoice>();
  const select=(value?:RecordChoice)=>{
    setChoice(value);
    setListQuery({[key]:value?.value||"",[section+"_page"]:""});
  };
  return [id?(choice?.value===id?choice:{value:id,label:id}):undefined,select] as const;
}

export function PartyPicker({operatorID, selected, change, buyers=false, required=false, disabled=false}:{
  operatorID:string;selected?: RecordChoice;change:(value?:RecordChoice)=>void;buyers?:boolean;required?:boolean;disabled?:boolean;
}) {
  const {t}=useI18n();
  const {session}=useProduct();
  const [text,setText]=useState("");
  const [query,setQuery]=useState("");
  useEffect(()=>{
    const timer=setTimeout(()=>setQuery(text),220);
    return ()=>clearTimeout(timer);
  },[text]);
  const forSupply=buyers && required;
  const url=partyScope(operatorID)+"/references/"+(buyers?"buyers":"customers");
  const data=useInfiniteQuery({queryKey:["references",url,forSupply,query,session?.kind==="staff"?session.staff.id:null],
    initialPageParam:"",
    queryFn:({pageParam,signal})=>request(url+"?"+new URLSearchParams({q:query,cursor:pageParam,...(forSupply?{for_supply:"true"}:{})}),ReferenceSchema,{signal}),
    getNextPageParam:page=>page.next_cursor || undefined});
  const items=data.data?.pages.flatMap(p=>p.items) || [];
  return <RecordPicker label={buyers?t("采购方"):t("客户")} required={required} disabled={disabled}
    displayLabel={selected?.label||""} value={selected?.value||""} options={items}
    placeholder={buyers?t("搜索下级经营方"):t("搜索客户")} emptyLabel={t("清除选择")} explicitChoiceMessage={t("请选择实际业务记录")} loading={data.isFetching}
    loadingLabel={t("加载中")} error={data.error} onRetry={()=>void data.refetch()} moreLabel={t("加载更多")}
    onMore={data.hasNextPage?()=>void data.fetchNextPage():undefined}
    onQuery={value=>{setText(value);if (selected && value && value!==selected.label) change(undefined)}}
    onChoose={item=>{setText("");change(item??undefined)}}/>;
}

export function CashFields({currency="USD",amount}: {currency?:string; amount?:string}) {
  return <div className="grid grid-cols-[minmax(90px,1fr)_minmax(0,2fr)] gap-3">
    <ATGField label="实收币种"><Input required name="currency" className="uppercase" autoComplete="off" minLength={3} maxLength={3} pattern="[A-Za-z]{3}" defaultValue={currency}/></ATGField>
    <ATGField label="实收金额"><AmountInput name="amount" defaultValue={amount}/></ATGField>
  </div>;
}

export function ReceiptFields({length=500}:{length?:number}) {
  return <>
    <ATGField label="收款流水号"><Input required name="reference" autoComplete="off" maxLength={160}/></ATGField>
    <ATGField label="备注"><Input name="note" maxLength={length}/></ATGField>
  </>;
}
export function asText(data:FormData,key:string){ return String(data.get(key)??"").trim(); }
export function receipt(data:FormData) {
  return {currency:asText(data,"currency").toUpperCase(), amount:asText(data,"amount"),reference:asText(data,"reference"),note:asText(data,"note")};
}

export function Inventory({operatorID}:{operatorID:string}) {
  const {t}=useI18n();
  const data=useATG(atgScope(operatorID)+"/inventory",StockSchema);
  if(data.isPending) return <Loading/>;
  if(data.isError) return <ErrorPanel error={data.error} retry={data.refetch}/>;
  const st=data.data;
  return <>
    <dl className="grid gap-4 sm:grid-cols-3">
      {([["可售库存",st.available],["待交付预留",st.held],["七天预警线",st.threshold]] as const).map(([label,n],i)=>
        <div key={label} className="min-w-0">
          <dt className="text-sm text-ink-secondary">{t(label)}</dt>
          <dd className={"mt-2 break-words text-xl font-semibold "+(i===0 && st.low?"text-danger":"")}><Money value={n}/></dd>
        </div>
      )}
    </dl>
    {st.low && <p className="mt-3 text-sm text-danger">{t("可售库存不足，请及时补货。已发放的 ATG 仍可使用。")}</p>}
    <p className="mt-4 text-sm leading-6 text-ink-secondary">
      {st.days>0?t("近 {days} 个完整日净出库 {amount} ATG，按日均出库量估算一周用量。",{days:st.days,amount:st.outflow}):t("尚无完整日出库记录，售罄时提醒。")}
    </p>
  </>;
}
export function FactPanel({name,value,createdAt,children}:{name:string;value:string;createdAt:string;children?:ReactNode}){
  return <dl className="mb-4 divide-y divide-hairline border-b border-hairline">
    <Pair label={name}><span className="font-mono text-xs">{value}</span></Pair>
    <Pair label="创建时间"><When value={createdAt}/></Pair>
    {children}
  </dl>;
}
