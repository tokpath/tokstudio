"use client";
import { recordedPoolName } from "@/lib/pool-text";
import { useI18n } from "@/components/i18n";
import Link from "next/link";
import { useQuery } from "@tanstack/react-query";
import { ArrowRight, ChevronRight, KeyRound, Play } from "lucide-react";
import { request } from "@/lib/api-client";
import { compareDecimal } from "@/lib/decimal";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { customerKeyList,resourceViewerKey } from "./resource-page-query";
import { useCredits } from "./atg-ui";
import { useProduct } from "./context";
import { Empty, ErrorPanel, Heading, Loading, Money, Notice, Status, When } from "./shared";
import { CopyButton } from "./customer-ui";
import { dayRange, dayValue, statementPage } from "./customer-statement";

export function CustomerOverview() {
  const {t,locale}=useI18n();
  const {session,context}=useProduct();
  const credits=useCredits();
  const keys=useQuery(customerKeyList(session));
  const day=dayValue();
  const range=dayRange(day,day)!;
  const query=new URLSearchParams({...range,overview:"1"});
  const calls=useQuery({ queryKey:["requests","overview",resourceViewerKey(session),query.toString()],
    queryFn:({signal})=>request("/api/v1/me/requests?"+query,statementPage,{signal}) });
  const wallet=credits.data?.customer_atg, total=calls.data?.totals;
  const baseURL=session?.kind==="customer"?session.brand.api_base_url:context?.brand.api_base_url;
  const keyCount=keys.data?.items.filter(key=>key.status==="active").length;
  const today=`/workspace/requests?from=${day}&through=${day}`;
  return <>
    <Heading title={t("服务概览")} actions={<>
      <Button variant="outline" asChild><Link href="/workspace/buy">{t("购买 ATG")}</Link></Button>
      {keyCount===0?<Button asChild><Link href="/workspace/keys?create=1"><KeyRound/>{t("创建 API Key")}</Link></Button>
        :<Button asChild><Link href="/workspace/playground"><Play/>{t("在线体验")}</Link></Button>}
    </>}/>
    {credits.isError&&<ErrorPanel error={credits.error} retry={credits.refetch}/>}
    <div className="th-metrics">
      <Link href="/workspace/credit-sources" className="th-balance-card">
        <small>{t("可用 ATG")}<ChevronRight size={14}/></small>
        <strong>{wallet?<Money value={wallet.available}/>:"—"}</strong>
        <small>{t("在途预占")}{wallet?<Money value={wallet.held}/>:"—"}</small>
      </Link>
      <Link href={today+"&charge=charged"}>
        <small>{t("今日消耗")}<ChevronRight size={14}/></small>
        <strong>{total?<Money value={total.charged_atg}/>:"—"}</strong>
        <small>{t("扣除已冲正金额")}</small>
      </Link>
      <Link href={today}>
        <small>{t("今日请求")}<ChevronRight size={14}/></small>
        <strong>{total?.requests??"—"}</strong>
        <small>{Intl.DateTimeFormat().resolvedOptions().timeZone}</small>
      </Link>
      <Link href={today+"&status=failed"}>
        <small>{t("今日失败")}<ChevronRight size={14}/></small>
        <strong className={total?.failed?"text-danger":undefined}>{total?.failed??"—"}</strong>
        <small>{t("核对原因与扣费")}</small>
      </Link>
    </div>
    {wallet&&compareDecimal(wallet.available,"0")===0&&<div className="mb-4"><Notice>{t("暂无可用 ATG，请先购买或查看订单进度。")} <Link className="underline" href="/workspace/orders">{t("购买记录")}</Link></Notice></div>}
    {!baseURL&&<div className="mb-4"><Notice>{t("品牌 API 入口尚未配置，请联系经营方完成域名接入。")}</Notice></div>}
    <div className="grid items-start gap-4 xl:grid-cols-[minmax(0,2fr)_minmax(280px,1fr)]">
      <Card className="min-w-0 p-0">
        <div className="flex items-center justify-between gap-3 border-b border-hairline px-5 py-4">
          <h2 className="font-semibold">{t("最近调用")}</h2>
          <Link className="inline-flex items-center gap-1 text-sm text-brand-emphasis" href="/workspace/requests">{t("使用记录")}<ArrowRight size={15}/></Link>
        </div>
        {calls.isPending?<Loading/>:calls.isError?<ErrorPanel error={calls.error} retry={calls.refetch}/>:!calls.data.items.length?
          <Empty title={t("接入你的第一个应用")}>
            {wallet&&compareDecimal(wallet.available,"0")>0&&<p className="mb-2">{t("已有可用 ATG，可以继续创建或使用 Key。")}</p>}
          </Empty>:
          calls.data.items.map(row=><Link key={row.id} href={`/workspace/requests?record=${encodeURIComponent(row.id)}`} className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 border-b border-hairline px-5 py-3 text-sm last:border-0 hover:bg-canvas sm:grid-cols-[minmax(0,1.25fr)_auto_minmax(0,1fr)]">
            <div className="min-w-0"><p className="truncate font-medium" title={row.model_id}>{row.model_id}</p>
            <p className="mt-1 truncate text-xs text-ink-secondary">{[recordedPoolName(row,locale),row.key_name].filter(Boolean).join(" · ")}</p></div>
            <Status value={row.status}/>
            <div className="col-span-2 flex flex-wrap items-center justify-between gap-1 text-right sm:col-span-1 sm:block">
              <Money value={row.net_charged_atg??row.charged_atg}/><p className="text-xs text-ink-secondary sm:mt-1"><When value={row.created_at}/></p>
            </div>
          </Link>)}
      </Card>
      <Card className="min-w-0">
        <h2 className="font-semibold">{t("快速接入")}</h2>
        {keys.isError&&<ErrorPanel error={keys.error} retry={keys.refetch}/>}
        <nav aria-label={t("快速接入")} className="my-3 divide-y divide-hairline border-y border-hairline">
          {[{link:keyCount===0?"keys?create=1":"keys",label:keyCount===0?t("创建 API Key"):t("管理应用 Key")},
            {link:"models",label:t("选择模型并接入")},{link:"playground",label:t("在线体验")}].map(({link,label})=>
            <Link key={link} href={"/workspace/"+link} className="flex min-h-11 items-center justify-between gap-3 py-2 text-sm hover:text-brand-emphasis">{label}<ChevronRight size={15}/></Link>)}
        </nav>
        <span className="text-xs text-ink-secondary">API Base URL</span>
        <div className="mt-1 flex items-center justify-between gap-2 rounded-control bg-canvas px-3 py-1">
          <code className="min-w-0 break-all text-xs">{baseURL||"—"}</code>{baseURL&&<CopyButton value={baseURL} iconOnly/>}
        </div>
      </Card>
    </div>
  </>;
}
