"use client";

import { useDeferredValue, useId, useState, type ReactNode } from "react";
import { useInfiniteQuery } from "@tanstack/react-query";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { request } from "@/lib/api-client";
import { ReferenceSchema, type RecordChoice } from "./record-picker";
import { ErrorPanel } from "./shared";

export function ChecklistChoice({ label, detail, checked, disabled, row = false, onChange }: {
  label: string;
  detail?: ReactNode;
  checked: boolean;
  disabled?: boolean;
  row?: boolean;
  onChange: (checked: boolean) => void;
}) {
  const id = useId();
  return <label className={row
    ? "flex min-h-11 min-w-0 cursor-pointer items-center gap-3 rounded-control px-2 py-1.5 text-sm hover:bg-canvas has-[:checked]:bg-brand-soft/30 has-[:disabled]:cursor-default sm:min-h-9"
    : "flex min-h-11 min-w-0 items-center gap-3 rounded-control border border-hairline px-3 py-2 text-sm has-[:checked]:border-brand/40 has-[:checked]:bg-brand-soft/30"}>
    <input type="checkbox" className="size-4 shrink-0 accent-brand" aria-label={label} aria-describedby={detail ? id : undefined}
      checked={checked} disabled={disabled} onChange={event => onChange(event.target.checked)} />
    <span className={row ? "flex min-w-0 flex-1 flex-wrap items-baseline justify-between gap-x-4 gap-y-0.5 break-words" : "min-w-0 break-words"}>
      <span className="block min-w-0 font-medium">{label}</span>
      {detail && <span id={id} className="block min-w-0 text-xs text-ink-mute">{detail}</span>}
    </span>
  </label>;
}

export function ReferenceChecklist({ path, parameters = "", title, unit, layout = "cards", searchLabel, emptyLabel, noMatchesLabel,
  loadingLabel = "正在加载当前记录…", selected, disabled, limit, canSelect = () => true, choiceDetail, onChange }: {
  path: string;
  parameters?: string;
  title: string;
  unit?: string;
  layout?: "cards" | "rows";
  searchLabel: string;
  emptyLabel: string;
  noMatchesLabel: string;
  loadingLabel?: string;
  selected: RecordChoice[];
  disabled?: boolean;
  limit?: number;
  canSelect?: (choice: RecordChoice) => boolean;
  choiceDetail?: (choice: RecordChoice) => ReactNode;
  onChange: (selected: RecordChoice[]) => void;
}) {
  const { t } = useI18n();
  const headingID = useId();
  const [search, setSearch] = useState("");
  const query = useDeferredValue(search.trim());
  const isCurrentQuery = search.trim() === query;
  const references = useInfiniteQuery({
    queryKey: ["references", path, "checklist", parameters, query], staleTime: 0,
    initialPageParam: "",
    queryFn: ({ pageParam, signal }) => {
      const params = new URLSearchParams(parameters);
      params.set("q", query);
      params.set("cursor", pageParam);
      return request(`${path}?${params}`, ReferenceSchema, { signal });
    },
    getNextPageParam: page => page.next_cursor || undefined,
  });
  const matches = isCurrentQuery ? references.data?.pages.flatMap(page => page.items) ?? [] : [];
  const selectedByID = new Map(selected.map(choice => [choice.value, choice]));
  const loadedByID = new Map(matches.map(choice => [choice.value, choice]));
  const visible = [...loadedByID.values(), ...selected.filter(choice => !loadedByID.has(choice.value))];
  const selectable = [...loadedByID.values()].filter(canSelect);
  const addable = selectable.filter(choice => !selectedByID.has(choice.value));
  const remaining = limit === undefined ? Infinity : limit - selected.length;
  const rows = layout === "rows";
  const noMatches = isCurrentQuery && references.isSuccess && !matches.length;
  const empty = noMatches && !search && !visible.length && !references.hasNextPage;
  const showSearch = !rows || !empty;
  const unitID = unit && visible.length > 0 ? `${headingID}-unit` : undefined;
  const selectAll = selectable.length > 1 && <Button type="button" size="sm" variant={rows ? "ghost" : "outline"}
    disabled={disabled || !addable.length || addable.length > remaining} onClick={() => onChange([...selected, ...addable])}>{t("全选当前结果")}</Button>;
  const searchInput = showSearch && <Input type="search" maxLength={200}
    className={rows ? "min-w-0 sm:h-9 sm:min-h-9 sm:w-56" : "sm:max-w-64"} aria-label={t(searchLabel)} placeholder={t(searchLabel)}
    value={search} disabled={disabled} onChange={event => setSearch(event.target.value)}
    onKeyDown={event => { if (event.key === "Enter") event.preventDefault(); }} />;

  return <section aria-labelledby={headingID} aria-describedby={unitID} className={rows ? "min-w-0 space-y-2" : "min-w-0 space-y-3"}>
    <div className="flex flex-wrap items-center justify-between gap-2">
      <div className="flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-1">
        <h3 id={headingID} className="text-sm font-medium">{t(title)}</h3>
        {!showSearch && <p className="text-xs text-ink-mute">{t(emptyLabel)}</p>}
        {unit && unitID && <p id={unitID} className="text-xs text-ink-mute">{t(unit)}</p>}
      </div>
      {rows ? (showSearch || selectAll) && <div className="flex w-full min-w-0 flex-wrap items-center gap-2 sm:w-auto">
        {searchInput}{selectAll}
      </div> : searchInput}
    </div>
    {(!isCurrentQuery || references.isPending) && <p role="status" className="text-xs text-ink-mute">{t(loadingLabel)}</p>}
    {references.isError && <ErrorPanel error={references.error} compact retry={() => void references.refetch()} />}
    {showSearch && noMatches && <p className="text-xs text-ink-mute">{t(query ? noMatchesLabel : emptyLabel)}</p>}
    {!rows && selectAll}
    {visible.length > 0 && <div className={rows
      ? "max-h-56 space-y-0.5 overflow-y-auto py-0.5 sm:max-h-48"
      : "grid max-h-72 gap-2 overflow-y-auto p-0.5 sm:grid-cols-2"}>
      {visible.map(choice => {
        const checked = selectedByID.has(choice.value);
        return <ChecklistChoice key={choice.value} label={choice.label} detail={choiceDetail?.(choice)} row={rows} checked={checked}
          disabled={disabled || !checked && (remaining <= 0 || !canSelect(choice))}
          onChange={next => onChange(next ? [...selected, choice] : selected.filter(item => item.value !== choice.value))} />;
      })}
    </div>}
    {isCurrentQuery && references.hasNextPage && <Button type="button" size="sm" variant={rows ? "ghost" : "outline"} disabled={disabled || references.isFetching}
      onClick={() => void references.fetchNextPage()}>{t("加载更多")}</Button>}
  </section>;
}
