"use client";

import { useEffect, useId, useRef, type ReactNode } from "react";
import { Check, Eclipse, Layers, Orbit, Shapes, Sparkle, Sun } from "lucide-react";
import { useI18n } from "@/components/i18n";
import type { ModelPoolOption } from "@/lib/model-pool-contracts";
import { localizeNumberText } from "@/lib/i18n";
import { compareDecimal, formatDecimal } from "@/lib/decimal";

// Keep an empty group distinct from no group filter, including in deep links.
export function poolGroup(group?: string) {
  return "g-" + (group || "");
}

type Pool = ModelPoolOption & { model_count?: number };
function GroupMark({ name }: { name?: string }) {
  const kind = name?.trim().toLowerCase();
  const Icon = kind === "claude" ? Sun : kind === "openai" ? Orbit : kind === "gemini" ? Sparkle :
    kind === "grok" ? Eclipse : Shapes;
  return <span className="th-group-symbol" data-kind={kind} aria-hidden><Icon size={17} strokeWidth={2.2}/></span>;
}

export function poolSections<T extends Pool>(pools: T[], requested: string, groupParam: string, strict = true) {
  const groups = new Map<string, T[]>();
  for (const pool of pools) {
    const group = poolGroup(pool.group_name);
    const items = groups.get(group) ?? [];
    items.push(pool);
    groups.set(group, items);
  }
  const sections = Array.from(groups, ([id, items]) => ({
    id,
    name: items[0].group_name,
    items: items.sort((a,b) => compareDecimal(b.multiplier || "1", a.multiplier || "1") ||
      a.name.localeCompare(b.name, undefined, {numeric:true})),
  })).sort((a,b) => Number(!!b.name) - Number(!!a.name) || b.items.length - a.items.length ||
    a.id.localeCompare(b.id));
  const preferred = pools.find(p => p.id === requested);
  const group = sections.find(g => g.id === (preferred ? poolGroup(preferred.group_name) : groupParam)) ?? sections[0];
  const selected = strict && requested && !preferred ? undefined : preferred ?? group?.items[0];
  return { sections, group, selected };
}

export function Multiplier({ value }: { value?: string }) {
  const { t, locale } = useI18n();
  if (!value) return null;
  const text = localizeNumberText(formatDecimal(value, false), locale);
  return <span className="th-factor" aria-label={t("价格倍率") + " " + text + "×"}>{text}×</span>;
}

export function PoolNavigator<T extends Pool>({ directory, disabled, onChoose, meta, tools, children }: {
  directory: ReturnType<typeof poolSections<T>>;
  disabled?: boolean;
  onChoose: (pool:T) => void;
  meta?: (pool:T) => ReactNode;
  tools?: ReactNode;
  children?: ReactNode;
}) {
  const { t } = useI18n();
  const id = useId();
  const { sections, group, selected } = directory;
  const strip = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const grid = strip.current;
    const current = grid?.querySelector<HTMLButtonElement>('[aria-pressed=true]');
    if (!grid || !current || grid.scrollWidth <= grid.clientWidth) return;
    // Move only the horizontal strip, never the document or the user's search field.
    const left = current.getBoundingClientRect().left - grid.getBoundingClientRect().left;
    if (left < 0 || left + current.offsetWidth > grid.clientWidth) grid.scrollLeft += left - 2;
  }, [group?.id, selected?.id]);
  return <div className="th-pool-browser">
    <div className="th-pool-tools">
      {!!sections.length && <div role="group" aria-label={t("分组")} className="th-group-switch">
        {sections.map(section => <button type="button" key={section.id} disabled={disabled}
          aria-controls={id} aria-pressed={section.id===group.id}
          onClick={() => onChoose(section.id === group.id && selected ? selected : section.items[0])}>
          <GroupMark name={section.name}/>
          <span>{section.name || t("未分组")}</span>
          <span className="th-group-count">{section.items.length}</span>
        </button>)}
      </div>}
      {tools}
    </div>
    {children}
    <div ref={strip} id={id} className="th-pool-grid" role="group" aria-label={t("模型池")}>
      {group?.items.map(pool => {
        const active = pool.id === selected?.id;
        const count = pool.model_count ?? pool.models?.length;
        return <button type="button" key={pool.id} className="th-pool-tile" disabled={disabled}
          aria-pressed={active} aria-label={pool.name} aria-describedby={id+pool.id} title={pool.description || pool.name}
          onClick={() => onChoose(pool)}>
          <span className="th-pool-line-one">
            <span className="th-pool-name">{pool.name}</span>
            <Multiplier value={pool.multiplier}/>
          </span>
          <span id={id+pool.id} className="th-pool-meta">
            {pool.multiplier && <span className="sr-only">{t("价格倍率")} {pool.multiplier}×</span>}
            {count!==undefined && <span className="shrink-0"><Layers size={12} aria-hidden/>{t("{count} 个模型", {count})}</span>}
            {meta ? meta(pool) : pool.description && <span className="truncate">{pool.description}</span>}
            {active && <Check className="ml-auto size-3.5 shrink-0 text-brand-emphasis" aria-hidden/>}
          </span>
        </button>;
      })}
    </div>
  </div>;
}

export function PoolHeadline({ pool, children, actions }: {
  pool: Pool; children?: ReactNode; actions?: ReactNode;
}) {
  return <div className="th-pool-headline">
    <div className="min-w-0">
      <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1">
        <h2 className="text-[17px] font-semibold tracking-tight [overflow-wrap:anywhere]">{pool.name}</h2>
        <Multiplier value={pool.multiplier}/>{children}
      </div>
      {pool.description && <p className="mt-1.5 whitespace-pre-wrap text-[13px] leading-5 text-ink-secondary [overflow-wrap:anywhere]">{pool.description}</p>}
    </div>
    {actions && <div className="flex flex-wrap items-center gap-2">{actions}</div>}
  </div>;
}
