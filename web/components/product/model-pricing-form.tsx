"use client";

import { useEffect, useId, useRef, useState, type FormEvent } from "react";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { CommandResultSchema, type Entity, type JSONValue, type Operation } from "@/lib/contracts";
import { APIError } from "@/lib/api-client";
import { ConfigurationEditor } from "./operation-config-editor";
import { ConfigurationError, prepareConfiguration, validateModelConfiguration, validatePriceConfiguration } from "./operation-config";
import { ErrorPanel, Notice, useCommand } from "./shared";
import { PriceRates } from "./pricing-cards";
import {
  billingOperationNames, billingProfileIdentity, groupBillingProfiles, modelBillingProfiles, modelPriceBooks,
  priceEditorDraft, priceMeters, priceSelection, pricingEditorSchemas, pricingObject, projectPriceDraft,
} from "./model-pricing-config";

type RecordValue = Record<string, JSONValue>;

function priceDraftIdentity(price: RecordValue) {
  const rule = pricingObject(price.rule);
  const rates = Array.isArray(rule.components) ? rule.components.map(value => {
    const { key, per, rate, resolutions } = pricingObject(value);
    return [key, per, rate, (Array.isArray(resolutions) ? resolutions : []).map(value => {
      const { size, rate } = pricingObject(value);
      return [size, rate];
    })];
  }) : [];
  return JSON.stringify([priceSelection(price), price.ends_at || "", rule.mode, rule.multiplier, rates]);
}

function localTime(value: string) {
  if (!value) return "";
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? "" : new Date(date.getTime() - date.getTimezoneOffset() * 60_000).toISOString().slice(0, 16);
}

export function ModelPricingForm({ row, operatorID, operation, allowFollow, allowDownstream, onBlockedChange }: {
  row: Entity; operatorID: string; operation?: Operation; allowFollow: boolean; allowDownstream: boolean;
  onBlockedChange: (blocked: boolean) => void;
}) {
  const { t, locale } = useI18n();
  const timeID = useId();
  const form = useRef<HTMLFormElement>(null);
  const submitted = useRef<unknown>(undefined);
  const canEditPrices = !!operation;
  const canEditBilling = canEditPrices && row.values.can_edit_billing === true;
  const [profiles] = useState(() => modelBillingProfiles(row));
  const [groups] = useState(() => groupBillingProfiles(profiles));
  const [initialPrice, setInitialPrice] = useState(() => priceEditorDraft(row, operatorID));
  const [price, setPrice] = useState(initialPrice.draft);
  const [selected, setSelected] = useState(() => initialPrice.book?.operations?.filter(op => op in profiles) || groups[0]?.operations || []);
  const [profile, setProfile] = useState(() => profiles[selected[0]] || { input: [], output: [] });
  const [effectiveAt, setEffectiveAt] = useState(() => initialPrice.book?.operations?.length ? String(initialPrice.book.price.effective_at || "") : "");
  const [referencePending, setReferencePending] = useState(false);
  const [error, setError] = useState<ConfigurationError>();
  const [serverNeedsTime, setServerNeedsTime] = useState(false);
  const path = operation?.path || `/api/v1/operators/${encodeURIComponent(operatorID)}/pricing`;
  const command = useCommand(path, CommandResultSchema, operation?.method);
  const { billingSchema, priceSchema } = pricingEditorSchemas(operation || { name: "model_pricing", path, label: "计费与价格", method: "POST", fields: [] }, operatorID);
  const locked = command.busy || command.unresolved;
  useEffect(() => { onBlockedChange(locked); return () => onBlockedChange(false); }, [locked, onBlockedChange]);

  const profileKey = billingProfileIdentity(profile);
  const changedOperations = canEditBilling ? selected.filter(op => profileKey !== billingProfileIdentity(profiles[op])) : [];
  const draftProfiles = { ...profiles, ...Object.fromEntries(changedOperations.map(op => [op, profile])) };
  const meters = priceMeters(row, draftProfiles, changedOperations.length > 0);
  const visiblePrice = projectPriceDraft(price, meters);
  const priceChanged = canEditPrices && priceDraftIdentity(visiblePrice) !== priceDraftIdentity(projectPriceDraft(initialPrice.draft, meters));
  const existingPlan = initialPrice.book?.operations || [];
  const reschedule = existingPlan.length > 0 && (effectiveAt !== initialPrice.book?.price.effective_at || changedOperations.length > 0);
  const includePrice = priceChanged || reschedule && canEditPrices;
  const saveOperations = changedOperations.length ? changedOperations : includePrice && canEditBilling ? existingPlan : [];
  const saveProfile = changedOperations.length ? profile : profiles[saveOperations[0]];
  const changed = includePrice || changedOperations.length > 0;
  const priceScope = pricingObject(visiblePrice.scope);
  const scopeKey = `${priceScope.kind}:${priceScope.seller_id}:${priceScope.buyer_id || ""}`;
  const priceNeedsTime = includePrice && (visiblePrice.layer === "promotion" || !!initialPrice.book || pricingObject(row.values.priced_scopes)[scopeKey] === true);
  const timeRequired = serverNeedsTime || priceNeedsTime || saveOperations.length > 0 && row.values.billing_effective_at_required === true;
  const selectedLabel = (operations: string[]) => operations.map(op => t(billingOperationNames[op] || op)).join("、");

  function useGroup(operations: string[]) {
    setSelected(operations);
    setProfile(profiles[operations[0]] || { input: [], output: [] });
    setError(undefined);
  }

  function chooseAbility(op: string, checked: boolean) {
    if (!selected.length && checked) setProfile(profiles[op]);
    setSelected(Object.keys(profiles).filter(item => item === op ? checked : selected.includes(item)));
    setError(undefined);
  }

  function editPrice(nextValue: string) {
    const next = pricingObject(pricingObject(JSON.parse(nextValue)).price);
    setError(undefined);
    setServerNeedsTime(false);
    if (priceSelection(next) === priceSelection(price)) {
      setPrice(next);
      return;
    }
    const selection = priceEditorDraft(row, operatorID, next);
    setInitialPrice(selection);
    setPrice(selection.draft);
    setEffectiveAt(selection.book?.operations?.length ? String(selection.book.price.effective_at || "") : "");
    if (!changedOperations.length && selection.book?.operations?.length) useGroup(selection.book.operations.filter(op => op in profiles));
  }

  function showError(problem: ConfigurationError) {
    setError(problem);
    const field = [...(form.current?.querySelectorAll<HTMLElement>("[data-config-path]") || [])].find(element => element.dataset.configPath === problem.fieldPath);
    const details = field?.closest("details");
    if (details) details.open = true;
    field?.querySelector<HTMLElement>("input,select,textarea,button")?.focus();
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (locked || command.result || !changed || referencePending) return;
    try {
      if (timeRequired && !effectiveAt) throw new ConfigurationError("请选择生效时间。", "effective_at");
      let preparedBilling: JSONValue | undefined;
      if (saveOperations.length) {
        preparedBilling = prepareConfiguration(saveProfile, billingSchema.fields!.billing, "计费模板", "billing");
        for (const op of saveOperations) validateModelConfiguration({ action: "billing", operation: op, billing: preparedBilling });
      }
      let preparedPrice: JSONValue | undefined;
      const time = effectiveAt && new Date(effectiveAt).toISOString();
      if (includePrice) {
        const unselected = form.current?.querySelector<HTMLElement>("[data-record-picker-draft]:enabled");
        if (unselected) throw new ConfigurationError("请选择实际业务记录", unselected.closest<HTMLElement>("[data-config-path]")?.dataset.configPath);
        const prepared = pricingObject(prepareConfiguration({ price: visiblePrice }, priceSchema));
        const mutable = pricingObject(prepared.price);
        validatePriceConfiguration({ price: { ...mutable, model_id: row.id, effective_at: time } }, row.values.priced_scopes);
        preparedPrice = mutable;
      }
      const configuration = {
        action: "model_pricing", model_id: row.id, expected_version: Number(row.values.model_version ?? row.version ?? 0),
        ...(preparedBilling && { operations: saveOperations, billing: preparedBilling }),
        ...(preparedPrice && { price: preparedPrice }), ...(time && { effective_at: time }),
      };
      setError(undefined);
      submitted.current = { configuration };
      await command.run(submitted.current);
    } catch (problem) {
      showError(problem instanceof ConfigurationError ? problem : new ConfigurationError("请检查输入"));
    }
  }

  const timeError = command.error instanceof APIError && command.error.code === "effective_time_required";
  useEffect(() => {
    if (timeError) {
      setServerNeedsTime(true);
      form.current?.querySelector<HTMLElement>('[data-config-path="effective_at"] input')?.focus();
    }
  }, [timeError]);

  if (command.result) return <div role="status"><Notice>{command.result.message ? t(command.result.message) : t("计费与价格已保存。")}</Notice></div>;
  return <form ref={form} onSubmit={event => void submit(event)} noValidate className="space-y-6">
    <details className="rounded-control border border-hairline p-4">
      <summary className="cursor-pointer font-medium">{t("计费模板")}</summary>
      <div className="mt-4 space-y-4">
        {canEditBilling ? <>
          {groups.length > 1 && <div className="flex flex-wrap gap-2" role="group" aria-label={t("现有计费模板")}>
            {groups.map(group => <Button key={group.operations[0]} type="button" variant="outline" size="sm" disabled={locked} onClick={() => useGroup(group.operations)}>{selectedLabel(group.operations)}</Button>)}
          </div>}
          <fieldset className="space-y-2 text-sm" disabled={locked}>
            <legend className="font-medium">{t("适用能力")}</legend>
            <p className="text-xs text-ink-mute">{t("选中的能力共用下方计量规则。")}</p>
            <div className="flex flex-wrap gap-2">{Object.keys(profiles).map(op => <label key={op} className="flex min-h-11 items-center gap-2 rounded-control border border-hairline px-3">
              <input type="checkbox" checked={selected.includes(op)} onChange={event => chooseAbility(op, event.target.checked)} />{t(billingOperationNames[op])}
            </label>)}</div>
          </fieldset>
          {!!selected.length && <ConfigurationEditor schema={billingSchema} value={JSON.stringify({ operation: selected.length === 1 ? selected[0] : "", billing: profile })} disabled={locked} change={value => {
            setProfile(pricingObject(pricingObject(JSON.parse(value)).billing));
            setError(undefined);
          }} />}
        </> : groups.map(group => <section key={group.operations[0]} className="space-y-3">
          <h3 className="text-sm font-medium">{selectedLabel(group.operations)}</h3>
          <ConfigurationEditor schema={billingSchema} value={JSON.stringify({ operation: group.operations.length === 1 ? group.operations[0] : "", billing: group.profile })} disabled change={() => {}} />
        </section>)}
      </div>
    </details>
    {canEditPrices ? <>
      {existingPlan.length > 0 && <Notice>{t("正在编辑待生效的计费与价格计划。")} {selectedLabel(existingPlan)}</Notice>}
      <ConfigurationEditor schema={priceSchema} value={JSON.stringify({ price: visiblePrice })} disabled={locked || referencePending}
        operatorID={operatorID} allowFollow={allowFollow} allowDownstream={allowDownstream} allowResolutionChanges={canEditBilling} onPendingChange={setReferencePending}
        change={editPrice} />
      <div className="max-w-sm" data-config-path="effective_at">
        <label htmlFor={timeID} className="text-sm text-ink-secondary">{t("生效时间")}{timeRequired && <span className="ml-1 text-danger" aria-hidden="true">*</span>}</label>
        <Input id={timeID} className="mt-2" type="datetime-local" value={localTime(effectiveAt)} required={timeRequired} disabled={locked}
          onChange={event => { setEffectiveAt(event.target.value); setError(undefined); if (timeError) command.reset(); }} />
        <p className="mt-2 text-xs text-ink-mute">{t(timeRequired ? "建议预留五分钟发送通知。" : "留空时，保存后立即生效。")}</p>
      </div>
      {error && <p role="alert" className="text-sm text-danger">{error.localized(locale)}</p>}
      {!!command.error && <ErrorPanel error={command.error} />}
      {command.unresolved ? <Button type="button" disabled={command.busy} onClick={() => { void command.run(submitted.current); }}>{t("重试本次操作")}</Button>
        : <Button type="submit" disabled={!changed || locked || referencePending}>{t(command.busy ? "正在提交，请稍候…" : "保存计费与价格")}</Button>}
    </> : <div className="space-y-4">{modelPriceBooks(row).map(({ price }, index) => {
      const rule = pricingObject(price.rule);
      return rule.mode === "follow" ? <p key={index} className="text-sm text-ink-secondary">{t("跟随上级供货价")} × {String(rule.multiplier)}</p>
        : <PriceRates key={index} components={rule.components} />;
    })}</div>}
  </form>;
}
