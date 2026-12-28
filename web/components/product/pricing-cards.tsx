"use client";

import { useI18n } from "@/components/i18n";
import type { ContextPriceAmount,WorkdayPriceAmount,JSONValue } from "@/lib/contracts";
import { formatDecimal } from "@/lib/decimal";
import { localizeNumberText } from "@/lib/i18n";
import { billingLabel,contextPriceHelp,workdayPriceHelp,isCacheReadPriceComponent,isCacheWritePriceComponent } from "@/lib/model-billing";
import { Money } from "./shared";


const object = (value: JSONValue | undefined): Record<string, JSONValue> => value && typeof value === "object" && !Array.isArray(value) ? value : {};
const units: Record<string, string> = { token: "Token", character: "字符", image: "张", megapixel: "百万像素", second: "秒" };

export function PriceRateUnit({ per, unit }: { per: string; unit: string }) {
  const { t, locale } = useI18n();
  return <> / {localizeNumberText(formatDecimal(per), locale)} {t(units[unit] || unit)}</>;
}

type Rate = {component:string; label:string; per:string; unit:string; amount:string; tiers?:ContextPriceAmount[]; windows?:WorkdayPriceAmount[]};

function sequence(component:string) {
  if(isCacheWritePriceComponent(component))return 2;
  if(isCacheReadPriceComponent(component))return 1;
  return component.startsWith("output")?3:0;
}

export function RateTable({rows,compact=false}:{rows:Rate[];compact?:boolean}) {
  const { t,locale }=useI18n();
  const thresholds=[...new Set(rows.flatMap(row=>row.tiers?.map(tier=>tier.above_input_tokens)??[]))].sort((a,b)=>a-b);
  const windows=rows.find(row=>row.windows?.length)?.windows??[];
  const amounts=[...rows].sort((a,b)=>sequence(a.component)-sequence(b.component));
  const number=new Intl.NumberFormat(locale);
  return <div className="min-w-0 space-y-2">
    <div className="th-rates th-scrollbar">
      <table className={"w-full text-left "+(compact?"text-xs":"text-sm")}>
        <thead><tr>
          <th scope="col">{t("计费项目")}</th><th scope="col">{t("计价单位")}</th>
          <th scope="col" className="text-right">{t((thresholds.length||windows.length)?"基础单价":"单价")}</th>
          {windows.map(w=><th key={w.start} scope="col" className="text-right">{w.start}–{w.end}</th>)}
          {thresholds.map(v=><th key={v} scope="col" className="text-right">{t("超过 {tokens} 输入 Token",{tokens:number.format(v)})}</th>)}
        </tr></thead>
        <tbody>{amounts.map((row,i)=><tr key={row.component+":"+i}>
          <th scope="row">{row.label}</th>
          <td className="text-ink-secondary">{localizeNumberText(formatDecimal(row.per),locale)} {t(units[row.unit]||row.unit)}</td>
          <td className="text-right"><Money exact value={row.amount}/></td>
          {windows.map((w,index)=><td key={w.start} className="text-right"><Money exact value={row.windows?.[index]?.amount_atg??row.amount}/></td>)}
          {thresholds.map(v=><td key={v} className="text-right"><Money exact value={row.tiers?.find(tier=>tier.above_input_tokens===v)?.amount_atg??row.amount}/></td>)}
        </tr>)}</tbody>
      </table>
    </div>
    {!!thresholds.length&&<ContextPriceNote/>}
    {!!windows.length && <p className="text-xs leading-5 text-ink-mute">{t(workdayPriceHelp)}</p>}
  </div>;
}

function ContextPriceNote() {
  const {t}=useI18n();
  return <p className="text-xs leading-5 text-ink-mute">{t(contextPriceHelp)}</p>;
}

export function PriceRates({ components, contextTiers, workdayWindows }: { components: JSONValue | undefined; contextTiers?: JSONValue; workdayWindows?: JSONValue }) {
  const { t } = useI18n();
  const items: Record<string, JSONValue>[] = (Array.isArray(components) ? components.map(object) : []).flatMap(item => [item, ...(Array.isArray(item.resolutions) ? item.resolutions.map(row => { const resolution = object(row); return { ...item, label: `${String(item.label || item.key)} · ${String(resolution.size)}`, rate: resolution.rate, resolutions: [] }; }) : [])]);
  if (!items.length) return <p className="text-sm text-hold">{t("价格未配齐，暂不可调用")}</p>;
  const tiers = Array.isArray(contextTiers) ? contextTiers.map(object) : [];
  return <RateTable rows={items.map(item=>{
    const component=String(item.component||item.key);
    const amount=String(item.rate??item.amount_atg??"0");
    return {component,label:billingLabel(String(item.label||component),t,component),per:String(item.per||"1"),unit:String(item.unit),amount,
      windows:(Array.isArray(workdayWindows)?workdayWindows.map(object):[]).map(w=>({start:String(w.start),end:String(w.end),amount_atg:String(object(w.rates)[component]??amount)})),
      tiers:tiers.map(tier=>({above_input_tokens:Number(tier.above_input_tokens),amount_atg:String(object(tier.rates)[component]??amount)}))};
  })}/>;
}
