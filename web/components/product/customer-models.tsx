"use client";
import { type Translator } from "@/lib/i18n";
import { compareDecimal,subtractDecimal } from "@/lib/decimal";
import { billingLabel, cacheWriteFallbackHelp, isCacheReadPriceComponent, isCacheWritePriceComponent } from "@/lib/model-billing";
import { recordedPoolName, poolMatches, poolText } from "@/lib/pool-text";
import { useI18n } from "@/components/i18n";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { useEffect, useId, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ArrowRight, KeyRound, Search, X } from "lucide-react";
import { request } from "@/lib/api-client";
import { ModelSchema,collection,type Model } from "@/lib/contracts";
import type {ModelPoolOption} from "@/lib/model-pool-contracts";
import { defaultModelPoolID } from "@/lib/model-pool-contracts";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { useProduct } from "./context";
import { Empty, ErrorPanel, Heading, Loading, Notice, Status, When } from "./shared";
import { CopyButton } from "./customer-ui";
import { FieldHelp } from "./field-help";
import { resourceViewerKey, customerKeyChoices, customerModelList, customerModelPools, publicModelList, publicModelPools } from "./resource-page-query";
import { KeyEditor } from "./customer-keys";
import { PoolHeadline, poolGroup, poolSections, PoolNavigator, Multiplier } from "./pool-navigator";
import { ModelRateTable } from "./model-rate-table";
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
  const [protocol, setProtocol] = useState<ExampleProtocol>();
  const [language, setLanguage] = useState<"curl" | "python">("curl");
  const [creatingKey, setCreatingKey] = useState(false);
  const createKeyTrigger = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    setModelID(initialModel || "");
    setOperation("");
    setProtocol(undefined);
  }, [initialModel]);
  const selected = models.find(model => model.id === modelID);
  const capabilities = selected?.capabilities || [];
  const nativeProtocols = selected?.native_protocols;
  const protocols = exampleProtocols.filter(item =>
    item === "openai" || capabilities.some(capability => nativeProtocols?.[capability]?.includes(item)),
  );
  const preferGemini = (nativeProtocols?.image || nativeProtocols?.image_edit)?.includes("gemini") &&
    capabilities.every(item => item==="image" || item==="image_edit");
  const selectedProtocol = protocol && protocols.includes(protocol) ? protocol : preferGemini ? "gemini" : "openai";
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
  return <Card id="connection-guide" tabIndex={-1} aria-labelledby={headingID} className="scroll-mt-20 border-brand/40"><div className="mb-5 flex flex-wrap items-start justify-between gap-3 pr-8"><h2 id={headingID} className="min-w-0 text-lg font-semibold [overflow-wrap:anywhere]">{selected ? selected.name : t("将模型接入你的应用")}</h2><Button variant="outline" asChild><Link href="/workspace/keys"><KeyRound />{t("管理 API Key")}</Link></Button></div>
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
          setProtocol(undefined);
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
      per:price.per||"1",unit:price.unit,amount:price.amount_atg,tiers:price.context_tiers,windows:price.workday_windows
    }))}/>
    <CacheWritePriceNote prices={prices} />
  </div>;
}

const availableStatuses = ["active", "published", "ready", "available"];
const selectClass = "th-filter min-w-0 max-w-full";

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

function CustomerRates({ models, keys, poolID, compare, onSelect, selectedModel, locked }: {
  models: Model[]; keys?: DirectoryKey[]; poolID?:string; compare?:ModelPoolOption[];
  onSelect?:(model:string,pool:string)=>void; selectedModel?:string; locked:boolean;
}) {
  const { t, locale } = useI18n();
  const rows = models.map(model => {
    const id = poolID || model.pool_id || "";
    const pool = compare?.find(p=>p.id===id);
    const eligible = id ? keys?.filter(key=>supportsCall(key,id,model.id)) : undefined;
    const selected = model.id === selectedModel;
    const params = new URLSearchParams({model:model.id});
    if(id) params.set("pool_id",id);
    function openGuide() {
      onSelect?.(model.id, id);
      requestAnimationFrame(() => {
        const guide=document.getElementById("connection-guide");
        guide?.focus({preventScroll:true});
        guide?.scrollIntoView?.({block:"start"});
      });
    }
    const label = <>
      {pool && <div className="flex items-center gap-2 text-xs text-brand-emphasis">
        {[poolText(pool, locale).group,poolText(pool, locale).name].filter(Boolean).join(" / ")} <Multiplier value={pool.multiplier}/>
      </div>}
      <div className="th-model-id">
        <h3>{model.name || model.id}</h3>
        <CopyButton value={model.id} label={t("复制 ID")} iconOnly/>
      </div>
      {model.name && model.name !== model.id && <code className="block text-xs text-ink-secondary">{model.id}</code>}
      <div className="th-model-meta">
        {!availableStatuses.includes(model.status) && <Status value={model.status}/>}
        {model.capabilities.map(c=><span key={c}>{t(capabilityLabels[c] || c)}</span>)}
        {eligible && (eligible.length ? <span title={eligible.map(k=>k.name).join(" · ")} className="truncate">Key · {eligible[0].name}{eligible.length>1 && " +"+(eligible.length-1)}</span> :
          <Link className="text-brand-emphasis hover:underline" href={`/workspace/keys?create=1&pool_id=${encodeURIComponent(id)}&model=${encodeURIComponent(model.id)}`}>{t("创建 Key")}</Link>)}
      </div>
      {model.unavailable_reason && <p className="mt-1 text-xs text-hold">{t(model.unavailable_reason)}</p>}
    </>;
    const action = onSelect ? <Button type="button" variant="ghost" size="sm" disabled={locked} onClick={openGuide}>
      {t(selected ? "已选择 · 查看接入" : "接入此模型")}<ArrowRight aria-hidden/>
    </Button> : <Button asChild variant="ghost" size="sm"><Link href={`/workspace/models?${params}`}>{t("接入此模型")}<ArrowRight aria-hidden/></Link></Button>;
    const extra = model.upcoming_changes?.length ? model.upcoming_changes.map(change => <details key={change.id}>
      <summary className="w-fit cursor-pointer py-1 text-xs font-medium text-brand-emphasis">{t("计划变更 · {kind}", {kind:modelTerm(change.kind,t)})}</summary>
      <div className="space-y-2 py-2 text-sm">
        <p>{t("生效于")} <When value={change.effective_at}/> · <Status value={change.status}/></p>
        {change.prices && <PublicPriceRates prices={change.prices} compact/>}
      </div>
    </details>) : null;
    return {key:JSON.stringify([id,model.id]), name:model.id, prices:model.prices, active:selected, label, action, extra};
  });
  return <ModelRateTable title={t("模型目录与价格")} rows={rows}/>;
}

// A model Key already selects a single pool. Keep its filters separate from
// the cross-pool browser so clearing a Key restores the directory context.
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
      <Input aria-label={t("搜索模型")} placeholder={t("搜索模型名称或 ID")} value={search} onChange={event => setSearch(event.target.value)} className="col-span-2 sm:col-span-1" />
      <select aria-label={t("按模型能力筛选")} className={selectClass} value={capability} onChange={event => setCapability(event.target.value)}><option value="">{t("全部能力")}</option>{capabilities.map(item => <option key={item} value={item}>{t(capabilityLabels[item] || item)}</option>)}</select>
      <select aria-label={t("按可用状态筛选")} className={selectClass} value={availability} onChange={event => setAvailability(event.target.value)}><option value="">{t("全部状态")}</option><option value="available">{t("当前可调用")}</option></select>
    </div>
    {filtering && <div className="mb-3 flex flex-wrap items-center justify-between gap-2 text-xs text-ink-mute"><span role="status">{t("显示 {shown} / {total} 个模型", { shown: filtered.length, total: models.length })}</span><Button type="button" variant="link" size="sm" onClick={() => { setSearch(""); setCapability(""); setAvailability(""); }}>{t("清除筛选")}</Button></div>}
    {!filtered.length ? <Empty title={t("没有匹配的模型")}/> :
      <CustomerRates models={filtered} keys={keys} poolID={poolID} selectedModel={selectedModel} onSelect={onSelect} locked={locked}/>}
  </>;
}

function useDirectory(pools:ModelPoolOption[], requested:string) {
  const [term,setTerm]=useListFilter("q"), [group]=useListFilter("group"), [cap,setCap]=useListFilter("pool_cap");
  const [name,setName]=useListFilter("compare"), [availability,setAvailability]=useListFilter("availability");
  const search=term.toLowerCase().trim();
  const names=new Map<string,number>();
  const matchPool=(p:ModelPoolOption)=>poolMatches(p, search);
  // The public model response spells the generation operation "image".
  const operation = (value:string) => value === "image_generation" ? "image" : value === "video_generation" ? "video" : value;
  const capabilities=[...new Set(pools.flatMap(p=>Object.values(p.capabilities||{}).flat()).map(operation))].sort();
  const visible=pools.filter(p=>{
    const matching=(p.models||[]).filter(id=>!cap||p.capabilities?.[id]?.some(c=>operation(c)===cap));
    for(const id of matching) if(search && id.toLowerCase().includes(search)) names.set(id,(names.get(id)||0)+1);
    return (!cap||matching.length) && (!search||matchPool(p)||matching.some(id=>id.toLowerCase().includes(search)));
  });
  const directory=poolSections(visible,requested,group,!search && !cap);
  const results=[...names.keys()].filter(id=>(names.get(id)||0)>1).sort((a,b)=>Number(b.toLowerCase()===search)-Number(a.toLowerCase()===search)||a.localeCompare(b)).slice(0,12);
  const active=results.includes(name)?name:"";
  const filter=(model:Model) => (!availability||availableStatuses.includes(model.status)) &&
    (!cap||model.capabilities.includes(cap)) &&
    (!search||active||directory.selected && matchPool(directory.selected)||model.id.toLowerCase().includes(search));
  return {directory,visible,term,setTerm,cap,setCap,capabilities,names,results,active,setName,filter,availability,setAvailability};
}

type Directory = ReturnType<typeof useDirectory>;

function BrowsePools({index, disabled, onChoose, keys, onSelect, keyControl}:{
  index: Directory; disabled:boolean; onChoose:(pool:ModelPoolOption)=>void; keys?:DirectoryKey[];
  onSelect?:(name:string,pool:string)=>void; keyControl?:React.ReactNode;
}) {
  const {t}=useI18n();
  const {session,context}=useProduct();
  const {directory,visible,term,setTerm,cap,setCap,capabilities,names,results,active,setName,filter,availability,setAvailability}=index;
  const compare=useQuery({queryKey:["public-models","compare",context?.internal?undefined:context?.operator.id,resourceViewerKey(session),active],enabled:!!active,
    queryFn:({signal})=>request(`/api/v1/public/model-comparison?${new URLSearchParams({model:active})}`,collection(ModelSchema),{signal})});
  const compared=compare.data?.items.filter(m=>visible.some(p=>p.id===m.pool_id)&&filter(m))??[];
  const tools=<form className="th-pool-search" role="search" onSubmit={e=>{e.preventDefault();if(!disabled&&results.length)setName(results[0])}}>
    <label className="relative min-w-0 flex-1">
      <Search className="absolute left-3 top-1/2 size-4 -translate-y-1/2 text-ink-mute" aria-hidden/>
      <Input className="pl-9" type="search" aria-label={t("跨池搜索模型")} placeholder={t("搜索分组、模型池或模型")} disabled={disabled}
        value={term} onChange={e=>{setTerm(e.target.value);setName("")}}/>
    </label>
    {!!capabilities.length&&<select className={selectClass} disabled={disabled} aria-label={t("跨池筛选能力")} value={cap} onChange={e=>{setCap(e.target.value);setName("")}}>
      <option value="">{t("全部能力")}</option>
      {capabilities.map(c=><option key={c} value={c}>{t(capabilityLabels[c] || c)}</option>)}
    </select>}
    {(cap||term||availability)&&<Button variant="ghost" size="sm" type="button" disabled={disabled} onClick={()=>{setTerm("");setName("");setCap("");setAvailability("")}}>{t("清除")}</Button>}
  </form>;
  return <>
    <PoolNavigator directory={directory} disabled={disabled} tools={tools} onChoose={pool=>{setName(""); onChoose(pool)}}>
      {results.length>0 && <div className="th-compare-list">
        <span>{t("同名比价")}</span>
        {results.map(id=><button key={id} type="button" disabled={disabled} aria-pressed={id===active} onClick={()=>setName(id===active?"":id)}>
          {id}<span>{names.get(id)}</span>
        </button>)}
      </div>}
    </PoolNavigator>
    {!visible.length ? <Empty title={t("没有匹配的模型")}/> : <>
      <div className="th-price-scope">
        {active ? <h2 className="text-base font-semibold">{t("同名比价")} · {active}</h2> : directory.selected && <PoolHeadline pool={directory.selected}/>}
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          {keyControl}
          <select aria-label={t("按可用状态筛选")} className={selectClass} disabled={disabled} value={availability} onChange={e=>setAvailability(e.target.value)}>
            <option value="">{t("全部状态")}</option><option value="available">{t("当前可调用")}</option>
          </select>
          <FieldHelp title={t("价格与模型发生变化时")}><p>{t("每次请求受理时锁定价格。模型不会被自动替换，已受理的流式及异步请求沿用原价格。模型访问同时取决于经营方开放状态和 Key 的模型范围。")}</p></FieldHelp>
        </div>
      </div>
      {active && (compare.isPending ? <Loading/> : compare.isError ? <ErrorPanel error={compare.error} retry={compare.refetch}/> :
        compared.length ? <CustomerRates models={compared} keys={keys} locked={disabled} compare={visible} onSelect={onSelect}/> : <Empty title={t("没有匹配的模型")}/>)}
    </>}
  </>;
}

function PoolRates({index, models, ...props}:Omit<Parameters<typeof CustomerRates>[0],"poolID"> & {index:Directory}) {
  const {selected} = index.directory;
  const filtered = models.filter(index.filter);
  if (!selected || index.active) return null;
  if (!filtered.length) return <Empty title={index.term||index.cap||index.availability?"没有匹配的模型":"暂未上架模型"}/>;
  return <CustomerRates {...props} poolID={selected.id} models={filtered}/>;
}

const resetFilters = {model_q:"",cap:""};

export function PublicPoolModelCatalog() {
  const {t}=useI18n();
  const pools=useQuery(publicModelPools());
  const [poolID,setPoolID]=useState<string>();
  const param=useSearchParams()?.get("pool_id");
  useEffect(()=>{setPoolID(param ?? new URLSearchParams(window.location.search).get("pool_id") ?? "")},[param]);
  const options=pools.data?.items??[];
  const index=useDirectory(options,poolID||"");
  const {selected}=index.directory;
  const models=usePublicModels(index.active || poolID===undefined ? undefined : selected?.id);

  function choose(pool:ModelPoolOption) {
    setPoolID(pool.id);
    setListQuery({pool_id:pool.id, group:poolGroup(pool),...resetFilters}, {push:true});
  }
  if(pools.isPending || poolID===undefined) return <Loading/>;
  if(pools.isError) return <ErrorPanel error={pools.error} retry={pools.refetch}/>;
  if(!options.length) return <Empty title={t("暂未上架模型")}/>;
  return <div className="th-market">
    {poolID && !options.some(p=>p.id===poolID) && <Notice>{t("模型池暂不可用")}</Notice>}
    <BrowsePools index={index} disabled={false} onChoose={choose}/>
    {selected && !index.active && (models.isPending ? <Loading/> : models.isError ? <ErrorPanel error={models.error} retry={models.refetch}/> :
      <PoolRates index={index} models={models.data.items} locked={false}/>)}
  </div>;
}

export function CustomerModels() {
  const { t, locale } = useI18n();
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
  const index = useDirectory(options,selection?.poolID||"");
  const selectedPool = index.directory.selected;
  const scopePoolID = selectedKey ? selectedKey.pool_id || defaultModelPoolID : selectedPool?.id;
  const scope = selectedKey ? { keyID: selectedKey.id } : { poolID: selectedPool?.id };
  const selectionsAvailable = !!selectedKey || !!selection && !selection.keyID && !!selectedPool && !index.active;
  const data = useQuery({ ...customerModelList(session, scope), enabled: selectionsAvailable });
  const disabled = locked || keyOpen;
  const modelID = selection && (!selection.poolID || scopePoolID === selection.poolID) ? selection.modelID : "";
  const focusGuide = useRef(false);

  function select(next: NonNullable<typeof selection>) {
    if (disabled) return;
    const changedScope=selection?.keyID!==next.keyID||(!next.keyID&&selectedPool?.id!==next.poolID);
    const pool = options.find(p=>p.id===next.poolID);
    index.setName("");
    setSelection(next);
    setListQuery({key_id:next.keyID,pool_id:next.poolID,model:next.modelID,group:pool ? poolGroup(pool) : "",
      ...(changedScope?resetFilters:{})}, {push:changedScope||!selection?.modelID});
  }

  function selectModel(id: string, pool?:string) {
    if (!selection) return;
    focusGuide.current = !!id && (!!index.active || !!pool && pool !== scopePoolID);
    select({ ...selection, poolID:selectedKey?"":pool||scopePoolID||"", modelID:id });
  }
  useEffect(()=>{
    if(focusGuide.current && modelID && data.isSuccess) {
      const guide = document.getElementById("connection-guide");
      guide?.focus({preventScroll:true});
      guide?.scrollIntoView?.({block:"start"});
      focusGuide.current = false;
    }
  },[modelID,scopePoolID,data.isSuccess]);

  const keyPool = options.find(pool => pool.id === scopePoolID);
  const keyControl = selection && (!!activeKeys.length || selection.keyID) ? <select aria-label={t("按 API Key 查看")} className={selectClass} value={selection.keyID}
    onChange={event => select({ poolID:event.target.value ? "" : scopePoolID || "", keyID:event.target.value, modelID:"" })}
    disabled={disabled || keys.isPending || keys.isError}>
    <option value="">{t(selection.keyID ? "按模型池查看" : "按 API Key 查看")}</option>
    {selection.keyID && !selectedKey && <option value={selection.keyID} disabled>{t("原先选择的 Key")}</option>}
    {activeKeys.map(key => <option key={key.id} value={key.id}>{[key.name,recordedPoolName(key,locale)].filter(Boolean).join(" · ")}</option>)}
  </select> : null;

  return <>
    <Heading title={t("模型广场")} actions={<Button asChild variant="outline"><Link href="/workspace/keys"><KeyRound/>{t("管理 API Key")}</Link></Button>} />
    {!selection ? <Loading /> : <div className="th-market">
      {selection.keyID ? <div className="th-price-scope">
        {selectedKey && <CustomerPoolSummary names={keyPool?.names??selectedKey.pool_names} name={selectedKey.pool_name || keyPool?.name || t("模型池暂不可用")} multiplier={keyPool?.multiplier} description={keyPool?.description} descriptions={keyPool?.descriptions} group_name={keyPool?.group_name} group_names={keyPool?.group_names} />}
        {keyControl}
      </div> : pools.isPending ? <Loading /> : pools.isError ? <ErrorPanel error={pools.error} retry={pools.refetch}/> : <>
        {selection.poolID && !options.some(p=>p.id===selection.poolID) && <Notice>{t("模型池暂不可用")}</Notice>}
        {options.length ? <BrowsePools index={index} keys={keys.data} onSelect={selectModel} disabled={disabled}
          keyControl={keyControl} onChoose={pool => select({ poolID:pool.id,keyID:"",modelID:"" })}/> : <Empty title={t("暂未上架模型")}/>}
      </>}
      {keys.isError && <ErrorPanel error={keys.error} retry={keys.refetch} compact/>}
      {selection.keyID && keys.isPending && <Loading/>}
      {selection.keyID && keys.isSuccess && !selectedKey && <Notice>{t("所选 API Key 已不可用，请重新选择或前往 Key 管理。")}</Notice>}
      {selectionsAvailable && (data.isPending ? <Loading/> : data.isError && !data.data ? <ErrorPanel error={data.error} retry={data.refetch}/> : <>
        {modelID && <div className="relative">
          <ConnectionGuide models={data.data.items} initialModel={modelID} poolID={scopePoolID} keyID={selectedKey?.id} onSelect={selectModel} locked={disabled} onLockChange={setLocked} onEditorChange={setKeyOpen}/>
          <Button className="absolute right-2 top-3" type="button" variant="ghost" size="icon" aria-label={t("收起")} disabled={disabled} onClick={()=>selectModel("")}><X/></Button>
        </div>}
        {selectedKey ? <ModelCatalog keys={keys.data} key={selectedKey.id} poolID={scopePoolID} models={data.data.items} onSelect={selectModel} selectedModel={modelID} locked={disabled}/> :
          <PoolRates index={index} models={data.data.items} keys={keys.data} selectedModel={modelID} onSelect={selectModel} locked={disabled}/>}
      </>)}
    </div>}
  </>;
}
