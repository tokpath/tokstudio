"use client";

import { poolGroupLabels, poolMatches, poolText } from "@/lib/pool-text";
import { Multiplier, poolGroup } from "./pool-navigator";
import { ChevronDown, Check } from "lucide-react";
import { useId, useRef, useState, type ReactNode } from "react";
import { useI18n } from "@/components/i18n";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import type { ModelPoolOption } from "@/lib/model-pool-contracts";

export function CustomerPoolSummary(props: Pick<ModelPoolOption, "name" | "names" | "description" | "descriptions" | "group_name" | "group_names" | "multiplier">) {
  const { t, locale } = useI18n();
  const { multiplier } = props;
  const { name, description, group: group_name } = poolText(props, locale);
  const longDescription = description && (description.length > 120 || description.split("\n").length > 2);
  return <div className="min-w-0">
    <p className="text-sm font-medium [overflow-wrap:anywhere]">{group_name && <span className="mr-2 font-normal text-ink-mute">{group_name} /</span>}{name} <Multiplier value={multiplier}/></p>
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
  const { t, locale } = useI18n();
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
      <div className="min-w-0 flex-1 basis-40"><CustomerPoolSummary group_name={selected.group_name} group_names={selected.group_names} descriptions={showChoices ? undefined : selected.descriptions} multiplier={selected.multiplier} names={selected.names} name={selected.name} description={showChoices ? undefined : selected.description} /></div>
      {canSwitch && <Button ref={switchButton} type="button" variant="ghost" size="sm" className="-my-1.5 shrink-0" aria-expanded={showChoices} aria-controls={id} disabled={disabled} onClick={() => setComparing(open => !open)}>
        {t(showChoices ? "收起" : "切换模型池")}<ChevronDown aria-hidden="true" className={showChoices ? "rotate-180" : undefined} />
      </Button>}
    </div>}
    <div id={id} hidden={!showChoices} className={selected ? "mt-3" : undefined}>
      {!selected && <p className="mb-2 text-sm font-medium">{t("请选择模型池")}</p>}
      {showChoices && <div role="group" aria-label={t("模型池")} ><PoolGroups pools={pools} columns="sm:grid-cols-2">{pool => {
          const checked = pool.id === selected?.id;
          const descriptionID = `${id}-${pool.id}`;
          const { name, description } = poolText(pool, locale);
          return <button key={pool.id} type="button" aria-label={name} aria-pressed={checked} aria-describedby={description ? descriptionID : undefined} disabled={disabled}
            className={`flex min-w-0 items-start justify-between gap-2 rounded-control border px-3 py-2.5 text-left focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand disabled:opacity-60 ${checked ? "border-brand/60 bg-brand-soft" : "border-hairline bg-canvas-raised hover:border-brand/50"}`}
            onClick={() => choose(pool.id)}>
            <span className="min-w-0 text-sm font-medium [overflow-wrap:anywhere]">
              {name} <Multiplier value={pool.multiplier}/>
              {description && <span id={descriptionID} className="mt-1 block whitespace-pre-wrap text-xs font-normal leading-5 text-ink-secondary">{description}</span>}
            </span>
            {checked && <Check aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-brand-emphasis" />}
          </button>;
        }}</PoolGroups>
      </div>}
    </div>
  </div>;
}

export function PoolGroups<T extends ModelPoolOption>({pools,columns,children,search=true}:{
 pools:T[];columns:string;children:(pool:T)=>ReactNode;search?:boolean
}) {
 const { t, locale } = useI18n();
 const [term,setTerm]=useState("");
 const filter=term.trim().toLowerCase();
 const groups=new Map<string,T[]>();
 const searchable=search && pools.length>=5;
 for(const p of pools) {
  const group=poolGroup(p);
  if(searchable && filter && !poolMatches(p, filter) && !p.models?.some(value=>value.toLowerCase().includes(filter)))continue;
  if(!groups.has(group))groups.set(group,[]);
  groups.get(group)!.push(p);
 }
 const labels=poolGroupLabels(Array.from(groups.values(), items => items[0]), locale, t("未分组"));
 return <div className="min-w-0 space-y-4">
  {searchable && <Input type="search" aria-label={t("搜索分组、模型池或模型")} placeholder={t("搜索分组、模型池或模型")} value={term} onChange={e=>setTerm(e.target.value)}/>}
  {!groups.size && <p role="status" className="py-3 text-sm text-ink-mute">{t("没有匹配的模型")}</p>}
  {Array.from(groups,([group,items],index)=><div key={group} className="min-w-0">
    {(items[0].group_name || groups.size>1) && <p className="mb-2 flex items-center gap-3 break-all text-sm font-medium text-ink-secondary">{labels[index]}<span className="h-px flex-1 bg-hairline"/></p>}
    <div className={`grid gap-3 ${columns}`}>{items.map(children)}</div>
  </div>)}
 </div>;
}
