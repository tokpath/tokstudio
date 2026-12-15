"use client";
import { useI18n } from "@/components/i18n";
import Link from "next/link";
import { ArrowRight, ChevronRight, KeyRound } from "lucide-react";
import { operatorLanding } from "@/lib/navigation";
import { useProduct } from "./context";
import { Heading, Loading } from "./shared";
import { Card } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { CopyButton } from "./customer-ui";
import { PublicPoolModelCatalog } from "./customer-models";

export function PublicHome() {
  const {t}=useI18n();
  const {context,session}=useProduct();
  if(context?.internal) {
    const staff=session?.kind==="staff"?session.workspaces.find(w=>w.operator.id===session.active_operator_id) || session.workspaces[0]:undefined;
    return <main className="mx-auto max-w-lg px-6 py-24"><Card>
      <p className="th-eyebrow mb-3 text-brand-emphasis">{context.brand.name}</p>
      <h1 className="mb-8 text-2xl font-semibold">{t("平台管理")}</h1>
      <Button asChild><Link href={staff?operatorLanding(staff):"/login"}>{t(staff?"进入工作台":"经营人员登录")} <ArrowRight/></Link></Button>
    </Card></main>
  }
  if(!context) return <main className="mx-auto max-w-6xl px-6 py-12"><Loading/></main>;
  return <main className="mx-auto max-w-[1360px] px-5 pb-16 pt-5 lg:px-8">
    <section className="th-storefront">
      <div className="min-w-0">
        <h1 className="text-balance text-2xl font-semibold tracking-tight md:text-[28px]">{t("选择模型，接入应用")}</h1>
        <p className="mt-2 max-w-xl text-[13px] leading-5 text-ink-secondary">{t("每把 Key 绑定一个模型池，所有 Key 共用 ATG 余额。按调用用量扣费，余额长期有效。")}</p>
        <div className="mt-4 flex flex-wrap items-center gap-3">
          <Button size="sm" asChild><Link href="/workspace/keys"><KeyRound/>{t("管理 API Key")}</Link></Button>
          <Link className="inline-flex items-center gap-1 text-[13px] font-medium text-brand-emphasis" href="/workspace/buy">{t("购买 ATG")}<ChevronRight className="size-4"/></Link>
          <span className="text-xs text-ink-secondary">{t("1 USD 对应 100 ATG")}</span>
        </div>
      </div>
      <div className="min-w-0">
        <p className="mb-2 text-xs font-medium text-ink-secondary">{t("API Base URL")}</p>
        <div className="flex flex-wrap items-center justify-between gap-1 rounded-control border border-hairline bg-canvas-raised px-3 py-1.5">
          <code className="break-all text-[13px]">{context.brand.api_base_url || t("品牌 API 入口待配置")}</code>
          {context.brand.api_base_url && <CopyButton value={context.brand.api_base_url} label={t("复制 Base URL")}/>}
        </div>
      </div>
    </section>
    <section className="mt-6 scroll-mt-20" id="models">
      <h2 className="mb-3 text-lg font-semibold tracking-tight">{t("模型与价格")}</h2>
      <PublicPoolModelCatalog/>
    </section>
  </main>
}

export function ModelsPage() {
  const {t}=useI18n();
  const {context}=useProduct();
  if (!context || context.internal) return <PublicHome/>;
  return <main className="mx-auto max-w-[1360px] px-5 py-8 lg:px-8">
    <Heading eyebrow={context.operator.name} title={t("模型与价格")} actions={<Button asChild variant="outline"><Link href="/workspace/buy">{t("购买 ATG")}</Link></Button>}/>
    <PublicPoolModelCatalog/>
  </main>
}
