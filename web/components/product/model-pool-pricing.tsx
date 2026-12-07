"use client";

import { useEffect, useState, type FormEvent } from "react";
import { useQuery } from "@tanstack/react-query";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { APIError, request } from "@/lib/api-client";
import { CommandResultSchema, Decimal, ResourcePageSchema, type Entity } from "@/lib/contracts";
import { compareDecimal } from "@/lib/decimal";
import { ModelPoolSchema, type ModelPool, type PricingPool } from "@/lib/model-pool-contracts";
import { ModelPricingForm } from "./model-pricing-form";
import { modelPriceBooks, priceTargetID, pricingObject, records } from "./model-pricing-config";
import { OperatorPanel, recordTitle } from "./operator-resources";
import { PriceRates } from "./pricing-cards";
import { ChecklistChoice, ReferenceChecklist } from "./reference-checklist";
import type { RecordChoice } from "./record-picker";
import type { resourceViewerKey } from "./resource-page-query";
import { Empty, ErrorPanel, Loading, Notice, When, useCommand } from "./shared";

function operatorPath(operatorID: string) {
  return `/api/v1/operators/${encodeURIComponent(operatorID)}`;
}

function effectiveTime(value: string) {
  if (!value) return undefined;
  const time = new Date(value);
  return Number.isNaN(time.getTime()) ? undefined : time.toISOString();
}

function EffectiveTimeControl({ value, change, required }: { value: string; change: (next: string) => void; required: boolean }) {
  const { t } = useI18n();
  return <label className="block max-w-xs text-sm font-medium">{t("生效时间")}
    <Input className="mt-2" type="datetime-local" value={value} onChange={event => change(event.target.value)} required={required} />
    <span className="mt-2 block text-xs font-normal text-ink-mute">{t(required ? "建议预留五分钟发送通知。" : "留空时，保存后立即生效。")}</span>
  </label>;
}

function CommandFeedback({ command }: { command: { error: unknown; result: unknown; unresolved: boolean } }) {
  const { t } = useI18n();
  return <>{!!command.error && <ErrorPanel error={command.error} />}
    {command.unresolved && <Notice>{t("操作结果待核实，配置已锁定，再次提交会重试原请求。")}</Notice>}
    {!!command.result && <div role="status"><Notice>{t("操作已完成")}</Notice></div>}
  </>;
}

function usePanelCommand(path: string, onBlockedChange: (blocked: boolean) => void) {
  const command = useCommand(path, CommandResultSchema);
  const locked = command.busy || command.unresolved;
  useEffect(() => { onBlockedChange(locked); return () => onBlockedChange(false); }, [locked, onBlockedChange]);
  return { command, locked };
}

export function ModelPoolPricingForm({ operatorID, pool, allowDownstream, onBlockedChange }: { operatorID: string; pool: PricingPool; allowDownstream: boolean; onBlockedChange: (blocked: boolean) => void }) {
  const { t } = useI18n();
  const base = operatorPath(operatorID);
  const [current] = useState(() => ({ version: pool.version, targets: pool.targets ?? [] }));
  const [retail, setRetail] = useState(true);
  const [buyers, setBuyers] = useState<RecordChoice[]>([]);
  const [multipliers, setMultipliers] = useState(() => Object.fromEntries(current.targets.map(target => [target.buyer_id || "", target.multiplier])));
  const [time, setTime] = useState("");
  const { command, locked } = usePanelCommand(`${base}/pricing`, onBlockedChange);
  const targets = [...(retail ? [{ value: "", label: t("客户零售价") }] : []), ...buyers];
  const invalid = targets.some(target => {
    const value = multipliers[target.value] ?? "1";
    return !Decimal.safeParse(value).success || compareDecimal(value, "0") <= 0;
  });
  const requiresTime = command.error instanceof APIError && command.error.code === "effective_time_required";
  function submit(event: FormEvent) {
    event.preventDefault();
    if (command.unresolved) { void command.run(undefined); return; }
    if (locked || invalid || !targets.length || command.result) return;
    void command.run({ configuration: {
      action: "pool_pricing", pool_id: pool.id, expected_version: current.version,
      targets: targets.map(({ value }) => ({ ...(value && { buyer_id: value }), multiplier: multipliers[value] ?? "1" })),
      effective_at: effectiveTime(time),
    } });
  }
  return <form onSubmit={submit} className="space-y-4">
    <fieldset disabled={locked || !!command.result} className="space-y-4">
      <legend className="mb-3 text-lg font-semibold">{t("设置池倍率")}</legend>
      <ChecklistChoice row label={t("客户零售价")} checked={retail} onChange={setRetail} />
      {allowDownstream && <ReferenceChecklist path={`${base}/references/buyers`} title="对下级供货价" searchLabel="搜索直属下级"
        emptyLabel="暂无直属下级" noMatchesLabel="未找到匹配的直属下级" selected={buyers} disabled={locked || !!command.result} onChange={setBuyers} layout="rows" />}
      <div className="grid gap-3 sm:grid-cols-2">{targets.map(target => <label key={target.value || "retail"} className="block min-w-0 break-words text-sm font-medium">
        {t("{target} 的倍率", { target: target.label })}
        <Input className="mt-2" required inputMode="decimal" value={multipliers[target.value] ?? "1"} onChange={event => setMultipliers(previous => ({ ...previous, [target.value]: event.target.value }))} />
      </label>)}</div>
      {invalid && <p role="alert" className="text-sm text-danger">{t("倍率必须是大于零的小数。")}</p>}
      <EffectiveTimeControl value={time} change={setTime} required={requiresTime} />
    </fieldset>
    <CommandFeedback command={command} />
    {!command.result && <Button type="submit" disabled={command.busy || !command.unresolved && (invalid || !targets.length)}>{t(command.unresolved ? "重试本次操作" : "保存池倍率")}</Button>}
  </form>;
}

export function ModelPoolFlagForm({ operatorID, pool, mode, onBlockedChange }: { operatorID: string; pool: ModelPool; mode: "listing" | "authorization"; onBlockedChange: (blocked: boolean) => void }) {
  const { t } = useI18n();
  const authorization = mode === "authorization";
  const base = operatorPath(operatorID);
  const path = `${base}/model-pools/${encodeURIComponent(pool.id)}`;
  const [buyers, setBuyers] = useState<RecordChoice[]>([]);
  const buyerID = buyers[0]?.value;
  const readPath = `${path}${buyerID ? `?${new URLSearchParams({ buyer_id: buyerID })}` : ""}`;
  const saved = useQuery({
    queryKey: ["model-pools", readPath], enabled: !authorization || !!buyerID,
    queryFn: ({ signal }) => request(readPath, ModelPoolSchema, { signal }),
  });
  const version = authorization ? saved.data?.authorization_version : saved.data?.listing_version;
  const wasEnabled = authorization ? saved.data?.authorization_enabled : saved.data?.listing_enabled;
  const pending = authorization ? saved.data?.authorization_pending_enabled : saved.data?.listing_pending_enabled;
  const [enabled, setEnabled] = useState(true);
  const [time, setTime] = useState("");
  const { command, locked } = usePanelCommand(`${path}/${mode}`, onBlockedChange);
  const changed = wasEnabled !== enabled || typeof pending === "boolean" && pending !== enabled;
  const requiresTime = changed && ((version ?? 0) > 0 || !enabled || typeof pending === "boolean");
  function submit(event: FormEvent) {
    event.preventDefault();
    if (command.unresolved) { void command.run(undefined); return; }
    if (locked || command.result || !changed || version === undefined || authorization && !buyerID) return;
    void command.run({ enabled, expected_version: version, effective_at: effectiveTime(time), ...(buyerID && { buyer_id: buyerID }) });
  }
  return <form className="space-y-4" onSubmit={submit}>
    <fieldset className="space-y-4" disabled={locked || !!command.result}>
      <legend className="mb-3 text-lg font-semibold">{t(authorization ? "整池授权 / 撤销" : "整池上架 / 下架")}</legend>
      {authorization && <ReferenceChecklist path={`${base}/references/buyers`} title="被授权的直属下级" searchLabel="搜索直属下级"
        emptyLabel="暂无直属下级" noMatchesLabel="未找到匹配的直属下级" selected={buyers} limit={1} disabled={locked || !!command.result}
        onChange={next => { setBuyers(next); setTime(""); command.reset(); }} layout="rows" />}
      {(!authorization || buyerID) && (saved.isPending ? <Loading /> : saved.isError ? <ErrorPanel error={saved.error} retry={() => void saved.refetch()} /> :
        <p className="text-sm text-ink-secondary">{t(authorization ? wasEnabled ? "已授权" : "尚未授权" : wasEnabled ? "已上架" : "尚未上架")}</p>)}
      <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={enabled} onChange={event => setEnabled(event.target.checked)} />{t(authorization ? "授权此模型池" : "上架此模型池")}</label>
      <EffectiveTimeControl value={time} change={setTime} required={requiresTime} />
    </fieldset>
    <CommandFeedback command={command} />
    {!command.result && <Button type="submit" disabled={command.busy || !command.unresolved && (version === undefined || !changed || saved.isFetching)}>{t(command.unresolved ? "重试本次操作" : "保存")}</Button>}
  </form>;
}

export function PoolModelPricingDetail({ operatorID, pool, model, viewer, mayEdit, allowDownstream, allowFollow, close }: { operatorID: string; pool: PricingPool; model: Entity; viewer: ReturnType<typeof resourceViewerKey>; mayEdit: boolean; allowDownstream: boolean; allowFollow: boolean; close: () => void }) {
  const { t, locale } = useI18n();
  const path = `${operatorPath(operatorID)}/pricing?${new URLSearchParams({ model_id: model.id })}`;
  const data = useQuery({ queryKey: ["resource", path, viewer], queryFn: ({ signal }) => request(path, ResourcePageSchema, { signal }) });
  const [blocked, setBlocked] = useState(false);
  const [editing, setEditing] = useState<"adjust" | "restore">();
  const row = data.data?.items.find(item => item.id === model.id);
  const operation = mayEdit ? data.data?.operations.find(operation => operation.name === "model_pricing") : undefined;
  const overrides = row ? modelPriceBooks(row).filter(book => (book.price.layer || "regular") === "regular") : [];
  const inherited = records(row?.values.inherited_prices);
  return <OperatorPanel open title={recordTitle(model, "pricing", locale)} description={pool.name} blocked={blocked} close={close}>
    {data.isPending ? <Loading /> : data.isError ? <ErrorPanel error={data.error} retry={() => void data.refetch()} /> : !row ? <Empty>{t("当前筛选下没有记录。")}</Empty> :
      <div className="space-y-5">
        {operation && <div className="flex flex-wrap gap-2">
          {editing ? <Button type="button" variant="outline" disabled={blocked} onClick={() => setEditing(undefined)}>{t("查看当前价格")}</Button> : <>
            <Button type="button" onClick={() => setEditing("adjust")}>{t("微调模型价格")}</Button>
            {!!overrides.length && <Button type="button" variant="outline" onClick={() => setEditing("restore")}>{t("恢复池价格")}</Button>}
          </>}
        </div>}
        {editing === "adjust" ? <ModelPricingForm row={row} operatorID={operatorID} operation={operation} allowDownstream={allowDownstream} allowFollow={allowFollow} onBlockedChange={setBlocked} /> :
          editing === "restore" ? <RestorePoolPricing operatorID={operatorID} row={row} onBlockedChange={setBlocked} /> : <>
            {inherited.map(target => {
              const buyerID = String(target.buyer_id || "");
              const currentBook = overrides.find(book => priceTargetID(book.price) === buyerID && book.status === "active");
              const price = currentBook?.price || pricingObject(target.price);
              const rule = pricingObject(price.rule);
              return <section key={buyerID || "retail"} className="space-y-3 rounded-control border border-hairline p-4">
                <h3 className="font-medium">{buyerID ? String(target.name || pool.targets?.find(item => item.buyer_id === buyerID)?.name || t("对下级供货价")) : t("客户零售价")}</h3>
                <p className="text-sm text-ink-secondary">{currentBook ? t("模型独立价格") : `${t("继承池价格")} × ${String(target.multiplier || "1")}`}</p>
                {rule.mode === "follow" ? <p className="text-sm">{t("跟随上级供货价")} × {String(rule.multiplier)}</p> :
                  <PriceRates components={rule.components ?? price.components} contextTiers={rule.context_tiers ?? price.context_tiers} />}
              </section>;
            })}
            {modelPriceBooks(row).filter(book => !inherited.some(item => String(item.buyer_id || "") === priceTargetID(book.price)) || book.price.layer === "promotion" || book.status === "scheduled").map((book, index) => {
              const rule = pricingObject(book.price.rule);
              return <section key={String(book.price.id || index)} className="space-y-3 rounded-control border border-hairline p-4">
                <h3 className="font-medium">{priceTargetID(book.price) ? book.name : t("客户零售价")} · {t(book.price.layer === "promotion" ? "限时促销价" : "模型独立价格")}</h3>
                {book.status === "scheduled" && <p className="text-xs text-ink-secondary">{t("生效时间")} <When value={String(book.price.effective_at)} /></p>}
                {rule.mode === "follow" ? <p className="text-sm">{t("跟随上级供货价")} × {String(rule.multiplier)}</p> : <PriceRates components={rule.components} contextTiers={rule.context_tiers} />}
              </section>;
            })}
            {!inherited.length && !modelPriceBooks(row).length && <Empty title={t("尚未定价")} />}
          </>}
      </div>}
  </OperatorPanel>;
}

function RestorePoolPricing({ operatorID, row, onBlockedChange }: { operatorID: string; row: Entity; onBlockedChange: (blocked: boolean) => void }) {
  const { t } = useI18n();
  const choices = [...new Map(modelPriceBooks(row).filter(book => (book.price.layer || "regular") === "regular")
    .map(book => [priceTargetID(book.price), book.name])).entries()];
  const [targets, setTargets] = useState<string[]>([]);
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
      {choices.map(([id, name]) => <ChecklistChoice key={id || "retail"} row label={id ? name : t("客户零售价")} checked={targets.includes(id)}
        onChange={checked => setTargets(previous => checked ? [...previous, id] : previous.filter(value => value !== id))} />)}
      <EffectiveTimeControl value={time} change={setTime} required={requiresTime} />
    </fieldset>
    <CommandFeedback command={command} />
    {!command.result && <Button type="submit" disabled={command.busy || !command.unresolved && !targets.length}>{t(command.unresolved ? "重试本次操作" : "恢复池价格")}</Button>}
  </form>;
}
