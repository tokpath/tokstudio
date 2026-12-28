"use client";

import { useEffect, useState, type CSSProperties, type ReactNode } from "react";
import { ArrowDown, ArrowUp, ArrowUpDown } from "lucide-react";
import { useI18n } from "@/components/i18n";
import type { Model } from "@/lib/contracts";
import { compareDecimal, formatDecimal } from "@/lib/decimal";
import { localizeNumberText, type Translator } from "@/lib/i18n";
import { billingLabel, cacheWriteFallbackHelp, contextPriceHelp, workdayPriceHelp, isCacheWritePriceComponent } from "@/lib/model-billing";
import { Money } from "./shared";

type Rate = Model["prices"][number];
export type ModelRateRow = {
  key: string;
  name: string;
  label: ReactNode;
  action: ReactNode;
  prices: Rate[];
  active?: boolean;
  extra?: ReactNode;
};

const primary = ["input", "input_text_tokens", "input_image_tokens", "input_image_images", "output", "output_text_tokens", "output_image_tokens", "output_image_images", "cache_write", "cache_write_5m", "cache_write_30m", "cache_write_1h", "cache", "cache_text", "cache_image"];
const labels: Record<string,string> = {
  input:"输入", output:"输出", cache:"缓存读取", cache_write:"缓存写入",
  input_text_tokens:"输入文本", input_image_tokens:"输入图片", input_image_images:"输入图片",
  output_text_tokens:"输出文本", output_image_tokens:"输出图片", output_image_images:"输出图片",
};
const units: Record<string,string> = { token:"Token", image:"张", character:"字符", megapixel:"百万像素", second:"秒", request:"请求", minute:"分钟" };
function columnName(rate: Rate, t: Translator) {
  if (labels[rate.component]) return t(labels[rate.component]);
  const duration = /^cache_write_(5m|30m|1h)$/.exec(rate.component);
  if (duration) return t("缓存写入") + " · " + duration[1];
  if (rate.component === "cache_text" || rate.component === "cache_image") return billingLabel(rate.component,t,rate.component);
  return billingLabel(rate.label || rate.component, t, rate.component);
}

function rateKey(rate: Rate) {
  return JSON.stringify([rate.component,rate.unit,rate.per||"1"]);
}

function thresholds(prices: Rate[]) {
  return [...new Set(prices.flatMap(p => p.context_tiers?.map(t => t.above_input_tokens) ?? []))].sort((a,b)=>a-b);
}

function rateAt(rate: Rate, threshold?: number) {
  return rate.context_tiers?.find(tier => tier.above_input_tokens === threshold)?.amount_atg ?? rate.amount_atg;
}

function useShanghaiClock(enabled:boolean) {
  const [clock,setClock]=useState<string>();
  useEffect(()=>{
    if (!enabled) return;
    let timer:ReturnType<typeof setTimeout>;
    const refresh=()=>{
      const now=Date.now(), local=new Date(now+8*3600*1000);
      setClock([0,6].includes(local.getUTCDay()) ? "" : local.toISOString().slice(11,16));
      timer=setTimeout(refresh,60000-now%60000);
    };
    refresh();
    return ()=>clearTimeout(timer);
  },[enabled]);
  return clock;
}

function meterIndex({component}: Rate) {
  const index = primary.indexOf(component);
  return index < 0 ? primary.length : index;
}

export function ModelRateTable({ rows, title }: { rows: ModelRateRow[]; title: string }) {
  const { t, locale } = useI18n();
  const [sort, setSort] = useState<{ key:string; desc:boolean }>();
  const distinct = new Map<string, Rate>();
  for (const row of rows) for (const rate of row.prices) distinct.set(rateKey(rate), rate);
  const ordered = [...distinct.values()].sort((a, b) => meterIndex(a) - meterIndex(b));
  // Keep a stable grid even when image models quote many resolution variants.
  // Overflow meters stay visible with their own labels and denominators.
  const columns = ordered.slice(0, 6);
  const keys = new Set(columns.map(rateKey));
  const tiered = rows.some(row=>thresholds(row.prices).length > 0);
  const timed=rows.some(row=>row.prices.some(p=>p.workday_windows?.length));
  const clock=useShanghaiClock(timed);
  const slotNow=(w:{start:string;end:string})=>!!clock && clock>=w.start && clock<w.end;
  const currentAmount=(rate:Rate)=>rate.workday_windows?.find(slotNow)?.amount_atg??rate.amount_atg;
  const layered=tiered || timed;
  const shared = columns[0] && columns.every(p => p.per === columns[0].per && p.unit === columns[0].unit);
  const format = (amount: string) => localizeNumberText(formatDecimal(amount), locale);
  function unit(rate: Rate) {
    if (rate.unit === "token" && rate.per === "1000000") return t("{currency} / 百万 Token", {currency:"ATG"});
    return "ATG / " + (rate.per && rate.per !== "1" ? format(rate.per) + " " : "") + t(units[rate.unit] || rate.unit);
  }
  function range(cuts:number[], index:number) {
    const short = (n:number) => n%1000 === 0 ? format(String(n/1000)) + "K" : format(String(n));
    if (!cuts.length) return t("全长度");
    if (!index) return "≤ " + short(cuts[0]);
    if (index === cuts.length) return "> " + short(cuts[index-1]);
    return "(" + short(cuts[index-1]) + ", " + short(cuts[index]) + "]";
  }
  const active = sort && (sort.key === "name" || keys.has(sort.key)) ? sort : undefined;
  const body = rows.map(row => ({...row, meters:new Map(row.prices.map(p => [rateKey(p), p]))}));
  if (active) body.sort((a, b) => {
    const direction = active.desc ? -1 : 1;
    if (active.key === "name") return direction * a.name.localeCompare(b.name,locale,{numeric:true});
    const first = a.meters.get(active.key), next = b.meters.get(active.key);
    if (!first || !next) return Number(!!next) - Number(!!first);
    return direction * compareDecimal(currentAmount(first), currentAmount(next));
  });
  function header(key:string, label:string, detail?:string) {
    const current = active?.key === key;
    const Icon = current ? active.desc ? ArrowDown : ArrowUp : ArrowUpDown;
    return <th key={key} scope="col" aria-sort={current ? active.desc ? "descending" : "ascending" : "none"}>
      <button type="button" className="th-price-sort" onClick={()=>setSort({ key, desc:current && !active.desc })}>
        <span>{label}</span><Icon aria-hidden size={12}/>
      </button>
      {detail && <span className="th-price-unit">{detail}</span>}
    </th>;
  }
  return <div className="th-model-rates">
    <table aria-label={title}>
      <thead><tr>
        {header("name",t("模型 ID"),shared ? unit(columns[0]) : undefined)}
        {layered && <th scope="col">{t(timed ? "计价条件" : "输入长度")}</th>}
        {columns.map(rate=>header(rateKey(rate),columnName(rate,t),shared ? undefined : unit(rate)))}
        <th scope="col">{t("操作")}</th>
      </tr></thead>
      {body.map(row => {
        const cuts=thresholds(row.prices);
        const overflow=row.prices.filter(p=>!keys.has(rateKey(p)));
        const span=columns.length + (layered ? 3 : 2);
        const slots = row.prices.find(p=>p.workday_windows?.length)?.workday_windows ?? [];
        const current=slots.length && clock!==undefined ? 1+slots.findIndex(slotNow) : -1;
        const steps = [
          ...[0,...cuts].map((n,i)=>({label:slots.length?t("基础单价"):range(cuts,i), amount:(p:Rate)=>rateAt(p,n)})),
          ...slots.map((w,i)=>({label:w.start+"–"+w.end, amount:(p:Rate)=>p.workday_windows?.[i]?.amount_atg??p.amount_atg}))
        ];
        return <tbody key={row.key} data-active={row.active||undefined}>
          <tr className="th-rate-main" data-many-tiers={steps.length>3||slots.length>0||undefined} style={{"--tiers":steps.length} as CSSProperties}>
            <th scope="row" className="th-model-name">
              {row.label}
              {!row.prices.length && <span className="text-xs text-ink-mute">{t("价格待公布")}</span>}
              {shared && <span className="th-mobile-unit">{unit(columns[0])}</span>}
            </th>
            {layered && <td className="th-rate-tiers">
              <span className="th-mobile-caption">{t(timed ? "计价条件" : "输入长度")}</span>
              {steps.map((step,i) => <span className="th-rate-value" key={step.label} aria-current={current===i||undefined} title={slots.length ? t(workdayPriceHelp) : i ? t("超过 {tokens} 输入 Token",{tokens:format(String(cuts[i-1]))}) : t("基础单价")}>{step.label}</span>)}
            </td>}
            {columns.map(column=>{
              const key=rateKey(column);
              const rate=row.meters.get(key);
              return <td key={key} className="th-rate-cell" data-empty={!rate || undefined}>
                <span className="th-mobile-caption">{columnName(column,t)}{!shared && <span>{unit(column)}</span>}</span>
                {steps.map((step,i)=><span className="th-rate-value" key={step.label} aria-current={current===i||undefined} data-bracket={step.label}>
                  {rate ? <Money value={step.amount(rate)} exact showUnit={false}/> : "—"}
                </span>)}
              </td>;
            })}
            <td className="th-rate-action">{row.action}</td>
          </tr>
          {!!overflow.length && <tr><td className="th-rate-others" colSpan={span}>
            <dl>{overflow.map(rate => <div key={rateKey(rate)}>
              <dt>{columnName(rate, t)} · {unit(rate)}</dt>
              {steps.map(step=><dd key={step.label}>
                {steps.length>1 && <span>{step.label}</span>}<Money value={step.amount(rate)} exact showUnit={false}/>
              </dd>)}
            </div>)}</dl>
          </td></tr>}
          {row.extra && <tr><td colSpan={span} className="th-price-plan">{row.extra}</td></tr>}
        </tbody>;
      })}
    </table>
    {(timed || tiered || ordered.some(p => isCacheWritePriceComponent(p.component))) && <div className="th-price-notes">
      {timed && <p>{t(workdayPriceHelp)}</p>}
      {tiered && <p>{t(contextPriceHelp)}</p>}
      {ordered.some(p => isCacheWritePriceComponent(p.component)) && <p>{t(cacheWriteFallbackHelp)}</p>}
    </div>}
  </div>;
}
