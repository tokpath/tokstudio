"use client";

import { ChevronDown, Check } from "lucide-react";
import { useId, useRef, useState } from "react";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import type { ModelPoolOption } from "@/lib/model-pool-contracts";

export function CustomerPoolSummary({ name, description }: Pick<ModelPoolOption, "name" | "description">) {
  const { t } = useI18n();
  const longDescription = description && (description.length > 120 || description.split("\n").length > 2);
  return <div className="min-w-0">
    <p className="text-sm font-medium [overflow-wrap:anywhere]">{name}</p>
    {description && (longDescription ? <details className="mt-1 text-xs">
      <summary className="w-fit cursor-pointer font-medium text-brand-emphasis">{t("模型池简介")}</summary>
      <p className="mt-1 whitespace-pre-wrap leading-5 text-ink-secondary [overflow-wrap:anywhere]">{description}</p>
    </details> : <p className="mt-1 whitespace-pre-wrap text-xs leading-5 text-ink-secondary [overflow-wrap:anywhere]">{description}</p>)}
  </div>;
}

export function CustomerPoolPicker({ pools, selected, onChoose, disabled }: {
  pools: ModelPoolOption[];
  selected?: ModelPoolOption;
  onChoose: (id: string) => void;
  disabled?: boolean;
}) {
  const { t } = useI18n();
  const id = useId();
  const switchButton = useRef<HTMLButtonElement>(null);
  const [comparing, setComparing] = useState(false);
  const canSwitch = pools.length > 1;
  const showChoices = !selected || canSwitch && comparing;

  if (!pools.length) return null;

  function choose(id: string) {
    if (id !== selected?.id) onChoose(id);
    setComparing(false);
    if (canSwitch) requestAnimationFrame(() => switchButton.current?.focus({ preventScroll: true }));
  }

  return <div className="min-w-0">
    {selected && <div className="flex flex-wrap items-start justify-between gap-x-4 gap-y-1">
      <div className="min-w-0 flex-1 basis-40"><CustomerPoolSummary name={selected.name} description={showChoices ? undefined : selected.description} /></div>
      {canSwitch && <Button ref={switchButton} type="button" variant="ghost" size="sm" className="-my-1.5 shrink-0" aria-expanded={showChoices} aria-controls={id} disabled={disabled} onClick={() => setComparing(open => !open)}>
        {t(showChoices ? "收起" : "切换模型池")}<ChevronDown aria-hidden="true" className={showChoices ? "rotate-180" : undefined} />
      </Button>}
    </div>}
    <div id={id} hidden={!showChoices} className={selected ? "mt-3" : undefined}>
      {!selected && <p className="mb-2 text-sm font-medium">{t("请选择模型池")}</p>}
      {showChoices && <div role="group" aria-label={t("模型池")} className="grid gap-2 sm:grid-cols-2">
        {pools.map((pool, index) => {
          const checked = pool.id === selected?.id;
          const descriptionID = `${id}-${index}`;
          return <button key={pool.id} type="button" aria-label={pool.name} aria-pressed={checked} aria-describedby={pool.description ? descriptionID : undefined} disabled={disabled}
            className={`flex min-w-0 items-start justify-between gap-2 rounded-control border px-3 py-2.5 text-left focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand disabled:opacity-60 ${checked ? "border-brand/60 bg-brand-soft" : "border-hairline bg-canvas-raised hover:border-brand/50"}`}
            onClick={() => choose(pool.id)}>
            <span className="min-w-0 text-sm font-medium [overflow-wrap:anywhere]">
              {pool.name}
              {pool.description && <span id={descriptionID} className="mt-1 block whitespace-pre-wrap text-xs font-normal leading-5 text-ink-secondary">{pool.description}</span>}
            </span>
            {checked && <Check aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-brand-emphasis" />}
          </button>;
        })}
      </div>}
    </div>
  </div>;
}
