"use client";
import { createContext, useContext } from "react";
import * as Dialog from "@radix-ui/react-dialog";
import { CopyButton } from "@/components/product/customer-ui";
import Link from "next/link";
import { Send, X } from "lucide-react";
import { useI18n } from "@/components/i18n";
import { notices, tokPath } from "@/lib/tokpath-site";

export const TokPathSite=createContext(false);

export function TelegramSupport({sidebar=false}:{sidebar?:boolean}) {
  const {t}=useI18n();
  if(!useContext(TokPathSite))return null;
  const account=<span className="inline-flex items-center gap-1.5">
    <span className="select-all font-medium text-ink">{tokPath.telegram}</span>
    <CopyButton value={tokPath.telegram} iconOnly/>
  </span>;
  if(!sidebar)return <span className="inline-flex flex-wrap items-center gap-1.5">
    <Send size={15} aria-hidden/>{t("Telegram 客服")} {account}
  </span>;
  return <Dialog.Root modal={false}>
    <Dialog.Trigger className="th-nav-item w-full text-left"
      aria-label={t("Telegram 客服")} title={t("Telegram 客服")}>
      <Send size={17} aria-hidden/><span className="th-side-label">{t("客服")}</span>
    </Dialog.Trigger>
    <Dialog.Portal>
      <Dialog.Content aria-describedby={undefined}
        className="fixed bottom-4 left-1/2 z-50 w-max max-w-[calc(100vw-1.5rem)] -translate-x-1/2 rounded-xl border border-hairline bg-canvas-raised px-4 py-3 text-sm text-ink shadow-lg lg:bottom-16 lg:left-3 lg:translate-x-0">
        <div className="mb-1 flex items-center justify-between gap-4">
          <Dialog.Title className="text-xs text-ink-secondary">{t("Telegram 客服")}</Dialog.Title>
          <Dialog.Close aria-label={t("关闭")} className="-mr-1 grid size-8 place-items-center rounded-control hover:bg-canvas">
            <X size={16} aria-hidden/>
          </Dialog.Close>
        </div>
        {account}
      </Dialog.Content>
    </Dialog.Portal>
  </Dialog.Root>;
}

export function KVoucherCollector() {
  const {t}=useI18n();
  if(!useContext(TokPathSite))return null;
  return <p className="my-2 break-words text-sm leading-6 text-ink-secondary">
    {t("选择 KVoucher 付款时，{agent} 受 {company} 委托代收款项。",{agent:tokPath.collectionAgent,company:tokPath.company})}
  </p>;
}

export function PolicyLinks({checkout=false}:{checkout?:boolean}) {
  const {t}=useI18n();
  if(!useContext(TokPathSite))return null;
  return <div className="my-3 flex flex-wrap gap-x-3 gap-y-1 text-xs leading-5 text-ink-secondary">
    {checkout&&<span className="w-full">{t("签约与收款方")} · {tokPath.company}</span>}
    {!checkout&&<span>{t("继续前请阅读")}</span>}
    <Link className="underline underline-offset-2" href="/legal/terms" target="_blank" rel="noopener noreferrer">{t(notices.terms)}</Link>
    <Link className="underline underline-offset-2" href="/legal/privacy" target="_blank" rel="noopener noreferrer">{t(notices.privacy)}</Link>
    {checkout&&<Link className="underline underline-offset-2" href="/legal/refunds" target="_blank" rel="noopener noreferrer">{t(notices.refunds)}</Link>}
  </div>;
}

export function TokPathFooter() {
  const {t}=useI18n();
  return <div className="mx-auto max-w-5xl space-y-2 text-xs leading-6 text-ink-secondary">
    <nav className="flex flex-wrap items-center justify-center gap-x-5 gap-y-1" aria-label={t("服务与政策")}>
      {Object.entries(notices).map(([key,title])=><Link key={key} href={"/legal/"+key} prefetch={false} className="hover:text-brand-emphasis hover:underline">{t(title)}</Link>)}
      <TelegramSupport/>
    </nav>
    <p className="text-ink-mute">{t("签约、收款和个人资料责任方")} · {tokPath.company} · UEN {tokPath.uen}
      <span className="mx-3 hidden sm:inline">/</span><span className="block sm:inline">{t("日常运营方")} · {tokPath.operations}</span></p>
  </div>;
}
