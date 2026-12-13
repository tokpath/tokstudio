"use client";

import { recordPickerEvent } from "./record-picker";
import * as Dialog from "@radix-ui/react-dialog";
import { X } from "lucide-react";
import { useRef, type ReactNode } from "react";
import { LanguageControl, useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";

export function CustomerDrawer({ title, description, close, closeLabel, blocked, returnFocus, children }: {
  title: string;
  description?: string;
  close: () => void;
  closeLabel?: string;
  blocked?: boolean;
  returnFocus?: () => HTMLElement | null | undefined;
  children: ReactNode;
}) {
  const { t } = useI18n();
  const heading = useRef<HTMLHeadingElement>(null);
  return <Dialog.Root open onOpenChange={open => { if (!open && !blocked) close(); }}>
    <Dialog.Portal>
      <Dialog.Overlay className="fixed inset-0 z-40 bg-scrim" />
      <Dialog.Content
        className="th-operation-panel th-customer-drawer fixed inset-y-0 right-0 z-50 w-full max-w-3xl overflow-y-auto border-l border-hairline bg-canvas-raised p-5 focus:outline-none sm:p-8"
        {...(description ? {} : { "aria-describedby": undefined })}
        onOpenAutoFocus={event => {
          event.preventDefault();
          heading.current?.focus({ preventScroll: true });
        }}
        onCloseAutoFocus={event => {
          if (!returnFocus) return;
          event.preventDefault();
          returnFocus()?.focus({ preventScroll: true });
        }}
        onEscapeKeyDown={event => { if (blocked || event.target instanceof Element && event.target.hasAttribute("data-record-picker-escape")) event.preventDefault(); }}
        onPointerDownOutside={event => { if (blocked || recordPickerEvent(event)) event.preventDefault(); }}
        onInteractOutside={event => { if (blocked || recordPickerEvent(event)) event.preventDefault(); }}
      >
        <div className="mb-6 flex items-start justify-between gap-4 border-b border-hairline pb-5">
          <div className="min-w-0">
            <Dialog.Title ref={heading} tabIndex={-1} className="text-xl font-semibold focus:outline-none">{title}</Dialog.Title>
            {description && <Dialog.Description className="mt-2 break-words text-sm leading-6 text-ink-mute">{description}</Dialog.Description>}
          </div>
          <div className="flex shrink-0 items-center gap-1">
            <LanguageControl />
            <Dialog.Close asChild>
              <Button type="button" variant="ghost" size="icon" aria-label={closeLabel || t("关闭办理面板")} disabled={blocked}><X aria-hidden="true" /></Button>
            </Dialog.Close>
          </div>
        </div>
        {children}
      </Dialog.Content>
    </Dialog.Portal>
  </Dialog.Root>;
}
