"use client";

import { useEffect, useId, useRef, type ReactNode } from "react";
import { Check, Eclipse, Layers, Orbit, Shapes, Sparkle, Sun } from "lucide-react";
import { poolText, poolGroupLabels } from "@/lib/pool-text";
import { useI18n } from "@/components/i18n";
import type { ModelPoolOption } from "@/lib/model-pool-contracts";
import { localizeNumberText } from "@/lib/i18n";
import { compareDecimal, formatDecimal } from "@/lib/decimal";

// Keep an empty group distinct from no group filter, including in deep links.
export function poolGroup(pool: Pick<ModelPoolOption, "group_id" | "group_name">) {
  return pool.group_id ? "id-" + pool.group_id : "g-" + (pool.group_name || "");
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
    const group = poolGroup(pool);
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
  // Old links address a group by its exact source name. A name can later
  // belong to more than one group, so require an explicit choice in that case.
  const matches = sections.filter(section => section.id === groupParam ||
    groupParam === "g-" + (section.name || "") ||
    section.items[0].group_aliases?.some(alias => groupParam === "g-" + alias));
  const ambiguous = !preferred && matches.length > 1;
  const group = preferred ? sections.find(s => s.id === poolGroup(preferred)) :
    ambiguous ? undefined : matches[0] ?? sections[0];
  const selected = strict && requested && !preferred ? undefined : preferred ?? group?.items[0];
  return { sections, group, selected, ambiguous };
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
  const { t, locale } = useI18n();
  const id = useId();
  const { sections, group, selected } = directory;
  const labels = poolGroupLabels(sections.map(section => section.items[0]), locale, t("未分组"));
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
        {sections.map((section, index) => <button type="button" key={section.id} disabled={disabled}
          aria-controls={id} aria-pressed={section.id===group?.id}
          onClick={() => onChoose(section.id ===group?.id && selected ? selected : section.items[0])}>
          <GroupMark name={section.name}/>
          <span>{labels[index]}</span>
          <span className="th-group-count">{section.items.length}</span>
        </button>)}
      </div>}
      {tools}
    </div>
    {directory.ambiguous && <p className="text-sm text-ink-secondary" role="status">{t("旧链接匹配到多个分组，请重新选择分组。")}</p>}
    {children}
    <div ref={strip} id={id} className="th-pool-grid" role="group" aria-label={t("模型池")}>
      {group?.items.map(pool => {
        const { description } = poolText(pool, locale);
        const active = pool.id === selected?.id;
        const count = pool.model_count ?? pool.models?.length;
        return <button type="button" key={pool.id} className="th-pool-tile" disabled={disabled}
          aria-pressed={active} aria-label={pool.name} aria-describedby={id+pool.id} title={description || pool.name}
          onClick={() => onChoose(pool)}>
          <span className="th-pool-line-one">
            <span className="th-pool-name">{pool.name}</span>
            <Multiplier value={pool.multiplier}/>
          </span>
          <span id={id+pool.id} className="th-pool-meta">
            {pool.multiplier && <span className="sr-only">{t("价格倍率")} {pool.multiplier}×</span>}
            {count!==undefined && <span className="shrink-0"><Layers size={12} aria-hidden/>{t("{count} 个模型", {count})}</span>}
            {meta ? meta(pool) : description && <span className="truncate">{description}</span>}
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
  const { locale } = useI18n();
  const { description } = poolText(pool, locale);
  return <div className="th-pool-headline">
    <div className="min-w-0">
      <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1">
        <h2 className="text-[17px] font-semibold tracking-tight [overflow-wrap:anywhere]">{pool.name}</h2>
        <Multiplier value={pool.multiplier}/>{children}
      </div>
      {description && <p className="mt-1.5 whitespace-pre-wrap text-[13px] leading-5 text-ink-secondary [overflow-wrap:anywhere]">{description}</p>}
    </div>
    {actions && <div className="flex flex-wrap items-center gap-2">{actions}</div>}
  </div>;
}
