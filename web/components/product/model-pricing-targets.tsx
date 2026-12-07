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
  const savedBuyersByID = new Map(savedBuyers.map(buyer => [buyer.value, buyer]));
  const selectedBuyers = targets.filter(Boolean).map(value => savedBuyersByID.get(value) ?? {
    value, label: priceBookForTarget(books, value, layer)?.name || t("已选择关联记录"),
  });

  function status(target: string) {
    const book = priceBookForTarget(books, target, layer);
    return t(book ? book.status === "scheduled" ? "待生效" : "已生效" : "尚未定价");
  }

  return <fieldset className="min-w-0" disabled={disabled}>
    <legend className="text-base font-semibold">{t("本次定价范围")}</legend>
    <div className="mt-2 space-y-2">
      <ChecklistChoice row label={t("客户零售价")} detail={`${t("客户 ATG")} · ${status("")}`} checked={retail} disabled={disabled}
        onChange={checked => onChange(checked ? ["", ...targets] : targets.filter(Boolean))} />
      {allowDownstream && <div className="border-t border-hairline pt-2">
        <ReferenceChecklist path={`/api/v1/operators/${encodeURIComponent(operatorID)}/references/buyers`} layout="rows" unit="采购 ATG"
          title="对下级供货价" searchLabel="搜索直属下级" emptyLabel="暂无直属下级" noMatchesLabel="未找到匹配的直属下级" loadingLabel="正在加载直属下级…"
          selected={selectedBuyers} disabled={disabled} choiceDetail={buyer => status(buyer.value)} onChange={selected => {
            setSavedBuyers(selected);
            const buyers = selected.map(buyer => buyer.value);
            onChange(retail ? ["", ...buyers] : buyers);
          }} />
      </div>}
      <div className={targets.length > 1 ? "flex flex-wrap items-baseline gap-x-3 gap-y-1 text-xs text-ink-secondary" : "sr-only"}>
        <p aria-live="polite">{t("已选 {count} 个定价对象", { count: targets.length })}</p>
        {targets.length > 1 && <p className="text-ink-mute">{t("勾选一个或多个定价对象，共用下方的价目和生效时间。")}</p>}
      </div>
    </div>
  </fieldset>;
}
