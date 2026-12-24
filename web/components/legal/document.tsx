"use client";

import Link from "next/link";
import { useI18n } from "@/components/i18n";
import { localeTags } from "@/lib/i18n";
import { notices, tokPath, type NoticeName } from "@/lib/tokpath-site";
import { TelegramSupport } from "./links";
import zh from "./zh.json";
import en from "./en.json";
import ja from "./ja.json";
import ru from "./ru.json";
import hi from "./hi.json";
import ms from "./ms.json";
import th from "./th.json";

const copy = {zh,en,ja,ru,hi,ms,th};

export function PolicyDocument({name}:{name:NoticeName}) {
  const {locale,t}=useI18n();
  const date=new Intl.DateTimeFormat(localeTags[locale],{year:"numeric",month:"long",day:"numeric",timeZone:"UTC"}).format(new Date(tokPath.effective));
  return <main className="mx-auto grid max-w-5xl gap-6 px-5 py-8 sm:px-8 md:grid-cols-[190px_minmax(0,1fr)] md:gap-12 md:py-14">
    <nav aria-label={t("服务与政策")} className="flex flex-wrap gap-1 self-start text-sm md:sticky md:top-24 md:flex-col print:hidden">
      {Object.entries(notices).map(([slug,title])=>
        <Link key={slug} href={"/legal/"+slug} aria-current={slug===name?"page":undefined}
          className={"rounded-control px-3 py-2 leading-6 hover:bg-brand-soft "+(slug===name?"bg-brand-soft font-semibold text-brand-emphasis":"text-ink-secondary")}>
          {t(title)}
        </Link>)}
    </nav>
    <article className="min-w-0 break-words [overflow-wrap:anywhere]">
      <header className="mb-7 border-b border-hairline pb-6">
        <p className="th-eyebrow mb-3 text-brand-emphasis">TokPath</p>
        <h1 className="text-3xl font-semibold leading-tight tracking-tight">{t(notices[name])}</h1>
        <dl className="mt-4 grid gap-2 text-sm leading-6">
          <div><dt className="text-ink-secondary">{t("签约、收款和个人资料责任方")}</dt>
            <dd className="font-medium">{tokPath.company} · UEN {tokPath.uen}</dd></div>
          <div><dt className="text-ink-secondary">{t("日常运营方")}</dt><dd className="font-medium">{tokPath.operations}</dd></div>
        </dl>
        <p className="mt-3 text-sm leading-6 text-ink-mute">{t("生效日期")} <time dateTime={tokPath.effective}>{date}</time></p>
      </header>
      <div className="space-y-7">
        {copy[locale][name].map(([heading,body])=><section key={heading}>
          <h2 className="mb-2 text-lg font-semibold leading-7">{heading}</h2>
          <p className="text-[15px] leading-7 text-ink-secondary">{body}</p>
        </section>)}
      </div>
      <section className="mt-9 border-t border-hairline pt-6 text-sm leading-6">
        <h2 className="mb-3 text-base font-semibold">{t("公司资料与客服")}</h2>
        <address className="space-y-1 not-italic text-ink-secondary">
          <p className="font-medium text-ink">{tokPath.company} · UEN {tokPath.uen}</p>
          <p>{t("注册地址")} · {tokPath.address}</p>
          <p className="pt-2">{t("地址仅作公司资料披露。咨询、账单和隐私请求请通过 Telegram 提交。")}</p>
          <TelegramSupport/>
        </address>
      </section>
    </article>
  </main>;
}
