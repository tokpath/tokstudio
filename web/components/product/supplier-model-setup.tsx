"use client";

import { useId, useRef, useState, type FormEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus, Search } from "lucide-react";
import { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { request } from "@/lib/api-client";
import { refreshCommandQueries } from "@/lib/command-refresh";
import { SupplierConnectionListSchema } from "@/lib/supplier-connection-contracts";
import { ErrorPanel, Loading } from "./shared";
import { selectStyle, useModelSetupCommand } from "./use-model-setup-command";

const adapters = ["openai", "anthropic", "gemini", "elevenlabs", "openrouter"] as const;
const modelOperations = [
  "chat", "responses", "messages", "embedding", "image_generation", "image_edit", "speech", "transcription", "video_generation",
] as const;
const Adapter = z.enum(adapters);
const Operation = z.enum(modelOperations);
const Rates = z.record(z.string(), z.string());
const Offer = z.object({
  provider: z.string(),
  provider_name: z.string(),
  id: z.string(),
  name: z.string(),
  canonical_id: z.string().optional(),
  aliases: z.array(z.string()).optional(),
  adapter: Adapter.optional(),
  operations: z.array(Operation),
  streaming_operations: z.array(Operation).default([]),
  input_modalities: z.array(z.string()),
  output_modalities: z.array(z.string()),
  limits: z.object({ context: z.number(), input: z.number(), output: z.number() }),
  pricing: z.object({
    currency: z.string(),
    base: Rates.optional(),
    tiers: z.array(z.object({ above_input_tokens: z.number(), rates: Rates })).optional(),
  }),
});
const Directory = z.object({
  companies: z.array(z.object({ id: z.string(), name: z.string(), model_count: z.number() })),
  items: z.array(Offer),
  source: z.literal("models.dev"),
  source_url: z.literal("https://models.dev/api.json"),
});
const BatchResult = z.object({
  connection_id: z.string(),
  items: z.array(z.object({
    id: z.string(),
    model: z.string(),
    adapter: Adapter,
    status: z.enum(["created", "existing"]),
  })),
});

type Adapter = z.infer<typeof Adapter>;
type Operation = z.infer<typeof Operation>;
type Offer = z.infer<typeof Offer>;
type DraftRow = {
  key: string;
  model: string;
  adapter: Adapter | "";
  operations: Operation[];
  streamingOperations: Operation[];
  offer?: Offer;
};
type BatchResult = z.infer<typeof BatchResult>;

const maxModels = 200;
const fieldStyle = "flex min-w-0 flex-col gap-1.5 text-sm font-medium";
const checkboxStyle = "size-4 shrink-0 accent-brand-emphasis";
const adapterNames: Record<Adapter, string> = {
  openai: "OpenAI",
  anthropic: "Anthropic",
  gemini: "Gemini",
  elevenlabs: "ElevenLabs",
  openrouter: "OpenRouter",
};
const operationNames: Record<Operation, string> = {
  chat: "对话", responses: "Responses", messages: "Messages", embedding: "向量",
  image_generation: "图片生成", image_edit: "图片编辑", speech: "语音生成",
  transcription: "语音转写", video_generation: "视频生成",
};
const allOperations = modelOperations.filter(operation => operation !== "messages");
const permittedOperations: Record<Adapter, readonly Operation[]> = {
  openai: allOperations,
  anthropic: ["chat", "responses"],
  gemini: allOperations,
  elevenlabs: ["speech", "transcription"],
  openrouter: ["chat", "responses", "embedding", "speech", "transcription"],
};
const streamableOperations: Record<Adapter, readonly Operation[]> = {
  openai: ["chat", "responses", "image_generation", "image_edit", "speech", "transcription"],
  anthropic: ["chat", "responses"],
  gemini: ["chat", "responses", "speech", "transcription"],
  elevenlabs: ["speech"],
  openrouter: ["chat", "responses"],
};

function permittedCapabilities(adapter: Adapter | "", operations: Operation[], streamingOperations: Operation[]) {
  if (!adapter) return { operations: [], streamingOperations: [] };
  const supported = operations.filter(operation => permittedOperations[adapter].includes(operation));
  return {
    operations: supported,
    streamingOperations: streamingOperations.filter(operation => supported.includes(operation) && streamableOperations[adapter].includes(operation)),
  };
}

const modalityNames: Record<string, string> = {
  text: "文本", image: "图片", audio: "音频", video: "视频", pdf: "PDF", embedding: "向量",
};
const rateNames: Record<string, string> = {
  input: "输入", output: "输出", cache_read: "缓存读取", cache_write: "缓存写入",
  input_audio: "音频输入", output_audio: "音频输出", reasoning: "推理",
};

function referenceKey(offer: Offer) {
  return JSON.stringify([offer.provider, offer.id]);
}

function offerLabel(offer: Offer) {
  return `${offer.provider_name} · ${offer.name}`;
}

export function SupplierModelSetup({ operatorID }: { operatorID: string }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  return open
    ? <SupplierModelSetupForm key={operatorID} operatorID={operatorID} close={() => setOpen(false)} />
    : <div className="mb-5">
      <Button type="button" onClick={() => setOpen(true)}>
        <Plus size={16} aria-hidden />{t("接入供应商模型")}
      </Button>
    </div>;
}

function SupplierModelSetupForm({ operatorID, close }: { operatorID: string; close: () => void }) {
  const { t } = useI18n();
  const base = `/api/v1/operators/${encodeURIComponent(operatorID)}`;
  const connectionsPath = base + "/supplier-connections";
  const batchPath = base + "/supplier-model-batches";
  const cache = useQueryClient();
  const connections = useQuery({
    queryKey: ["supplier-connections", connectionsPath],
    queryFn: ({ signal }) => request(connectionsPath, SupplierConnectionListSchema, { signal }),
  });
  const command = useModelSetupCommand();
  const [connectionID, setConnectionID] = useState("");
  const [expectedVersion, setExpectedVersion] = useState<number>();
  const [name, setName] = useState("");
  const [address, setAddress] = useState("");
  const [apiKey, setAPIKey] = useState("");
  const [rows, setRows] = useState<DraftRow[]>([]);
  const [result, setResult] = useState<BatchResult>();
  const keyHelp = useId();
  const manualCounter = useRef(0);
  const existing = connections.data?.items.find(connection => connection.id === connectionID);
  const defaultAdapter: Adapter | "" = Adapter.safeParse(existing?.adapter).data || "";
  const selected = new Set(rows.map(row => row.key));
  const completeRows = rows.every(row => row.model.trim() && row.adapter && row.operations.length > 0);
  const upstreams = new Set(rows.map(row => JSON.stringify([row.adapter, row.model.trim()])));
  const duplicates = completeRows && upstreams.size !== rows.length;

  function chooseConnection(id: string) {
    const connection = connections.data?.items.find(item => item.id === id);
    setConnectionID(id);
    setExpectedVersion(connection?.version);
    setName(connection?.name || "");
    setAddress(connection?.base_url || "");
    setAPIKey("");
    setResult(undefined);
  }

  function chooseOffers(offers: Offer[], checked: boolean) {
    const keys = new Set(offers.map(referenceKey));
    setRows(old => {
      if (!checked) return old.filter(row => !keys.has(row.key));
      const picked = new Set(old.map(row => row.key));
      const additions = offers.filter(offer => !picked.has(referenceKey(offer)));
      if (old.length + additions.length > maxModels) return old;
      return [...old, ...additions.map((offer): DraftRow => {
        const adapter = offer.adapter || defaultAdapter;
        const capabilities = permittedCapabilities(adapter, offer.operations, offer.streaming_operations);
        return { key: referenceKey(offer), model: offer.id, adapter, ...capabilities, offer };
      })];
    });
  }

  function addManualModel() {
    const key = `manual:${++manualCounter.current}`;
    setRows(old => old.length < maxModels
      ? [...old, { key, model: "", adapter: defaultAdapter, operations: [], streamingOperations: [] }]
      : old);
  }

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!rows.length || !completeRows || duplicates || command.busy) return;
    const attached = !!existing?.base_url;
    const reply = await command.post(batchPath, BatchResult, {
      connection_id: existing?.id,
      expected_version: expectedVersion ?? existing?.version,
      name: !attached || existing.name !== name.trim() ? name.trim() : undefined,
      base_url: attached ? undefined : address.trim(),
      api_key: apiKey.trim() || undefined,
      adapter: defaultAdapter || rows[0].adapter,
      models: rows.map(row => ({
        reference_provider: row.offer?.provider,
        reference_model: row.offer?.id,
        model: row.model.trim(),
        adapter: row.adapter,
        operations: row.operations,
        streaming_operations: row.streamingOperations.length ? row.streamingOperations : undefined,
      })),
    });
    if (!reply) return;
    setResult(reply);
    setRows([]);
    setAPIKey("");
    setConnectionID(reply.connection_id);
    setExpectedVersion(undefined);
    refreshCommandQueries(cache, batchPath, window.location.pathname);
  }

  return <Card className="mb-6 space-y-5 border-brand/30">
    <header className="flex items-center justify-between gap-3">
      <h2 className="text-xl font-semibold">{t("接入供应商模型")}</h2>
      <Button type="button" size="sm" variant="ghost" disabled={command.busy} onClick={close}>{t("关闭")}</Button>
    </header>
    <form onSubmit={save} className="space-y-6">
      <fieldset disabled={command.busy} className="space-y-6">
        <section className="space-y-3" aria-label={t("供应商连接")}>
          <div className="grid gap-3 md:grid-cols-2">
            <label className={fieldStyle}>
              {t("已保存的连接")}
              <select className={selectStyle} value={connectionID} onChange={event => chooseConnection(event.target.value)}>
                <option value="">{t("新建连接")}</option>
                {connections.data?.items.map(connection => <option key={connection.id} value={connection.id} disabled={!connection.enabled}>{connection.name}</option>)}
              </select>
            </label>
            <label className={fieldStyle}>
              {t("连接名称")}
              <Input value={name} onChange={event => setName(event.target.value)} required />
            </label>
            <label className={fieldStyle}>
              API Base URL
              <Input type="text" inputMode="url" value={address} onChange={event => setAddress(event.target.value)}
                readOnly={!!existing?.base_url} required placeholder="https://provider.example/v1" />
            </label>
            <div className="space-y-1">
              <label className={fieldStyle}>
                {t("API 密钥")}
                <Input type="password" autoComplete="new-password" value={apiKey} maxLength={4096}
                  onChange={event => setAPIKey(event.target.value)} required={!connectionID}
                  aria-describedby={connectionID ? keyHelp : undefined} />
              </label>
              {connectionID && <p id={keyHelp} className="text-xs text-ink-mute">{t("密钥为空时保留已保存的密钥。")}</p>}
            </div>
          </div>
          {connections.isError && <ErrorPanel compact error={connections.error} retry={() => void connections.refetch()} />}
        </section>
        <DirectoryBrowser base={base} selected={selected} choose={chooseOffers} />
        <section className="space-y-3" aria-label={t("已选模型")}>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-sm font-semibold">{t("已选择 {count} 个模型", { count: rows.length })}</h3>
            <Button type="button" size="sm" variant="outline" disabled={rows.length >= maxModels} onClick={addManualModel}>
              <Plus size={15} aria-hidden />{t("手动添加模型")}
            </Button>
          </div>
          {rows.map(row => <ChosenModel key={row.key} row={row}
            edit={patch => setRows(old => old.map(item => item.key === row.key ? { ...item, ...patch } : item))}
            remove={() => setRows(old => old.filter(item => item.key !== row.key))} />)}
          {rows.length > 0 && !completeRows &&
            <p className="text-xs text-ink-mute">{t("请填写每行的上游模型 ID，并确认协议和调用能力。")}</p>}
          {duplicates && <p role="alert" className="text-sm text-danger">{t("同一接口协议下的上游模型 ID 不能重复。")}</p>}
        </section>
        <div className="flex flex-wrap items-center gap-3">
          <Button type="submit" disabled={!!connectionID && !existing || !rows.length || !completeRows || duplicates}>
            {command.busy ? t("正在保存…") : t("保存供应商模型")}
          </Button>
          {rows.length >= maxModels && <span className="text-xs text-ink-mute">{t("每次最多接入 {count} 个模型。", { count: maxModels })}</span>}
        </div>
      </fieldset>
      {!!command.error && <ErrorPanel compact error={command.error} />}
      {result && <div className="rounded-control border border-hairline bg-canvas px-4 py-3 text-sm" role="status">
        <p className="font-medium">{t("供应商模型已保存")}</p>
        <ul className="mt-2 space-y-1 text-ink-secondary">
          {result.items.map(item => <li key={item.id}>
            {item.model} · {adapterNames[item.adapter]} · {t(item.status === "created" ? "已创建" : "已存在")}
          </li>)}
        </ul>
      </div>}
    </form>
  </Card>;
}

function DirectoryBrowser({ base, selected, choose }: {
  base: string; selected: Set<string>; choose: (offers: Offer[], checked: boolean) => void;
}) {
  const { t } = useI18n();
  const directory = useQuery({
    queryKey: ["supplier-model-directory", base],
    queryFn: ({ signal }) => request(base + "/supplier-model-directory", Directory, { signal }),
  });
  const [search, setSearch] = useState("");
  const [companies, setCompanies] = useState(new Set<string>());
  const query = search.trim().toLowerCase();
  const byCompany = new Map<string, Offer[]>();
  const browsing = query !== "" || companies.size > 0;
  for (const offer of browsing ? directory.data?.items || [] : []) {
    if (companies.size > 0 && !companies.has(offer.provider)) continue;
    const terms = [offer.name, offer.id, offer.canonical_id, offer.provider, offer.provider_name, ...(offer.aliases || [])];
    if (query && !terms.some(term => term?.toLowerCase().includes(query))) continue;
    const matching = byCompany.get(offer.provider) || [];
    matching.push(offer);
    byCompany.set(offer.provider, matching);
  }
  return <section className="space-y-3" aria-label={t("原厂模型目录")}>
    <div className="flex items-baseline justify-between gap-3">
      <h3 className="text-sm font-semibold">{t("原厂模型目录")}</h3>
      {directory.data && <a href={directory.data.source_url} target="_blank" rel="noreferrer"
        className="text-xs text-brand-emphasis underline">{directory.data.source}</a>}
    </div>
    {directory.isPending && <Loading />}
    {directory.isError && <ErrorPanel compact error={directory.error} retry={() => void directory.refetch()} />}
    {directory.data && <div className="grid gap-3 lg:grid-cols-[minmax(11rem,1fr)_minmax(0,3fr)]">
      <fieldset className="max-h-52 space-y-1 overflow-y-auto rounded-control border border-hairline px-3 pb-2 lg:max-h-80">
        <legend className="px-1 text-xs font-semibold">{t("公司")}</legend>
        {directory.data.companies.map(company => <label key={company.id} className="flex min-w-0 items-center gap-2 py-1 text-sm">
          <input type="checkbox" className={checkboxStyle} checked={companies.has(company.id)}
            onChange={event => setCompanies(old => {
              const next = new Set(old);
              if (event.target.checked) next.add(company.id);
              else next.delete(company.id);
              return next;
            })} />
          <span className="min-w-0 flex-1 break-words">{company.name}</span>
          <span className="text-xs tabular-nums text-ink-mute">{company.model_count}</span>
        </label>)}
      </fieldset>
      <div className="min-w-0 space-y-2">
        <label className="relative block">
          <Search size={15} className="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-ink-mute" aria-hidden />
          <Input type="search" aria-label={t("搜索公司或模型")} placeholder={t("搜索公司、模型名称或 ID")}
            className="pl-9" maxLength={200} value={search} onChange={event => setSearch(event.target.value)} />
        </label>
        <div className="max-h-[21rem] overflow-y-auto rounded-control border border-hairline">
          {byCompany.size === 0 && <p className="p-3 text-sm text-ink-mute">{
            t(directory.data.items.length === 0 ? "目录暂无模型" : query || companies.size ? "没有匹配的模型" : "选择公司或搜索模型")
          }</p>}
          {Array.from(byCompany, ([id, offers]) => {
            const all = offers.every(offer => selected.has(referenceKey(offer)));
            const unselectedCount = offers.filter(offer => !selected.has(referenceKey(offer))).length;
            return <div key={id}>
              <label className="flex items-center gap-2 border-b border-hairline bg-canvas px-3 py-2 text-sm font-semibold">
                <input type="checkbox" className={checkboxStyle} checked={all}
                  aria-label={t("全选 {company} 当前模型", { company: offers[0].provider_name })}
                  disabled={!all && selected.size + unselectedCount > maxModels}
                  onChange={event => choose(offers, event.target.checked)} />
                {offers[0].provider_name}
              </label>
              {offers.map(offer => {
                const key = referenceKey(offer);
                return <label key={key} className="flex cursor-pointer items-start gap-2 border-b border-hairline px-3 py-2.5 last:border-b-0">
                  <input type="checkbox" className={`${checkboxStyle} mt-0.5`} checked={selected.has(key)}
                    aria-label={offerLabel(offer)} disabled={selected.size >= maxModels && !selected.has(key)}
                    onChange={event => choose([offer], event.target.checked)} />
                  <span className="min-w-0 flex-1 space-y-1">
                    <span className="block break-words text-sm font-medium">{offer.name}</span>
                    <code className="block break-all text-xs text-ink-mute">{offer.id}</code>
                    <OfferDetails offer={offer} />
                  </span>
                </label>;
              })}
            </div>;
          })}
        </div>
      </div>
    </div>}
  </section>;
}

function OfferDetails({ offer }: { offer: Offer }) {
  const { locale, t } = useI18n();
  const modalities = (items: string[]) => items.map(item => t(modalityNames[item] || item)).join(" / ");
  const rates = (values: Record<string, string>) => Object.entries(values)
    .map(([key, amount]) => `${t(rateNames[key] || key)} ${amount}`).join(" · ");
  return <>
    <span className="flex flex-wrap gap-x-3 gap-y-1 text-xs text-ink-secondary">
      {offer.adapter && <span>{t("建议协议 {protocol}", { protocol: adapterNames[offer.adapter] })}</span>}
      {offer.operations.length > 0 && <span>{t("建议能力 {operations}", { operations: offer.operations.map(op => t(operationNames[op])).join(" / ") })}</span>}
      {offer.input_modalities.length > 0 && <span>{t("输入模态 {modalities}", { modalities: modalities(offer.input_modalities) })}</span>}
      {offer.output_modalities.length > 0 && <span>{t("输出模态 {modalities}", { modalities: modalities(offer.output_modalities) })}</span>}
      {offer.limits.context > 0 && <span>{t("上下文 {tokens} Token", { tokens: Intl.NumberFormat(locale).format(offer.limits.context) })}</span>}
    </span>
    <span className="block text-xs leading-5 text-ink-mute">
      {offer.pricing.base && Object.keys(offer.pricing.base).length > 0
        ? <>{rates(offer.pricing.base)} · {t("{currency} / 百万 Token", { currency: offer.pricing.currency })}</>
        : t("暂无原厂参考价格")}
    </span>
    {offer.pricing.tiers?.map(tier => <span key={tier.above_input_tokens} className="block text-xs leading-5 text-ink-mute">
      {t("超过 {tokens} 输入 Token", { tokens: Intl.NumberFormat(locale).format(tier.above_input_tokens) })} · {rates(tier.rates)} · {t("{currency} / 百万 Token", { currency: offer.pricing.currency })}
    </span>)}
  </>;
}

function ChosenModel({ row, edit, remove }: { row: DraftRow; edit: (patch: Partial<DraftRow>) => void; remove: () => void }) {
  const { t } = useI18n();
  const adapter = row.adapter;
  return <fieldset className="space-y-3 rounded-control border border-hairline px-3 pb-3">
    <legend className="max-w-full break-words px-1 text-xs font-medium text-ink-secondary">
      {row.offer ? offerLabel(row.offer) : t("手动模型")}
    </legend>
    <div className="grid gap-3 sm:grid-cols-[minmax(0,2fr)_minmax(0,1fr)_auto] sm:items-end">
      <label className={fieldStyle}>
        {t("上游模型 ID")}
        <Input value={row.model} maxLength={300} onChange={event => edit({ model: event.target.value })} required />
      </label>
      <label className={fieldStyle}>
        {t("接口协议")}
        <select className={selectStyle} required value={row.adapter} onChange={event => {
          const adapter = Adapter.safeParse(event.target.value).data || "";
          const capabilities = !row.adapter && row.offer
            ? permittedCapabilities(adapter, row.offer.operations, row.offer.streaming_operations)
            : permittedCapabilities(adapter, row.operations, row.streamingOperations);
          edit({ adapter, ...capabilities });
        }}>
          <option value="" disabled>{t("请选择")}</option>
          {adapters.map(adapter => <option key={adapter} value={adapter}>{adapterNames[adapter]}</option>)}
        </select>
      </label>
      <Button type="button" variant="ghost" className="justify-self-start" onClick={remove}>{t("移除模型")}</Button>
    </div>
    {adapter && <fieldset className="flex flex-wrap gap-x-4 gap-y-2">
      <legend className="mb-2 text-sm font-medium">{t("调用能力")}</legend>
      {permittedOperations[adapter].map(operation => {
        const selected = row.operations.includes(operation);
        const label = t(operationNames[operation]);
        return <div key={operation} className="space-y-1">
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" className={checkboxStyle} checked={selected} onChange={event => edit(event.target.checked
              ? { operations: [...row.operations, operation] }
              : {
                operations: row.operations.filter(op => op !== operation),
                streamingOperations: row.streamingOperations.filter(op => op !== operation),
              })} />
            {label}
          </label>
          {selected && streamableOperations[adapter].includes(operation) &&
            <label className="ml-5 flex items-center gap-1.5 text-xs text-ink-secondary">
              <input type="checkbox" className={checkboxStyle} checked={row.streamingOperations.includes(operation)}
                aria-label={t("{ability}支持流式输出", { ability: label })}
                onChange={event => edit({ streamingOperations: event.target.checked
                  ? [...row.streamingOperations, operation] : row.streamingOperations.filter(op => op !== operation) })} />
              {t("支持流式输出")}
            </label>}
        </div>;
      })}
    </fieldset>}
  </fieldset>;
}
