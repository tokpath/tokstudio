"use client";

import { useEffect, useId, useRef, useState, type FormEvent } from "react";
import { ChevronDown } from "lucide-react";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { CommandResultSchema, type Entity, type JSONValue, type Operation } from "@/lib/contracts";
import { APIError } from "@/lib/api-client";
import { ConfigurationEditor } from "./operation-config-editor";
import { ConfigurationError, prepareConfiguration, validateModelConfiguration, validatePriceConfiguration } from "./operation-config";
import { ErrorPanel, Notice, useCommand } from "./shared";
import { PriceRates } from "./pricing-cards";
import { ModelPriceEditor } from "./model-price-editor";
import { ModelPricingTargets } from "./model-pricing-targets";
import {
  billingOperationNames, billingProfileIdentity, groupBillingProfiles, inheritedModelPriceBooks, modelBillingProfiles, modelPriceBooks,
  priceBookForTarget, priceDraftIdentity, priceEditorDraft, priceMeters, priceTargetScope, pricingEditorSchemas, pricingObject,
  projectPriceDraft, selectedPriceBooks,
} from "./model-pricing-config";

type RecordValue = Record<string, JSONValue>;

function localTime(value: string) {
  if (!value) return "";
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? "" : new Date(date.getTime() - date.getTimezoneOffset() * 60_000).toISOString().slice(0, 16);
}

export function ModelPricingForm({ row, operatorID, operation, allowFollow, allowDownstream, onBlockedChange, initialBuyerID = "" }: {
  row: Entity; operatorID: string; operation?: Operation; allowFollow: boolean; allowDownstream: boolean;
  onBlockedChange: (blocked: boolean) => void; initialBuyerID?: string;
}) {
  const { t, locale } = useI18n();
  const timeID = useId();
  const billingHelpID = useId();
  const priceErrorID = useId();
  const form = useRef<HTMLFormElement>(null);
  const submitted = useRef<unknown>(undefined);
  const canEditPrices = !!operation;
  const canEditBilling = canEditPrices && row.values.can_edit_billing === true;
  const [profiles] = useState(() => modelBillingProfiles(row));
  const [groups] = useState(() => groupBillingProfiles(profiles));
  const [books] = useState(() => modelPriceBooks(row));
  const [inheritedBooks] = useState(() => inheritedModelPriceBooks(row));
  const [layer, setLayer] = useState("regular");
  const [targets, setTargets] = useState(() => {
    const initial = [allowDownstream ? initialBuyerID : ""];
    const { plannedTargets } = selectedPriceBooks(books, initial, layer);
    return allowDownstream && plannedTargets.length ? plannedTargets : initial;
  });
  const { selectedBooks, plannedTargets, plan } = selectedPriceBooks(books, targets, layer);
  const [priceEdits, setPriceEdits] = useState<RecordValue>();
  const [selected, setSelected] = useState(() => plan?.operations?.filter(op => op in profiles) || groups[0]?.operations || []);
  const [profile, setProfile] = useState(() => profiles[selected[0]] || { input: [], output: [] });
  const [effectiveAt, setEffectiveAt] = useState(() => String(plan?.price.effective_at || ""));
  const [error, setError] = useState<ConfigurationError>();
  const [serverNeedsTime, setServerNeedsTime] = useState(false);
  const path = operation?.path || `/api/v1/operators/${encodeURIComponent(operatorID)}/pricing`;
  const command = useCommand(path, CommandResultSchema, operation?.method);
  const { billingSchema, priceSchema } = pricingEditorSchemas(operation || { name: "model_pricing", path, label: "计费与价格", method: "POST", fields: [] }, operatorID);
  const locked = command.busy || command.unresolved;
  const timeError = command.error instanceof APIError && command.error.code === "effective_time_required";
  useEffect(() => { onBlockedChange(locked); return () => onBlockedChange(false); }, [locked, onBlockedChange]);

  const profileKey = billingProfileIdentity(profile);
  const changedOperations = canEditBilling ? selected.filter(op => profileKey !== billingProfileIdentity(profiles[op])) : [];
  const draftProfiles = { ...profiles, ...Object.fromEntries(changedOperations.map(op => [op, profile])) };
  const meters = priceMeters(row, draftProfiles, changedOperations.length > 0);
  const { draft: initialPrice, mixed } = priceEditorDraft(selectedBooks.map((book, index) => book ?? priceBookForTarget(inheritedBooks, targets[index], layer)), layer, meters);
  const visiblePrice = priceEdits ? projectPriceDraft(priceEdits, meters) : initialPrice;
  const priceChanged = targets.length > 0 && priceDraftIdentity(visiblePrice) !== priceDraftIdentity(initialPrice);
  const existingPlan = plan?.operations || [];
  const planConflict = plannedTargets.length > 0 && !plan;
  const planNeedsBillingPermission = existingPlan.length > 0 && !canEditBilling;
  const reschedule = !!plan && (effectiveAt !== plan.price.effective_at || changedOperations.length > 0);
  const includePrice = canEditPrices && (priceChanged || reschedule);
  const saveOperations = changedOperations.length ? changedOperations : includePrice && canEditBilling ? existingPlan : [];
  const saveProfile = changedOperations.length ? profile : profiles[saveOperations[0]];
  const changed = !planConflict && !planNeedsBillingPermission && (includePrice || changedOperations.length > 0);
  const knownScopes = pricingObject(row.values.priced_scopes);
  const priceNeedsTime = includePrice && (layer === "promotion" || selectedBooks.some(Boolean) || targets.some(target => {
    const scope = priceTargetScope(operatorID, target);
    return knownScopes[`${scope.kind}:${scope.seller_id}:${scope.buyer_id || ""}`] === true;
  }));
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

  function choosePriceTargets(nextTargets: string[], nextLayer = layer) {
    const nextPlan = selectedPriceBooks(books, nextTargets, nextLayer).plan;
    setTargets(nextTargets);
    setLayer(nextLayer);
    setError(undefined);
    setServerNeedsTime(false);
    if (timeError) command.reset();
    const changesPlan = nextLayer !== layer || nextPlan !== plan;
    if (changesPlan || !nextTargets.some(target => targets.includes(target))) setPriceEdits(undefined);
    if (changesPlan) setEffectiveAt(String(nextPlan?.price.effective_at || ""));
    if (!changedOperations.length && nextPlan !== plan && nextPlan?.operations?.length) useGroup(nextPlan.operations.filter(op => op in profiles));
  }

  function editPrice(next: RecordValue) {
    if (next.layer !== "regular" && next.layer !== "promotion") return;
    if (next.layer !== layer) choosePriceTargets(targets, next.layer);
    else {
      setPriceEdits(next);
      setError(undefined);
    }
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
    if (locked || command.result || !changed) return;
    try {
      if (timeRequired && !effectiveAt) throw new ConfigurationError("请选择生效时间。", "effective_at");
      let preparedBilling: JSONValue | undefined;
      if (saveOperations.length) {
        preparedBilling = prepareConfiguration(saveProfile, billingSchema.fields!.billing, "计费模板", "billing");
        for (const op of saveOperations) validateModelConfiguration({ action: "billing", operation: op, billing: preparedBilling });
      }
      const time = effectiveAt && new Date(effectiveAt).toISOString();
      let preparedPrices: RecordValue[] = [];
      if (includePrice) {
        const prepared = pricingObject(prepareConfiguration({ price: visiblePrice }, priceSchema));
        const draft = pricingObject(prepared.price);
        preparedPrices = targets.map(target => {
          const price = { ...draft, scope: priceTargetScope(operatorID, target), rule: { ...pricingObject(draft.rule) } };
          validatePriceConfiguration({ price: { ...price, model_id: row.id, effective_at: time } }, row.values.priced_scopes);
          return price;
        });
      }
      const configuration = {
        action: "model_pricing", model_id: row.id, expected_version: Number(row.values.model_version ?? row.version ?? 0),
        ...(preparedBilling && { operations: saveOperations, billing: preparedBilling }),
        ...(preparedPrices.length === 1 && { price: preparedPrices[0] }),
        ...(preparedPrices.length > 1 && { prices: preparedPrices }),
        ...(time && { effective_at: time }),
      };
      setError(undefined);
      submitted.current = { configuration };
      await command.run(submitted.current);
    } catch (problem) {
      showError(problem instanceof ConfigurationError ? problem : new ConfigurationError("请检查输入"));
    }
  }

  useEffect(() => {
    if (timeError) {
      setServerNeedsTime(true);
      form.current?.querySelector<HTMLElement>('[data-config-path="effective_at"] input')?.focus();
    }
  }, [timeError]);

  if (command.result) return <div role="status"><Notice>{command.result.message ? t(command.result.message) : t("计费与价格已保存。")}</Notice></div>;
  const timeInputError = error?.fieldPath === "effective_at";
  return <form ref={form} onSubmit={event => void submit(event)} noValidate className="min-w-0 space-y-5">
    <details className="group/billing border-b border-hairline pb-2">
      <summary className="flex min-h-11 w-fit cursor-pointer list-none items-center gap-2 rounded-control font-semibold focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand sm:min-h-9 [&::-webkit-details-marker]:hidden">
        {t("计费模板")}<ChevronDown className="size-4 text-ink-secondary group-open/billing:rotate-180" aria-hidden="true" />
      </summary>
      <div className="mt-4 space-y-4">
        {canEditBilling ? <>
          {groups.length > 1 && <div className="flex flex-wrap gap-2" role="group" aria-label={t("现有计费模板")}>
            {groups.map(group => <Button key={group.operations[0]} type="button" variant="outline" size="sm" disabled={locked} onClick={() => useGroup(group.operations)}>{selectedLabel(group.operations)}</Button>)}
          </div>}
          <fieldset className="min-w-0 text-sm" disabled={locked} aria-describedby={billingHelpID}>
            <legend className="font-medium">{t("适用能力")}</legend>
            <p id={billingHelpID} className="mt-1 text-xs text-ink-mute">{t("选中的能力共用下方计量规则。")}</p>
            <div className="mt-1 flex flex-wrap gap-x-5 gap-y-1">{Object.keys(profiles).map(op => <label key={op} className="flex min-h-11 items-center gap-2 sm:min-h-9">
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
      <ModelPricingTargets operatorID={operatorID} allowDownstream={allowDownstream} books={[...books, ...inheritedBooks]} layer={layer} targets={targets}
        disabled={locked} onChange={choosePriceTargets} />
      {existingPlan.length > 0 && <Notice>{t("正在编辑待生效的计费与价格计划。")} {selectedLabel(existingPlan)}</Notice>}
      {planConflict && <Notice>
        <p>{t("所选对象中有待生效的计费与价格计划。编辑该计划时须保持原来的定价对象。")}</p>
        <Button className="mt-2" type="button" size="sm" variant="outline" disabled={locked} onClick={() => choosePriceTargets(plannedTargets)}>{t("选中原计划对象")}</Button>
      </Notice>}
      {planNeedsBillingPermission && <Notice>{t("此待生效计划包含计费模板，需要计费模板管理权限才能编辑。")}</Notice>}
      {mixed && !planConflict && <Notice>{t("所选对象的价目不同或部分尚未定价。生效后，所有勾选对象都将使用此处填写的价目。")}</Notice>}
      {targets.length > 0 ? <ModelPriceEditor price={visiblePrice} schema={priceSchema.fields!.price} promotionEnd={localTime(String(visiblePrice.ends_at || ""))}
        disabled={locked} allowFollow={allowFollow} allowResolutionChanges={canEditBilling} reference={row.values.reference_context_prices}
        error={error && !timeInputError ? { path: error.fieldPath, id: priceErrorID } : undefined} change={editPrice} />
        : <p className="text-sm text-ink-secondary">{t("选择定价对象后可编辑价目。")}</p>}
      {error && !timeInputError && <p id={priceErrorID} role="alert" className="text-sm text-danger">{error.localized(locale)}</p>}
      {!!command.error && <ErrorPanel error={command.error} />}
      <div className="th-form-actions items-start justify-between gap-3 py-4 max-sm:static">
        <div className="min-w-0 flex-1 basis-full sm:basis-60" data-config-path="effective_at">
          <label htmlFor={timeID} className="block text-sm font-medium">{t("生效时间")}{timeRequired && <span className="ml-1 text-danger" aria-hidden="true">*</span>}</label>
          <Input id={timeID} className="mt-1 max-w-60" type="datetime-local" value={localTime(effectiveAt)} required={timeRequired} disabled={locked}
            aria-invalid={timeInputError || timeError || undefined} aria-describedby={timeInputError ? `${timeID}-hint ${timeID}-error` : `${timeID}-hint`}
            onChange={event => { setEffectiveAt(event.target.value); setError(undefined); if (timeError) command.reset(); }} />
          <p id={`${timeID}-hint`} className="mt-1.5 text-xs text-ink-mute">{t(timeRequired ? "建议预留五分钟发送通知。" : "留空时，保存后立即生效。")}</p>
          {timeInputError && <p id={`${timeID}-error`} role="alert" className="mt-1.5 text-sm text-danger">{error.localized(locale)}</p>}
        </div>
        <div className="w-full sm:mt-6 sm:w-auto [&>button]:w-full">
          {command.unresolved ? <Button type="button" disabled={command.busy} onClick={() => { void command.run(submitted.current); }}>{t("重试本次操作")}</Button>
            : <Button type="submit" disabled={!changed || locked}>{t(command.busy ? "正在提交，请稍候…" : "保存计费与价格")}</Button>}
        </div>
      </div>
    </> : <div className="space-y-4">{books.map(({ price }, index) => {
      const rule = pricingObject(price.rule);
      return rule.mode === "follow" ? <p key={index} className="text-sm text-ink-secondary">{t("跟随上级供货价")} × {String(rule.multiplier)}</p>
        : <PriceRates key={index} components={rule.components} contextTiers={rule.context_tiers} />;
    })}</div>}
  </form>;
}
