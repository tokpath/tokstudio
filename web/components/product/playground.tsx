"use client";

import { useI18n } from "@/components/i18n";
import { APIError, newActionKey, request } from "@/lib/api-client";
import { collection, KeySchema, ModelSchema, PlaygroundResultSchema, RequestSchema, type Model } from "@/lib/contracts";
import { customerRequestReason, customerRequestResultURL, pendingRequestStatuses } from "@/lib/customer-request";
import { compareDecimal } from "@/lib/decimal";
import { billingLabel } from "@/lib/model-billing";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowRight, FlaskConical, Send } from "lucide-react";
import Link from "next/link";
import { useEffect, useRef, useState, type FormEvent } from "react";
import { z } from "zod";
import { useProduct } from "./context";
import { capabilityLabels, modelTerm } from "./customer-models";
import { CopyButton } from "./customer-ui";
import { FieldHelp } from "./field-help";
import { Empty, ErrorPanel, Heading, Loading, Money, Notice, Status, statusLabels, When } from "./shared";

const modelStatuses = ["active", "published", "ready", "available"];
const selectClass = "mt-2 h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3";
const keyPage = collection(KeySchema.pick({ id: true, name: true, prefix: true, status: true, model_ids: true }).extend({
  budget: KeySchema.shape.budget.pick({ limit_atg: true }).optional(),
}));
const attemptSchema = z.object({ keyID: z.string().min(1).max(128), actionKey: z.uuid(), modelID: z.string().min(1) });
type Attempt = z.infer<typeof attemptSchema>;
type Experience = z.infer<typeof PlaygroundResultSchema>;

async function listKeys(signal: AbortSignal) {
  const keys = new Map<string, (z.infer<typeof keyPage>)["items"][number]>();
  const cursors = new Set<string>();
  let cursor: string | null | undefined;
  do {
    const page = await request(cursor ? `/api/v1/me/keys?${new URLSearchParams({ cursor })}` : "/api/v1/me/keys", keyPage, { signal });
    for (const key of page.items) keys.set(key.id, key);
    cursor = page.next_cursor;
    if (cursor && cursors.has(cursor)) throw new Error("Repeated cursor");
    if (cursor) cursors.add(cursor);
  } while (cursor);
  return Array.from(keys.values());
}

function readAttempt(storageKey: string): Attempt | null {
  try {
    const parsed = attemptSchema.safeParse(JSON.parse(sessionStorage.getItem(storageKey) ?? "null"));
    return parsed.success ? parsed.data : null;
  } catch {
    return null;
  }
}

function saveAttempt(storageKey: string, attempt: Attempt) {
  try {
    // Only identifiers for the read-only lookup belong in browser storage.
    sessionStorage.setItem(storageKey, JSON.stringify(attempt));
  } catch { /* The current page can still check the request. */ }
}

function clearAttempt(storageKey: string, attempt: Attempt) {
  try {
    if (readAttempt(storageKey)?.actionKey === attempt.actionKey) sessionStorage.removeItem(storageKey);
  } catch { /* Storage may be disabled. */ }
}

function outcomeUnknown(error: unknown) {
  return !(error instanceof APIError) || !error.status || error.status === 408 || error.code === "invalid_response"
    || error.code === "in_progress" || (error.status >= 500 && !["route_unavailable", "admission_unavailable"].includes(error.code));
}

const playgroundErrorMessages: Record<string, string> = {
  invalid_input: "输入不完整、不符合限制或身份凭据不可用",
  playground_key_required: "请选择用于网页体验的 API Key。",
  playground_key_unavailable: "所选 API Key 已不可用，请重新选择或前往 Key 管理。",
  playground_model_not_allowed: "所选 API Key 无权调用此模型，请调整模型范围或选择其他 Key。",
  insufficient_asset: "可用调用额度不足，请查看额度或购买套餐。",
  pending_configuration: "相关能力尚未完成配置或验证，请联系当前经营方",
  route_unavailable: "模型暂时不可用，请稍后重试。",
  admission_unavailable: "模型暂时不可用，请稍后重试。",
  forbidden: "当前身份没有此经营范围的操作权限",
  version_conflict: "内容已变化或操作编号已被其它内容使用，请刷新后重新确认",
};
const limitMessages = ["API Key 预算已用尽", "API Key 请求频率已达到上限", "API Key 同时请求数已达到上限"];

function traceID(error: unknown) {
  return error instanceof APIError && /^[\w-]{1,128}$/.test(error.requestId) ? error.requestId : "";
}

function ExperienceError({ error, fallback = "暂时无法完成请求。", retry }: { error: unknown; fallback?: string; retry?: () => void }) {
  const { t } = useI18n();
  if (!(error instanceof APIError)) return <ErrorPanel error={new Error(fallback)} retry={retry} />;
  let message = Object.hasOwn(playgroundErrorMessages, error.code) ? playgroundErrorMessages[error.code] : fallback;
  if (error.status === 401) message = "请先登录。";
  if (error.code === "request_limit") message = limitMessages.find(source => t(source) === t(error.message)) || "所选 API Key 已达到使用上限。";
  const code = /^[a-z_]{1,64}$/.test(error.code) ? error.code : "service_error";
  return <ErrorPanel error={new APIError(code, message, traceID(error), error.retryable)} retry={retry} requestIdLabel="HTTP 追踪编号" />;
}

export function Playground() {
  const { session } = useProduct();
  if (session?.kind !== "customer") return <Loading />;
  const storageKey = `tokstudio:playground:${JSON.stringify([session.brand.id, session.customer.id])}`;
  return <PlaygroundExperience key={storageKey} storageKey={storageKey} />;
}

function PlaygroundExperience({ storageKey }: { storageKey: string }) {
  const { t } = useI18n();
  const cache = useQueryClient();
  const [modelID, setModelID] = useState("");
  const [keyID, setKeyID] = useState("");
  const [capability, setCapability] = useState("");
  const [input, setInput] = useState("");
  const [file, setFile] = useState<File>();
  const [attempt, setAttempt] = useState<Attempt | null>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>();
  const [response, setResponse] = useState<Experience>();
  const sending = useRef(false);
  useEffect(() => {
    setModelID(new URLSearchParams(window.location.search).get("model") || "");
    setAttempt(readAttempt(storageKey));
  }, [storageKey]);

  const models = useQuery({ queryKey: ["my-models"], queryFn: ({ signal }) => request("/api/v1/me/models", collection(ModelSchema), { signal }) });
  const keys = useQuery({ queryKey: ["keys", "playground", storageKey], queryFn: ({ signal }) => listKeys(signal) });
  const lookup = useQuery({
    queryKey: ["playground-request", storageKey, attempt?.keyID, attempt?.actionKey],
    enabled: !!attempt && !busy && !response,
    queryFn: ({ signal }) => {
      const search = new URLSearchParams({ key_id: attempt!.keyID, idempotency_key: attempt!.actionKey });
      return request(`/api/v1/me/playground/request?${search}`, PlaygroundResultSchema, { signal });
    },
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });
  const result = lookup.data ?? response;
  const requestID = result?.request_id;
  useEffect(() => {
    if (!requestID) return;
    void cache.invalidateQueries({ queryKey: ["credits"] });
    void cache.invalidateQueries({ queryKey: ["keys"] });
    void cache.invalidateQueries({ queryKey: ["requests"] });
  }, [cache, requestID]);

  const model = models.data?.items.find(item => item.id === modelID);
  const availableModel = !!model && modelStatuses.includes(model.status);
  const activeKeys = keys.data?.filter(key => key.status === "active") || [];
  const eligibleKeys = availableModel ? activeKeys.filter(key => key.model_ids === null || key.model_ids.includes(modelID)) : [];
  const selectedKey = eligibleKeys.find(key => key.id === keyID);
  const canSend = !models.isError && !keys.isError && !keys.isFetching && !!selectedKey && !!model?.capabilities.includes(capability);
  const displayModelID = attempt?.modelID || modelID;
  const displayModel = models.data?.items.find(item => item.id === displayModelID);
  const integrationLink = displayModelID ? `/workspace/models?model=${encodeURIComponent(displayModelID)}` : "/workspace/models";

  function selectModel(id: string) {
    setModelID(id);
    setCapability("");
    setKeyID("");
    setFile(undefined);
    setError(undefined);
    const url = new URL(window.location.href);
    if (id) url.searchParams.set("model", id);
    else url.searchParams.delete("model");
    window.history.replaceState(window.history.state, "", url);
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!canSend || sending.current || attempt !== null) return;
    const needsFile = capability === "transcription" || capability === "image_edit";
    if ((needsFile && !file) || (capability !== "transcription" && !input)) return;

    const current = { keyID, actionKey: newActionKey(), modelID };
    let body: FormData | { key_id: string; model: string; capability: string; input: string } = { key_id: keyID, model: modelID, capability, input };
    if (needsFile && file) {
      const form = new FormData();
      form.append("key_id", keyID);
      form.append("model", modelID);
      form.append("capability", capability);
      form.append("file", file);
      if (capability === "image_edit") form.append("input", input);
      body = form;
    }

    sending.current = true;
    setBusy(true);
    setError(undefined);
    saveAttempt(storageKey, current);
    setAttempt(current);
    try {
      setResponse(await request("/api/v1/me/playground", PlaygroundResultSchema, { method: "POST", body, actionKey: current.actionKey }));
      setInput("");
      setFile(undefined);
    } catch (error) {
      setError(error);
      if (!outcomeUnknown(error)) {
        clearAttempt(storageKey, current);
        setAttempt(null);
        if (error instanceof APIError && ["playground_key_unavailable", "playground_model_not_allowed"].includes(error.code)) {
          setKeyID("");
          void keys.refetch();
        }
      } else {
        setInput("");
        setFile(undefined);
      }
    } finally {
      sending.current = false;
      setBusy(false);
    }
  }

  function startNewExperience() {
    if (attempt) clearAttempt(storageKey, attempt);
    setAttempt(null);
    setResponse(undefined);
    setError(undefined);
    setCapability("");
    setKeyID("");
    setInput("");
    setFile(undefined);
  }

  const noRecord = lookup.error instanceof APIError && lookup.error.status === 404 && lookup.error.code === "not_found";
  const lookupTrace = traceID(error);
  const selectedKeyName = keys.data?.find(key => key.id === attempt?.keyID)?.name;
  return <>
    <Heading title={t("模型体验")} description={t("发送一次请求，检查结果与实际费用，再把模型接入应用。")} actions={<>
      <Button asChild variant="outline"><Link href="/workspace/keys">{t("管理 API Key")}</Link></Button>
      <Button asChild variant="outline"><Link href={integrationLink}>{t("获取 API 接入代码")}<ArrowRight /></Link></Button>
    </>} />
    <div className="grid items-start gap-6 xl:grid-cols-[1.5fr_1fr]">
      <Card>
        <div className="mb-6 flex items-center gap-3">
          <FlaskConical className="h-5 w-5 shrink-0 text-brand-emphasis" aria-hidden="true" />
          <div>
            <h2 className="font-semibold">{result ? t("本次体验结果") : attempt ? t("本次体验状态") : t("准备本次请求")}</h2>
            <p className="mt-1 text-xs text-ink-mute">{t("与 API 共用账号额度和模型计费规则")}</p>
          </div>
        </div>
        {result ? <ExperienceResult result={result} keyName={selectedKeyName} integrationLink={integrationLink} refreshOutput={lookup.refetch} startNewExperience={startNewExperience} />
          : attempt ? <div className="space-y-5">
            <div role="status"><Notice>{busy ? t("受理与执行中…") : lookup.isFetching ? t("正在核实原请求…") : noRecord ? t("暂未查到原请求，受理结果仍待核实。请稍后再查。") : t("提交结果待核实，可以查询原请求。")}</Notice></div>
            {!busy && lookup.isError && !noRecord && <ExperienceError error={lookup.error} fallback="暂时无法核实原请求，请稍后再查。" />}
            {lookupTrace && <p className="break-all font-mono text-xs text-ink-mute">{t("HTTP 追踪编号")} {lookupTrace}</p>}
            <div className="flex flex-wrap gap-3">
              {!busy && <Button type="button" onClick={() => void lookup.refetch()} disabled={lookup.isFetching}>{t("核实原请求")}</Button>}
              <Button asChild variant="outline"><Link href="/workspace/requests">{t("查看用量账单")}<ArrowRight /></Link></Button>
              {!busy && !lookup.isFetching && <Button type="button" variant="outline" onClick={startNewExperience}>{t("开始新的体验")}</Button>}
            </div>
            {!busy && <p className="text-xs leading-6 text-ink-mute">{t("可以离开此页并返回核实。若另行发送新请求，原请求仍可能受理并计费。")}</p>}
          </div>
          : attempt === undefined || models.isPending ? <Loading />
          : models.isError ? <ExperienceError error={models.error} retry={() => void models.refetch()} />
          : !models.data.items.length && !modelID ? <Empty title={t("当前没有可体验模型")}>{t("经营方开放模型后可在此体验。")}<Link href="/workspace/models" className="ml-2 text-brand-emphasis underline">{t("查看模型目录")}</Link></Empty>
          : <form className="space-y-5" onSubmit={submit}>
            <div className="grid gap-5 sm:grid-cols-2">
              <label className="block text-sm">{t("公开模型")}
                <select className={selectClass} required value={modelID} onChange={event => selectModel(event.target.value)}>
                  <option value="">{t("选择要体验的模型")}</option>
                  {modelID && !model && <option value={modelID} disabled>{modelID}</option>}
                  {models.data.items.map(item => <option key={item.id} value={item.id} disabled={!modelStatuses.includes(item.status)}>{item.id}</option>)}
                </select>
              </label>
              <label className="block text-sm">{t("能力")}
                <select className={selectClass} required value={capability} disabled={!availableModel} onChange={event => { setCapability(event.target.value); setFile(undefined); }}>
                  <option value="">{t("选择模型支持的能力")}</option>
                  {model?.capabilities.map(item => <option key={item} value={item}>{t(capabilityLabels[item] || item)}</option>)}
                </select>
              </label>
            </div>
            {modelID && !model && <Notice>{t("所选模型已不在当前目录，请明确选择其他模型；系统不会自动替换。")}</Notice>}
            {model && !availableModel && <Notice>{t("所选模型暂不可用，请选择其他模型。")}</Notice>}
            <label className="block text-sm">{t("API Key")}
              <select className={selectClass} required aria-describedby="playground-key-help" value={keyID} onChange={event => { setKeyID(event.target.value); setError(undefined); }} disabled={keys.isFetching || keys.isError || !eligibleKeys.length}>
                <option value="">{t("选择 API Key")}</option>
                {keyID && !selectedKey && <option value={keyID} disabled>{keys.data?.find(key => key.id === keyID)?.name || t("原先选择的 Key")}</option>}
                {eligibleKeys.map(key => <option key={key.id} value={key.id}>{key.name}{key.prefix ? ` · ${key.prefix}…` : ""}</option>)}
              </select>
            </label>
            <p id="playground-key-help" className="text-xs leading-6 text-ink-mute">{t("体验使用所选 Key 的模型权限、预算、频率和并发限制。费用计入该 Key。")}</p>
            {keys.isPending ? <p role="status" className="text-xs text-ink-mute">{t("正在读取 Key 状态")}</p> :
              keys.isError ? <ExperienceError error={keys.error} fallback="无法读取 API Key，请重试或前往 Key 管理。" retry={() => void keys.refetch()} /> :
              !activeKeys.length ? <Notice>{t("没有可用的 API Key。请创建或启用一个 Key 后再体验。")}</Notice> :
              availableModel && !eligibleKeys.length ? <Notice>{t("没有有效的 Key 允许访问此模型。请调整模型范围或选择其他模型。")}</Notice> :
              keyID && !selectedKey ? <Notice>{t("所选 API Key 已不可用，请重新选择或前往 Key 管理。")}</Notice> : null}
            {selectedKey?.budget?.limit_atg && compareDecimal(selectedKey.budget.limit_atg, "0") === 0 && <Notice>{t("此 Key 的预算上限为 0 ATG，只能发送无需预占额度的请求。")}</Notice>}
            {capability === "image_edit" && <label className="block text-sm">{t("原图")}
              <Input type="file" accept="image/png,image/jpeg,image/webp" required className="mt-2" onChange={event => setFile(event.target.files?.[0])} />
            </label>}
            {capability === "transcription" ? <label className="block text-sm">{t("音频文件")}
              <Input type="file" accept="audio/*" required className="mt-2" onChange={event => setFile(event.target.files?.[0])} />
            </label> : <label className="block text-sm">{capability === "embedding" ? t("需要向量化的文本") : capability === "speech" ? t("合成语音文本") : t("本次输入")}
              <textarea required value={input} onChange={event => setInput(event.target.value)} placeholder={capability === "image_edit" ? t("描述你想怎么修改原图") : capability === "image" || capability === "video" ? t("描述你想生成的内容") : t("输入要发送给模型的内容")} className="mt-2 min-h-44 w-full rounded-control border border-hairline bg-canvas-raised p-3 text-sm leading-7" />
            </label>}
            {!!error && <ExperienceError error={error} />}
            <p className="text-xs leading-6 text-ink-mute">{t("点击发送会按实际用量计费。当前内容只用于本次体验，不建立长期会话历史。")}</p>
            <div className="flex flex-wrap gap-3">
              <Button type="submit" disabled={!canSend}><Send />{t("确认计费并发送")}</Button>
              <Button type="button" variant="ghost" onClick={() => setInput("")}>{t("清空输入")}</Button>
            </div>
          </form>}
      </Card>
      <ExperienceAside model={displayModel} modelID={displayModelID} />
    </div>
  </>;
}

function ExperienceResult({ result, keyName, integrationLink, refreshOutput, startNewExperience }: { result: Experience; keyName?: string; integrationLink: string; refreshOutput: () => Promise<unknown>; startNewExperience: () => void }) {
  const { t } = useI18n();
  const task = useQuery({
    queryKey: ["request-detail", result.request_id],
    queryFn: ({ signal }) => request(`/api/v1/me/requests/${encodeURIComponent(result.request_id)}`, RequestSchema, { signal }),
    refetchInterval: query => pendingRequestStatuses.includes(query.state.data?.status ?? result.status) ? 3000 : false,
  });
  const current = task.data || result;
  const pending = pendingRequestStatuses.includes(current.status);
  const reason = customerRequestReason(current.reason, current.status);
  const expiry = task.data?.result_expires_at ?? result.result_expires_at;
  const resultURL = !expiry || Date.parse(expiry) > Date.now() ? customerRequestResultURL(result.request_id, task.data?.result_url ?? result.result_url) : undefined;
  const resolvedKeyName = task.data?.key_name || keyName;
  const mediaKind = result.media_kind;
  const awaitingOutput = pendingRequestStatuses.includes(result.status) && !!task.data && !pending;
  const missingOutput = ["completed", "succeeded"].includes(result.status) && !result.result_url && !result.text && !result.images?.length;
  useEffect(() => {
    if (awaitingOutput) void refreshOutput();
  }, [awaitingOutput, refreshOutput]);
  useEffect(() => {
    if (!missingOutput) return;
    // The final charge can be visible before the result is stored.
    const timer = window.setTimeout(() => void refreshOutput(), 1000);
    return () => window.clearTimeout(timer);
  }, [missingOutput, refreshOutput, result.request_id]);
  return <div className="space-y-5">
    <div className="flex flex-wrap items-center justify-between gap-3">
      <Status value={Object.hasOwn(statusLabels, current.status) ? current.status : "unknown"} />
      <CopyButton value={result.request_id} label={t("复制请求编号")} />
    </div>
    <p className="break-all text-xs text-ink-mute">{t("请求编号")} <code>{result.request_id}</code></p>
    {resolvedKeyName && <p className="break-words text-xs text-ink-secondary">{t("使用 Key")} · {resolvedKeyName}</p>}
    <div className="rounded-control bg-canvas p-4">
      <p className="mb-2 text-xs text-ink-mute">{pending ? t("目前已扣费（仍在处理中）") : t("本次实际扣费")}</p>
      <p className="text-xl font-semibold"><Money value={task.data?.net_charged_atg ?? current.charged_atg} /></p>
      {task.data && <p className="mt-2 text-xs text-ink-mute">{t("在途预占")} <Money value={task.data.held_atg} /></p>}
    </div>
    {pending && <Notice>{t("正在跟进原任务。可离开本页，稍后到用量账单查询；查询原任务不会再次调用模型。")}</Notice>}
    {reason && <Notice>{t(reason)}</Notice>}
    {result.text && <pre className="max-h-[36rem] overflow-auto whitespace-pre-wrap rounded-control bg-canvas p-4 text-sm leading-7">{result.text}</pre>}
    {result.images?.map((src, index) => /^data:image\/(png|jpeg|webp);base64,[A-Za-z0-9+/]+={0,2}$/.test(src) ? <img key={index} src={src} alt={t("本次生成图像 {index}", { index: index + 1 })} className="max-h-[36rem] max-w-full rounded-control" /> : null)}
    {resultURL && <div>
      {mediaKind === "audio" && <audio controls src={resultURL} className="mb-4 w-full" />}
      {mediaKind === "video" && <video controls src={resultURL} className="mb-4 max-h-[36rem] w-full" />}
      <Button asChild variant="outline"><a href={resultURL} rel="noreferrer">{t("取得暂存结果")}<ArrowRight /></a></Button>
      <p className="mt-3 text-xs leading-6 text-ink-mute">{expiry ? <>{t("保留至")} <When value={expiry} /></> : t("保留期限尚未返回，请尽快取得结果。")}</p>
    </div>}
    {task.isError && <ExperienceError error={task.error} retry={() => void task.refetch()} />}
    <div className="flex flex-wrap gap-3 border-t border-hairline pt-5">
      <Button asChild><Link href={`/workspace/requests?record=${encodeURIComponent(result.request_id)}`}>{t("核对费用与任务状态")}<ArrowRight /></Link></Button>
      <Button asChild variant="outline"><Link href={integrationLink}>{t("接入此模型")}<ArrowRight /></Link></Button>
      {(awaitingOutput || missingOutput) && <Button variant="outline" onClick={() => void refreshOutput()}>{t("刷新暂存结果")}</Button>}
      <Button variant="outline" onClick={startNewExperience}>{t("开始新的体验")}</Button>
    </div>
    <p className="text-xs leading-6 text-ink-mute">{t("新体验会建立新的计费请求，当前结果不会保留为会话历史。")}</p>
  </div>;
}

function ExperienceAside({ model, modelID }: { model?: Model; modelID: string }) {
  const { t } = useI18n();
  return <aside className="space-y-5">
    <Card>
      <h2 className="mb-4 font-semibold">{t("本次模型与价格")}</h2>
      {modelID && <p className="mb-4 break-all text-sm font-medium">{modelID}</p>}
      {model ? <div className="space-y-3 border-t border-hairline pt-4">{model.prices.map((price, index) => <div key={index} className="flex flex-wrap justify-between gap-2 text-xs">
        <span>{price.label ? billingLabel(price.label, t) : modelTerm(price.component, t)} {t("/ 每")} {price.per || "1"} {modelTerm(price.unit, t)}</span>
        <span><Money value={price.amount_atg} /></span>
      </div>)}</div> : !modelID && <p className="text-sm leading-7 text-ink-mute">{t("先选择一个模型，在这里核对其公布的计量价格与限制。")}</p>}
      <p className="mt-4 text-xs leading-6 text-ink-mute">{t("最终按受理时的价格与可核实的实际用量结算，页面不会预先生成虚构费用。")}</p>
    </Card>
    <div className="flex items-center gap-2 text-sm text-ink-secondary">
      <span>{t("结果暂存与请求安全")}</span>
      <FieldHelp title={t("结果暂存与请求安全")}>
        <p>{t("网页仅保留当前体验所需的上下文，离开后不建立长期历史。异步结果保留期限由任务记录返回，请及时获取。")}</p>
        <p>{t("结果不明时继续核实原任务；取消或中断按已发生且可确认的用量结算，可在请求明细申请取消。")}</p>
      </FieldHelp>
    </div>
    <Link href="/workspace/requests" className="inline-block text-sm text-brand-emphasis underline">{t("查看之前的请求元数据与暂存结果")}</Link>
  </aside>;
}
