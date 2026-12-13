"use client";

import { useEffect, useId, useRef, useState, type KeyboardEvent } from "react";
import { createPortal } from "react-dom";
import { ChevronDown } from "lucide-react";
import { z } from "zod";
import { Button } from "@/components/ui/button";
import { ErrorPanel } from "./shared";

const RecordChoiceSchema = z.object({
  value: z.string(),
  label: z.string(),
  defaults: z.record(z.string(), z.unknown()).optional(),
});
export const ReferenceSchema = z.object({
  items: z.array(RecordChoiceSchema),
  next_cursor: z.string().optional(),
});
export type RecordChoice = z.infer<typeof RecordChoiceSchema>;

// One field searches and chooses. Typing asks for matches; choosing a row keeps its id.
export function recordPickerEvent(event: { detail?: { originalEvent?: Event } }) {
  const target = event.detail?.originalEvent?.target;
  return target instanceof Element && !!target.closest("[data-record-picker-menu]");
}

export function RecordPicker({ label, required, invalid, disabled, ready = true, value, displayLabel, options, placeholder, emptyLabel, explicitChoiceMessage, loading, loadingLabel = placeholder, error, onRetry, moreLabel, onMore, onQuery, onChoose }: {
  label: string;
  required?: boolean;
  invalid?: boolean;
  disabled?: boolean;
  ready?: boolean;
  value: string;
  displayLabel: string;
  options: RecordChoice[];
  placeholder: string;
  emptyLabel: string;
  explicitChoiceMessage?: string;
  loading?: boolean;
  loadingLabel?: string;
  error?: unknown;
  onRetry?: () => void;
  moreLabel?: string;
  onMore?: () => void;
  onQuery: (query: string) => void;
  onChoose: (choice: RecordChoice | null) => void;
}) {
  const listId = useId();
  const root = useRef<HTMLDivElement>(null);
  const list = useRef<HTMLUListElement>(null);
  const chooseRef = useRef(onChoose);
  chooseRef.current = onChoose;
  const [open, setOpen] = useState(false);
  const [draft, setDraft] = useState<string | null>(null);
  const [box, setBox] = useState<{ top?: number; bottom?: number; left: number; width: number; maxHeight: number }>();
  const [activeValue, setActiveValue] = useState<string>();
  const picked = useRef("");
  const explicitChoice = !!explicitChoiceMessage;
  const waiting = !explicitChoice && !!loading && options.length === 0 && !value;
  const inactive = !!disabled || !ready || waiting;
  const shown = draft ?? displayLabel;
  const unselected = explicitChoice && draft !== null && draft !== displayLabel;
  const rows: RecordChoice[] = [
    ...(!explicitChoice && value && !options.some(item => item.value === value) && displayLabel ? [{ value, label: displayLabel }] : []),
    ...options,
  ];
  const emptyChoice = { value: "", label: emptyLabel };
  const choices = explicitChoice ? [...rows, emptyChoice] : [emptyChoice, ...rows];
  const activeIndex = choices.findIndex(item => item.value === activeValue);
  const choiceId = (index: number) => `${listId}-${index}`;
  const draftId = `${listId}-draft`;

  useEffect(() => {
    if (explicitChoice) return;
    if (!draft) { picked.current = ""; return; }
    if (picked.current === draft) return;
    const match = rows.find(item => item.value === draft || item.label === draft);
    if (!match || match.value === value) return;
    picked.current = draft;
    chooseRef.current(match);
    setDraft(null);
    setOpen(false);
  }, [draft, explicitChoice, rows, value]);

  useEffect(() => {
    if (!open) return;
    const place = (event?: Event) => {
      const target = event?.target;
      if (target instanceof Node && list.current?.contains(target)) return;
      const rect = root.current?.getBoundingClientRect();
      if (!rect) return;
      const below = window.innerHeight - rect.bottom, above = rect.top;
      const up = below < 200 && above > below;
      const width = Math.min(rect.width, Math.max(0,window.innerWidth-16));
      const left = Math.max(8, Math.min(rect.left,window.innerWidth-width-8));
      setBox({ ...(up?{bottom: window.innerHeight-rect.top+4}:{top: rect.bottom+4}),
        left, width, maxHeight: Math.max(48,Math.min(240,(up?above:below)-12)) });
    };
    const close = (event: PointerEvent) => {
      const target = event.target as Node;
      if (root.current?.contains(target) || list.current?.contains(target)) return;
      setOpen(false);
      if (!explicitChoice) setDraft(null);
    };
    place();
    // A drawer may still be sliding in when the picker receives focus.
    // Its final position does not trigger scroll or resize.
    const dialog = root.current?.closest('[role="dialog"]');
    dialog?.addEventListener("animationend",place);
    dialog?.addEventListener("transitionend",place);
    window.addEventListener("scroll", place, true);
    window.addEventListener("resize", place);
    document.addEventListener("pointerdown", close);
    return () => {
      dialog?.removeEventListener("animationend",place);
      dialog?.removeEventListener("transitionend",place);
      window.removeEventListener("scroll", place, true);
      window.removeEventListener("resize", place);
      document.removeEventListener("pointerdown", close);
    };
  }, [explicitChoice, open, unselected]);

  // The menu is portaled onto document.body, outside the dialog. A modal dialog
  // cancels wheel and touch moves that reach document, so this list could not scroll.
  useEffect(() => {
    const node = list.current;
    if (!open || !node) return;
    const keepScroll = (event: Event) => event.stopPropagation();
    node.addEventListener("wheel", keepScroll);
    node.addEventListener("touchmove", keepScroll);
    return () => {
      node.removeEventListener("wheel", keepScroll);
      node.removeEventListener("touchmove", keepScroll);
    };
  }, [open, box]);

  function reveal() {
    if (inactive) return;
    if (!explicitChoice) setDraft("");
    setActiveValue(undefined);
    onQuery(explicitChoice ? draft ?? "" : "");
    setOpen(true);
  }
  function type(next: string) {
    const clearSelection = explicitChoice && !next && !!value;
    setDraft(clearSelection ? null : next);
    onQuery(next);
    setOpen(true);
    setActiveValue(undefined);
    if (explicitChoice) {
      if (clearSelection) onChoose(null);
      return;
    }
    const match = rows.find(item => item.value === next || item.label === next);
    if (match) { onChoose(match); setDraft(null); setOpen(false); }
  }
  function choose(choice: RecordChoice) {
    onChoose(choice === emptyChoice ? null : choice);
    setDraft(null);
    setOpen(false);
  }
  function handleKey(event: KeyboardEvent<HTMLInputElement>) {
    if (event.nativeEvent.isComposing) return;
    if (event.key === "Escape") {
      setOpen(false);
      setDraft(null);
    } else if (event.key === "Enter") {
      event.preventDefault();
      if (!explicitChoice || !open) return;
      const choice = choices[activeIndex] ?? rows.find(item => item.value === draft || item.label === draft);
      if (choice) choose(choice);
    } else if (explicitChoice && (event.key === "ArrowDown" || event.key === "ArrowUp")) {
      event.preventDefault();
      if (!open) { reveal(); return; }
      const direction = event.key === "ArrowDown" ? 1 : -1;
      const index = activeIndex < 0 && direction < 0 ? choices.length - 1 : Math.max(0, Math.min(choices.length - 1, activeIndex + direction));
      setActiveValue(choices[index].value);
      document.getElementById(choiceId(index))?.scrollIntoView?.({ block: "nearest" });
    }
  }

  const menu = open && box ? <ul ref={list} id={listId} role="listbox" aria-label={label} aria-busy={explicitChoice && loading || undefined} data-record-picker-menu="" style={{ ...box, pointerEvents: "auto" }} className="pointer-events-auto fixed z-[80] max-h-60 overflow-auto overscroll-contain rounded-control border border-hairline bg-canvas-raised py-1 text-sm shadow-lg">
    {choices.map((item, index) => <li key={item === emptyChoice ? `${listId}-empty` : item.value}>
      <button id={choiceId(index)} type="button" value={item.value} tabIndex={explicitChoice ? -1 : undefined} role="option" aria-selected={item.value === value} className={`block min-h-11 w-full px-3 text-left hover:bg-canvas ${item === emptyChoice ? "text-ink-secondary" : ""} ${index === activeIndex ? "bg-canvas" : ""}`} onMouseDown={event => event.preventDefault()} onClick={() => choose(item)}>{item.label}</button>
    </li>)}
    {loading && <li className="px-3 py-2 text-xs text-ink-mute">{loadingLabel}</li>}
    {onMore && moreLabel && <li className="px-2 py-1"><Button type="button" size="sm" variant="outline" disabled={disabled} onMouseDown={event => event.preventDefault()} onClick={onMore}>{moreLabel}</Button></li>}
  </ul> : null;

  return <div ref={root} className="relative mt-2 min-w-0">
    <div className={`flex min-h-11 items-center rounded-control border ${invalid ? "border-danger" : "border-hairline"} bg-canvas-raised ${inactive ? "opacity-60" : ""}`}>
      <input role="combobox" aria-label={label} aria-expanded={open} aria-controls={listId} aria-autocomplete="list" aria-invalid={invalid || undefined}
        aria-activedescendant={open && activeIndex >= 0 ? choiceId(activeIndex) : undefined} aria-describedby={unselected ? draftId : undefined}
        data-record-picker-draft={unselected ? "" : undefined} data-record-picker-escape={explicitChoice && (open || draft !== null) ? "" : undefined}
        className={`min-h-11 min-w-0 flex-1 bg-transparent px-3 py-2 text-sm text-ink outline-none placeholder:text-ink-mute ${explicitChoice ? "focus:placeholder:text-transparent" : ""}`} value={shown} required={required} disabled={inactive} placeholder={placeholder}
        onFocus={reveal} onClick={() => { if (explicitChoice && !open) reveal(); }}
        onBlur={event => { if (explicitChoice && !list.current?.contains(event.relatedTarget)) setOpen(false); }}
        onChange={event => type(event.target.value)} onKeyDown={handleKey} />
      <button type="button" tabIndex={-1} aria-hidden className="grid h-11 w-11 place-items-center text-ink-mute" disabled={inactive} onMouseDown={event => event.preventDefault()} onClick={() => {
        if (!open) reveal();
        else { setOpen(false); if (!explicitChoice) setDraft(null); }
      }}><ChevronDown size={16} /></button>
    </div>
    {unselected && <p id={draftId} className="mt-1 text-xs text-ink-mute">{explicitChoiceMessage}</p>}
    {menu && createPortal(menu, document.body)}
    {!!error && onRetry && <div className="mt-2"><ErrorPanel compact error={error} retry={onRetry} /></div>}
  </div>;
}
