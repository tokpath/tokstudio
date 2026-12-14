"use client";
import { useI18n } from "@/components/i18n";
import Link from "next/link";
import { useQuery } from "@tanstack/react-query";
import { ArrowRight, ChevronRight, KeyRound, Layers3 } from "lucide-react";
import { operatorLanding } from "@/lib/navigation";
import { useProduct } from "./context";
import { Empty, ErrorPanel, Heading, Loading } from "./shared";
import { Card } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { CopyButton } from "./customer-ui";
import { modelTerm,PublicPoolModelCatalog } from "./customer-models";
import { PoolGroups } from "./customer-pool-picker";
import { publicModelPools } from "./resource-page-query";

export function PublicHome() {
  const {t}=useI18n();
  const {context,session}=useProduct();
  const pools=useQuery({...publicModelPools(),enabled:!!context && !context.internal});
  if(context?.internal) {
    const staff=session?.kind==="staff"?session.workspaces.find(w=>w.operator.id===session.active_operator_id) || session.workspaces[0]:undefined;
    return <main className="mx-auto max-w-lg px-6 py-24"><Card>
      <p className="th-eyebrow mb-3 text-brand-emphasis">{context.brand.name}</p>
      <h1 className="mb-8 text-2xl font-semibold">{t("平台管理")}</h1>
      <Button asChild><Link href={staff?operatorLanding(staff):"/login"}>{t(staff?"进入工作台":"经营人员登录")} <ArrowRight/></Link></Button>
    </Card></main>
  }
  if(!context) return <main className="mx-auto max-w-6xl px-6 py-12"><Loading/></main>;
  return <main className="mx-auto max-w-[1360px] px-5 pb-16 pt-7 lg:px-8 lg:pt-10">
    <section className="grid min-w-0 items-center gap-6 border-b border-hairline pb-8 lg:grid-cols-[1fr_minmax(360px,.7fr)]">
      <div className="min-w-0">
        <p className="th-eyebrow mb-3 text-brand-emphasis">{context.brand.name}</p>
        <h1 className="text-balance text-3xl font-semibold leading-tight tracking-tight lg:text-[2.65rem]">{t("选择模型，接入应用")}</h1>
        <p className="mt-3 max-w-xl text-sm leading-6 text-ink-secondary">{t("每把 Key 绑定一个模型池，所有 Key 共用 ATG 余额。按调用用量扣费，余额长期有效。")}</p>
        <div className="mt-5 flex flex-wrap gap-3">
          <Button asChild><Link href="/models">{t("探索模型与价格")}<ArrowRight/></Link></Button>
          <Button asChild variant="outline"><Link href="/workspace/keys"><KeyRound/>{t("管理 API Key")}</Link></Button>
        </div>
      </div>
      <Card className="min-w-0">
        <div className="mb-3 flex items-center justify-between gap-3 text-sm font-medium">{t("API Base URL")}
        {context.brand.api_base_url && <CopyButton value={context.brand.api_base_url} label={t("复制 Base URL")}/>}</div>
        <code className="block break-all rounded-control bg-canvas px-3 py-3 text-sm">{context.brand.api_base_url || t("品牌 API 入口待配置")}</code>
        <div className="mt-5 flex flex-wrap items-center justify-between gap-2 text-sm"><span className="text-ink-secondary">{t("1 USD 对应 100 ATG")}</span>
          <Link className="inline-flex items-center gap-1 font-medium text-brand-emphasis" href="/workspace/buy">{t("购买 ATG")}<ChevronRight className="size-4"/></Link>
        </div>
      </Card>
    </section>
    <section className="mt-8">
      <div className="mb-5 flex flex-wrap items-center justify-between gap-3">
        <h2 className="text-2xl font-semibold tracking-tight">{t("模型池")}</h2>
        <Link href="/models" className="inline-flex items-center gap-2 text-sm font-medium text-brand-emphasis">{t("全部模型与价格")}<ArrowRight aria-hidden className="size-4"/></Link>
      </div>
      {pools.isPending?<Loading/>:pools.isError?<ErrorPanel error={pools.error} retry={()=>void pools.refetch()}/>:!pools.data.items.length?
        <Empty title={t("当前经营方暂无已上架的模型池")}/>:
        <PoolGroups pools={pools.data.items} columns="sm:grid-cols-2 lg:grid-cols-3">{pool=>
          <Link key={pool.id} href={`/models?${new URLSearchParams({pool_id:pool.id})}`} prefetch={false}
            className="flex min-w-0 flex-col gap-3 rounded-card border border-hairline bg-canvas-raised p-5 transition-colors hover:border-brand/60">
            <div className="flex items-center gap-3"><Layers3 aria-hidden className="size-5 shrink-0 text-brand-emphasis"/>
              <h3 className="flex-1 break-words font-semibold [overflow-wrap:anywhere]">{pool.name}</h3>
              <ChevronRight className="size-4 shrink-0 text-ink-mute" aria-hidden/>
            </div>
            {pool.description && <p className="line-clamp-3 whitespace-pre-wrap text-sm leading-6 text-ink-secondary [overflow-wrap:anywhere]">{pool.description}</p>}
            {!!pool.models?.length && <p className="truncate font-mono text-xs text-ink-mute">{pool.models.slice(0,3).join(" · ")}</p>}
            {pool.example&&!!pool.rates?.length&&<div className="mt-auto border-t border-hairline pt-2 text-xs leading-5 text-ink-secondary">
              <span className="block truncate font-medium text-ink">{pool.example} · {t("基础单价")}</span>
              {pool.rates.slice(0,2).map(rate=><p key={rate.component} className="flex flex-wrap justify-between gap-x-1">
                <span>{modelTerm(rate.label||rate.component,t)}</span><span className="tabular-nums">{rate.amount_atg} ATG / {rate.per} {modelTerm(rate.unit,t)}</span>
              </p>)}
            </div>}
            <span className="mt-auto inline-flex items-center gap-2 pt-1 text-sm font-medium text-brand-emphasis">{t("查看池内模型")}{pool.models && <span className="tabular-nums">{pool.models.length}</span>}</span>
          </Link>
        }</PoolGroups>}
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
