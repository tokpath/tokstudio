"use client";
import { localizeNumberText, type Translator } from "@/lib/i18n";
import { formatDecimal,compareDecimal,subtractDecimal } from "@/lib/decimal";
import { billingLabel, cacheWriteFallbackHelp, isCacheReadPriceComponent, isCacheWritePriceComponent } from "@/lib/model-billing";
import { useI18n } from "@/components/i18n";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { useEffect, useId, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ArrowRight, ChevronDown, KeyRound, Search } from "lucide-react";
import { request } from "@/lib/api-client";
import { ModelSchema,collection,type Model } from "@/lib/contracts";
import type {ModelPoolOption} from "@/lib/model-pool-contracts";
import { defaultModelPoolID } from "@/lib/model-pool-contracts";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { useProduct } from "./context";
import { Empty, ErrorPanel, Heading, Loading, Money, Notice, Status, When } from "./shared";
import { CopyButton } from "./customer-ui";
import { FieldHelp } from "./field-help";
import { resourceViewerKey, customerKeyChoices, customerModelList, customerModelPools, publicModelList, publicModelPools } from "./resource-page-query";
import { KeyEditor } from "./customer-keys";
import { CustomerPoolSummary } from "./customer-pool-picker";
import { apiExample, exampleProtocols, sdkBaseURL, type ExampleProtocol } from "./customer-api-example";
import { setListQuery,useListFilter } from "./list-location";
import { RateTable } from "./pricing-cards";

export { apiExample, browserCapability } from "./customer-api-example";

function usePublicModels(poolID?: string) {
  return useQuery({
    ...publicModelList(poolID), enabled: !!poolID,
    refetchOnWindowFocus: "always",
    refetchInterval: query => {
      const now = Date.now();
      const times = query.state.data?.items.flatMap(model =>
        (model.upcoming_changes || []).map(change => new Date(change.effective_at).getTime())
      ) || [];
      const next = times.reduce((soonest, time) => time > now ? Math.min(soonest, time) : soonest, Infinity);
      return next===Infinity ? false : Math.min(2_147_483_647, Math.max(1000, next - now + 250));
    },
  });
}

export const capabilityLabels: Record<string, string> = { chat: "文本对话", responses: "Responses", embedding: "向量", image: "图像生成", image_edit: "图片编辑", speech: "语音合成", transcription: "语音转写", video: "视频生成" };
const modelTerms: Record<string, string> = {
  model_pricing: "计费与价格",
 "普通输入":"普通输入","输入文本":"输入文本","输入图片":"输入图片","输入音频":"输入音频","输入视频":"输入视频","输出文本":"输出文本","输出图片":"输出图片","输出音频":"输出音频","输出视频":"输出视频","缓存读取":"缓存读取","全部模态":"全部模态","文本":"文本","图片":"图片","音频":"音频","视频":"视频",

  cache:"缓存读取",megapixels:"输出像素面积",megapixel:"百万像素",input_seconds:"处理时长",output_seconds:"输出时长",input: "普通输入", output: "输出", input_tokens: "输入 token", output_tokens: "输出 token", cached_input: "缓存输入", cached_input_tokens: "缓存输入 token", cache_read: "缓存读取", cache_write: "缓存写入", tokens: "token 数", token: "token", request: "请求", image: "图像", images: "图像", audio: "音频", video: "视频", text: "文本", file: "文件", second: "秒", seconds: "秒", minute: "分钟", minutes: "分钟", character: "字符", characters: "字符", byte: "字节", bytes: "字节", adjustment: "调整", model: "模型", listing: "模型上架状态", authorization: "模型授权", uncached_input: "非缓存输入", ordinary_output: "普通输出", reasoning: "推理", video_second: "视频秒数", price: "价格", regular_price: "常规价格", promotional_price: "促销价格", model_disable: "模型停用", emergency_model_disable: "模型紧急停用", model_enable: "模型启用",
};
// Translate known presentation codes only; retain arbitrary model identifiers,
// parameter names and provider-specific units exactly as supplied.
export function modelTerm(value: string, t: Translator) {
  if (isCacheReadPriceComponent(value) || value.startsWith("cache_write")) return billingLabel(value, t, value);
  if (value.includes(" · ")) return value.split(" · ").map(part => modelTerms[part] ? t(modelTerms[part]) : part).join(" · ");
  return modelTerms[value] ? t(modelTerms[value]) : value;
}
const exampleProtocolLabels: Record<ExampleProtocol, string> = {
  openai: "OpenAI 兼容",
  anthropic: "Anthropic Messages",
  gemini: "Gemini generateContent",
  elevenlabs: "ElevenLabs TTS",
};

export function ConnectionGuide({ models, initialModel, poolID, keyID, compact = false, onSelect, locked = false, onLockChange, onEditorChange }: { models: Model[]; initialModel?: string; poolID?: string; keyID?: string; compact?: boolean; onSelect?: (id: string) => void; locked?: boolean; onLockChange?: (locked: boolean) => void; onEditorChange?: (open: boolean) => void }) {
  const { t, locale } = useI18n();
  const { context, session } = useProduct();
  const brandBaseURL = session?.kind === "customer" ? session.brand.api_base_url : context?.brand.api_base_url;
  const [modelID, setModelID] = useState(initialModel || "");
  const [operation, setOperation] = useState("");
  const [protocol, setProtocol] = useState<ExampleProtocol>("openai");
  const [language, setLanguage] = useState<"curl" | "python">("curl");
  const [creatingKey, setCreatingKey] = useState(false);
  const createKeyTrigger = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    setModelID(initialModel || "");
    setOperation("");
    setProtocol("openai");
  }, [initialModel]);
  const selected = models.find(model => model.id === modelID);
  const capabilities = selected?.capabilities || [];
  const nativeProtocols = selected?.native_protocols;
  const protocols = exampleProtocols.filter(item =>
    item === "openai" || capabilities.some(capability => nativeProtocols?.[capability]?.includes(item)),
  );
  const selectedProtocol = protocols.includes(protocol) ? protocol : "openai";
  const operations = selectedProtocol === "openai" ? capabilities :
    capabilities.filter(capability => nativeProtocols?.[capability]?.includes(selectedProtocol));
  const selectedOperation = operations.includes(operation) ? operation : operations[0] || "chat";
  const baseURL = sdkBaseURL(brandBaseURL || "", selectedProtocol);
  const baseURLLabel = selectedProtocol === "openai" ? t("API Base URL") : t("SDK Base URL");
  const example = apiExample(brandBaseURL || "", modelID || t("<公开模型 ID>"), selectedOperation, language, locale, {}, selectedProtocol);
  const experience = new URLSearchParams();
  if (modelID) experience.set("model", modelID);
  if (keyID) experience.set("key_id", keyID);
  else if (poolID) experience.set("pool_id", poolID);
  const headingID = useId();
  return <Card id="connection-guide" tabIndex={-1} aria-labelledby={headingID} className="scroll-mt-6 border-brand/40"><div className="mb-5 flex flex-wrap items-start justify-between gap-3"><h2 id={headingID} className="min-w-0 text-lg font-semibold [overflow-wrap:anywhere]">{selected ? selected.name : t("将模型接入你的应用")}</h2><Button variant="outline" asChild><Link href="/workspace/keys"><KeyRound />{t("管理 API Key")}</Link></Button></div>
    <div className="mb-5 grid gap-4 lg:grid-cols-2">
      <div className="rounded-control bg-canvas p-4">
        <div className="mb-2 flex items-center gap-2 text-xs text-ink-mute">
          <span>{baseURLLabel}</span>
          <FieldHelp title={baseURLLabel}>
            <p>{t("使用当前品牌公布的 API 地址。账号、余额和 Key 仍归注册时确认的经营方。")}</p>
            {selectedProtocol !== "openai" && <p>{t("将此地址填入官方 SDK 的 Base URL。下方 HTTP 示例已包含完整请求地址。")}</p>}
          </FieldHelp>
        </div>
        <div className="flex flex-wrap items-center justify-between gap-3">
          <code className="break-all text-sm">{baseURL || t("品牌尚未配置 API Base URL")}</code>
          {baseURL && <CopyButton key={baseURL} value={baseURL} label={t("复制 Base URL")} />}
        </div>
        {baseURL && selectedProtocol === "gemini" && <p className="mt-2 text-xs text-ink-secondary">{t("Gemini SDK 的 API 版本设为 v1beta。")}</p>}
      </div>
      <div className="rounded-control bg-canvas p-4">
        <div className="mb-2 flex items-center gap-2 text-xs text-ink-mute"><span>API Key</span><FieldHelp title="API Key">
          <p>{t("完整密钥可以随时从列表复制。你可以随时停用、重置或调整预算。")}</p>
          <p>{t("请保存在应用的环境变量中，避免放进网页代码或公开仓库。")}</p>
        </FieldHelp></div>
        <p className="mb-3 text-xs leading-6 text-ink-secondary">{t("将密钥保存为环境变量")} <code>TOKENHUB_API_KEY</code></p>
        <Button ref={createKeyTrigger} aria-haspopup="dialog" size="sm" variant="outline" disabled={creatingKey || !selected} onClick={() => { setCreatingKey(true); onEditorChange?.(true); }}><KeyRound />{t("为此模型创建 Key")}</Button>
      </div>
    </div>
    {creatingKey && <KeyEditor initialPoolID={poolID} initialModelIDs={modelID ? [modelID] : undefined} onLockChange={onLockChange}
      drawerReturnFocus={() => createKeyTrigger.current?.matches(":enabled") ? createKeyTrigger.current : document.getElementById("connection-guide")}
      close={() => { setCreatingKey(false); onEditorChange?.(false); onLockChange?.(false); }} />}
    <div className="mb-4 grid gap-3 md:grid-cols-3">
      <label className="min-w-0 text-sm">{compact ? t("示例模型") : t("公开模型")}
        <select className="mt-2 h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3 text-sm" value={modelID} onChange={event => {
          setModelID(event.target.value);
          setOperation("");
          setProtocol("openai");
          onSelect?.(event.target.value);
        }} disabled={locked || creatingKey || !models.length}>
          <option value="">{t("选择要接入的模型")}</option>
          {modelID && !selected && <option value={modelID}>{modelID}</option>}
          {models.map(model => <option key={model.id} value={model.id}>{model.id}</option>)}
        </select>
      </label>
      <label className="min-w-0 text-sm">{t("接口协议")}
        <select className="mt-2 h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3 text-sm" value={selectedProtocol} onChange={event => setProtocol(event.target.value as ExampleProtocol)} disabled={protocols.length === 1}>
          {protocols.map(item => <option key={item} value={item}>{item === "openai" ? t(exampleProtocolLabels[item]) : exampleProtocolLabels[item]}</option>)}
        </select>
      </label>
      <label className="min-w-0 text-sm">{t("调用能力")}
        <select className="mt-2 h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3 text-sm" value={selectedOperation} onChange={event => setOperation(event.target.value)} disabled={!selected}>
          {operations.map(capability => <option key={capability} value={capability}>{t(capabilityLabels[capability] || capability)}</option>)}
        </select>
      </label>
    </div>
    {modelID && <div className="mb-4 flex flex-wrap items-center gap-3"><code className="break-all text-xs text-ink-mute">{modelID}</code><CopyButton value={modelID} label={t("复制模型 ID")} /></div>}
    {modelID && !selected && <div className="mb-4"><Notice>{t("所选模型已不在当前目录，请明确选择其他模型；系统不会自动替换。")}</Notice></div>}
    {selectedProtocol === "elevenlabs" && <p className="mb-3 text-xs text-ink-secondary">{t("使用其他音色时，请替换请求地址中的 ElevenLabs 音色 ID。")}</p>}
    {baseURL && <div className="overflow-hidden rounded-control bg-code text-code-ink"><div className="flex flex-wrap items-center justify-between gap-2 border-b border-code-hairline px-4 py-3"><div role="group" aria-label={t("代码语言")} className="flex gap-1">{(["curl", "python"] as const).map(item => <button type="button" key={item} aria-pressed={language === item} className={`rounded-stamp px-3 py-1.5 text-xs ${language === item ? "bg-code-hairline text-white" : "text-code-ink/70"}`} onClick={() => setLanguage(item)}>{item === "curl" ? "cURL" : "Python"}</button>)}</div><CopyButton key={example} value={example} label={t("复制代码")} disabled={!selected} /></div><pre className="max-h-96 overflow-auto p-4 text-xs leading-7"><code>{example}</code></pre></div>}
    <div className="mt-3 flex items-start gap-2 text-xs leading-6 text-ink-mute"><p>{t("运行示例会按实际用量扣减 ATG。")}</p><FieldHelp title={t("请求重试与计费")}><p>{t("如果示例包含占位内容，请先替换。重试同一请求时，请沿用原幂等编号和请求内容。")}{selectedOperation === "transcription" && language === "python" ? t(" Python 转写示例需要 requests。") : ""}</p></FieldHelp></div>
    {selected && !["active", "published", "ready", "available"].includes(selected.status) && <div className="mt-4"><Notice>{t("此模型当前不可调用：")}{(selected.unavailable_reason ? t(selected.unavailable_reason) : undefined) || t("请查看模型状态或联系经营方。")}</Notice></div>}
    {!baseURL && <div className="mt-4"><Notice>{t("品牌 API 入口尚未配置，请联系经营方完成域名接入。")}</Notice></div>}
    <div className="mt-5 flex flex-wrap gap-5 text-sm text-brand-emphasis"><Link href={`/workspace/playground${experience.size ? `?${experience}` : ""}`} className="inline-flex items-center gap-1">{t("打开模型体验")}<ArrowRight className="h-3 w-3" /></Link><Link href="/workspace/requests" className="underline">{t("查看请求与用量")}</Link></div>
  </Card>;
}
function CacheWritePriceNote({ prices }: { prices: Model["prices"] }) {
  const { t } = useI18n();
  if (!prices.some(price => isCacheWritePriceComponent(price.component))) return null;
  return <p className="text-xs leading-6 text-ink-mute">{t(cacheWriteFallbackHelp)}</p>;
}

export function PublicPriceRates({ prices, compact = false }: { prices: Model["prices"]; compact?: boolean }) {
  const { t }=useI18n();
  if(!prices.length)return <p className="text-xs text-ink-mute">{t("价格待公布")}</p>;
  return <div className="min-w-0 space-y-2">
    <RateTable compact={compact} rows={prices.map(price=>({
      component:price.component,label:price.label?billingLabel(price.label,t,price.component):modelTerm(price.component,t),
      per:price.per||"1",unit:price.unit,amount:price.amount_atg,tiers:price.context_tiers
    }))}/>
    <CacheWritePriceNote prices={prices} />
  </div>;
}

const availableStatuses = ["active", "published", "ready", "available"];
const selectClass = "min-h-11 min-w-0 max-w-full rounded-control border border-hairline bg-canvas-raised px-3 text-sm";
const mainMeterLabels: Record<string, string> = {
  input: "普通输入", output: "输出", input_tokens: "输入 token", output_tokens: "输出 token",
  input_text_tokens: "输入文本", output_text_tokens: "输出文本",
};

function primaryPrices(prices: Model["prices"]) {
  const ordinary = prices.filter(price => !/^(cache(?:_|$)|cached_input)/.test(price.component));
  const base = ordinary.filter(price => !price.component.includes(":"));
  const byDirection = (direction: "input" | "output") =>
    base.find(price => price.component.startsWith(direction) && mainMeterLabels[price.component]) ??
    base.find(price => price.component.startsWith(`${direction}_`));
  const input = byDirection("input"), output = byDirection("output");
  return input || output ? [input, output].filter(rate => rate !== undefined) : ordinary.slice(0, 2);
}

function CatalogModelRow({ model, selected, onSelect, poolID, poolLabel, locked, keys }: {
  keys?:DirectoryKey[];
  model: Model;
  poolLabel?:string;
  selected: boolean;
  onSelect?: (id: string) => void;
  poolID?: string;
  locked: boolean;
}) {
  const { t, locale } = useI18n();
  const eligible=poolID?keys?.filter(k=>supportsCall(k,poolID,model.id)):undefined;
  const pricesID = useId();
  const [pricesOpen, setPricesOpen] = useState(false);
  const available = availableStatuses.includes(model.status);
  const primary = primaryPrices(model.prices);
  const denominator = (price: Model["prices"][number]) => `${localizeNumberText(formatDecimal(price.per || "1"), locale)} ${modelTerm(price.unit, t)}`;
  const sharedUnit = primary.length > 1 && primary.every(price => price.unit === primary[0].unit && formatDecimal(price.per || "1") === formatDecimal(primary[0].per || "1"));
  const modelParams = new URLSearchParams({ model: model.id });
  if (poolID) modelParams.set("pool_id", poolID);

  function openGuide() {
    onSelect?.(model.id);
    requestAnimationFrame(() => {
      const guide = document.getElementById("connection-guide");
      guide?.focus({ preventScroll: true });
      guide?.scrollIntoView?.({ block: "start" });
    });
  }

  return <li className={`px-4 py-3 sm:px-5${selected ? " bg-brand-soft/30" : ""}`}>
    <div className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-start gap-x-4 gap-y-2 lg:grid-cols-[minmax(0,1.2fr)_minmax(0,1fr)_auto]">
      <div className="min-w-0">
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
          {poolLabel && <span className="w-full break-words text-xs font-medium text-brand-emphasis">{poolLabel}</span>}
          {eligible&&<div className="w-full text-xs text-ink-secondary">{eligible.length?"Key · "+eligible.map(k=>k.name).join(" · "):<Link className="text-brand-emphasis" href={`/workspace/keys?create=1&pool_id=${encodeURIComponent(poolID!)}`}>{t("为此池创建 Key")}</Link>}</div>}
          <h2 className="min-w-0 font-semibold [overflow-wrap:anywhere]">{model.name || model.id}</h2>
          <CopyButton value={model.id} label={t("复制 ID")} iconOnly />
          {!available && <Status value={model.status} />}
        </div>
        {model.name && model.name !== model.id && <p className="mt-0.5 font-mono text-xs text-ink-mute [overflow-wrap:anywhere]">{model.id}</p>}
        {!!model.capabilities.length && <p className="mt-1 text-xs leading-5 text-ink-secondary">{model.capabilities.map(item => t(capabilityLabels[item] || item)).join(" · ")}</p>}
        {model.unavailable_reason && <p className="mt-1 text-xs leading-5 text-hold">{t(model.unavailable_reason)}</p>}
      </div>
      <div className="col-span-2 row-start-2 min-w-0 text-xs leading-5 lg:col-span-1 lg:col-start-2 lg:row-start-1">
        {sharedUnit && <p className="text-ink-mute">ATG / {denominator(primary[0])}</p>}
        <div className={sharedUnit ? "flex flex-wrap gap-x-4" : undefined}>
          {primary.map(price => {
            const mainLabel = mainMeterLabels[price.component];
            const label = mainLabel ? t(mainLabel) : price.label ? billingLabel(price.label, t, price.component) : modelTerm(price.component, t);
            const base = !!price.context_tiers?.length || model.prices.some(item => item.component.startsWith(`${price.component}:`));
            return <div key={price.component} className="flex min-w-0 flex-wrap items-baseline gap-x-2">
              <span className="text-ink-secondary [overflow-wrap:anywhere]">{label}{base && <span className="ml-1 text-ink-mute">({t("基础单价")})</span>}</span>
              <span className="font-medium [overflow-wrap:anywhere]"><Money value={price.amount_atg} exact showUnit={!sharedUnit} />{!sharedUnit && <span className="font-normal text-ink-mute"> / {denominator(price)}</span>}</span>
            </div>;
          })}
        </div>
        {model.prices.length ? <Button type="button" variant="link" size="sm" className="min-h-7 px-0 py-1 text-xs" aria-expanded={pricesOpen} aria-controls={pricesID} onClick={() => setPricesOpen(open => !open)}>
          {t("完整价格")}<ChevronDown aria-hidden="true" className={pricesOpen ? "rotate-180" : undefined} />
        </Button> : <span className="text-ink-mute">{t("价格待公布")}</span>}
      </div>
      <div className="col-start-2 row-start-1 max-w-36 lg:col-start-3 lg:max-w-none">
        {onSelect ? <Button type="button" variant="outline" size="sm" disabled={locked} onClick={openGuide}>{t(selected ? "已选择 · 查看接入" : "接入此模型")}<ArrowRight aria-hidden="true" /></Button> :
          <Button asChild variant="outline" size="sm"><Link href={`/workspace/models?${modelParams}`}>{t("接入此模型")}<ArrowRight aria-hidden="true" /></Link></Button>}
      </div>
    </div>
    <div id={pricesID} hidden={!pricesOpen} className="mt-3 min-w-0">
      {pricesOpen && <PublicPriceRates prices={model.prices} />}
    </div>
    {model.upcoming_changes?.map(change => <details className="mt-1" key={change.id}>
      <summary className="w-fit cursor-pointer rounded-control py-1 text-xs font-medium text-brand-emphasis">{t("计划变更 · {kind}", { kind: modelTerm(change.kind, t) })}</summary>
      <div className="mt-1 space-y-2 rounded-control border border-hairline p-3 text-sm">
        <p>{t("生效于")} <When value={change.effective_at} /> · <Status value={change.status} /></p>
        {change.prices && <PublicPriceRates prices={change.prices} compact />}
      </div>
    </details>)}
  </li>;
}

export function ModelCatalog({ models, onSelect, selectedModel, poolID, keys, locked = false }: { keys?:DirectoryKey[]; models: Model[]; onSelect?: (id: string) => void; selectedModel?: string; poolID?: string; locked?: boolean }) {
  const { t } = useI18n();
  const [search, setSearch] = useListFilter("model_q"), [capability, setCapability] = useListFilter("cap"), [availability, setAvailability] = useListFilter("availability");
  const capabilities = [...new Set(models.flatMap(model => model.capabilities))];
  const term = search.trim().toLowerCase();
  const filtering = !!(search || capability || availability);
  const filtered = models.filter(model => (!availability || availableStatuses.includes(model.status)) &&
    (!capability || model.capabilities.includes(capability)) && `${model.name} ${model.id}`.toLowerCase().includes(term));

  if (!models.length) return <Empty title={t("暂未上架模型")}>{t("经营方完成授权、价格和路由验证后会在这里开放调用。")}</Empty>;

  return <>
    <div className="mb-3 grid grid-cols-2 gap-2 sm:grid-cols-[minmax(0,1fr)_auto_auto]">
      <div className="relative col-span-2 min-w-0 sm:col-span-1"><Search aria-hidden="true" className="absolute left-3 top-3.5 h-4 w-4 text-ink-mute" /><Input aria-label={t("搜索模型")} placeholder={t("搜索模型名称或 ID")} value={search} onChange={event => setSearch(event.target.value)} className="pl-10" /></div>
      <select aria-label={t("按模型能力筛选")} className={selectClass} value={capability} onChange={event => setCapability(event.target.value)}><option value="">{t("全部能力")}</option>{capabilities.map(item => <option key={item} value={item}>{t(capabilityLabels[item] || item)}</option>)}</select>
      <select aria-label={t("按可用状态筛选")} className={selectClass} value={availability} onChange={event => setAvailability(event.target.value)}><option value="">{t("全部状态")}</option><option value="available">{t("当前可调用")}</option></select>
    </div>
    {filtering && <div className="mb-3 flex flex-wrap items-center justify-between gap-2 text-xs text-ink-mute"><span role="status">{t("显示 {shown} / {total} 个模型", { shown: filtered.length, total: models.length })}</span><Button type="button" variant="link" size="sm" className="text-xs" onClick={() => { setSearch(""); setCapability(""); setAvailability(""); }}>{t("清除筛选")}</Button></div>}
    {!filtered.length ? <Empty title={t("没有匹配的模型")}>{t("换一个名称或能力试试。")}</Empty> :
      <ul aria-label={t("模型目录与价格")} className="divide-y divide-hairline rounded-card border border-hairline bg-canvas-raised">
        {filtered.map(model => <CatalogModelRow key={model.id} model={model} keys={keys} selected={model.id === selectedModel} onSelect={onSelect} poolID={poolID} locked={locked} />)}
      </ul>}
  </>;
}

type DirectoryKey = {
  status:string; id:string; name:string; pool_id?:string; model_ids?:string[]|null;
  budget?:{limit_atg?:string|null; spent_atg?:string; held_atg?:string};
};
function supportsCall(key:DirectoryKey,pool:string,model:string){
 const budget=key.budget;
 if (key.status!=="active" || (key.pool_id||defaultModelPoolID)!==pool ||
    (key.model_ids?.length&&!key.model_ids.includes(model))) return false;
 return !budget?.limit_atg || compareDecimal(subtractDecimal(budget.limit_atg,budget.spent_atg||"0"),budget.held_atg||"0")>0;
}

function BrowsePools({pools,selected,disabled=false,keys,onChoose,onSelect}:{
  pools:ModelPoolOption[];selected?:ModelPoolOption;disabled?:boolean;keys?:DirectoryKey[];
  onChoose:(id:string)=>void;onSelect?:(id:string,model:string)=>void;
}){
 const {t}=useI18n();
 const {session,context}=useProduct();
 const [term,setTerm]=useListFilter("q"), [groupLabel,setGroup]=useListFilter("group"), [cap,setCap]=useListFilter("pool_cap");
 const group=groupLabel.startsWith("g-")?groupLabel.slice(2):undefined;
 const [selectedName,setName]=useListFilter("compare");
 const groups=[...new Set(pools.map(p=>p.group_name||""))];
 const capabilities=[...new Set(pools.flatMap(p=>Object.values(p.capabilities||{}).flat()))].sort();
 const search=term.toLowerCase().trim();
 const names=new Map<string,number>();
 const visible=pools.filter(p=>{
   if(group!==undefined&&(p.group_name||"")!==group)return false;
   const matching=(p.models||[]).filter(name=>(!cap||p.capabilities?.[name]?.includes(cap)));
   for(const name of matching)if(search&&name.toLowerCase().includes(search))names.set(name,(names.get(name)||0)+1);
   if(cap&&!matching.length)return false;
   return !search||[p.group_name,p.name,p.description,...matching].some(v=>v?.toLowerCase().includes(search));
 });
 const results=[...names.keys()].sort((a,b)=>Number(b.toLowerCase()===search)-Number(a.toLowerCase()===search)||a.localeCompare(b)).slice(0,12);
 const active=!selected&&names.has(selectedName)?selectedName:"";
 const compare=useQuery({queryKey:["public-models","compare",context?.internal?undefined:context?.operator.id,resourceViewerKey(session),active],enabled:!!active,
    queryFn:({signal})=>request(`/api/v1/public/model-comparison?${new URLSearchParams({model:active})}`,collection(ModelSchema),{signal})});
 const filtering=!!(term||cap||group!==undefined);
 function reset(){setTerm("");setName("");setGroup("");setCap("")}
 function choose(pool:string,model?:string){
    if(model&&onSelect)onSelect(pool,model);else onChoose(pool);
 }
 if (selected) return <div className="flex flex-wrap items-center justify-between gap-2">
    <div className="min-w-0 flex-1"><CustomerPoolSummary {...selected}/></div>
    {pools.length>1&&<Button type="button" disabled={disabled} variant="outline" size="sm" onClick={()=>onChoose("")}>{t("切换模型池")}</Button>}
 </div>;
 return <div className="min-w-0 space-y-3">
   <form className="flex min-w-0 flex-wrap items-center gap-2" onSubmit={e=>{e.preventDefault();if(!disabled&&results.length)setName(results[0])}}>
    <div className="relative min-w-0 flex-1 basis-52">
      <Search className="absolute left-3 top-3.5 size-4 text-ink-mute" aria-hidden/>
      <Input className="pl-9" type="search" aria-label={t("跨池搜索模型")} placeholder={t("搜索分组、模型池或模型")} disabled={disabled}
        value={term} onChange={e=>{setTerm(e.target.value);setName("")}}/>
    </div>
    {!!capabilities.length&&<select className={selectClass} disabled={disabled} aria-label={t("跨池筛选能力")} value={cap} onChange={e=>setCap(e.target.value)}>
      <option value="">{t("全部能力")}</option>
      {capabilities.map(c=><option key={c} value={c}>{t(capabilityLabels[c] || c)}</option>)}
    </select>}
    {filtering&&<Button variant="ghost" type="button" disabled={disabled} onClick={reset}>{t("清除")}</Button>}
   </form>
   {groups.length>1&&<div role="group" aria-label={t("分组")} className="flex flex-wrap gap-1.5">
     {[undefined,...groups].map(g=><button key={g===undefined?"all":"g-"+g} type="button" aria-pressed={group===g} disabled={disabled}
       onClick={()=>setGroup(g===undefined?"":"g-"+g)} className="min-h-9 rounded-control px-3 text-sm text-ink-secondary hover:bg-canvas-raised aria-pressed:bg-brand-soft aria-pressed:text-brand-emphasis">
       {g===undefined?t("全部分组"):g||t("未分组")}
     </button>)}
   </div>}
   {!!results.length&&<div className="flex flex-wrap gap-2">
     {results.map(name=><Button key={name} type="button" disabled={disabled} size="sm" variant={active===name?"secondary":"outline"} className="max-w-full" onClick={()=>setName(name)}>
       <span className="truncate">{name}</span><span className="text-ink-secondary">{names.get(name)}</span>
     </Button>)}
   </div>}
   {active?(compare.isPending?<Loading/>:compare.isError?<ErrorPanel error={compare.error} retry={compare.refetch}/>:<ul className="divide-y divide-hairline rounded-card border border-hairline bg-canvas-raised">
    {compare.data.items.map(model=>{
      const pool=visible.find(p=>p.id===model.pool_id);
      if(!pool||cap&&!model.capabilities.includes(cap))return null;
      return <CatalogModelRow key={pool.id} model={model} selected={false} poolID={pool.id} keys={keys}
        poolLabel={[pool.group_name,pool.name].filter(Boolean).join(" / ")} locked={disabled} onSelect={onSelect&&(name=>choose(pool.id,name))}/>;
    })}
    {!compare.data.items.length&&<li className="p-4 text-sm">{t("没有匹配的模型")}</li>}
   </ul>):<div className="grid min-w-0 gap-3 sm:grid-cols-2 xl:grid-cols-3" role="group" aria-label={t("模型池")}>
     {visible.map(p=><button type="button" key={p.id} aria-label={p.name} disabled={disabled} onClick={()=>choose(p.id)}
       className="min-w-0 rounded-card border border-hairline bg-canvas-raised p-4 text-left hover:border-brand">
        <span className="flex items-baseline justify-between gap-3">
          <span className="min-w-0 font-semibold">{p.name}</span>
          <span className="shrink-0 text-xs text-ink-secondary">{p.models?.length??"—"} {t("模型")}</span>
        </span>
        {p.group_name&&<span className="mt-1 block text-xs text-brand-emphasis">{p.group_name}</span>}
        <span className="mt-2 block text-sm leading-5 text-ink-secondary">{p.description||p.models?.slice(0,3).join(" · ")}</span>
     </button>)}
     {!visible.length&&<p role="status" className="text-sm text-ink-secondary">{t("没有匹配的模型")}</p>}
   </div>}
 </div>
}

export function PublicPoolModelCatalog() {
  const { t } = useI18n();
  const pools = useQuery(publicModelPools());
  const [poolID, setPoolID] = useState<string>();
  const param=useSearchParams()?.get("pool_id");
  useEffect(() => { setPoolID(param ?? new URLSearchParams(window.location.search).get("pool_id") ?? ""); }, [param]);
  const options = pools.data?.items ?? [];
  const selected = options.find(pool => pool.id === poolID) ?? (poolID === "" && options.length === 1 ? options[0] : undefined);
  const models = usePublicModels(selected?.id);

  function choosePool(id: string) {
    setPoolID(id);
    setListQuery({pool_id:id,model_q:"",cap:"",availability:""}, {push:true});
  }

  if (pools.isPending || poolID === undefined) return <Loading />;
  if (pools.isError) return <ErrorPanel error={pools.error} retry={() => void pools.refetch()} />;
  if (!options.length) return <Empty title={t("暂未上架模型")} />;

  return <div className="space-y-4">
    {poolID && !selected && <Notice>{t("模型池暂不可用")}</Notice>}
    <BrowsePools pools={options} selected={selected} onChoose={choosePool} />
    {selected && (models.isPending ? <Loading /> : models.isError ? <ErrorPanel error={models.error} retry={() => void models.refetch()} /> :
      <ModelCatalog key={selected.id} models={models.data.items} poolID={selected.id} />)}
  </div>;
}

export function CustomerModels() {
  const { t } = useI18n();
  const { session } = useProduct();
  const searchParams = useSearchParams()?.toString();
  const pools = useQuery(customerModelPools(session));
  const keys = useQuery(customerKeyChoices(session));
  const [selection, setSelection] = useState<{ poolID: string; keyID: string; modelID: string }>();
  const [locked, setLocked] = useState(false), [keyOpen, setKeyOpen] = useState(false);
  useEffect(() => {
    const params = new URLSearchParams(searchParams ?? window.location.search);
    setSelection({ poolID: params.get("pool_id") || "", keyID: params.get("key_id") || "", modelID: params.get("model") || "" });
  }, [searchParams]);
  const options = pools.data?.items ?? [];
  const activeKeys = keys.data?.filter(key => key.status === "active") ?? [];
  const selectedKey = activeKeys.find(key => key.id === selection?.keyID);
  const selectedPool = options.find(pool => pool.id === selection?.poolID) ??
    (selection?.poolID === "" && options.length === 1 ? options[0] : undefined);
  const scopePoolID = selectedKey ? selectedKey.pool_id || defaultModelPoolID : selectedPool?.id;
  const scope = selectedKey ? { keyID: selectedKey.id } : { poolID: selectedPool?.id };
  const selectionsAvailable = !!selectedKey || !!selection && !selection.keyID && !!selectedPool;
  const data = useQuery({ ...customerModelList(session, scope), enabled: selectionsAvailable });
  const disabled = locked || keyOpen;

  function select(next: NonNullable<typeof selection>) {
    if (disabled) return;
    setSelection(next);
    const changedScope=selection?.keyID!==next.keyID||(!next.keyID&&selectedPool?.id!==next.poolID);
    setListQuery({key_id:next.keyID,pool_id:next.poolID,model:next.modelID,
      ...(changedScope?{model_q:"",cap:"",availability:""}:{})},
      {push:changedScope||!selection?.modelID});
  }

  function selectModel(id: string) {
    if (selection) select({ ...selection, poolID: selectedKey ? "" : scopePoolID || "", modelID: id });
  }

  const keyPool = options.find(pool => pool.id === scopePoolID);
  return <>
    <Heading title={t("模型广场")} actions={<Button asChild variant="outline"><Link href="/workspace/keys">{t("管理 API Key")}</Link></Button>} />
    {!selection ? <Loading /> : <div className="space-y-4">
      {selection.keyID ? selectedKey && <CustomerPoolSummary name={selectedKey.pool_name || keyPool?.name || t("模型池暂不可用")} description={keyPool?.description} /> :
        pools.isPending ? <Loading /> : pools.isError ? <ErrorPanel error={pools.error} retry={() => void pools.refetch()} /> : <>
          {selection.poolID && !selectedPool && <Notice>{t("模型池暂不可用")}</Notice>}
          <BrowsePools pools={options} keys={keys.data} onSelect={(id,name)=>select({poolID:id,keyID:"",modelID:name})} selected={selectedPool} disabled={disabled} onChoose={id => select({ poolID: id, keyID: "", modelID: "" })} />
          {!options.length && <Empty title={t("暂未上架模型")} />}
        </>}
      {(!!activeKeys.length || selection.keyID) && <details open={selection.keyID ? true : undefined} className="text-xs text-ink-secondary">
        <summary className="w-fit cursor-pointer rounded-control py-1 font-medium text-brand-emphasis">{t("按 API Key 查看")}</summary>
        <select aria-label={t("按 API Key 查看")} className={`${selectClass} mt-2 w-full max-w-lg`} value={selection.keyID}
          onChange={event => select({ poolID: event.target.value ? "" : scopePoolID || "", keyID: event.target.value, modelID: "" })}
          disabled={disabled || keys.isPending || keys.isError}>
          <option value="">{t("按模型池查看")}</option>
          {selection.keyID && !selectedKey && <option value={selection.keyID} disabled>{t("原先选择的 Key")}</option>}
          {activeKeys.map(key => <option key={key.id} value={key.id}>{[key.name, key.pool_name].filter(Boolean).join(" · ")}</option>)}
        </select>
      </details>}
      {keys.isError && <ErrorPanel error={keys.error} retry={() => void keys.refetch()} compact />}
      {selection.keyID && keys.isPending && <Loading />}
      {selection.keyID && keys.isSuccess && !selectedKey && <Notice>{t("所选 API Key 已不可用，请重新选择或前往 Key 管理。")}</Notice>}
      {selectionsAvailable && (data.isPending ? <Loading /> : data.isError && !data.data ? <ErrorPanel error={data.error} retry={() => void data.refetch()} /> : <>
        {selection.modelID && <ConnectionGuide models={data.data.items} initialModel={selection.modelID} poolID={scopePoolID} keyID={selectedKey?.id} onSelect={selectModel} locked={disabled} onLockChange={setLocked} onEditorChange={setKeyOpen} />}
        <section aria-label={t("模型目录与价格")}>
          <div className="mb-2 flex justify-end">
            <FieldHelp title={t("价格与模型发生变化时")}><p>{t("每次请求受理时锁定价格。模型不会被自动替换，已受理的流式及异步请求沿用原价格。模型访问同时取决于经营方开放状态和 Key 的模型范围。")}</p></FieldHelp>
          </div>
          <ModelCatalog keys={keys.data} poolID={scopePoolID} key={selectedKey?.id || scopePoolID} models={data.data.items} onSelect={selectModel} selectedModel={selection.modelID} locked={disabled} />
        </section>
      </>)}
    </div>}
  </>;
}
