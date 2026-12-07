"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { useI18n } from "@/components/i18n";
import { request } from "@/lib/api-client";
import { ReferenceChecklist } from "./reference-checklist";
import { type RecordChoice } from "./record-picker";
import { ErrorPanel } from "./shared";
import { Preset, PresetList } from "./onboarding-types";
import { selectStyle, useOnboardingCommand } from "./onboarding-connections";

export type BuyerRate = RecordChoice & { multiplier: string };
export type Policy = { retail: string; list: boolean; buyers: BuyerRate[]; date: string };
export function targets(buyers: BuyerRate[]) {
  return buyers.map((b) => ({ operator_id: b.value, multiplier: b.multiplier }));
}

export function OnboardingPrices({
  base,
  value,
  change,
  disabled,
}: {
  base: string;
  value: Policy;
  change: (p: Policy) => void;
  disabled: boolean;
}) {
  const { t } = useI18n();
  const path = base + "/onboarding/presets";
  const presets = useQuery({
    queryKey: ["onboarding-presets", base],
    queryFn: ({ signal }) => request(path, PresetList, { signal }),
  });
  const [name, setName] = useState("");
  const command = useOnboardingCommand();
  function choose(n: string) {
    setName(n);
    const preset = presets.data?.items.find((p) => p.name === n);
    if (preset)
      change({
        ...value,
        retail: preset.retail_multiplier,
        list: preset.list,
        buyers: (preset.targets || []).map((b) => ({
          value: b.operator_id,
          label: b.name || value.buyers.find((row) => row.value === b.operator_id)?.label || b.operator_id,
          multiplier: b.multiplier,
        })),
      });
  }
  async function save() {
    const p = await command.post(path, Preset, {
      name: name.trim(),
      version: presets.data?.items.find((p) => p.name === name.trim())?.version || 0,
      retail_multiplier: value.retail,
      list: value.list,
      targets: targets(value.buyers),
    });
    if (p) {
      setName(p.name);
      await presets.refetch();
    }
  }
  return (
    <fieldset disabled={disabled || command.busy} className="space-y-4">
      <legend className="mb-2 font-semibold">{t("定价与授权")}</legend>
      {!!presets.data?.items.length && (
        <label className="block text-sm">
          {t("经营方案")}
          <select
            className={selectStyle}
            value={presets.data.items.some((p) => p.name === name) ? name : ""}
            onChange={(e) => choose(e.target.value)}
          >
            <option value="">{t("请选择")}</option>
            {presets.data.items.map((p) => (
              <option key={p.name}>{p.name}</option>
            ))}
          </select>
        </label>
      )}
      <div className="grid gap-3 sm:grid-cols-2">
        <label className="text-sm">
          {t("零售价倍率")}
          <Input
            inputMode="decimal"
            value={value.retail}
            onChange={(e) => change({ ...value, retail: e.target.value })}
          />
        </label>
        <label className="text-sm">
          {t("生效时间")}
          <Input
            type="datetime-local"
            value={value.date}
            onChange={(e) => change({ ...value, date: e.target.value })}
          />
        </label>
      </div>
      <label className="block text-sm">
        <input
          type="checkbox"
          checked={value.list}
          onChange={(e) => change({ ...value, list: e.target.checked })}
        />{" "}
        {t("本方上架")}
      </label>
      <ReferenceChecklist
        path={base + "/references/buyers"}
        title="授权给直属下级"
        searchLabel="搜索直属下级"
        emptyLabel="暂无直属下级"
        noMatchesLabel="未找到匹配的直属下级"
        selected={value.buyers}
        limit={50}
        onChange={(rows) =>
          change({
            ...value,
            buyers: rows.map((r) => ({
              ...r,
              multiplier: value.buyers.find((b) => b.value === r.value)?.multiplier || value.retail,
            })),
          })
        }
      />
      {value.buyers.map((b) => (
        <label key={b.value} className="grid gap-2 text-sm sm:grid-cols-[1fr_9rem] sm:items-center">
          <span>
            {b.label} · {t("供货价倍率")}
          </span>
          <Input
            inputMode="decimal"
            value={b.multiplier}
            onChange={(e) =>
              change({
                ...value,
                buyers: value.buyers.map((row) =>
                  row.value === b.value ? { ...row, multiplier: e.target.value } : row,
                ),
              })
            }
          />
        </label>
      ))}
      <details className="text-sm">
        <summary className="cursor-pointer">{t("保存为经营方案")}</summary>
        <div className="mt-2 flex gap-2">
          <Input
            aria-label={t("方案名称")}
            placeholder={t("方案名称")}
            value={name}
            onChange={(e) => setName(e.target.value)}
            maxLength={80}
          />
          <Button
            variant="outline"
            disabled={!name.trim() || presets.isPending || presets.isError}
            onClick={() => void save()}
          >
            {t("保存")}
          </Button>
        </div>
      </details>
      {command.error != null && <ErrorPanel error={command.error} />}
      {presets.isError && <ErrorPanel error={presets.error} retry={() => void presets.refetch()} />}
    </fieldset>
  );
}
