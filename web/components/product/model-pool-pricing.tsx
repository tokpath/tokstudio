"use client";

import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { APIError, request } from "@/lib/api-client";
import { CommandResultSchema, Decimal, ResourcePageSchema, type Entity, type JSONValue, type Operation } from "@/lib/contracts";
import { compareDecimal, previewDecimal } from "@/lib/decimal";
import { localizeNumberText } from "@/lib/i18n";
import { ModelPoolSchema, PoolModelPriceSummarySchema, type ModelPool, type PoolPriceTarget, type PricingPool } from "@/lib/model-pool-contracts";
import { ModelPricingForm } from "./model-pricing-form";
import { modelPriceBooks, priceTargetID, pricingObject, records } from "./model-pricing-config";
import { PriceRates, PriceRateUnit } from "./pricing-cards";
import { pricingRefetchInterval } from "./pricing-refresh";
import { ChecklistChoice } from "./reference-checklist";
import type { resourceViewerKey } from "./resource-page-query";
import { ErrorPanel, Loading, Notice, When, useCommand } from "./shared";
import { billingLabel } from "@/lib/model-billing";

function operatorPath(operatorID: string) {
  return `/api/v1/operators/${encodeURIComponent(operatorID)}`;
}

function effectiveTime(value: string) {
  if (!value) return undefined;
  const time = new Date(value);
  return Number.isNaN(time.getTime()) ? undefined : time.toISOString();
}

function EffectiveTimeControl({ value, change, required, immediateHint = "留空时，保存后立即生效。" }: {
  value: string; change: (next: string) => void; required: boolean; immediateHint?: string;
}) {
  const { t } = useI18n();
  return <label className="block max-w-xs text-sm font-medium">{t("生效时间")}
    <Input className="mt-2" type="datetime-local" value={value} onChange={event => change(event.target.value)} required={required} />
    <span className="mt-2 block text-xs font-normal text-ink-mute">{t(required ? "建议预留五分钟发送通知。" : immediateHint)}</span>
  </label>;
}

function CommandFeedback({ command, configuredLabel }: { command: { error: unknown; result?: { status?: string } | null; unresolved: boolean }; configuredLabel?: string }) {
  const { t } = useI18n();
  return <>{!!command.error && <ErrorPanel error={command.error} />}
    {command.unresolved && <Notice>{t("操作结果待核实，配置已锁定，再次提交会重试原请求。")}</Notice>}
    {!!command.result && <div role="status"><Notice>{t(command.result.status === "announced" ? "生效计划已保存" : command.result.status === "unchanged" ? "所选项目已是目标状态，或已有对应的生效计划。" : command.result.status === "configured" && configuredLabel ? configuredLabel : "操作已完成")}</Notice></div>}
  </>;
}

function usePanelCommand(path: string, onBlockedChange: (blocked: boolean) => void) {
  const command = useCommand(path, CommandResultSchema);
  const locked = command.busy || command.unresolved;
  useEffect(() => { onBlockedChange(locked); return () => onBlockedChange(false); }, [locked, onBlockedChange]);
  return { command, locked };
}

const pendingPoolPriceLabels = {
  capabilities: "待配置模型能力",
  official: "缺少可用的官方参考价",
  procurement: "缺少可用的上级采购价",
} as const;

export function PoolModelPriceSummary({ row }: { row: Entity }) {
  const { t, locale } = useI18n();
  const result = PoolModelPriceSummarySchema.safeParse(row.values.price_summary);
  if (!result.success) return null;
  const { status, components, context_tiered: tiered, pending_pool_price: pending } = result.data;
  if (status === "missing" && pending) return <p className="mt-1 text-xs text-hold">
    {t("跟随池倍率 × {multiplier}", { multiplier: pending.multiplier })} · {t(pendingPoolPriceLabels[pending.reason])}
  </p>;
  const label = { inherited: "继承池价格", override: "模型独立价格", promotion: "限时促销价", missing: "尚未定价" }[status];
  const groups = new Map<string, typeof components>();
  for (const item of components) {
    const key = `${item.per}:${item.unit}`;
    groups.set(key, [...(groups.get(key) ?? []), item]);
  }
  return <div className="mt-1 space-y-1 text-xs">
    <p className={status === "inherited" && !tiered ? "sr-only" : status === "missing" ? "text-hold" : "text-ink-secondary"}>
      <span className={status === "inherited" ? "sr-only" : undefined}>{t(label)}</span>
      {tiered && <>{status !== "inherited" && " · "}{t("基础单价")}</>}
    </p>
    {!!groups.size && <ul className="space-y-0.5">
      {[...groups].map(([key, items]) => <li key={key} className="flex flex-wrap items-baseline gap-x-3 gap-y-0.5 text-ink-secondary">
        {items.map(({ component, label, amount_atg }) => <span key={component} className="inline-flex items-baseline gap-x-1">
          <span>{component === "input" ? t("输入") : component === "output" ? t("输出") : component === "cache" ? t("缓存读取") : billingLabel(label, t, component)}</span>
          <span title={amount_atg} className="font-medium tabular-nums text-ink">{localizeNumberText(previewDecimal(amount_atg), locale)}</span>
        </span>)}
        <span className="text-ink-mute">{items[0].unit === "token" && items[0].per === "1000000" ? t("{currency} / 百万 Token", { currency: "ATG" }) : <>ATG<PriceRateUnit per={items[0].per} unit={items[0].unit} /></>}</span>
      </li>)}
    </ul>}
  </div>;
}

export function PoolPriceInheritanceNote({ rows }: { rows: Entity[] }) {
  const { t } = useI18n();
  if (!rows.some(row => pricingObject(row.values.price_summary).status === "inherited")) return null;
  return <p className="text-xs text-ink-secondary">{t("默认跟随池价格")}</p>;
}

function PoolTargetList({ targets, selected, onSelect, onClear, children }: {
  targets: PoolPriceTarget[]; selected: ReadonlySet<string>; onSelect: (targets: PoolPriceTarget[]) => void;
  onClear: () => void; children: (target: PoolPriceTarget) => ReactNode;
}) {
  const { t } = useI18n();
  const [search, setSearch] = useState("");
  const query = search.trim().toLowerCase();
  const visible = targets.filter(target => !target.buyer_id || target.name.toLowerCase().includes(query) || target.buyer_id.toLowerCase().includes(query));
  const addable = visible.filter(target => (!query || !!target.buyer_id) && !selected.has(target.buyer_id || ""));
  return <div className="space-y-2">
    {targets.some(target => target.buyer_id) && <Input className="max-w-xs" type="search" aria-label={t("搜索直属下级")} placeholder={t("搜索直属下级")} value={search} onChange={event => setSearch(event.target.value)} />}
    {!!targets.length && <div className="flex flex-wrap gap-1">
      {targets.length > 1 && <Button type="button" variant="ghost" size="sm" disabled={!addable.length || selected.size + addable.length > 200} onClick={() => onSelect(addable)}>{t("全选当前结果")}</Button>}
      <Button type="button" variant="ghost" size="sm" disabled={!selected.size} onClick={onClear}>{t("清除选择")}</Button>
    </div>}
    <div className="max-h-72 divide-y divide-hairline overflow-y-auto">{visible.map(children)}</div>
    {!visible.length && <p className="text-sm text-ink-mute">{t(search ? "未找到匹配的直属下级" : "暂无直属下级")}</p>}
  </div>;
}

export function ModelPoolPricingForm({ operatorID, pool, allowDownstream, officialBasis = false, onBlockedChange }: { operatorID: string; pool: PricingPool; allowDownstream: boolean; officialBasis?: boolean; onBlockedChange: (blocked: boolean) => void }) {
  const { t } = useI18n();
  const base = operatorPath(operatorID);
  const [current] = useState(() => ({ version: pool.version, targets: pool.targets ?? [], priced: pool.has_current_inherited_price }));
  const available = [{ name: t("客户零售价"), multiplier: current.targets.find(target => !target.buyer_id)?.multiplier ?? "1", buyer_id: "" },
    ...(allowDownstream ? current.targets.filter(target => target.buyer_id) : [])];
  const [selected, setSelected] = useState(new Set([""]));
  const [sharedDraft, setSharedDraft] = useState<string>();
  const [customize, setCustomize] = useState(false);
  const [individual, setIndividual] = useState<Record<string, string>>({});
  const [time, setTime] = useState("");
  const { command, locked } = usePanelCommand(`${base}/pricing`, onBlockedChange);
  const targets = available.filter(target => selected.has(target.buyer_id || ""));
  const sameMultipliers = targets.length > 0 && targets.every(target => compareDecimal(target.multiplier, targets[0].multiplier) === 0);
  const multiplier = sharedDraft ?? (sameMultipliers ? targets[0].multiplier : "");
  const individualMode = customize && targets.length > 1;
  const targetMultiplier = (target: PoolPriceTarget) => individualMode ? individual[target.buyer_id || ""] || multiplier || target.multiplier : multiplier;
  const positive = (value: string) => Decimal.safeParse(value).success && compareDecimal(value, "0") > 0;
  const invalid = targets.some(target => !positive(targetMultiplier(target)));
  const changed = !invalid && targets.some(target => compareDecimal(targetMultiplier(target), target.multiplier) !== 0);
  const requiresTime = changed && current.priced || command.error instanceof APIError && command.error.code === "effective_time_required";
  const chosen = effectiveTime(time);
  function submit(event: FormEvent) {
    event.preventDefault();
    if (command.unresolved) { void command.run(undefined); return; }
    if (locked || invalid || !targets.length || command.result || requiresTime && !chosen) return;
    void command.run({ configuration: {
      action: "pool_pricing", pool_id: pool.id, expected_version: current.version,
      targets: targets.map(target => ({ ...(target.buyer_id && { buyer_id: target.buyer_id }), multiplier: targetMultiplier(target) })),
      effective_at: chosen,
    } });
  }
  return <form onSubmit={submit} className="space-y-4">
    <fieldset disabled={locked || !!command.result} className="space-y-4">
      <legend className="sr-only">{t("设置池倍率")}</legend>
      <p className="text-sm text-ink-secondary">{t(officialBasis ? "以官方参考价为基准" : "以向上级采购该模型的单价为基准")}</p>
      <PoolTargetList targets={available} selected={selected} onSelect={matching => setSelected(previous => new Set([...previous, ...matching.map(target => target.buyer_id || "")]))}
        onClear={() => { setSelected(new Set()); setSharedDraft(undefined); setIndividual({}); setCustomize(false); }}>{target => {
        const id = target.buyer_id || "";
        return <ChecklistChoice key={id || "retail"} row label={target.name} detail={`× ${target.multiplier}`} checked={selected.has(id)}
          disabled={!selected.has(id) && selected.size >= 200} onChange={checked => setSelected(previous => {
            const next = new Set(previous);
            if (checked) next.add(id); else next.delete(id);
            return next;
          })} />;
      }}</PoolTargetList>
      <label className="block max-w-xs text-sm font-medium">{t("共用倍率")}
        <Input className="mt-2" required={!individualMode} inputMode="decimal" value={multiplier} onChange={event => setSharedDraft(event.target.value)} />
      </label>
      {targets.length > 1 && <ChecklistChoice row label={t("分别调整倍率")} checked={customize} onChange={setCustomize} />}
      {individualMode && <div className="grid gap-3 sm:grid-cols-2">{targets.map(target => {
        const id = target.buyer_id || "";
        return <label key={id || "retail"} className="block min-w-0 break-words text-sm font-medium">
          {t("{target} 的倍率", { target: target.name })}
          <Input className="mt-2" inputMode="decimal" placeholder={multiplier || target.multiplier} value={individual[id] ?? ""} onChange={event => setIndividual(previous => ({ ...previous, [id]: event.target.value }))} />
        </label>;
      })}</div>}
      {invalid && (!!multiplier || individualMode) && <p role="alert" className="text-sm text-danger">{t("倍率必须是大于零的小数。")}</p>}
      <EffectiveTimeControl value={time} change={setTime} required={requiresTime} />
    </fieldset>
    <CommandFeedback command={command} />
    {!command.result && <Button type="submit" disabled={command.busy || !command.unresolved && (invalid || !targets.length || requiresTime && !chosen)}>{t(command.unresolved ? "重试本次操作" : "保存池倍率")}</Button>}
  </form>;
}

export function ModelPoolFlagForm({ operatorID, pool, mode, onBlockedChange }: { operatorID: string; pool: ModelPool | PricingPool; mode: "listing" | "authorization"; onBlockedChange: (blocked: boolean) => void }) {
  return mode === "authorization" ? <PoolAuthorizationForm operatorID={operatorID} pool={pool} onBlockedChange={onBlockedChange} /> :
    <PoolListingForm operatorID={operatorID} pool={pool} onBlockedChange={onBlockedChange} />;
}

function PoolAuthorizationForm({ operatorID, pool, onBlockedChange }: { operatorID: string; pool: PricingPool; onBlockedChange: (blocked: boolean) => void }) {
  const { t } = useI18n();
  const buyers = (pool.targets ?? []).filter(target => target.buyer_id && target.authorization_version !== undefined);
  const [selected, setSelected] = useState<Record<string, number>>({});
  const [time, setTime] = useState("");
  const { command, locked } = usePanelCommand(`${operatorPath(operatorID)}/pricing`, onBlockedChange);
  const picked = buyers.filter(target => selected[target.buyer_id!] !== undefined);
  const affected = (enabled: boolean) => picked.filter(target => target.authorization_enabled !== enabled ||
    typeof target.authorization_pending_enabled === "boolean" && target.authorization_pending_enabled !== enabled);
  const grant = affected(true), revoke = affected(false);
  const needsTime = (targets: PoolPriceTarget[], enabled: boolean) => targets.some(target =>
    !enabled || (target.authorization_version ?? 0) > 0 || typeof target.authorization_pending_enabled === "boolean");
  const grantNeedsTime = needsTime(grant, true), revokeNeedsTime = needsTime(revoke, false);
  const chosen = effectiveTime(time);
  function submit(event: FormEvent) {
    event.preventDefault();
    if (command.unresolved) { void command.run(undefined); return; }
    const action = (event.nativeEvent as SubmitEvent).submitter?.getAttribute("value");
    if (locked || command.result || action !== "grant" && action !== "revoke") return;
    const enabled = action === "grant";
    if (!affected(enabled).length || needsTime(affected(enabled), enabled) && !chosen) return;
    void command.run({ configuration: { action: "pool_authorization_batch", enabled, effective_at: chosen,
      targets: picked.map(target => ({ pool_id: pool.id, buyer_id: target.buyer_id, expected_version: selected[target.buyer_id!] })) } });
  }
  return <form className="space-y-4" onSubmit={submit}>
    <fieldset disabled={locked || !!command.result} className="space-y-4">
      <legend className="sr-only">{t("整池授权 / 撤销")}</legend>
      <PoolTargetList targets={buyers} selected={new Set(Object.keys(selected))}
        onSelect={matching => setSelected(previous => ({ ...previous, ...Object.fromEntries(matching.map(target => [target.buyer_id!, target.authorization_version!])) }))}
        onClear={() => { setSelected({}); setTime(""); }}>{target => {
        const id = target.buyer_id!;
        const version = target.authorization_version;
        return <ChecklistChoice key={id} row label={target.name} checked={selected[id] !== undefined}
          disabled={version === undefined || selected[id] === undefined && picked.length >= 200}
          detail={<>{t(target.authorization_enabled ? "已授权" : "尚未授权")}{target.authorization_effective_at && typeof target.authorization_pending_enabled === "boolean" &&
            <> · {t(target.authorization_pending_enabled ? "授权待生效" : "撤销待生效")} <When value={target.authorization_effective_at} /></>}</>}
          onChange={checked => setSelected(previous => {
            const next = { ...previous };
            if (checked && version !== undefined) next[id] = version; else delete next[id];
            return next;
          })} />;
      }}</PoolTargetList>
      {!!picked.length && <EffectiveTimeControl value={time} change={setTime} required={grantNeedsTime || revokeNeedsTime && !grant.length} />}
      {revokeNeedsTime && !!grant.length && !grantNeedsTime && <p className="text-xs text-ink-mute">{t("撤销授权须选择生效时间。")}</p>}
    </fieldset>
    <CommandFeedback command={command} />
    {command.unresolved ? <Button type="submit" disabled={command.busy}>{t("重试本次操作")}</Button> : !command.result &&
      <div className="flex flex-wrap gap-2">
        <Button type="submit" value="grant" disabled={locked || !grant.length || grantNeedsTime && !chosen}>{t("授权选中下级")}</Button>
        <Button type="submit" value="revoke" variant="outline" disabled={locked || !revoke.length || revokeNeedsTime && !chosen}>{t("撤销选中授权")}</Button>
      </div>}
  </form>;
}

function PoolListingForm({ operatorID, pool, onBlockedChange }: { operatorID: string; pool: ModelPool; onBlockedChange: (blocked: boolean) => void }) {
  const { t } = useI18n();
  const path = `${operatorPath(operatorID)}/model-pools/${encodeURIComponent(pool.id)}`;
  const saved = useQuery({
    queryKey: ["model-pools", path], queryFn: ({ signal }) => request(path, ModelPoolSchema, { signal }),
    refetchOnMount: "always",
    refetchInterval: query => {
      const plan = query.state.data;
      if (typeof plan?.listing_pending_enabled !== "boolean" || !plan.listing_effective_at) return false;
      const wait = Date.parse(plan.listing_effective_at) - Date.now();
      return Number.isFinite(wait) ? Math.max(3000, Math.min(wait, 2_147_483_647)) : false;
    },
  });
  const version = saved.data?.listing_version;
  const listed = saved.data?.listing_enabled;
  const pending = saved.data?.listing_pending_enabled;
  const planTime = saved.data?.listing_effective_at;
  const hasPlan = typeof pending === "boolean";
  const rescheduling = hasPlan && pending !== listed;
  const keepLabel = listed ? "保持上架" : "保持未上架";
  const changeLabel = rescheduling ? (listed ? "调整下架时间" : "调整上架时间") : (listed ? "下架模型池" : "上架模型池");
  const [draft, setDraft] = useState<{ state: string; value: string }>();
  const state = JSON.stringify([version, listed, pending, planTime]);
  const time = draft?.state === state ? draft.value : "";
  const effective = effectiveTime(time);
  const { command, locked } = usePanelCommand(`${path}/listing`, onBlockedChange);
  const requiresTime = version !== 0 || listed === true || hasPlan;
  const repeatedSchedule = rescheduling && effective && planTime && Date.parse(effective) === Date.parse(planTime);
  const conflict = command.error instanceof APIError && command.error.code === "version_conflict";
  const ready = saved.isSuccess && !saved.isFetching && typeof listed === "boolean" && version !== undefined;

  function submit(event: FormEvent) {
    event.preventDefault();
    if (command.unresolved) { void command.run(undefined); return; }
    const keep = (event.nativeEvent as SubmitEvent).submitter?.getAttribute("value") === "keep";
    if (!ready || locked || conflict || command.result || requiresTime && !effective || (keep ? !rescheduling : repeatedSchedule)) return;
    void command.run({ enabled: keep ? listed : !listed, expected_version: version, effective_at: effective });
  }
  async function reload() {
    const fresh = await saved.refetch();
    if (fresh.isSuccess) {
      setDraft(undefined);
      command.reset();
    }
  }

  return <form className="space-y-4" onSubmit={submit}>
    <fieldset className="space-y-4" disabled={locked || !!command.result}>
      <legend className="sr-only">{t("整池上架 / 下架")}</legend>
      {saved.isPending ? <Loading /> : saved.isError ? <ErrorPanel error={saved.error} retry={() => void saved.refetch()} /> :
        typeof listed === "boolean" && <dl className="space-y-1 text-sm text-ink-secondary">
          <div className="flex flex-wrap items-baseline gap-x-2"><dt>{t("当前状态")}</dt><dd className="font-medium text-ink">{t(listed ? "已上架" : "尚未上架")}</dd></div>
          {hasPlan && <div className="flex flex-wrap items-baseline gap-x-2"><dt>{t("待生效计划")}</dt>
            <dd className="font-medium text-ink">{t(pending === listed ? keepLabel : pending ? "上架待生效" : "下架待生效")}</dd>
            {planTime && <dd><When value={planTime} /></dd>}
          </div>}
        </dl>}
      {saved.isSuccess && typeof listed === "boolean" && version !== undefined && !command.result && <>
        <EffectiveTimeControl value={time} change={value => setDraft({ state, value })} required={requiresTime} immediateHint="留空立即上架。" />
        {hasPlan && <p className="text-xs text-ink-secondary">{t("新计划会替换当前计划。")}</p>}
      </>}
    </fieldset>
    <CommandFeedback command={command} configuredLabel="模型池已上架" />
    {command.unresolved ? <Button type="submit" disabled={command.busy}>{t("重试本次操作")}</Button> :
      conflict ? <Button type="button" disabled={saved.isFetching} onClick={() => void reload()}>{t("刷新")}</Button> :
        !command.result && typeof listed === "boolean" && version !== undefined && <div className="flex flex-wrap gap-2">
          <Button type="submit" disabled={locked || !ready || requiresTime && !effective || !!repeatedSchedule}>{t(changeLabel)}</Button>
          {rescheduling && <Button type="submit" value="keep" variant="outline" disabled={locked || !ready || !effective}>{t(keepLabel)}</Button>}
        </div>}
  </form>;
}

export function PoolModelPricingDetail({ operatorID, modelID, viewer, mayEdit, allowDownstream, allowFollow, onBlockedChange, buyerID = "", showModelName = false }: {
  operatorID: string; modelID: string; viewer: ReturnType<typeof resourceViewerKey>;
  mayEdit: boolean; allowDownstream: boolean; allowFollow: boolean; showModelName?: boolean;
  onBlockedChange: (blocked: boolean) => void; buyerID?: string;
}) {
  const { t } = useI18n();
  const path = `${operatorPath(operatorID)}/pricing?${new URLSearchParams({ model_id: modelID })}`;
  const queryKey = ["resource", path, viewer] as const;
  const cache = useQueryClient();
  const [blocked, setBlocked] = useState(false);
  const [editing, setEditing] = useState<{ mode: "adjust" | "restore"; row: Entity; operation: Operation }>();
  const data = useQuery({
    queryKey,
    queryFn: ({ signal }) => request(path, ResourcePageSchema, { signal }),
    refetchInterval: query => editing ? false : pricingRefetchInterval(query.state.data),
  });
  const [openingEditor, setOpeningEditor] = useState(false);
  const [scope, setScope] = useState(buyerID);
  useEffect(() => { onBlockedChange(blocked); return () => onBlockedChange(false); }, [blocked, onBlockedChange]);
  const row = data.data?.items.find(item => item.id === modelID);
  const modelName = showModelName && row && <div>
    <h3 className="text-base font-semibold [overflow-wrap:anywhere]">{String(row.values.call_name || row.values.name || modelID)}</h3>
    {typeof row.values.pool_name === "string" && row.values.pool_name && <p className="text-sm text-ink-secondary [overflow-wrap:anywhere]">{row.values.pool_name}</p>}
  </div>;
  const operation = mayEdit ? data.data?.operations.find(operation => operation.name === "model_pricing") : undefined;
  const books = row ? modelPriceBooks(row) : [];
  const inherited = records(row?.values.inherited_prices);
  const inheritedTarget = inherited.find(target => String(target.buyer_id || "") === scope);
  const scopedBooks = books.filter(book => priceTargetID(book.price) === scope);
  const active = scopedBooks.filter(book => book.status === "active");
  const regular = active.find(book => (book.price.layer || "regular") === "regular");
  const promotion = active.find(book => book.price.layer === "promotion");
  const current = promotion || regular;
  const prices = current?.price || pricingObject(inheritedTarget?.price);
  const poolPriceUnavailable = !current && inheritedTarget?.available === false;
  const needsBasis = inheritedTarget?.available === false && (!current || pricingObject(current.price.rule).mode === "follow");
  const multiplier = String(inheritedTarget?.multiplier || "1");
  let priceLabel = `${t("继承池价格")} × ${multiplier}`;
  if (promotion) priceLabel = t("限时促销价");
  else if (regular) priceLabel = t("模型独立价格");
  else if (inheritedTarget?.overridden === true) priceLabel = `${t("模型独立价格")} × ${multiplier}`;
  else if (poolPriceUnavailable) priceLabel = t("跟随池倍率 × {multiplier}", { multiplier });
  const pendingReason = row?.status === "disabled" && Array.isArray(row.values.capabilities) && !row.values.capabilities.length
    ? "capabilities" : allowFollow ? "procurement" : "official";
  const targets = [...new Map(inherited.map(target => [String(target.buyer_id || ""), String(target.name || "")])).entries()];
  const meters = new Map([...records(row?.values.current_pricing_components), ...records(row?.values.pricing_components)].map(meter => [meter.key, meter.label]));
  async function openEditor(mode: "adjust" | "restore") {
    if (!row || !operation || openingEditor) return;
    const state = cache.getQueryState(queryKey);
    if (!data.isStale && !state?.isInvalidated && state?.fetchStatus !== "fetching") {
      setEditing({ mode, row, operation });
      return;
    }
    setOpeningEditor(true);
    try {
      const fresh = await data.refetch({ cancelRefetch: false });
      const nextRow = fresh.data?.items.find(item => item.id === modelID);
      const nextOperation = fresh.data?.operations.find(item => item.name === "model_pricing");
      if (fresh.isSuccess && nextRow && nextOperation) setEditing({ mode, row: nextRow, operation: nextOperation });
    } finally {
      setOpeningEditor(false);
    }
  }
  function rates(price: Record<string, JSONValue>) {
    const rule = pricingObject(price.rule);
    if (rule.mode === "follow") return <p className="text-sm">{t("跟随上级供货价")} × {String(rule.multiplier)}</p>;
    if (!Array.isArray(rule.components) || !rule.components.length) return <p className="text-sm text-hold">{t("尚未定价")}</p>;
    const components = records(rule.components).map(item => ({ ...item, label: meters.get(item.key) || item.label || item.key }));
    return <PriceRates components={components} contextTiers={rule.context_tiers} />;
  }
  if (editing) return <div className="space-y-5">
    {modelName}
    <Button type="button" variant="outline" disabled={blocked} onClick={() => setEditing(undefined)}>{t("查看当前价格")}</Button>
    {editing.mode === "adjust" ? <ModelPricingForm row={editing.row} operatorID={operatorID} operation={editing.operation} allowDownstream={allowDownstream} allowFollow={allowFollow} onBlockedChange={setBlocked} initialBuyerID={scope} /> :
      <RestorePoolPricing operatorID={operatorID} row={editing.row} onBlockedChange={setBlocked} buyerID={scope} />}
  </div>;
  const refreshingInvalidated = data.isFetching && cache.getQueryState(queryKey)?.isInvalidated;
  return data.isPending || refreshingInvalidated ? <Loading /> : data.isError ? <ErrorPanel error={data.error} retry={() => void data.refetch()} /> :
    !row ? <p className="text-sm text-ink-secondary">{t("当前筛选下没有记录。")}</p> : <div className="space-y-5">
      {modelName}
      {operation && <div className="flex flex-wrap gap-2">
        <Button type="button" disabled={openingEditor || data.isFetching} onClick={() => void openEditor("adjust")}>{t("微调模型价格")}</Button>
        {(regular || inheritedTarget?.overridden === true) && <Button type="button" variant="outline" disabled={openingEditor || data.isFetching} onClick={() => void openEditor("restore")}>{t("恢复池价格")}</Button>}
      </div>}
          {targets.length > 1 && <label className="block max-w-xs text-sm font-medium">{t("定价对象")}
            <select className="mt-2 block w-full rounded-control border border-hairline bg-canvas-raised p-2" value={scope} onChange={event => setScope(event.target.value)}>
              {targets.map(([id, name]) => <option key={id || "retail"} value={id}>{id ? name : t("客户零售价")}</option>)}
            </select>
          </label>}
          <div className="space-y-2">
            {(prices.rule || poolPriceUnavailable) && <p className="text-sm font-medium">{priceLabel}
              {promotion?.price.ends_at && <span className="ml-2 text-xs font-normal text-ink-secondary">{t("结束时间")} <When value={String(promotion.price.ends_at)} /></span>}</p>}
            {!poolPriceUnavailable && rates(prices)}
            {needsBasis && <div className="text-sm leading-6">
              <p className="text-hold">{t(pendingPoolPriceLabels[pendingReason])}</p>
              <p className="text-ink-secondary">{t("计费项目有可用的基准价后，系统会按当前倍率自动计算。")}</p>
            </div>}
          </div>
          {scopedBooks.filter(book => book.status === "scheduled").map((book, index) => <section key={String(book.price.id || index)} className="space-y-2 border-t border-hairline pt-3">
            <h3 className="text-sm font-medium">{t(book.price.layer === "promotion" ? "限时促销价" : "模型独立价格")} · {t("待生效")}</h3>
            <p className="text-xs text-ink-secondary">{t("生效时间")} <When value={String(book.price.effective_at)} /></p>
            {rates(book.price)}
          </section>)}
    </div>;
}

function RestorePoolPricing({ operatorID, row, onBlockedChange, buyerID }: { operatorID: string; row: Entity; onBlockedChange: (blocked: boolean) => void; buyerID: string }) {
  const { t } = useI18n();
  const choices = new Map(modelPriceBooks(row).filter(book => (book.price.layer || "regular") === "regular")
    .map(book => [priceTargetID(book.price), book.name] as const));
  for (const target of records(row.values.inherited_prices)) {
    if (target.overridden === true) choices.set(String(target.buyer_id || ""), String(target.name || ""));
  }
  const [targets, setTargets] = useState([buyerID]);
  const [time, setTime] = useState("");
  const { command, locked } = usePanelCommand(`${operatorPath(operatorID)}/pricing`, onBlockedChange);
  const requiresTime = command.error instanceof APIError && command.error.code === "effective_time_required";
  function submit(event: FormEvent) {
    event.preventDefault();
    if (command.unresolved) { void command.run(undefined); return; }
    if (locked || !targets.length || command.result) return;
    void command.run({ configuration: {
      action: "inherit_pool_pricing", model_id: row.id, expected_version: Number(row.values.model_version ?? row.version ?? 0),
      targets: targets.map(buyerID => buyerID ? { buyer_id: buyerID } : {}), effective_at: effectiveTime(time),
    } });
  }
  return <form className="space-y-4" onSubmit={submit}>
    <fieldset disabled={locked || !!command.result} className="space-y-4">
      <legend className="mb-3 text-lg font-semibold">{t("恢复池价格")}</legend>
      {Array.from(choices, ([id, name]) => <ChecklistChoice key={id || "retail"} row label={id ? name : t("客户零售价")} checked={targets.includes(id)}
        onChange={checked => setTargets(previous => checked ? [...previous, id] : previous.filter(value => value !== id))} />)}
      <EffectiveTimeControl value={time} change={setTime} required={requiresTime} />
    </fieldset>
    <CommandFeedback command={command} />
    {!command.result && <Button type="submit" disabled={command.busy || !command.unresolved && !targets.length}>{t(command.unresolved ? "重试本次操作" : "恢复池价格")}</Button>}
  </form>;
}
