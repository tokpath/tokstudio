"use client";

import { useId, type ReactNode } from "react";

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
