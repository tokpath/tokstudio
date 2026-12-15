"use client";

import type { ComponentProps } from "react";
import { Input } from "@/components/ui/input";
import { localDateTime } from "@/lib/date-time";

type Props = Omit<ComponentProps<"input">, "type" | "value" | "defaultValue" | "onChange" | "onMouseUp" | "onKeyDown"> & {
  value: string;
  onValueChange: (value: string) => void;
};

// WebKit loses focus if seeded on mousedown and resets to the year on click.
// Mouseup preserves the selected segment. Tab and validation focus stay inert.
export function DateTimeInput({ value, onValueChange, ...props }: Props) {
  function startEditing(input: HTMLInputElement) {
    if (value || input.value || input.validity.badInput || input.readOnly || input.matches(":disabled")) return;
    onValueChange(localDateTime(new Date()));
  }

  return <Input {...props} type="datetime-local" value={value}
    onMouseUp={event => { if (event.button === 0) startEditing(event.currentTarget); }}
    onKeyDown={event => {
      if (!event.metaKey && !event.ctrlKey && !event.altKey && /^(\d|ArrowUp|ArrowDown)$/.test(event.key)) {
        startEditing(event.currentTarget);
      }
    }}
    onChange={event => onValueChange(event.currentTarget.value)} />;
}
