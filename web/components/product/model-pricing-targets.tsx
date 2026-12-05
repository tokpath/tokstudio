"use client";

import { useState } from "react";
import { useI18n } from "@/components/i18n";
import { priceBookForTarget, type PriceBook } from "./model-pricing-config";
import { ChecklistChoice, ReferenceChecklist } from "./reference-checklist";
import type { RecordChoice } from "./record-picker";

export function ModelPricingTargets({ operatorID, allowDownstream, books, layer, targets, disabled, onChange }: {
  operatorID: string;
  allowDownstream: boolean;
  books: PriceBook[];
  layer: string;
  targets: string[];
  disabled: boolean;
  onChange: (targets: string[]) => void;
}) {
  const { t } = useI18n();
  const [savedBuyers, setSavedBuyers] = useState<RecordChoice[]>([]);
  const retail = targets.includes("");
  const selectedBuyers = targets.filter(Boolean).map(value => savedBuyers.find(buyer => buyer.value === value) ?? {
    value, label: priceBookForTarget(books, value, layer)?.name || t("已选择关联记录"),
  });

  function detail(target: string) {
    const book = priceBookForTarget(books, target, layer);
    const unit = t(target ? "采购 ATG" : "客户 ATG");
    const state = t(book ? book.status === "scheduled" ? "待生效" : "已生效" : "尚未定价");
    return `${unit} · ${state}`;
  }

  return <fieldset className="min-w-0 space-y-3 rounded-control border border-hairline p-4 text-sm" disabled={disabled}>
    <legend className="px-2 font-medium">{t("本次定价范围")}</legend>
    <p className="text-xs leading-5 text-ink-secondary">{t("勾选一个或多个定价对象，共用下方的价目和生效时间。")}</p>
    <ChecklistChoice label={t("客户零售价")} detail={detail("")} checked={retail} disabled={disabled}
      onChange={checked => onChange(checked ? ["", ...targets] : targets.filter(Boolean))} />
    {allowDownstream && <ReferenceChecklist path={`/api/v1/operators/${encodeURIComponent(operatorID)}/references/buyers`}
      title="对下级供货价" searchLabel="搜索直属下级" emptyLabel="暂无直属下级" noMatchesLabel="未找到匹配的直属下级" loadingLabel="正在加载直属下级…"
      selected={selectedBuyers} disabled={disabled} choiceDetail={buyer => detail(buyer.value)} onChange={selected => {
        setSavedBuyers(selected);
        const buyers = selected.map(buyer => buyer.value);
        onChange(retail ? ["", ...buyers] : buyers);
      }} />}
    <p aria-live="polite" className="text-xs text-ink-secondary">{t("已选 {count} 个定价对象", { count: targets.length })}</p>
  </fieldset>;
}
