"use client";
import { useI18n } from "@/components/i18n";
import Link from "next/link";
import { useQuery } from "@tanstack/react-query";
import { ArrowRight,Code2,KeyRound,ReceiptText } from "lucide-react";
import { request } from "@/lib/api-client";
import { collection,RequestSchema } from "@/lib/contracts";
import { compareDecimal } from "@/lib/decimal";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { customerKeyList } from "./resource-page-query";
import { useCredits } from "./atg-ui";
import { useProduct } from "./context";
import { Empty,ErrorPanel,Heading,Loading,Money,Notice,Status,When } from "./shared";
import { CopyButton,TaskLink } from "./customer-ui";

export function CustomerOverview() {
  const { t } = useI18n();
  const { session, context } = useProduct();
  const credits=useCredits();
  const keys = useQuery(customerKeyList(session));
  const requests = useQuery({ queryKey: ["requests", "", ""], queryFn: () => request("/api/v1/me/requests", collection(RequestSchema)) });
  const value = credits.data, baseURL = session?.kind === "customer" ? session.brand.api_base_url : context?.brand.api_base_url;
  const activeKeys = keys.data?.items.filter(key => key.status === "active");
  const firstUse = requests.isSuccess && requests.data.items.length === 0;
  return <>
    <Heading eyebrow={t("YOUR WORKSPACE")} title={firstUse && session?.kind === "customer" ? t("{name}，开始使用模型", { name: session.customer.display_name }) : t("服务概览")} description={firstUse ? t("准备额度和 Key，完成第一次调用。") : t("查看可用 ATG、API Key 和最近调用。")} actions={<Button asChild><Link href="/workspace/buy">{t("购买 ATG")}<ArrowRight /></Link></Button>} />
    {!baseURL && <div className="mb-5"><Notice>{t("品牌 API 入口尚未配置，请联系经营方完成域名接入。")}</Notice></div>}
    <div className="grid gap-4 lg:grid-cols-[1.5fr_1fr]">
      {credits.isPending ? <Loading /> : credits.isError ? <ErrorPanel error={credits.error} retry={() => void credits.refetch()} /> : value && <Card className="th-balance-card">
        <div className="flex flex-wrap items-start justify-between gap-3"><div><p className="text-sm text-ink-secondary">{t("当前可用服务额度")}</p><p className="my-4 break-words text-4xl font-semibold tracking-tight sm:text-5xl"><Money value={value.customer_atg.available} /></p></div><span className="rounded-full bg-brand-soft px-3 py-1.5 text-xs text-ink-secondary">{t("所有 Key 共享")}</span></div>
        <div className="grid gap-4 border-t border-hairline pt-4 sm:grid-cols-2 xl:grid-cols-5">{[{ label: t("购买来源剩余"), amount: value.customer_atg.purchased_remaining }, { label: t("赠送来源剩余"), amount: value.customer_atg.gift_remaining }, { label: t("佣金转入剩余"),amount:value.customer_atg.converted_remaining }, { label: t("外部发放剩余"), amount: value.customer_atg.external_remaining }, { label: t("请求在途预占"), amount: value.customer_atg.held }].map(item => <div key={item.label}><p className="mb-2 text-xs text-ink-mute">{item.label}</p><Money value={item.amount} /></div>)}</div>
        <div className="mt-5 flex flex-wrap items-center justify-between gap-3 border-t border-hairline pt-4 text-sm">
          <Link href="/workspace/credit-sources" className="text-brand-emphasis">{t("额度来源")} →</Link>
          <Link href="/workspace/orders" className="text-brand-emphasis">{t("购买记录")} →</Link>
        </div>
      </Card>}
      <Card className="flex flex-col">
        <h2 className="mb-4 font-semibold">{t("快速接入")}</h2>
        <span className="text-xs text-ink-secondary">API Base URL</span>
        <div className="mt-2 flex flex-wrap items-center justify-between gap-2 rounded-control bg-canvas p-3">
          <code className="min-w-0 break-all text-sm">{baseURL || "—"}</code>{baseURL && <CopyButton value={baseURL} iconOnly/>}
        </div>
        <div className="mt-auto flex flex-wrap items-center gap-3 pt-5"><Button asChild variant="outline"><Link href="/workspace/models">{t("浏览模型")}<ArrowRight/></Link></Button>
          <Link href="/workspace/playground" className="text-sm font-medium text-brand-emphasis">{t("在线体验")}</Link>
        </div>
      </Card>
    </div>
    {value && compareDecimal(value.customer_atg.available, "0") === 0 && <div className="mt-4"><Notice>{t("暂无可用 ATG，请先购买或查看订单进度。")}</Notice></div>}
    <div className="my-6 grid gap-3 md:grid-cols-3"><TaskLink href="/workspace/keys" title={activeKeys?.length ? t("管理应用 Key") : t("创建 API Key")} icon={<KeyRound className="h-4 w-4" />}>{keys.isPending ? t("正在读取 Key 状态") : keys.isError ? t("打开 Key 页面核实访问凭据") : t("{count} 个有效 Key，分别管理应用预算", { count: activeKeys?.length || 0 })}</TaskLink><TaskLink href="/workspace/models" title={t("选择模型并接入")} icon={<Code2 className="h-4 w-4" />}>{t("复制品牌 API 入口、模型 ID 和调用示例")}</TaskLink><TaskLink href="/workspace/requests" title={t("查看用量账单")} icon={<ReceiptText className="h-4 w-4" />}>{t("追溯实际扣费、在途预占和结果")}</TaskLink></div>
    {firstUse && <Card className="mb-7"><div className="mb-5 flex flex-wrap items-center justify-between gap-3"><h2 className="text-lg font-semibold">{t("接入你的第一个应用")}</h2><Link href="/workspace/playground" className="text-sm text-brand-emphasis underline">{t("先体验模型")}</Link></div><ol className="grid gap-5 md:grid-cols-3">{[{ title: t("准备服务额度"), copy: value ? compareDecimal(value.customer_atg.available, "0") > 0 ? t("已有可用 ATG，可以继续创建或使用 Key。") : t("购买 ATG，成功交付后额度即可用于调用。") : t("额度状态未读取，请先核实资产。"), href: "/workspace/buy", action: t("购买 ATG") }, { title: t("创建并保存 API Key"), copy: activeKeys?.length ? t("已有有效 Key。若未保存完整密钥，可重置或为新应用单独创建。") : t("每个应用使用独立 Key，可设置使用预算和模型范围。"), href: "/workspace/keys", action: t("管理 Key") }, { title: t("运行请求，核对消费"), copy: t("在接入页选择模型并复制代码。运行后在用量账单查看稳定请求编号。"), href: "/workspace/models", action: t("获取接入代码") }].map((step, index) => <li key={step.title} className="flex items-start gap-3"><span className="grid h-7 w-7 shrink-0 place-items-center rounded-full bg-brand-soft font-mono text-xs text-brand-emphasis">{index + 1}</span><div className="min-w-0"><p className="text-sm font-medium">{step.title}</p><p className="mt-1 text-xs leading-6 text-ink-secondary">{step.copy}</p><Link href={step.href} className="mt-1 inline-block text-xs text-brand-emphasis underline">{step.action}</Link></div></li>)}</ol></Card>}
    <section><div className="mb-4 flex flex-wrap items-center justify-between gap-3"><h2 className="text-xl font-semibold">{t("最近调用")}</h2><Link href="/workspace/requests" className="text-sm text-brand-emphasis underline">{t("查看全部用量")}</Link></div>{requests.isPending ? <Loading /> : requests.isError ? <ErrorPanel error={requests.error} retry={() => void requests.refetch()} compact /> : !requests.data.items.length ? <Empty title={t("还没有调用记录")}><Link href="/workspace/models" className="text-brand-emphasis underline">{t("接入应用")}</Link>{t("或")}<Link href="/workspace/playground" className="text-brand-emphasis underline">{t("打开模型体验")}</Link>{t("，首笔调用后在这里核对费用。")}</Empty> : <div className="overflow-hidden rounded-card border border-hairline bg-canvas-raised">{requests.data.items.slice(0, 5).map(item => <Link href={`/workspace/requests?record=${encodeURIComponent(item.id)}`} key={item.id} className="flex flex-wrap items-center justify-between gap-4 border-b border-hairline px-5 py-4 last:border-0 hover:bg-canvas"><div className="min-w-0"><p className="break-all text-sm font-medium">{item.model_id}</p><p className="mt-1 text-xs text-ink-mute">{item.key_name} · <When value={item.created_at} /></p></div><div className="flex items-center gap-4"><Money value={item.net_charged_atg ?? item.charged_atg} /><Status value={item.status} /><ArrowRight className="h-4 w-4 text-ink-mute" /></div></Link>)}</div>}</section>
    {value && <div className="mt-6 flex flex-wrap items-center justify-between gap-3 border-t border-hairline pt-4 text-sm text-ink-secondary"><Link href="/workspace/referrals" className="text-brand-emphasis underline">{t("邀请朋友与推广收益")}</Link><span>{t("可用佣金")} <Money value={value.commission_atg.available} /> · {t("提现预占")} <Money value={value.commission_atg.held} /></span></div>}
  </>;
}
