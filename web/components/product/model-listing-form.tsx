"use client";

import { useEffect, useId, useRef, useState, type FormEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { APIError, request } from "@/lib/api-client";
import { refreshCommandQueries } from "@/lib/command-refresh";
import { CommandResultSchema, type Operation } from "@/lib/contracts";
import { listingResultUnresolved } from "./pricing-refresh";
import { ReferenceChecklist } from "./reference-checklist";
import { ReferenceSchema, type RecordChoice } from "./record-picker";
import { ErrorPanel, Notice, useCommand } from "./shared";

const targetLimit = 200;
const buyerLimit = 50;
const modelCheckPageSize = 20;
const FlagSchema = z.object({ version: z.number().int().nonnegative(), enabled: z.boolean(), pending_enabled: z.boolean().optional() });
type ModelFlag = z.infer<typeof FlagSchema>;

function modelFlag(model: RecordChoice | undefined, buyerID?: string): ModelFlag | undefined {
  const defaults = model?.defaults;
  if (!defaults) return;
  const authorizations = defaults.authorizations as Record<string, unknown> | undefined;
  const value = buyerID ? authorizations?.[buyerID] : {
    version: defaults.listing_version, enabled: defaults.listing_enabled, pending_enabled: defaults.pending_enabled,
  };
  const parsed = FlagSchema.safeParse(value);
  return parsed.success ? parsed.data : undefined;
}

function changesFlag(flag: ModelFlag, enabled: boolean, scheduled: boolean) {
  if (flag.pending_enabled === undefined) return flag.enabled !== enabled;
  if (flag.pending_enabled !== enabled) return true;
  return scheduled && flag.enabled !== enabled;
}

async function readSelectedModels(path: string, parameters: string, ids: string[], signal: AbortSignal) {
  const pages = [];
  for (let index = 0; index < ids.length; index += modelCheckPageSize) {
    const params = new URLSearchParams(parameters);
    for (const id of ids.slice(index, index + modelCheckPageSize)) params.append("model_id", id);
    pages.push(request(`${path}?${params}`, ReferenceSchema, { signal }));
  }
  return (await Promise.all(pages)).flatMap(page => page.items);
}

export function ModelListingForm({ operation, operatorID, allowDownstream, permitted, onBlockedChange, onClose }: {
  operation: Operation;
  operatorID: string;
  allowDownstream: boolean;
  permitted: boolean;
  onBlockedChange: (blocked: boolean) => void;
  onClose: () => void;
}) {
  const { t } = useI18n();
  const cache = useQueryClient();
  const id = useId();
  const submitted = useRef<unknown>(undefined);
  const submitting = useRef(false);
  const verifyOnClose = useRef(false);
  const timeInput = useRef<HTMLInputElement>(null);
  const [mode, setMode] = useState<"listing" | "authorization">("listing");
  const [enabled, setEnabled] = useState(true);
  const [buyers, setBuyers] = useState<RecordChoice[]>([]);
  const [models, setModels] = useState<RecordChoice[]>([]);
  const [effectiveAt, setEffectiveAt] = useState("");
  const [validation, setValidation] = useState("");
  const authorizing = allowDownstream && mode === "authorization";
  const command = useCommand(operation.path, CommandResultSchema, operation.method, { isUnresolved: listingResultUnresolved });
  const locked = command.busy || command.unresolved;
  const path = `/api/v1/operators/${encodeURIComponent(operatorID)}/references`;
  const modelPath = `${path}/models`;
  const buyerIDs = authorizing ? buyers.map(buyer => buyer.value).sort() : [];
  const canChooseModels = !authorizing || buyerIDs.length > 0;
  const targetCount = models.length * (authorizing ? buyerIDs.length : 1);
  const tooMany = targetCount > targetLimit;
  const params = new URLSearchParams({ purpose: "listing" });
  for (const buyerID of buyerIDs) params.append("buyer_id", buyerID);
  const parameters = params.toString();
  const modelIDs = models.map(model => model.value).sort();
  const confirmed = useQuery({
    queryKey: ["references", modelPath, "selected", parameters, modelIDs], staleTime: 0,
    enabled: permitted && canChooseModels && modelIDs.length > 0 && !tooMany,
    queryFn: ({ signal }) => readSelectedModels(modelPath, parameters, modelIDs, signal),
  });
  const confirmedModels = new Map(confirmed.data?.map(model => [model.value, model]));
  const pairs = models.flatMap(model => (authorizing ? buyerIDs : [undefined]).map(buyerID => {
    const choice = confirmedModels.get(model.value);
    return { model, buyerID, choice, flag: modelFlag(choice, buyerID) };
  }));
  const unchecked = confirmed.isSuccess && !confirmed.isFetching
    ? [...new Set(pairs.filter(({ flag }) => !flag).map(({ model }) => model.label))] : [];
  const changes = pairs.filter(({ flag }) => flag && changesFlag(flag, enabled, !!effectiveAt));
  const unavailable = enabled ? [...new Set(changes.filter(({ choice }) => choice?.defaults?.can_enable !== true).map(({ model }) => model.label))] : [];
  const operationError = command.error instanceof APIError ? command.error : undefined;
  const timeRequired = operationError?.code === "effective_time_required" || changes.some(({ flag }) => flag && (!enabled || flag.version > 0 || flag.pending_enabled !== undefined));
  const errorTarget = operationError && [models.find(model => model.value === operationError.modelID)?.label,
    buyers.find(buyer => buyer.value === operationError.buyerID)?.label].filter(Boolean).join(" · ");
  const canSubmit = permitted && canChooseModels && targetCount > 0 && !tooMany && confirmed.isSuccess && !confirmed.isFetching
    && !unchecked.length && !unavailable.length && operationError?.code !== "version_conflict";

  useEffect(() => { onBlockedChange(command.busy); return () => onBlockedChange(false); }, [command.busy, onBlockedChange]);
  useEffect(() => () => {
    if (verifyOnClose.current) refreshCommandQueries(cache, operation.path, window.location.pathname);
  }, [cache, operation.path]);

  function clearFeedback(refreshingTargets = false) {
    setValidation("");
    if (command.error && (operationError?.code !== "version_conflict" || refreshingTargets)) command.reset();
  }

  async function run(body: unknown) {
    if (submitting.current) return;
    submitting.current = true;
    try {
      verifyOnClose.current = !(await command.run(body));
    } finally {
      submitting.current = false;
    }
  }

  function submit(event: FormEvent) {
    event.preventDefault();
    if (locked || !canSubmit) return;
    const time = effectiveAt ? new Date(effectiveAt) : undefined;
    if (timeRequired && !time || time && !Number.isFinite(time.getTime())) {
      setValidation("请选择生效时间。");
      timeInput.current?.focus();
      return;
    }
    const targets = pairs.flatMap(({ model, buyerID, flag }) => flag ? [{
      model_id: model.value, expected_version: flag.version, ...(buyerID && { buyer_id: buyerID }),
    }] : []);
    if (targets.length !== targetCount) return;
    submitted.current = { configuration: {
      action: authorizing ? "authorization_batch" : "listing_batch", enabled, targets,
      ...(time && { effective_at: time.toISOString() }),
    } };
    setValidation("");
    void run(submitted.current);
  }

  function canSelect(model: RecordChoice) {
    if (enabled) return model.defaults?.can_enable === true;
    return (authorizing ? buyerIDs : [undefined]).some(buyerID => {
      const flag = modelFlag(model, buyerID);
      return flag?.enabled === true || flag?.pending_enabled === true;
    });
  }

  function modelDetail(model: RecordChoice) {
    const choice = confirmedModels.get(model.value) ?? model;
    const restriction = choice.defaults?.model_enabled === false ? t("平台已停用") : choice.defaults?.can_enable === false ? t("未获上级授权") : "";
    if (!authorizing) {
      const flag = modelFlag(choice);
      if (!flag) return restriction;
      const listing = t(flag.enabled ? "已上架" : "尚未上架");
      const pending = typeof flag.pending_enabled === "boolean" ? t(flag.pending_enabled ? "上架待生效" : "下架待生效") : "";
      return [listing, pending, restriction].filter(Boolean).join(" · ");
    }
    const flags = buyerIDs.map(buyer => modelFlag(choice, buyer));
    if (flags.some(flag => !flag)) return restriction;
    const authorized = flags.filter(flag => flag?.enabled).length;
    const pending = flags.filter(flag => typeof flag?.pending_enabled === "boolean").length;
    return [t("{count}/{total} 个下级已授权", { count: authorized, total: flags.length }),
      pending && t("{count} 项授权变更待生效", { count: pending }), restriction].filter(Boolean).join(" · ");
  }

  if (command.result) return <div role="status"><Notice>
    <p className="font-medium text-ink">{t("{operation}已受理", { operation: t(operation.label) })}</p>
    <p>{t(command.result.message || "本次办理已保存。返回业务记录即可查看最新进展及后续可办理事项。")}</p>
    <Button type="button" variant="outline" size="sm" className="mt-3" onClick={onClose}>{t("返回记录")}</Button>
  </Notice></div>;
  if (!permitted && !locked) return <Notice>{t("当前渠道已进入接管流程，此操作不可继续。请查看停业与接管状态。")}</Notice>;

  return <form onSubmit={submit} noValidate className="space-y-5">
    {allowDownstream && <label className="block max-w-sm text-sm font-medium">{t("办理事项")}
      <select className="mt-2 min-h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3" value={mode} disabled={locked}
        onChange={event => {
          setMode(event.target.value === "authorization" ? "authorization" : "listing");
          setModels([]);
          setEffectiveAt("");
          clearFeedback(true);
        }}>
        <option value="listing">{t("本经营方上架 / 下架")}</option>
        <option value="authorization">{t("授权 / 撤销下级模型权限")}</option>
      </select>
    </label>}
    <fieldset className="space-y-2" disabled={locked}>
      <legend className="text-sm font-medium">{t("目标状态")}</legend>
      <div className="flex flex-wrap gap-2">{[true, false].map(value => <label key={String(value)} className="flex min-h-11 items-center gap-2 rounded-control border border-hairline px-3 text-sm">
        <input type="radio" name={id} className="accent-brand" checked={enabled === value} onChange={() => { setEnabled(value); clearFeedback(); }} />
        {t(authorizing ? value ? "授权" : "撤销授权" : value ? "上架" : "下架")}
      </label>)}</div>
    </fieldset>
    {authorizing && <ReferenceChecklist path={`${path}/buyers`} title="被授权的直属下级" searchLabel="搜索直属下级" emptyLabel="暂无直属下级"
      noMatchesLabel="未找到匹配的直属下级" loadingLabel="正在加载直属下级…" selected={buyers} disabled={locked} limit={buyerLimit}
      onChange={next => { setBuyers(next); clearFeedback(true); }} />}
    {canChooseModels ? <ReferenceChecklist path={modelPath} parameters={parameters} title="公开模型" searchLabel="搜索模型" emptyLabel="暂无记录"
      noMatchesLabel="未找到匹配的公开模型" selected={models} disabled={locked} limit={Math.floor(targetLimit / Math.max(1, buyerIDs.length))}
      canSelect={canSelect} choiceDetail={modelDetail} onChange={next => { setModels(next); clearFeedback(true); }} />
      : <p className="text-sm text-ink-mute">{t("请先选择至少一个直属下级。")}</p>}
    <p aria-live="polite" className="text-sm text-ink-secondary">{authorizing
      ? t("已选 {models} 个模型 × {buyers} 个直属下级，共 {count} 项", { models: models.length, buyers: buyers.length, count: targetCount })
      : t("已选 {count} 个模型", { count: models.length })}</p>
    {tooMany && <p role="alert" className="text-sm text-danger">{t("一次最多提交 {count} 项，请减少模型或下级。", { count: targetLimit })}</p>}
    {confirmed.isFetching && <p role="status" className="text-sm text-ink-mute">{t("正在核对所选模型的状态。")}</p>}
    {confirmed.isError && <ErrorPanel error={confirmed.error} retry={() => void confirmed.refetch()} compact />}
    {unchecked.length > 0 && <Notice>
      <p>{t("无法核实以下模型的当前状态，请重新选择或重试读取。")} {unchecked.join(" · ")}</p>
      <Button type="button" variant="outline" size="sm" className="mt-2" disabled={locked} onClick={() => void confirmed.refetch()}>{t("重试读取")}</Button>
    </Notice>}
    {unavailable.length > 0 && <Notice>{t("请检查下列不能办理的模型或下级。")} {unavailable.join(" · ")}</Notice>}
    <div className="max-w-sm" data-config-path="effective_at">
      <label htmlFor={`${id}-time`} className="text-sm text-ink-secondary">{t("生效时间")}{timeRequired && <span className="ml-1 text-danger" aria-hidden="true">*</span>}</label>
      <Input id={`${id}-time`} ref={timeInput} className="mt-2" type="datetime-local" aria-label={t("生效时间")} value={effectiveAt} required={timeRequired} disabled={locked}
        onChange={event => { setEffectiveAt(event.target.value); clearFeedback(); }} />
      <p className="mt-2 text-xs text-ink-mute">{t(timeRequired ? "建议预留五分钟发送通知。" : "留空时，保存后立即生效。")}</p>
    </div>
    {validation && <p role="alert" className="text-sm text-danger">{t(validation)}</p>}
    {!!command.error && <div className="space-y-2">
      {errorTarget && <p className="text-sm font-medium text-ink">{errorTarget}</p>}
      <ErrorPanel error={command.error} retry={operationError?.code === "version_conflict" ? () => {
        void confirmed.refetch().then(result => { if (result.isSuccess) clearFeedback(true); });
      } : undefined} />
    </div>}
    {command.unresolved ? <Notice>
      <p className="font-medium text-ink">{t("本次办理结果待核实")}</p>
      <p>{t("重试会沿用原提交和操作编号。关闭后请先核对模型的上架或授权状态，再决定是否重新提交。")}</p>
      <div className="mt-3 flex flex-wrap gap-2">
        <Button type="button" disabled={command.busy} onClick={() => void run(submitted.current)}>{t("重试本次操作")}</Button>
        <Button type="button" variant="outline" disabled={command.busy} onClick={onClose}>{t("关闭并核对状态")}</Button>
      </div>
    </Notice> : <Button type="submit" disabled={locked || !canSubmit}>{t(command.busy ? "正在提交，请稍候…" : operation.label)}</Button>}
  </form>;
}
