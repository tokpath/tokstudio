"use client";
import { createContext, useContext } from "react";
import Link from "next/link";
import { Send } from "lucide-react";
import { useI18n } from "@/components/i18n";
import { notices, tokPath } from "@/lib/tokpath-site";

export const TokPathSite=createContext(false);

export function TelegramSupport({compact=false}:{compact?:boolean}) {
  const {t}=useI18n();
  if(!useContext(TokPathSite))return null;
  return <a href={tokPath.telegramURL} target="_blank" rel="noopener noreferrer"
    className="inline-flex shrink-0 items-center gap-1.5 font-medium text-brand-emphasis hover:underline"
    title={"Telegram "+tokPath.telegram} aria-label={t("Telegram 客服")+" "+tokPath.telegram}>
    <Send size={15} aria-hidden/>{compact?<span className="hidden lg:inline">{t("客服")}</span>:<>{"Telegram "+tokPath.telegram}</>}
  </a>;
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
