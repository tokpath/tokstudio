"use client";
import { translate, localizeNumberText, type Locale, type Translator } from "@/lib/i18n";
import { billingLabel, cacheWriteFallbackHelp, isCacheReadPriceComponent, isCacheWritePriceComponent } from "@/lib/model-billing";
import { useI18n } from "@/components/i18n";
import Link from "next/link";
import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ArrowRight, Code2, KeyRound, Search } from "lucide-react";
import type { Model } from "@/lib/contracts";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { useProduct } from "./context";
import { Empty, ErrorPanel, Heading, Loading, Money, Notice, Status, When } from "./shared";
import { ContextHelp, CopyButton } from "./customer-ui";
import { FieldHelp } from "./field-help";
import { publicModelList } from "./resource-page-query";
import { KeyEditor } from "./customer-keys";

export function usePublicModels(featured = false) {
  return useQuery({
    ...publicModelList(featured),
    refetchOnWindowFocus: "always",
    refetchInterval: query => {
      const now = Date.now();
      const times = query.state.data?.items.flatMap(model =>
        (model.upcoming_changes || []).map(change => new Date(change.effective_at).getTime())
      ) || [];
      const next = times.reduce((soonest, time) => time > now ? Math.min(soonest, time) : soonest, Infinity);
      return Math.min(60_000, Math.max(1000, next - now + 250));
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
export function browserCapability(operation: string) { return ({ image_generation: "image", video_generation: "video" } as Record<string, string>)[operation] || operation; }
const paths: Record<string, string> = { chat: "chat/completions", responses: "responses", embedding: "embeddings", image: "images/generations", image_edit: "images/edits", speech: "audio/speech", transcription: "audio/transcriptions", video: "videos" };
export function apiExample(baseURL: string, modelID: string, operation: string, language: "curl" | "python", locale: Locale = "zh", parameters: Record<string, unknown> = {}) {
  if (!baseURL.trim()) return "";
  const t = (source: string) => translate(locale, source);
  operation = browserCapability(operation);
  const endpoint = `${baseURL.replace(/\/+$/, "")}/${paths[operation] || "chat/completions"}`;
  const body = operation === "chat" ? { model: modelID, messages: [{ role: "user", content: t("你好") }] } : operation === "responses" || operation === "embedding" ? { model: modelID, input: t("你好") } : operation === "speech" ? { model: modelID, input: t("你好"), voice: t("<模型支持的音色>") } : { model: modelID, prompt: t("<你的描述>") };
  const requestBody = { ...body, ...parameters };
  if (operation === "transcription" || operation === "image_edit") {
    const edit = operation === "image_edit";
    const field = edit ? "image" : "file";
    const file = t(edit ? "<本地图片路径>" : "<本地音频路径>");
    const form = { model: modelID, ...(edit ? { prompt: t("<你的描述>") } : {}) };
    const fields = Object.entries(form).map(([key, value]) => `-F ${JSON.stringify(`${key}=${value}`)}`);
    return language === "curl" ? `curl ${JSON.stringify(endpoint)} \\\n  -H "Authorization: Bearer $TOKENHUB_API_KEY" \\\n  -H "Idempotency-Key: ${t("<为本次请求生成唯一编号>")}" \\\n  ${fields.join(" ")} \\\n  -F "${field}=@${file}"` : `import os, uuid, requests\n\nwith open(${JSON.stringify(file)}, "rb") as upload:\n    response = requests.post(\n        ${JSON.stringify(endpoint)},\n        headers={"Authorization": "Bearer " + os.environ["TOKENHUB_API_KEY"],\n                 "Idempotency-Key": str(uuid.uuid4())},\n        data=${JSON.stringify(form)},\n        files={${JSON.stringify(field)}: upload},\n    )\n    response.raise_for_status()\n    print(response.json())`;
  }
  return language === "curl" ? `curl ${JSON.stringify(endpoint)} \\\n  -H "Authorization: Bearer $TOKENHUB_API_KEY" \\\n  -H "Content-Type: application/json" \\\n  -H "Idempotency-Key: ${t("<为本次请求生成唯一编号>")}" \\\n  -d '${JSON.stringify(requestBody, null, 2).replace(/'/g, "'\\''")}'` : `import json, os, uuid, urllib.request\n\nbody = ${JSON.stringify(requestBody, null, 2)}\nrequest = urllib.request.Request(\n    ${JSON.stringify(endpoint)},\n    data=json.dumps(body).encode(),\n    headers={"Authorization": "Bearer " + os.environ["TOKENHUB_API_KEY"],\n             "Content-Type": "application/json",\n             "Idempotency-Key": str(uuid.uuid4())},\n)\nwith urllib.request.urlopen(request) as response:\n    ${operation === "speech" ? 'open("speech.bin", "wb").write(response.read())' : "print(json.load(response))"}`;
}
export function ConnectionGuide({ models, initialModel, compact = false, onSelect, locked = false, onLockChange, onEditorChange }: { models: Model[]; initialModel?: string; compact?: boolean; onSelect?: (id: string) => void; locked?: boolean; onLockChange?: (locked: boolean) => void; onEditorChange?: (open: boolean) => void }) {
  const { t, locale } = useI18n();
  const { context, session } = useProduct();
  const baseURL = session?.kind === "customer" ? session.brand.api_base_url : context?.brand.api_base_url;
  const [modelID, setModelID] = useState(initialModel || ""), [operation, setOperation] = useState(""), [language, setLanguage] = useState<"curl" | "python">("curl"), [creatingKey, setCreatingKey] = useState(false);
  useEffect(() => { setModelID(initialModel || ""); setOperation(""); }, [initialModel]);
  const selected = models.find(model => model.id === modelID);
  const selectedOperation = selected?.capabilities.includes(operation) ? operation : selected?.capabilities[0] || "chat";
  const example = apiExample(baseURL || "", selected?.id || modelID || t("<公开模型 ID>"), selectedOperation, language, locale);
  return <Card id="connection-guide" className="scroll-mt-6 border-brand/40"><div className="mb-5 flex flex-wrap items-start justify-between gap-3"><div><div className="mb-2 flex items-center gap-2 text-brand-emphasis"><Code2 className="h-4 w-4" /><span className="th-eyebrow">{t("QUICK START")}</span></div><h2 className="text-lg font-semibold">{selected ? selected.name : t("将模型接入你的应用")}</h2><p className="mt-2 text-sm text-ink-secondary">{t("Base URL、应用 Key 和调用代码，在这里完成。")}</p></div><Button variant="outline" asChild><Link href="/workspace/keys"><KeyRound />{t("管理 API Key")}</Link></Button></div>
    <div className="mb-5 grid gap-4 lg:grid-cols-2"><div className="rounded-control bg-canvas p-4"><div className="mb-2 flex items-center gap-2 text-xs text-ink-mute"><span>API Base URL</span><FieldHelp title={t("API Base URL")}><p>{t("使用当前品牌公布的 API 地址。账号、套餐和 Key 仍归注册时确认的经营方。")}</p></FieldHelp></div><div className="flex flex-wrap items-center justify-between gap-3"><code className="break-all text-sm">{baseURL || t("品牌尚未配置 API Base URL")}</code>{baseURL && <CopyButton value={baseURL} label={t("复制 Base URL")} />}</div></div><div className="rounded-control bg-canvas p-4"><div className="mb-2 flex items-center gap-2 text-xs text-ink-mute"><span>API Key</span><FieldHelp title={t("完整密钥仅本次显示，请立即保存。")}><p>{t("关闭后无法再次查看。请保存在应用的环境变量中，避免放进网页代码或公开仓库。")}</p></FieldHelp></div><p className="mb-3 text-xs leading-6 text-ink-secondary">{t("将密钥保存为环境变量")} <code>TOKENHUB_API_KEY</code></p><Button size="sm" variant="outline" disabled={creatingKey || !selected} onClick={() => { setCreatingKey(true); onEditorChange?.(true); }}><KeyRound />{t("为此模型创建 Key")}</Button></div></div>
    {creatingKey && <KeyEditor initialModelIDs={modelID ? [modelID] : undefined} onLockChange={onLockChange} close={() => { setCreatingKey(false); onEditorChange?.(false); onLockChange?.(false); }} />}
    <div className="mb-4 grid gap-3 sm:grid-cols-2"><label className="text-sm">{compact ? t("示例模型") : t("公开模型")}<select className="mt-2 h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3 text-sm" value={modelID} onChange={event => { setModelID(event.target.value); setOperation(""); onSelect?.(event.target.value); }} disabled={locked || creatingKey || !models.length}><option value="">{t("选择要接入的模型")}</option>{modelID && !selected && <option value={modelID}>{modelID}</option>}{models.map(model => <option key={model.id} value={model.id}>{model.id}</option>)}</select></label><label className="text-sm">{t("调用能力")}<select className="mt-2 h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3 text-sm" value={selectedOperation} onChange={event => setOperation(event.target.value)} disabled={!selected}>{selected?.capabilities.map(capability => <option key={capability} value={capability}>{t(capabilityLabels[capability] || capability)}</option>)}</select></label></div>
    {modelID && <div className="mb-4 flex flex-wrap items-center gap-3"><code className="break-all text-xs text-ink-mute">{modelID}</code><CopyButton value={modelID} label={t("复制模型 ID")} /></div>}
    {modelID && !selected && <div className="mb-4"><Notice>{t("所选模型已不在当前目录，请明确选择其他模型；系统不会自动替换。")}</Notice></div>}
    {baseURL && <div className="overflow-hidden rounded-control bg-code text-code-ink"><div className="flex flex-wrap items-center justify-between gap-2 border-b border-code-hairline px-4 py-3"><div role="group" aria-label={t("代码语言")} className="flex gap-1">{(["curl", "python"] as const).map(item => <button type="button" key={item} aria-pressed={language === item} className={`rounded-stamp px-3 py-1.5 text-xs ${language === item ? "bg-code-hairline text-white" : "text-code-ink/70"}`} onClick={() => setLanguage(item)}>{item === "curl" ? "cURL" : "Python"}</button>)}</div><CopyButton key={example} value={example} label={t("复制代码")} disabled={!selected} /></div><pre className="max-h-96 overflow-auto p-4 text-xs leading-7"><code>{example}</code></pre></div>}
    <div className="mt-3 flex items-start gap-2 text-xs leading-6 text-ink-mute"><p>{t("运行示例会按实际用量扣减 ATG。")}</p><FieldHelp title={t("请求重试与计费")}><p>{t("先替换示例中的占位内容；同一次请求重试沿用原幂等编号与内容，新请求生成新编号。运行示例会按实际用量扣减 ATG。")}{selectedOperation === "transcription" && language === "python" ? t(" Python 转写示例需要 requests。") : ""}</p></FieldHelp></div>
    {selected && !["active", "published", "ready", "available"].includes(selected.status) && <div className="mt-4"><Notice>{t("此模型当前不可调用：")}{(selected.unavailable_reason ? t(selected.unavailable_reason) : undefined) || t("请查看模型状态或联系经营方。")}</Notice></div>}
    {!baseURL && <div className="mt-4"><Notice>{t("品牌 API 入口尚未配置，请联系经营方完成域名接入。")}</Notice></div>}
    <div className="mt-5 flex flex-wrap gap-5 text-sm text-brand-emphasis"><Link href={modelID ? `/workspace/playground?model=${encodeURIComponent(modelID)}` : "/workspace/playground"} className="inline-flex items-center gap-1">{t("打开模型体验")}<ArrowRight className="h-3 w-3" /></Link><Link href="/workspace/requests" className="underline">{t("查看请求与用量")}</Link></div>
  </Card>;
}
export function CacheWritePriceNote({ prices }: { prices: Model["prices"] }) {
  const { t } = useI18n();
  if (!prices.some(price => isCacheWritePriceComponent(price.component))) return null;
  return <p className="text-xs leading-6 text-ink-mute">{t(cacheWriteFallbackHelp)}</p>;
}

export function ModelCatalog({ models, onSelect, selectedModel, locked = false }: { models: Model[]; onSelect?: (id: string) => void; selectedModel?: string; locked?: boolean }) {
  const { t, locale } = useI18n();
  const [search, setSearch] = useState(""), [capability, setCapability] = useState(""), [availability, setAvailability] = useState("");
  const capabilities = Array.from(new Set(models.flatMap(model => model.capabilities)));
  const filtered = models.filter(model => (!availability || ["active", "published", "ready", "available"].includes(model.status)) && (!capability || model.capabilities.includes(capability)) && `${model.id} ${model.id}`.toLowerCase().includes(search.toLowerCase()));
  return <><div className="mb-5 flex flex-wrap gap-3"><div className="relative min-w-0 flex-1"><Search className="absolute left-3 top-3.5 h-4 w-4 text-ink-mute" /><Input aria-label={t("搜索模型")} placeholder={t("搜索模型名称或 ID")} value={search} onChange={event => setSearch(event.target.value)} className="pl-10" /></div><select aria-label={t("按模型能力筛选")} className="h-11 max-w-full rounded-control border border-hairline bg-canvas-raised px-3 text-sm" value={capability} onChange={event => setCapability(event.target.value)}><option value="">{t("全部能力")}</option>{capabilities.map(item => <option key={item} value={item}>{t(capabilityLabels[item] || item)}</option>)}</select><select aria-label={t("按可用状态筛选")} className="h-11 max-w-full rounded-control border border-hairline bg-canvas-raised px-3 text-sm" value={availability} onChange={event => setAvailability(event.target.value)}><option value="">{t("全部状态")}</option><option value="available">{t("当前可调用")}</option></select></div><div className="mb-4 flex flex-wrap items-center justify-between gap-2 text-xs text-ink-mute"><span>{t("显示 {shown} / {total} 个模型", { shown: filtered.length, total: models.length })}</span>{(search || capability || availability) && <button type="button" className="text-brand-emphasis underline" onClick={() => { setSearch(""); setCapability(""); setAvailability(""); }}>{t("清除筛选")}</button>}</div>
    {!filtered.length ? <Empty title={models.length ? t("没有匹配的模型") : t("暂未上架模型")}>{models.length ? t("换一个名称或能力试试。") : t("经营方完成授权、价格和路由验证后会在这里开放调用。")}</Empty> : <div className="grid gap-4 lg:grid-cols-2">{filtered.map(model => <Card key={model.id} className={`flex min-w-0 flex-col ${model.id === selectedModel ? "border-brand bg-brand-soft/10" : ""}`}><div className="flex flex-wrap items-start justify-between gap-3"><h2 className="text-lg font-semibold">{model.id}</h2><Status value={model.status} /></div><div className="mt-3 flex flex-wrap items-center gap-3"><CopyButton value={model.id} label={t("复制 ID")} /></div><div className="my-5 flex flex-wrap gap-2">{model.capabilities.map(item => <span key={item} className="rounded-stamp bg-brand-soft px-2.5 py-1 text-xs text-brand-emphasis">{t(capabilityLabels[item] || item)}</span>)}</div><div className="space-y-3 rounded-control bg-canvas p-4"><p className="text-xs text-ink-mute">{t("计量价格 · ATG")}</p>{!model.prices.length && <p className="text-sm text-ink-mute">{t("价格待公布")}</p>}{model.prices.map((price, index) => <div key={index} className="flex justify-between gap-4 text-sm"><span className="text-ink-secondary">{price.label ? billingLabel(price.label, t, price.component) : modelTerm(price.component, t)} {t("/ 每")} {price.per || "1"} {modelTerm(price.unit, t)}</span><span className="text-right"><Money value={price.amount_atg} /></span></div>)}<CacheWritePriceNote prices={model.prices} /></div>
      {model.upcoming_changes?.map(change => <div className="mt-4" key={change.id}><ContextHelp title={t("计划变更 · {kind}", { kind: modelTerm(change.kind, t) })}><p>{t("生效于")} <When value={change.effective_at} /> · <Status value={change.status} /></p>{change.prices?.map((price, i) => <div key={i}><p>{price.label ? billingLabel(price.label, t, price.component) : modelTerm(price.component, t)} {t("/ 每")} {localizeNumberText(price.per, locale)} {modelTerm(price.unit, t)}：<Money value={price.amount_atg} /></p></div>)}</ContextHelp></div>)}{model.unavailable_reason && <p className="mt-4 text-sm leading-6 text-hold">{t(model.unavailable_reason)}</p>}
      <div className="mt-auto flex flex-wrap gap-3 pt-5">{onSelect ? <Button variant="outline" disabled={locked} onClick={() => { onSelect(model.id); setTimeout(() => document.getElementById("connection-guide")?.scrollIntoView({ behavior: "smooth", block: "start" }), 0); }}>{model.id === selectedModel ? t("已选择 · 查看接入") : t("接入此模型")}</Button> : <Button asChild variant="outline"><Link href={`/workspace/models?model=${encodeURIComponent(model.id)}`}>{t("接入此模型")}</Link></Button>}</div></Card>)}</div>}
  </>;
}
export function CustomerModels() {
  const { t } = useI18n();
  const data = usePublicModels();
  const [selected, setSelected] = useState<string>(), [locked, setLocked] = useState(false), [keyOpen, setKeyOpen] = useState(false);
  useEffect(() => { setSelected(new URLSearchParams(window.location.search).get("model") || undefined); }, []);
  function selectModel(id: string) { if (locked || keyOpen) return; setSelected(id); const url = new URL(window.location.href); url.searchParams.set("model", id); window.history.replaceState(window.history.state, "", url); }
  return <><Heading title={t("模型与接入")} description={t("先比较能力和价格，再为所选模型创建 Key、复制代码。")} actions={<Button asChild variant="outline"><Link href="/workspace/keys">{t("管理 API Key")}</Link></Button>} />{data.isPending ? <Loading /> : data.isError && !data.data ? <ErrorPanel error={data.error} retry={() => void data.refetch()} /> : <div className="space-y-7"><section><div className="mb-5 flex flex-wrap items-center justify-between gap-3"><h2 className="text-xl font-semibold">{t("模型目录与价格")}</h2><FieldHelp title={t("价格与模型发生变化时")}><p>{t("每次请求受理时锁定价格。模型不会被自动替换，已受理的流式及异步请求沿用原价格。模型访问同时取决于经营方开放状态和 Key 的模型范围。")}</p></FieldHelp></div><ModelCatalog models={data.data.items} onSelect={selectModel} selectedModel={selected} locked={locked || keyOpen} /></section>{selected && <ConnectionGuide models={data.data.items} initialModel={selected} onSelect={selectModel} locked={locked || keyOpen} onLockChange={setLocked} onEditorChange={setKeyOpen} />}</div>}</>;
}
