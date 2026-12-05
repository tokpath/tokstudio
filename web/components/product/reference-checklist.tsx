"use client";

import { useDeferredValue, useId, useState, type ReactNode } from "react";
import { useInfiniteQuery } from "@tanstack/react-query";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { request } from "@/lib/api-client";
import { ReferenceSchema, type RecordChoice } from "./record-picker";
import { ErrorPanel } from "./shared";

export function ChecklistChoice({ label, detail, checked, disabled, onChange }: {
  label: string;
  detail?: ReactNode;
  checked: boolean;
  disabled?: boolean;
  onChange: (checked: boolean) => void;
}) {
  const id = useId();
  return <label className="flex min-h-11 min-w-0 items-center gap-3 rounded-control border border-hairline px-3 py-2 text-sm has-[:checked]:border-brand/40 has-[:checked]:bg-brand-soft/30">
    <input type="checkbox" className="size-4 shrink-0 accent-brand" aria-label={label} aria-describedby={detail ? id : undefined}
      checked={checked} disabled={disabled} onChange={event => onChange(event.target.checked)} />
    <span className="min-w-0 break-words">
      <span className="block font-medium">{label}</span>
      {detail && <span id={id} className="block text-xs text-ink-mute">{detail}</span>}
    </span>
  </label>;
}

export function ReferenceChecklist({ path, parameters = "", title, searchLabel, emptyLabel, noMatchesLabel,
  loadingLabel = "正在加载当前记录…", selected, disabled, limit, canSelect = () => true, choiceDetail, onChange }: {
  path: string;
  parameters?: string;
  title: string;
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

  return <section aria-labelledby={headingID} className="min-w-0 space-y-3">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <h3 id={headingID} className="text-sm font-medium">{t(title)}</h3>
      <Input type="search" maxLength={200} className="sm:max-w-64" aria-label={t(searchLabel)} placeholder={t(searchLabel)}
        value={search} disabled={disabled} onChange={event => setSearch(event.target.value)}
        onKeyDown={event => { if (event.key === "Enter") event.preventDefault(); }} />
    </div>
    {(!isCurrentQuery || references.isPending) && <p role="status" className="text-xs text-ink-mute">{t(loadingLabel)}</p>}
    {references.isError && <ErrorPanel error={references.error} compact retry={() => void references.refetch()} />}
    {isCurrentQuery && references.isSuccess && !matches.length && <p className="text-xs text-ink-mute">{t(query ? noMatchesLabel : emptyLabel)}</p>}
    {selectable.length > 1 && <Button type="button" size="sm" variant="outline" disabled={disabled || !addable.length || addable.length > remaining}
      onClick={() => onChange([...selected, ...addable])}>{t("全选当前结果")}</Button>}
    {visible.length > 0 && <div className="grid max-h-72 gap-2 overflow-y-auto p-0.5 sm:grid-cols-2">
      {visible.map(choice => {
        const checked = selectedByID.has(choice.value);
        return <ChecklistChoice key={choice.value} label={choice.label} detail={choiceDetail?.(choice)} checked={checked}
          disabled={disabled || !checked && (remaining <= 0 || !canSelect(choice))}
          onChange={next => onChange(next ? [...selected, choice] : selected.filter(item => item.value !== choice.value))} />;
      })}
    </div>}
    {isCurrentQuery && references.hasNextPage && <Button type="button" size="sm" variant="outline" disabled={disabled || references.isFetching}
      onClick={() => void references.fetchNextPage()}>{t("加载更多")}</Button>}
  </section>;
}
