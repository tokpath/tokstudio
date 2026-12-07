"use client";

import { Fragment, useEffect, useId, useRef } from "react";
import { Plus, Trash2 } from "lucide-react";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import type { JSONValue } from "@/lib/contracts";
import { formatDecimal } from "@/lib/decimal";
import type { Translator } from "@/lib/i18n";
import { billingLabel, cacheWriteFallbackHelp, contextPriceHelp, isCacheWritePriceComponent } from "@/lib/model-billing";
import { businessFieldHelp } from "./business-field-help";
import { FieldHelp } from "./field-help";
import { billingOperationNames, fillReferenceContextTiers, pricingObject } from "./model-pricing-config";
import { isResolutionPriceComponent, resolutionPriceable, type ConfigNode } from "./operation-config";

type Price = Record<string, JSONValue>;
type FieldError = { path: string; id: string };

const componentsPath = "price.rule.components";
const tiersPath = "price.rule.context_tiers";
const selectControl = "min-h-11 w-full min-w-0 rounded-control border border-hairline bg-canvas-raised px-2.5 text-base text-ink focus-visible:outline focus-visible:outline-2 focus-visible:outline-brand sm:min-h-9 sm:text-sm";
const compactInput = "h-11 px-2 text-base tabular-nums aria-[invalid=true]:border-danger sm:h-8 sm:min-h-8 sm:py-1 sm:text-sm";
const numericInput = `${compactInput} text-right`;
const cell = "border-b border-hairline px-2 py-1.5 align-middle";
const rowHeading = `${cell} sticky left-0 z-10 min-w-28 pl-3 text-left sm:min-w-44`;
const removeButton = "size-11 shrink-0 sm:size-7";
const units: Record<string, string> = { token: "Token", image: "张", megapixel: "百万像素", character: "字符", second: "秒" };
const abilityNames = new Set(Object.values(billingOperationNames));

function fieldError(path: string, error?: FieldError) {
  return error?.path === path ? { "aria-invalid": true, "aria-errormessage": error.id } : {};
}

function meterUnit(meter: Price, t: Translator) {
  const unit = String(meter.unit);
  return t("每 {per} {unit}", { per: formatDecimal(String(meter.per || "1")), unit: t(units[unit] || unit) });
}

export function ModelPriceEditor({ price, schema, promotionEnd, disabled, allowFollow, allowResolutionChanges, reference, error, change }: {
  price: Price;
  schema: ConfigNode;
  promotionEnd: string;
  disabled: boolean;
  allowFollow: boolean;
  allowResolutionChanges: boolean;
  reference?: JSONValue;
  error?: FieldError;
  change: (price: Price) => void;
}) {
  const { t } = useI18n();
  const multiplierID = useId();
  const rule = pricingObject(price.rule);
  const follows = rule.mode === "follow";
  const fields = schema.fields!;
  const ruleFields = fields.rule.fields!;
  const multiplierPath = "price.rule.multiplier";
  const multiplierHelp = businessFieldHelp(multiplierPath);
  const updateRule = (next: Price) => change({ ...price, rule: next });

  return <div className="min-w-0 space-y-4">
    <div className="flex flex-wrap items-end gap-x-4 gap-y-3">
      <label data-config-path="price.layer" className="grid w-full max-w-56 gap-1 text-xs text-ink-secondary sm:w-auto">
        {t(fields.layer.label)}
        <select className={selectControl} value={String(price.layer)} disabled={disabled} {...fieldError("price.layer", error)}
          onChange={event => change({ ...price, layer: event.target.value })}>
          {fields.layer.options?.map(([value, label]) => <option key={value} value={value}>{t(label)}</option>)}
        </select>
      </label>
      {(allowFollow || follows) && <label data-config-path="price.rule.mode" className="grid w-full max-w-72 gap-1 text-xs text-ink-secondary sm:w-auto">
        {t(ruleFields.mode.label)}
        <select className={selectControl} value={String(rule.mode)} disabled={disabled} {...fieldError("price.rule.mode", error)}
          onChange={event => updateRule({ ...rule, mode: event.target.value })}>
          {ruleFields.mode.options?.map(([value, label]) => <option key={value} value={value} disabled={value === "follow" && !allowFollow}>{t(label)}</option>)}
        </select>
      </label>}
      {price.layer === "promotion" && <label data-config-path="price.ends_at" className="grid w-full max-w-64 gap-1 text-xs text-ink-secondary sm:w-auto">
        {t(fields.ends_at.label)}
        <Input type="datetime-local" className={`${compactInput} sm:h-9 sm:min-h-9`} value={promotionEnd} required disabled={disabled} {...fieldError("price.ends_at", error)}
          onChange={event => change({ ...price, ends_at: event.target.value })} />
      </label>}
      {follows && <div data-config-path={multiplierPath} className="min-w-0">
        <div className="flex items-center gap-1">
          <label htmlFor={multiplierID} className="text-xs text-ink-secondary">{t(ruleFields.multiplier.label)}</label>
          {multiplierHelp && <FieldHelp title={t(ruleFields.multiplier.label)}>
            {t(multiplierHelp)}{fields.rule.help && "\n\n" + t(fields.rule.help)}
          </FieldHelp>}
        </div>
        <Input id={multiplierID} className={`${numericInput} max-w-36 sm:h-9 sm:min-h-9`} inputMode="decimal" value={String(rule.multiplier ?? "")} required
          disabled={disabled} {...fieldError(multiplierPath, error)} onChange={event => updateRule({ ...rule, multiplier: event.target.value })} />
      </div>}
    </div>
    {rule.mode === "manual" && <ManualPriceRates rule={rule} ruleSchema={fields.rule} disabled={disabled} allowResolutionChanges={allowResolutionChanges}
      reference={reference} error={error} change={updateRule} />}
  </div>;
}

function ManualPriceRates({ rule, ruleSchema, disabled, allowResolutionChanges, reference, error, change }: {
  rule: Price;
  ruleSchema: ConfigNode;
  disabled: boolean;
  allowResolutionChanges: boolean;
  reference?: JSONValue;
  error?: FieldError;
  change: (rule: Price) => void;
}) {
  const { t } = useI18n();
  const titleID = useId();
  const basisID = useId();
  const scroll = useRef<HTMLDivElement>(null);
  const addTier = useRef<HTMLButtonElement>(null);
  const focusTier = useRef<number | undefined>(undefined);
  const meters = Array.isArray(rule.components) ? rule.components.map(pricingObject) : [];
  const tiers = Array.isArray(rule.context_tiers) ? rule.context_tiers.map(pricingObject) : [];
  const abilityPrefix = String(meters[0]?.label || "").split(" · ")[0];
  const abilities = abilityPrefix.split("、");
  const sharedAbilities = abilities.every(ability => abilityNames.has(ability)) &&
    meters.every(meter => String(meter.label || "").startsWith(`${abilityPrefix} · `)) ? abilities.map(ability => t(ability)).join("、") : "";
  const firstUnit = meters.length ? meterUnit(meters[0], t) : "";
  const sharedUnit = meters.every(meter => meterUnit(meter, t) === firstUnit) ? firstUnit : "";
  const sharedBasis = [sharedAbilities, sharedUnit].filter(Boolean).join(" · ");
  const tokenMeters = meters.filter(meter => meter.unit === "token");
  const referenceTiers = pricingObject(reference).tiers;
  const canFill = tokenMeters.length > 0 && Array.isArray(referenceTiers) && referenceTiers.length > 0;
  const rateHelp = businessFieldHelp(`${componentsPath}.rate`);
  const resolutionHelp = ruleSchema.fields?.components?.item?.fields?.resolutions?.help;
  const updateTiers = (next: JSONValue[]) => change({ ...rule, context_tiers: next });
  const updateTier = (index: number, tier: Price) => updateTiers(tiers.map((previous, current) => current === index ? tier : previous));
  const updateMeter = (index: number, meter: Price) => change({ ...rule, components: meters.map((previous, current) => current === index ? meter : previous) });

  useEffect(() => {
    if (focusTier.current === undefined) return;
    const path = `${tiersPath}.${focusTier.current}.above_input_tokens`;
    const input = scroll.current?.querySelector<HTMLInputElement>(`[data-config-path="${path}"] input`);
    (input || addTier.current)?.focus();
    focusTier.current = undefined;
  }, [tiers.length]);

  if (!meters.length) return <p data-config-path={componentsPath} className="text-sm text-ink-mute">{t("先选择公开模型，系统会列出该模型的计费项目。")}</p>;

  return <section className="min-w-0 space-y-2">
    <div className="flex flex-wrap items-center justify-between gap-x-3">
      <div>
        <div className="flex items-center gap-1">
          <h3 id={titleID} className="text-sm font-semibold">{t("ATG 单价")}</h3>
          {(ruleSchema.help || rateHelp) && <FieldHelp title={t("ATG 单价")}>
            {[ruleSchema.help, rateHelp].filter((message): message is string => !!message).map(message => t(message)).join("\n\n")}
          </FieldHelp>}
        </div>
        {sharedBasis && <p id={basisID} className="text-xs text-ink-mute">{sharedBasis}</p>}
      </div>
      {(tokenMeters.length > 0 || tiers.length > 0) && <div className="flex flex-wrap items-center gap-x-1">
        {canFill && <Button type="button" variant="ghost" size="sm" disabled={disabled} onClick={() => {
          const filled = fillReferenceContextTiers(tiers, tokenMeters, reference!);
          if (filled.length > tiers.length) focusTier.current = tiers.length;
          updateTiers(filled);
        }}>{t("填入官方参考档位")}</Button>}
        <Button ref={addTier} type="button" variant="ghost" size="sm" className="text-brand-emphasis" disabled={disabled || !tokenMeters.length} onClick={() => {
          focusTier.current = tiers.length;
          updateTiers([...tiers, { above_input_tokens: "", rates: {} }]);
        }}><Plus aria-hidden="true" />{t("添加上下文档位")}</Button>
        <FieldHelp title={t("上下文价格档位")}>
          {t(contextPriceHelp)}{canFill && "\n\n" + t("按官方价目倍率和已填写的 ATG 基础单价补齐档位。缺少换算依据的单价可手动填写。")}
        </FieldHelp>
      </div>}
    </div>
    <div ref={scroll} role="region" aria-labelledby={titleID} tabIndex={tiers.length ? 0 : undefined}
      className="relative w-full max-w-full overflow-x-auto rounded-control border border-hairline [scroll-padding-inline-start:10.5rem] focus-visible:outline focus-visible:outline-2 focus-visible:outline-brand sm:[scroll-padding-inline-start:11rem]">
      <table aria-labelledby={titleID} aria-describedby={sharedBasis ? basisID : undefined} className="w-full border-separate border-spacing-0 text-sm [&_tbody_tr:last-child>*]:border-b-0">
        <thead className="text-xs text-ink-secondary">
          <tr>
            <th scope="col" className={`${rowHeading} bg-canvas font-medium`}>{t("计费项目")}</th>
            <th scope="col" className={`${cell} w-24 min-w-24 bg-canvas text-right font-medium sm:w-36 sm:min-w-36`}>{t("基础单价")}</th>
            {tiers.map((tier, index) => {
              const path = `${tiersPath}.${index}.above_input_tokens`;
              const label = t("上下文档位 {index}", { index: index + 1 });
              return <th key={index} scope="col" className={`${cell} w-36 min-w-36 bg-canvas text-left font-medium sm:w-40 sm:min-w-40`}>
                <div className="flex items-center justify-between gap-1">
                  <span className="whitespace-nowrap">{t("输入 token")} &gt;</span>
                  <Button type="button" variant="ghost" size="icon" className={removeButton} disabled={disabled}
                    aria-label={t("移除上下文档位 {index}", { index: index + 1 })} onClick={() => {
                      focusTier.current = Math.min(index, tiers.length - 2);
                      updateTiers(tiers.filter((_, current) => current !== index));
                    }}><Trash2 aria-hidden="true" /></Button>
                </div>
                <div data-config-path={path}>
                  <Input aria-label={t("{label}（{context}）", { label: t("输入 Token 门槛"), context: label })} inputMode="numeric" className={`${numericInput} min-w-0`}
                    value={String(tier.above_input_tokens ?? "")} required disabled={disabled} {...fieldError(path, error)}
                    onChange={event => {
                      const raw = event.target.value;
                      const value = /^\d+$/.test(raw) && Number.isSafeInteger(Number(raw)) ? Number(raw) : raw;
                      updateTier(index, { ...tier, above_input_tokens: value });
                    }} />
                </div>
              </th>;
            })}
          </tr>
        </thead>
        <tbody>{meters.map((meter, index) => {
          const path = `${componentsPath}.${index}`;
          const key = String(meter.key);
          const unit = String(meter.unit);
          const label = billingLabel(String(meter.label || key), t, key);
          const heading = sharedAbilities ? label.slice(`${sharedAbilities} · `.length) : label;
          const cacheWrite = isCacheWritePriceComponent(key);
          const fallback = cacheWrite ? t("留空时按缓存写入兜底规则计价。")
            : isResolutionPriceComponent(key, unit) ? t("留空时使用该计量项目的基础单价。") : undefined;
          const resolutions = Array.isArray(meter.resolutions) ? meter.resolutions : [];
          const pricesBySize = !key.includes(":") && resolutionPriceable(key, unit);
          const changeResolutions = (next: JSONValue[]) => updateMeter(index, { ...meter, resolutions: next });
          return <Fragment key={key}>
            <tr>
              <th scope="row" className={`${rowHeading} bg-canvas-raised font-medium`}>
                <div className="[overflow-wrap:anywhere]">{heading}{cacheWrite && <FieldHelp title={label}>{t(cacheWriteFallbackHelp)}</FieldHelp>}</div>
                {!sharedUnit && <div className="text-xs font-normal tabular-nums text-ink-mute [overflow-wrap:anywhere]">{meterUnit(meter, t)}</div>}
                {pricesBySize && (allowResolutionChanges || resolutions.length > 0) && <div className="flex flex-wrap items-center gap-x-1">
                  {allowResolutionChanges && <Button type="button" variant="ghost" size="sm" disabled={disabled} className="px-0 text-xs text-brand-emphasis sm:min-h-7"
                    onClick={() => changeResolutions([...resolutions, { size: "", rate: "" }])}><Plus aria-hidden="true" />{t("添加分辨率")}</Button>}
                  {resolutionHelp && <FieldHelp title={t("分辨率价格（可选）")}>{t(resolutionHelp)}</FieldHelp>}
                </div>}
              </th>
              <td className={cell}><RateInput path={`${path}.rate`} label={t("{label}（{context}）", { label: t("ATG 单价"), context: label })}
                value={meter.rate} fallback={fallback} disabled={disabled} error={error} change={rate => updateMeter(index, { ...meter, rate })} /></td>
              {tiers.map((tier, tierIndex) => {
                if (unit !== "token") return <td key={tierIndex} className={`${cell} text-center text-ink-mute`}><span aria-hidden="true">—</span></td>;
                const rates = pricingObject(tier.rates);
                const tierLabel = t("上下文档位 {index}", { index: tierIndex + 1 });
                return <td key={tierIndex} className={cell}><RateInput path={`${tiersPath}.${tierIndex}.rates.${key}`}
                  label={t("{label}（{context}）", { label, context: tierLabel })} value={rates[key]} fallback={t("留空时使用该计量项目的基础单价。")}
                  disabled={disabled} error={error} change={rate => {
                    const nextRates = { ...rates };
                    if (rate === "") delete nextRates[key];
                    else nextRates[key] = rate;
                    updateTier(tierIndex, { ...tier, rates: nextRates });
                  }} /></td>;
              })}
            </tr>
            {pricesBySize && resolutions.map((resolution, resolutionIndex) => {
              const item = pricingObject(resolution);
              const sizePath = `${path}.resolutions.${resolutionIndex}.size`;
              const update = (next: Price) => changeResolutions(resolutions.map((previous, current) => current === resolutionIndex ? next : previous));
              return <tr key={resolutionIndex}>
                <th scope="row" className={`${rowHeading} bg-canvas-raised font-normal`}>
                  <div data-config-path={sizePath} className="flex min-w-36 items-center gap-1 sm:max-w-48">
                    <Input aria-label={t("分辨率 {index}", { index: resolutionIndex + 1 })} className={`${compactInput} min-w-0 read-only:border-transparent read-only:bg-transparent`}
                      placeholder="1024x1024" value={String(item.size ?? "")} readOnly={!allowResolutionChanges} disabled={disabled} {...fieldError(sizePath, error)}
                      onChange={event => update({ ...item, size: event.target.value })} />
                    {allowResolutionChanges && <Button type="button" variant="ghost" size="icon" className={removeButton} disabled={disabled}
                      aria-label={t("移除分辨率 {index}", { index: resolutionIndex + 1 })}
                      onClick={() => changeResolutions(resolutions.filter((_, current) => current !== resolutionIndex))}><Trash2 aria-hidden="true" /></Button>}
                  </div>
                </th>
                <td className={cell}><RateInput path={`${path}.resolutions.${resolutionIndex}.rate`} label={t("该分辨率的 ATG 单价 {index}", { index: resolutionIndex + 1 })}
                  value={item.rate} fallback={t("留空时使用该计量项目的基础单价。")}
                  disabled={disabled} error={error} change={rate => update({ ...item, rate })} /></td>
                {tiers.length > 0 && <td colSpan={tiers.length} className={cell} />}
              </tr>;
            })}
          </Fragment>;
        })}</tbody>
      </table>
    </div>
  </section>;
}

function RateInput({ path, label, value, fallback, disabled, error, change }: {
  path: string;
  label: string;
  value?: JSONValue;
  fallback?: string;
  disabled: boolean;
  error?: FieldError;
  change: (value: string) => void;
}) {
  const hintID = useId();
  return <div data-config-path={path}>
    <Input aria-label={label} aria-describedby={fallback ? hintID : undefined} className={numericInput} inputMode="decimal"
      value={String(value ?? "")} placeholder={fallback ? "—" : undefined} required={!fallback} disabled={disabled} {...fieldError(path, error)}
      onChange={event => change(event.target.value)} />
    {fallback && <span id={hintID} className="sr-only">{fallback}</span>}
  </div>;
}
