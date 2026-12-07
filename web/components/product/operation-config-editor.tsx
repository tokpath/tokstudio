"use client";
import { billingLabel, cacheWriteFallbackHelp, isCacheWritePriceComponent } from "@/lib/model-billing";
import { useI18n } from "@/components/i18n";
import { FieldHelp } from "./field-help";
import { businessFieldHelp } from "./business-field-help";
import { YesNoChoice } from "./yes-no";

import { createContext, useContext, useDeferredValue, useId, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ArrowUp, ArrowDown, Plus, Trash2 } from "lucide-react";
import { z } from "zod";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import type { JSONValue } from "@/lib/contracts";
import { request } from "@/lib/api-client";
import { subscriptionVendor } from "@/lib/subscription-vendors";
import { configDefaults, groupResolutionPrices, isResolutionPriceComponent, nodeVisible, resolutionPriceable, retainKnownFields, type ConfigNode } from "./operation-config";
import { RecordPicker, ReferenceSchema, type RecordChoice } from "./record-picker";
import { BillingTemplateEditor } from "./billing-template-editor";
import { fillReferenceContextTiers } from "./model-pricing-config";

const control = "min-h-11 w-full min-w-0 rounded-control border border-hairline bg-canvas-raised px-3 py-2 text-sm focus-visible:outline focus-visible:outline-2 focus-visible:outline-brand";
const asObject = (value: JSONValue | undefined): Record<string, JSONValue> => value && typeof value === "object" && !Array.isArray(value) ? value : {};
const ReferencePending = createContext<(pending: boolean) => void>(() => {});
const ConfigurationFieldError = createContext<{ path: string; message: string } | undefined>(undefined);
const RoutingReferenceDefaults = z.object({
  routing_version: z.number().int().nonnegative(),
  route_strategy: z.string().min(1),
  route_bindings: z.array(z.object({ id: z.string().min(1), supplier_model_id: z.string().min(1), enabled: z.boolean() })),
});

export async function readRoutingReference(operatorID: string, modelID: string, signal?: AbortSignal) {
  const path = `/api/v1/operators/${encodeURIComponent(operatorID)}/references/models`;
  const current = await request(`${path}?purpose=routing&model_id=${encodeURIComponent(modelID)}`, ReferenceSchema, { signal });
  const found = current.items.find(item => item.value === modelID);
  if (!found) throw new Error("请选择实际业务记录");
  const defaults = RoutingReferenceDefaults.safeParse(found.defaults);
  if (!defaults.success) throw new Error("服务数据格式与当前页面不一致，请联系经营方核实。");
  return { ...found, defaults: defaults.data };
}

export function routingConfigurationFromReference(modelID: string, defaults?: Record<string, unknown>) {
  return {
    route: {
      public_model_id: modelID,
      strategy: String(defaults?.route_strategy || "priority"),
      bindings: Array.isArray(defaults?.route_bindings) ? defaults.route_bindings as JSONValue[] : [],
    },
    expected_version: typeof defaults?.routing_version === "number" ? defaults.routing_version : 0,
  };
}

export function ConfigurationEditor({ schema, value, disabled, change, operatorID, modelProfiles, referenceContextPrices, allowFollow = true, allowDownstream = true, allowResolutionChanges = true, onPendingChange = () => {}, onBillingModelChange, fieldError }: {
  schema: ConfigNode;
  value: string;
  disabled: boolean;
  change: (value: string) => void;
  operatorID?: string;
  modelProfiles?: JSONValue;
  referenceContextPrices?: JSONValue;
  allowFollow?: boolean;
  allowDownstream?: boolean;
  allowResolutionChanges?: boolean;
  onPendingChange?: (pending: boolean) => void;
  onBillingModelChange?: (effectiveAtRequired: boolean | undefined) => void;
  fieldError?: { path: string; message: string };
}) {
  const { t } = useI18n();
  const [emptyDefaults] = useState(() => configDefaults(schema) || {});
  let parsed: JSONValue;
  let invalid = false;
  try { parsed = value ? JSON.parse(value) as JSONValue : emptyDefaults; if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) throw new Error("configuration object required"); }
  catch { parsed = {}; invalid = true; }
  return <ReferencePending.Provider value={onPendingChange}><ConfigurationFieldError.Provider value={fieldError}><div className="space-y-5">
    {invalid ? <div className="rounded-control border border-danger/30 p-4 text-sm text-danger">{t("配置内容无法读取，请关闭后重新打开。")}</div> : <NodeEditor node={schema} value={parsed} disabled={disabled} operatorID={operatorID} referenceContext={{model_profiles:modelProfiles || {}, reference_context_prices: referenceContextPrices ?? null, allow_follow:allowFollow, allow_downstream:allowDownstream, allow_resolution_changes:allowResolutionChanges}} onBillingModelChange={onBillingModelChange} change={next => change(JSON.stringify(retainKnownFields(next, schema)))} root />}
  </div></ConfigurationFieldError.Provider></ReferencePending.Provider>;
}

function NodeEditor({ node, value, change, disabled, context = "", root = false, fieldPath = "", operatorID, choose, referenceContext, onBillingModelChange }: { node: ConfigNode; value: JSONValue | undefined; change: (value: JSONValue) => void; disabled: boolean; context?: string; root?: boolean; fieldPath?: string; operatorID?: string; choose?: (value: string, defaults: Record<string, unknown>) => void; referenceContext?: Record<string, JSONValue>; onBillingModelChange?: (effectiveAtRequired: boolean | undefined) => void }) {
  const { t } = useI18n();
  const id = useId();
  const fieldError = useContext(ConfigurationFieldError);
  const [modelMetadata,setModelMetadata]=useState<Record<string, JSONValue>>(() => asObject(referenceContext?.model_profiles));
  const help = businessFieldHelp(fieldPath, node.help, node.lookup);
  const label = context ? t("{label}（{context}）", { label: t(node.label), context }) : t(node.label);
  if (node.kind === "boolean") return <div data-config-path={fieldPath} className="min-w-0 text-sm"><span id={id} className="text-ink-secondary">{t(node.label)}</span>{node.required && <span className="ml-1 text-danger" aria-hidden="true">*</span>}{help && <FieldHelp title={t(node.label)}>{t(help)}</FieldHelp>}<YesNoChoice labelledBy={id} name={fieldPath || node.label} value={value === true} disabled={disabled} onChange={change} /></div>;
  if (node.kind === "object") {
    if (node.presentation === "billing") return <BillingTemplateEditor value={asObject(value)} operation={String(referenceContext?.operation || "")} disabled={disabled} change={change} variants={(direction, index, values, update) => <NodeEditor node={node.fields![direction].item!.fields!.variants} value={values} disabled={disabled} operatorID={operatorID} fieldPath={`${fieldPath}.${direction}.${index}.variants`} change={update} />} />;
    if (node.presentation === "price") {
      const price = asObject(value);
      const resolutions = Array.isArray(price.resolutions) ? price.resolutions : [];
      const componentKey = String(price.key || "");
      const unit = String(price.unit || "");
      const pricedBySize = !componentKey.includes(":") && resolutionPriceable(componentKey, unit);
      const canChangeSizes = referenceContext?.allow_resolution_changes !== false;
      const optionalRate = isCacheWritePriceComponent(componentKey) ? { required: false, help: cacheWriteFallbackHelp, hint: "留空时按缓存写入兜底规则计价。" }
        : isResolutionPriceComponent(componentKey, unit) ? { required: false, hint: "留空时使用该计量项目的基础单价。" } : undefined;
      const units: Record<string, string> = { token: "Token", image: "张", megapixel: "百万像素", character: "字符", second: "秒" };
      return <fieldset className="rounded-control border border-hairline p-4">
        <legend className="px-2 text-sm font-semibold">{billingLabel(String(price.label || price.key || "计费项目"), t, componentKey)}</legend>
        <p className="mb-3 text-xs text-ink-mute">{t("每 {per} {unit}", { per: String(price.per || "1"), unit: t(units[unit] || unit) })}</p>
        <div className="grid gap-4 sm:grid-cols-2">{Object.entries(node.fields || {}).filter(([key, child]) => key !== "resolutions" && !child.readOnly).map(([key, child]) => <NodeEditor
          key={key}
          node={key === "rate" && optionalRate ? { ...child, ...optionalRate } : child}
          value={price[key]}
          disabled={disabled}
          operatorID={operatorID}
          fieldPath={`${fieldPath}.${key}`}
          change={next => change({ ...price, [key]: next })}
        />)}</div>
        {pricedBySize && (canChangeSizes || resolutions.length > 0) && <ResolutionPrices fieldPath={fieldPath} help={node.fields?.resolutions?.help} rows={resolutions} disabled={disabled} canChangeSizes={canChangeSizes} change={next => change({ ...price, resolutions: next })} />}
      </fieldset>;
    }
    const data = asObject(value);
    const update = (key: string, selected: JSONValue, defaults?: Record<string, unknown>) => {
      const next = { ...data, [key]: selected };
      if (key === "public_model_id" && node.fields?.bindings) {
        const configuration = routingConfigurationFromReference(String(selected), defaults);
        Object.assign(next, configuration.route, { route_version: configuration.expected_version });
      }
      if (key === "route" && typeof asObject(selected).route_version === "number") {
        const {route_version, ...route} = asObject(selected);
        next.expected_version = route_version; next.route = route;
      }
      if(key==="template" && (selected==="tokens" || selected==="characters"))next.variants=[];
      if(key==="modality") {next.template=selected==="image"?"images":selected==="audio" || selected==="video"?"seconds":"tokens";next.variants=[];}
      if ((data.action === "listing" || data.action === "authorization") && (key === "action" || key === "buyer_id" || key === "enabled")) { next.model_id = ""; next.expected_version = ""; }
      if (key === "kind" && node.fields?.seller_id?.readOnly && node.fields?.buyer_id?.lookupBy) { next.buyer_id="";next.seller_id=selected==="supplier"?"":node.fields.seller_id.default || ""; }
      if (key === "buyer_id" && data.kind === "supplier" && typeof defaults?.provider_id === "string") next.seller_id=defaults.provider_id;
      if (key === "pricing_reference") { next.cost_provider=String(defaults?.cost_provider || ""); next.cost_model=String(defaults?.cost_model || ""); if (!data.model && defaults?.model) next.model=String(defaults.model); }
      if (key === "model_id" && data.rule && typeof data.rule === "object" && !Array.isArray(data.rule)) {
        const components = Array.isArray(defaults?.pricing_components) ? defaults.pricing_components as Record<string, JSONValue>[] : [];
        next.rule = { ...asObject(data.rule), components: groupResolutionPrices(components.map(item => ({ ...item, rate: "" }))), context_tiers: [] };
      }
      if (key === "model_id" && data.action === "billing") {
        const profiles=asObject(defaults?.billing as JSONValue);setModelMetadata(profiles);
        const op=Object.keys(profiles)[0] || "chat";next.operation=op;next.billing=profiles[op] || {input:[],output:[]};
        next.expected_version=typeof defaults?.expected_version === "number" ? defaults.expected_version : 0;
        const requiresEffectiveAt = defaults?.billing_effective_at_required;
        onBillingModelChange?.(typeof requiresEffectiveAt === "boolean" ? requiresEffectiveAt : undefined);
      }
      if (key === "operation" && data.action === "billing") next.billing=modelMetadata[String(selected)] || {input:[],output:[]};
      if (key === "credential_id") {
        next.provider_id = String(defaults?.provider_id || "");
        next.subscription_kind = String(defaults?.subscription_kind || "");
        const vendor = subscriptionVendor(next.subscription_kind);
        if (vendor) {
          next.provider = vendor.provider;
          next.capabilities = [{ operation: vendor.operation, streaming: true }];
          next.base_url = "";
          next.pricing_reference = "";
          next.cost_provider = "";
          next.cost_model = "";
        } else if (data.subscription_kind) {
          next.capabilities = [];
        }
      }
      if (key === "model_id" && (data.action === "listing" || data.action === "authorization")) {
        const version = defaults?.[data.action === "authorization" ? "authorization_version" : "listing_version"];
        next.expected_version = typeof version === "number" && Number.isSafeInteger(version) && version >= 0 ? version : "";
      }
      change(next);
    };
    const poolOperation = subscriptionVendor(data.subscription_kind)?.operation;
    const children = <div className="grid gap-4 sm:grid-cols-2">{Object.entries(node.fields || {}).filter(([key, child]) => !child.hidden && !child.readOnly && !child.generated && !(key === "action" && data.action === "listing" && referenceContext?.allow_downstream === false) && !(key === "scope" && fieldPath === "price" && referenceContext?.allow_downstream === false) && !(key === "mode" && data.mode === "manual" && referenceContext?.allow_follow === false) && key !== "version" && key !== "expected_version" && !key.endsWith("_version") && nodeVisible(child, data)).map(([key, child]) => <div key={key} className={["object", "array", "record", "textarea"].includes(child.kind) ? "min-w-0 sm:col-span-2" : "min-w-0"}><NodeEditor
      node={key==="mode" && referenceContext?.allow_follow===false && child.options?.some(([key])=>key==="follow") ? {...child,options:child.options.filter(([key])=>key!=="follow")} : data.action==="billing" && key==="operation" && Object.keys(modelMetadata).length ? {...child,options:child.options?.filter(([op])=>Object.hasOwn(modelMetadata,op))} : key==="template" && typeof data.modality==="string" ? {...child,options:child.options?.filter(([template])=>(data.modality==="all"?["tokens"]:data.modality==="text"?["tokens","characters"]:data.modality==="image"?["tokens","images","megapixels"]:["tokens","seconds"]).includes(template))} : child.lookupBy ? {...child,lookup:child.lookupBy.values[String(data[child.lookupBy.field])]} : child.lookupWhen && !child.lookupWhen.values.includes(String(data[child.lookupWhen.field])) ? { ...child, lookup: undefined } : child}
      value={data[key]} disabled={disabled || !!child.readOnly || (key === "provider" && !!poolOperation)} operatorID={operatorID} referenceContext={{ ...(referenceContext || {}), ...data }}
      context={root ? context : [context, t(node.label)].filter(Boolean).join(" · ")} fieldPath={fieldPath ? `${fieldPath}.${key}` : key}
      change={next => update(key, next)} choose={(selected, defaults) => update(key, selected, defaults)}
    /></div>)}</div>;
    return root ? children : <fieldset className="min-w-0 rounded-control border border-hairline bg-canvas/40 p-4"><legend className="px-2 text-sm font-semibold">{t(node.label)}{help && <FieldHelp title={t(node.label)}>{t(help)}</FieldHelp>}</legend>{children}</fieldset>;
  }
  if (node.kind === "array" && (node.presentation === "operations" || node.presentation === "supplier-operations")) {
    return <CapabilityEditor node={node} value={value} label={label} fieldPath={fieldPath} help={help} disabled={disabled} change={change} context={referenceContext} />;
  }
  if (node.kind === "array") {
    const items = Array.isArray(value) ? value : [];
    if (node.presentation === "context-prices") {
      const components = referenceContext?.components;
      const meters = Array.isArray(components) ? components.map(asObject).filter(meter => meter.unit === "token") : [];
      return meters.length || items.length ? <ContextPrices node={node} fieldPath={fieldPath} items={items} meters={meters}
        reference={referenceContext?.reference_context_prices} disabled={disabled} change={change} /> : null;
    }
    if (node.item?.presentation === "price") return <section className="space-y-3"><h4 className="text-sm font-medium">{t(node.label)}</h4>{items.length ? items.map((item,index) => <NodeEditor key={String(asObject(item).key || index)} node={node.item!} value={item} disabled={disabled} operatorID={operatorID} referenceContext={referenceContext} fieldPath={`${fieldPath}.${index}`} change={next => change(items.map((previous,i) => i===index ? next : previous))} />) : <p className="text-sm text-ink-mute">{t("先选择公开模型，系统会列出该模型的计费项目。")}</p>}</section>;
    if (node.options) {
      const known = node.options.map(([key]) => key);
      const selected = new Set(items.map(item => String(item)));
      const choose = (key: string, checked: boolean) => {
        const next = new Set(selected);
        if (checked) next.add(key); else next.delete(key);
        change(known.filter(item => next.has(item)));
      };
      return <fieldset data-config-path={fieldPath} className="min-w-0 text-sm"><legend className="text-sm font-medium">{t(node.label)}{help && <FieldHelp title={t(node.label)}>{t(help)}</FieldHelp>}</legend><div className="mt-2 grid gap-2 sm:grid-cols-2">{node.options.map(([key, text]) => <label key={key} className="flex min-h-11 items-center gap-3 rounded-control border border-hairline px-3 py-2"><input type="checkbox" aria-label={t(text)} checked={selected.has(key)} disabled={disabled} onChange={event => choose(key, event.target.checked)} />{t(text)}</label>)}</div></fieldset>;
    }
    return <section data-config-path={fieldPath} aria-label={label} className="min-w-0 space-y-3"><div className="flex flex-wrap items-center justify-between gap-3"><h4 className="text-sm font-medium">{t(node.label)}{help && <FieldHelp title={t(node.label)}>{t(help)}</FieldHelp>} <span className="font-normal text-ink-mute">{t("{count} 项", { count: items.length })}</span></h4><Button type="button" variant="outline" size="sm" disabled={disabled} onClick={() => change([...items, configDefaults(node.item!) ?? ""])}><Plus aria-hidden="true" />{t("添加{item}", { item: node.item?.kind === "object" ? t(node.item.label) : t("项目") })}</Button></div>{!items.length && <p className="rounded-control border border-dashed border-hairline p-4 text-xs text-ink-mute">{t("尚未添加{item}", { item: t(node.label) })}</p>}{items.map((item, index) => <div key={node.presentation === "routes" ? String(asObject(item).id || index) : index} className="flex min-w-0 items-start gap-2"><div className="min-w-0 flex-1"><NodeEditor node={node.item!} value={item} disabled={disabled} operatorID={operatorID} referenceContext={referenceContext} context={`${t(node.label)} ${index + 1}`} fieldPath={`${fieldPath}.${index}`} change={next => change(items.map((previous, i) => i === index ? next : previous))} /></div>{node.presentation === "routes" && <div className="flex flex-col"><Button type="button" variant="ghost" size="icon" aria-label={t("上移线路 {index}", {index:index + 1})} disabled={disabled || index === 0} onClick={() => { const next=[...items];[next[index-1],next[index]]=[next[index],next[index-1]];change(next); }}><ArrowUp aria-hidden="true" /></Button><Button type="button" variant="ghost" size="icon" aria-label={t("下移线路 {index}", {index:index + 1})} disabled={disabled || index === items.length - 1} onClick={() => { const next=[...items];[next[index+1],next[index]]=[next[index],next[index+1]];change(next); }}><ArrowDown aria-hidden="true" /></Button></div>}<Button type="button" variant="ghost" size="icon" aria-label={t("移除{item} {index}", { item: t(node.label), index: index + 1 })} disabled={disabled} onClick={() => change(items.filter((_, i) => i !== index))}><Trash2 aria-hidden="true" /></Button></div>)}</section>;
  }
  if (node.kind === "record") {
    const entries = Object.entries(asObject(value));
    const update = (index: number, key: string, item: JSONValue) => change(Object.fromEntries(entries.map((entry, i) => i === index ? [key, item] : entry)));
    return <section data-config-path={fieldPath} aria-label={label} className="min-w-0 space-y-3"><div className="flex flex-wrap items-center justify-between gap-3"><h4 className="text-sm font-medium">{t(node.label)}{help && <FieldHelp title={t(node.label)}>{t(help)}</FieldHelp>}</h4><Button type="button" variant="outline" size="sm" disabled={disabled || entries.some(([key]) => !key)} onClick={() => change({ ...asObject(value), "": configDefaults(node.item!) ?? "" })}><Plus aria-hidden="true" />{t("添加{item}项目", { item: t(node.label) })}</Button></div>{entries.map(([key, item], index) => <div key={index} className="min-w-0 space-y-3 rounded-control border border-hairline p-3"><div className="flex items-end gap-2"><label className="block min-w-0 flex-1 text-xs text-ink-secondary">{t("项目名称")}<Input aria-label={t("{item}项目名称 {index}", { item: t(node.label), index: index + 1 })} className="mt-2" value={key} disabled={disabled} onChange={event => { const next = event.target.value; if (next === key || !entries.some(([existing]) => existing === next)) update(index, next, item); }} /></label><Button type="button" variant="ghost" size="icon" aria-label={t("移除{item}项目 {index}", { item: t(node.label), index: index + 1 })} disabled={disabled} onClick={() => change(Object.fromEntries(entries.filter((_, i) => i !== index)))}><Trash2 aria-hidden="true" /></Button></div><NodeEditor node={node.item!} value={item} disabled={disabled} operatorID={operatorID} context={`${t(node.label)} · ${key || index + 1}`} fieldPath={`${fieldPath}.${key}`} change={next => update(index, key, next)} /></div>)}</section>;
  }
  const raw = value === undefined || value === null ? "" : String(value);
  if (node.lookup && operatorID) return <div data-config-path={fieldPath}><ConfigReference node={{ ...node, help }} label={label} value={raw} operatorID={operatorID} disabled={disabled} referenceContext={referenceContext} change={(selected, defaults) => choose ? choose(selected, defaults) : change(selected)} /></div>;
  const idLocked = fieldPath === "model.id" && Number(referenceContext?.expected_version) > 0;
  let displayed = raw;
  if (node.kind === "datetime" && raw) { const date = new Date(raw); if (!Number.isNaN(date.getTime())) displayed = new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16); }
  const error = fieldError?.path === fieldPath ? fieldError.message : undefined;
  const describedBy = [error && `${id}-error`, node.hint && `${id}-hint`].filter(Boolean).join(" ") || undefined;
  return <div data-config-path={fieldPath} className="min-w-0 text-sm"><div className="flex min-h-7 items-center max-sm:min-h-11"><label htmlFor={id} className="text-ink-secondary">{t(node.label)}</label>{node.required && <span className="ml-1 text-danger" aria-hidden="true">*</span>}{help && <FieldHelp title={t(node.label)}>{t(help)}</FieldHelp>}</div>
    {node.kind === "select" ? <select id={id} aria-label={label} className={`${control} mt-2`} value={raw} disabled={disabled} onChange={event => change(event.target.value)}><option value="">{t("请选择")}</option>{node.options?.map(([key, text]) => <option key={key} value={key}>{t(text)}</option>)}</select>
        : node.kind === "textarea" ? <textarea id={id} aria-label={label} className={`${control} mt-2 min-h-24`} value={raw} disabled={disabled} onChange={event => change(event.target.value)} />
          : <Input id={id} aria-label={label} aria-invalid={error ? true : undefined} aria-describedby={describedBy} className="mt-2" type={node.kind === "datetime" ? "datetime-local" : "text"} inputMode={node.kind === "integer" ? "numeric" : node.kind === "decimal" ? "decimal" : undefined} value={displayed} required={node.kind === "datetime" && node.required} disabled={disabled || idLocked} onChange={event => { const next = event.target.value; change(node.kind === "integer" && (node.signed ? /^-?\d+$/ : /^\d+$/).test(next) && Number.isSafeInteger(Number(next)) ? Number(next) : next); }} />}
    {error && <p id={`${id}-error`} role="alert" className="mt-2 text-xs text-danger">{error}</p>}
    {node.hint && <p id={`${id}-hint`} className="mt-2 text-xs leading-5 text-ink-mute">{t(node.hint)}</p>}
  </div>;
}

function ContextPrices({ node, fieldPath, items, meters, reference, disabled, change }: {
  node: ConfigNode; fieldPath: string; items: JSONValue[]; meters: Record<string, JSONValue>[]; reference?: JSONValue;
  disabled: boolean; change: (items: JSONValue[]) => void;
}) {
  const { t } = useI18n();
  const fields = node.item!.fields!;
  const title = t(node.label);
  const referenceTiers = asObject(reference).tiers;
  const canFill = meters.length > 0 && Array.isArray(referenceTiers) && referenceTiers.length > 0;
  return <section data-config-path={fieldPath} aria-label={title} className="space-y-3">
    <div className="flex flex-wrap items-center justify-between gap-3">
      <h4 className="text-sm font-medium">{title}{node.help && <FieldHelp title={title}>{t(node.help)}</FieldHelp>}</h4>
      <div className="flex flex-wrap items-center gap-2">
        {canFill && <Button type="button" variant="outline" size="sm" disabled={disabled} onClick={() => change(fillReferenceContextTiers(items, meters, reference!))}>{t("填入官方参考档位")}</Button>}
        <Button type="button" variant="outline" size="sm" disabled={disabled || !meters.length} onClick={() => change([...items, { above_input_tokens: "", rates: {} }])}>
          <Plus aria-hidden="true" />{t("添加上下文档位")}
        </Button>
      </div>
    </div>
    {canFill && <p className="text-xs leading-5 text-ink-mute">{t("按官方价目倍率和已填写的 ATG 基础单价补齐档位。缺少换算依据的单价可手动填写。")}</p>}
    {items.map((item, index) => {
      const tier = asObject(item);
      const rates = asObject(tier.rates);
      const path = `${fieldPath}.${index}`;
      const label = t("上下文档位 {index}", { index: index + 1 });
      const update = (next: Record<string, JSONValue>) => change(items.map((prior, i) => i === index ? next : prior));
      return <fieldset key={index} className="min-w-0 space-y-3 rounded-control border border-hairline p-4">
        <legend className="px-2 text-sm font-semibold">{label}</legend>
        <div className="flex items-end gap-3">
          <div className="w-52 min-w-0"><NodeEditor node={fields.above_input_tokens} value={tier.above_input_tokens} fieldPath={`${path}.above_input_tokens`}
            disabled={disabled} change={next => update({ ...tier, above_input_tokens: next })} /></div>
          <Button type="button" variant="ghost" size="icon" disabled={disabled} aria-label={t("移除上下文档位 {index}", { index: index + 1 })}
            onClick={() => change(items.filter((_, i) => i !== index))}><Trash2 aria-hidden="true" /></Button>
        </div>
        <div className="grid gap-4 sm:grid-cols-2">{meters.map(meter => {
          const key = String(meter.key);
          const meterLabel = billingLabel(String(meter.label || key), t, key);
          return <NodeEditor key={key} node={{ ...fields.rates.item!, label: meterLabel, hint: t("每 {per} {unit}", { per: String(meter.per), unit: t("Token") }) }}
            value={rates[key]} fieldPath={`${path}.rates.${key}`} disabled={disabled} change={next => {
              const nextRates = { ...rates };
              if (next === "") delete nextRates[key];
              else nextRates[key] = next;
              update({ ...tier, rates: nextRates });
            }} />;
        })}</div>
      </fieldset>;
    })}
  </section>;
}

function CapabilityEditor({ node, value, label, fieldPath, help, disabled, change, context }: { node: ConfigNode; value: JSONValue | undefined; label: string; fieldPath: string; help?: string; disabled: boolean; change: (value: JSONValue) => void; context?: Record<string, JSONValue> }) {
  const { t } = useI18n();
  const supplier = node.presentation === "supplier-operations";
  const pool = supplier ? subscriptionVendor(context?.subscription_kind) : undefined;
  const items = Array.isArray(value) ? value : [];
  const selected = new Map(items.map(item => { const cap = asObject(item); return [String(cap.operation || ""), cap]; }));
  const choices = (node.options || []).filter(([op]) => !pool || op === pool.operation);
  const choose = (op: string, checked: boolean) => change(choices.filter(([key]) => key === op ? checked : selected.has(key)).map(([key]) => selected.get(key) || { operation: key, ...(supplier ? { streaming: false } : {}) }));
  return <fieldset data-config-path={fieldPath} className="min-w-0 text-sm sm:col-span-2">
    <legend className="text-sm font-medium">{label}{help && <FieldHelp title={label}>{t(help)}</FieldHelp>}</legend>
    <div className="mt-2 grid gap-2 sm:grid-cols-2">{choices.map(([key, text]) => {
      const streaming = selected.get(key)?.streaming === true;
      return <div key={key} className="rounded-control border border-hairline px-3 py-2">
        <label className="flex min-h-11 items-center gap-3"><input type="checkbox" aria-label={t(text)} checked={selected.has(key)} disabled={disabled} onChange={event => choose(key, event.target.checked)} />{t(text)}</label>
        {supplier && selected.has(key) && !["embedding", "video_generation"].includes(key) && <label className="ml-7 flex min-h-11 items-center gap-3 text-xs text-ink-secondary">
          <input type="checkbox" aria-label={t("{ability}支持流式输出", { ability: t(text) })} checked={streaming} disabled={disabled} onChange={event => change(items.map(item => asObject(item).operation === key ? { ...asObject(item), streaming: event.target.checked } : item))} />{t("支持流式输出")}
        </label>}
      </div>;
    })}</div>
  </fieldset>;
}

function ResolutionPrices({ fieldPath, help, rows, disabled, canChangeSizes, change }: {
  fieldPath: string; help?: string; rows: JSONValue[]; disabled: boolean; canChangeSizes: boolean; change: (rows: JSONValue[]) => void;
}) {
  const { t } = useI18n();
  return <section className="mt-4 space-y-3 border-t border-hairline pt-4">
    <div className="flex flex-wrap items-center justify-between gap-3">
      <h5 className="text-sm font-medium">{t("分辨率价格（可选）")}{help && <FieldHelp title={t("分辨率价格（可选）")}>{t(help)}</FieldHelp>}</h5>
      {canChangeSizes && <Button type="button" variant="outline" size="sm" disabled={disabled} onClick={() => change([...rows, { size: "", rate: "" }])}><Plus aria-hidden="true" />{t("添加分辨率")}</Button>}
    </div>
    {rows.map((row, index) => {
      const item = asObject(row);
      const update = (key: string, next: string) => change(rows.map((previous, i) => i === index ? { ...asObject(previous), [key]: next } : previous));
      const size = String(item.size || "");
      return <div key={index} className="grid items-end gap-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto]">
        <div data-config-path={`${fieldPath}.resolutions.${index}.size`}>
          <label className="text-xs text-ink-secondary">{t("分辨率")}<Input aria-label={t("分辨率 {index}", { index: index + 1 })} className="mt-2" value={size} disabled={disabled} readOnly={!canChangeSizes} placeholder="1024x1024" onChange={event => update("size", event.target.value)} /></label>
        </div>
        <div data-config-path={`${fieldPath}.resolutions.${index}.rate`}>
          <label className="text-xs text-ink-secondary">{t("该分辨率的 ATG 单价")}<Input aria-label={t("该分辨率的 ATG 单价 {index}", { index: index + 1 })} className="mt-2" inputMode="decimal" value={String(item.rate ?? "")} disabled={disabled} onChange={event => update("rate", event.target.value)} /></label>
        </div>
        {canChangeSizes && <Button type="button" variant="ghost" size="icon" aria-label={t("移除分辨率 {index}", { index: index + 1 })} disabled={disabled} onClick={() => change(rows.filter((_, i) => i !== index))}><Trash2 aria-hidden="true" /></Button>}
      </div>;
    })}
  </section>;
}

function useReferenceLabel(path: string, value: string, enabled: boolean, buyerID = "", extra = "") {
  return useQuery({
    queryKey: ["reference-label", path, value, buyerID, extra],
    enabled: enabled && !!value && value !== "*",
    queryFn: ({ signal }) => request(`${path}?q=${encodeURIComponent(value)}${extra}${buyerID ? `&buyer_id=${encodeURIComponent(buyerID)}` : ""}`, ReferenceSchema, { signal }),
  });
}

function ConfigReference({ node, label, value, operatorID, disabled, change, referenceContext }: { node: ConfigNode; label: string; value: string; operatorID: string; disabled: boolean; change: (value: string, defaults: Record<string, unknown>) => void; referenceContext?: Record<string, JSONValue> }) {
  const { t } = useI18n();
  const pendingChanged = useContext(ReferencePending);
  const [search, setSearch] = useState(""); const deferred = useDeferredValue(search); const [cursor, setCursor] = useState(""); const [selectedLabel, setSelectedLabel] = useState("");
  const [searchRequested, setSearchRequested] = useState(false);
  const [choosing, setChoosing] = useState(false), [choiceError, setChoiceError] = useState<unknown>();
  const choiceSequence = useRef(0);
  const path = `/api/v1/operators/${encodeURIComponent(operatorID)}/references/${node.lookup}`;
  const pricingReference = node.lookup === "pricing-models";
  const supplierModelReference = node.lookup === "supplier-models";
  const explicitChoice = pricingReference || supplierModelReference;
  const listingReference = node.lookupPurpose === "listing";
  const routingReference = node.lookupPurpose === "routing";
  const needsBuyer = node.lookup === "models" && referenceContext?.action === "authorization", buyerID = needsBuyer ? String(referenceContext?.buyer_id || "") : "";
  const ready = !needsBuyer || !!buyerID;
  const modelID = supplierModelReference ? String(referenceContext?.public_model_id || "") : "";
  const extra = `${node.lookupPurpose ? `&purpose=${node.lookupPurpose}` : ""}${modelID ? `&public_model_id=${encodeURIComponent(modelID)}` : ""}`;
  const listEnabled = ready && (!routingReference || !value || searchRequested);
  const data = useQuery({ queryKey: ["references", path, deferred, cursor, buyerID, extra], enabled: listEnabled, ...(listingReference && { staleTime: 0 }), queryFn: ({ signal }) => request(`${path}?q=${encodeURIComponent(deferred)}&cursor=${encodeURIComponent(cursor)}${extra}${needsBuyer ? `&buyer_id=${encodeURIComponent(buyerID)}` : ""}`, ReferenceSchema, { signal }) });
  const selected = useReferenceLabel(path, value, ready && !routingReference && !data.data?.items.some(item => item.value === value), buyerID, extra);
  const enabledKey = needsBuyer ? "authorization_enabled" : "listing_enabled";
  function presentChoice(choice: RecordChoice) {
    if (!listingReference) return choice;
    const active = choice.defaults?.[enabledKey] === true;
    const state = needsBuyer ? (active ? "已授权" : "尚未授权") : (active ? "已上架" : "尚未上架");
    const planned = choice.defaults?.pending_enabled;
    let plan = "";
    if (planned === true) plan = needsBuyer ? "授权待生效" : "上架待生效";
    if (planned === false) plan = needsBuyer ? "撤销授权待生效" : "下架待生效";
    const restriction = choice.defaults?.model_enabled === false ? "平台已停用" : choice.defaults?.can_enable === false ? "未获上级授权" : "";
    const label = [choice.label, t(state), plan && t(plan), restriction && t(restriction)].filter(Boolean).join(" · ");
    return { ...choice, label };
  }
  const currentChoice = data.data?.items.find(item => item.value === value) ?? selected.data?.items.find(item => item.value === value);
  const currentLabel = !value ? "" : value === "*" ? t("全部已授权模型（跟随上级）") : currentChoice ? presentChoice(currentChoice).label : selectedLabel || (pricingReference || routingReference ? value : t(selected.isPending ? "正在读取关联记录名称…" : "已选择关联记录"));
  const waitingForSearch = explicitChoice && search !== deferred;
  const waitingForListing = listingReference && data.isFetching && !deferred && !value;
  const results = waitingForSearch || waitingForListing || (listingReference && data.isError) ? undefined : data.data;
  const nextCursor = results?.next_cursor;
  const withdrawing = referenceContext?.enabled === false;
  const choices = (results?.items ?? [])
    .filter(({ defaults }) => !listingReference || (withdrawing ? defaults?.[enabledKey] === true || typeof defaults?.pending_enabled === "boolean" : defaults?.can_enable === true))
    .map(presentChoice);
  async function selectChoice(choice: RecordChoice | null) {
    setChoiceError(undefined);
    if (!choice || !routingReference) {
      setSelectedLabel(choice?.label || ""); change(choice?.value || "", choice?.defaults || {}); return;
    }
    // A cached model choice may predate the last route save. Read the selected
    // model's current bindings and CAS together before replacing the draft.
    const sequence = ++choiceSequence.current;
    setChoosing(true); pendingChanged(true);
    try {
      const found = await readRoutingReference(operatorID, choice.value);
      if (sequence === choiceSequence.current) { setSelectedLabel(found.label); change(found.value, found.defaults); }
    } catch (error) { if (sequence === choiceSequence.current) setChoiceError(error); }
    finally { if (sequence === choiceSequence.current) { setChoosing(false); pendingChanged(false); } }
  }
  return <div className="min-w-0 text-sm"><div className="flex min-h-7 items-center max-sm:min-h-11"><span className="text-ink-secondary">{t(node.label)}</span>{node.required && <span className="ml-1 text-danger" aria-hidden="true">*</span>}{node.help && <FieldHelp title={t(node.label)}>{t(node.help)}</FieldHelp>}</div>
    <RecordPicker label={label} required={node.required} disabled={disabled || choosing} ready={ready} value={value} displayLabel={currentLabel} options={choices}
      placeholder={ready ? t("按名称或业务编号搜索") : t("请先选择被授权的直属下级")}
      emptyLabel={pricingReference ? t("不选择关联记录") : !ready ? t("请先选择被授权的直属下级") : listingReference && results && !choices.length ? t("暂无可选模型") : t("请选择实际业务记录")}
      explicitChoiceMessage={explicitChoice ? t("请选择实际业务记录") : undefined}
      wildcardLabel={node.wildcard && asObject(referenceContext?.rule).mode === "follow" ? t("全部已授权模型（跟随上级）") : undefined}
      loading={waitingForSearch || waitingForListing || data.isPending || choosing} loadingLabel={explicitChoice ? t("正在加载当前记录…") : undefined}
      error={choiceError || (!waitingForSearch && data.isError ? data.error : undefined)}
      onRetry={() => { setChoiceError(undefined); void data.refetch(); }}
      moreLabel={nextCursor ? t("更多记录") : undefined} onMore={nextCursor ? () => setCursor(nextCursor) : undefined}
      onQuery={next => { if (routingReference) setSearchRequested(true); setSearch(next); setCursor(""); }} onChoose={choice => void selectChoice(choice)} />
  </div>;
}
