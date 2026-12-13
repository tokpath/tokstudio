"use client";

import type { ReactNode } from "react";
import { useI18n } from "@/components/i18n";
import type { ContextPriceAmount,JSONValue } from "@/lib/contracts";
import { formatDecimal } from "@/lib/decimal";
import { localizeNumberText } from "@/lib/i18n";
import { billingLabel,contextPriceHelp } from "@/lib/model-billing";
import { Money } from "./shared";


const object = (value: JSONValue | undefined): Record<string, JSONValue> => value && typeof value === "object" && !Array.isArray(value) ? value : {};
const units: Record<string, string> = { token: "Token", character: "字符", image: "张", megapixel: "百万像素", second: "秒" };

export function PriceRateUnit({ per, unit }: { per: string; unit: string }) {
  const { t, locale } = useI18n();
  return <> / {localizeNumberText(formatDecimal(per), locale)} {t(units[unit] || unit)}</>;
}

export function TieredPrice({ amount, tiers, suffix, exact }: { amount: string; tiers?: ContextPriceAmount[]; suffix?: ReactNode; exact?: boolean }) {
  const { t, locale } = useI18n();
  return <div className="text-right">
    <div>{!!tiers?.length && <span className="mr-2 text-xs text-ink-mute">{t("基础单价")}</span>}<Money value={amount} exact={exact} />{suffix}</div>
    {tiers?.map(tier => <div key={tier.above_input_tokens} className="mt-1 flex flex-wrap items-baseline justify-end gap-x-2">
      <span className="text-xs text-ink-mute">{t("超过 {tokens} 输入 Token", { tokens: new Intl.NumberFormat(locale).format(tier.above_input_tokens) })}</span>
      <span><Money value={tier.amount_atg} exact={exact} />{suffix}</span>
    </div>)}
  </div>;
}

export function ContextPriceNote() {
  const { t } = useI18n();
  return <p className="text-xs leading-6 text-ink-mute">{t(contextPriceHelp)}</p>;
}

export function PriceRates({ components, contextTiers }: { components: JSONValue | undefined; contextTiers?: JSONValue }) {
  const { t } = useI18n();
  const items: Record<string, JSONValue>[] = (Array.isArray(components) ? components.map(object) : []).flatMap(item => [item, ...(Array.isArray(item.resolutions) ? item.resolutions.map(row => { const resolution = object(row); return { ...item, label: `${String(item.label || item.key)} · ${String(resolution.size)}`, rate: resolution.rate, resolutions: [] }; }) : [])]);
  if (!items.length) return <p className="text-sm text-hold">{t("价格未配齐，暂不可调用")}</p>;
  const tiers = Array.isArray(contextTiers) ? contextTiers.map(object) : [];
  return <div className="space-y-2"><ul className="space-y-2 text-sm">{items.map((item, index) => {
    const key = String(item.component || item.key);
    const amount = String(item.rate ?? item.amount_atg ?? "0");
    const amounts = tiers.some(tier => typeof object(tier.rates)[key] === "string") ? tiers.map(tier => ({
      above_input_tokens: Number(tier.above_input_tokens), amount_atg: String(object(tier.rates)[key] ?? amount),
    })) : undefined;
    const suffix = <PriceRateUnit per={String(item.per || "1")} unit={String(item.unit)} />;
    return <li key={index} className="flex flex-wrap justify-between gap-x-4 gap-y-1">
      <span className="text-ink-secondary">{billingLabel(String(item.label || key), t, key)}</span>
      <TieredPrice amount={amount} tiers={amounts} suffix={suffix} />
    </li>;
  })}</ul>{tiers.length > 0 && <ContextPriceNote />}</div>;
}
