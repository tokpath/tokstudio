"use client";

import { useEffect, useState } from "react";
import { CircleCheck, Clock3, LoaderCircle, TriangleAlert } from "lucide-react";
import { QRCodeSVG } from "qrcode.react";
import { useI18n } from "@/components/i18n";
import { checkoutUSDT, usdtNetwork, type Order } from "@/lib/atg";
import { Pair, useCredits } from "./atg-ui";
import { CopyButton } from "./customer-ui";
import { ErrorPanel, Money, When } from "./shared";

// Tick only the visible timer. The server deadline survives reloads,
// background tabs and changing devices. No extra HTTP requests per tick.
export function PaymentTimer({ expires }: { expires: string }) {
  const { t } = useI18n();
  const end = Date.parse(expires);
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    let timer: number;
    const sync = () => {
      window.clearTimeout(timer);
      const current = Date.now();
      setNow(current);
      if (end > current && !document.hidden) {
        timer = window.setTimeout(sync, (end - current - 1) % 1000 + 1);
      }
    };
    sync();
    document.addEventListener("visibilitychange", sync);
    return () => {
      window.clearTimeout(timer);
      document.removeEventListener("visibilitychange", sync);
    };
  }, [end]);
  const seconds = Math.min(900, Math.ceil((end - now) / 1000));
  if (!(seconds > 0)) return null;
  const tone = seconds <= 60 ? "text-danger" : seconds <= 180 ? "text-hold" : "text-ink";
  return <div className={"flex flex-wrap items-center gap-x-2 text-sm " + tone}>
    <Clock3 size={16} aria-hidden/>{t("剩余付款时间")}
    <strong dir="ltr" role="timer" aria-label={t("剩余付款时间")} className="text-xl tabular-nums">
      {String(Math.floor(seconds / 60)).padStart(2, "0")}:{String(seconds % 60).padStart(2, "0")}
    </strong>
  </div>;
}

export function DepositInstructions({order}:{order:Order}) {
  const {t}=useI18n();
  const chain=usdtNetwork(order.quote?.provider);
  if(!chain || !order.address)return null;
  const amount=checkoutUSDT(order.amount);
  const digits=amount.split(".")[1].length;
  return <section className="mt-3 space-y-4 text-sm">
    <div className="flex flex-wrap items-baseline justify-between gap-2">
      <h3 className="text-lg font-semibold">{chain.network}</h3>
      <span className="text-xs text-ink-secondary">{t("付款期限")} <When value={order.expires_at} seconds/></span>
    </div>
    <div className="rounded-card border border-hold/40 bg-hold/[0.06] p-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0">
          <p className="mb-1 text-ink-secondary">{t("收款方需到账")}</p>
          <strong dir="ltr" className="select-all break-all font-mono text-2xl tabular-nums">{amount} USDT</strong>
        </div>
        <CopyButton label="复制金额" value={amount}/>
      </div>
      <div className="mt-3 flex gap-2 border-t border-hold/25 pt-3 leading-6">
        <TriangleAlert aria-hidden size={19} className="mt-0.5 shrink-0 text-hold"/>
        <div>
          <p className="font-semibold text-hold">{t("请准确转入上方金额，保留全部 {digits} 位小数。金额不符将无法自动到账。",{digits:String(digits)})}</p>
          <p className="mt-1">{t("请单笔足额转账，手续费另付。请勿四舍五入或拆分付款。")}</p>
        </div>
      </div>
    </div>
    <div className="grid items-center gap-4 sm:grid-cols-[168px_minmax(0,1fr)]">
      <QRCodeSVG value={order.address} size={164} level="M" marginSize={4} title={t("收款地址二维码")} className="mx-auto shrink-0 rounded-control"/>
      <div className="min-w-0 space-y-2">
        <p className="font-medium">{t("收款地址")}</p>
        <code dir="ltr" className="block select-all break-all leading-6">{order.address}</code>
        <CopyButton label="复制地址" value={order.address}/>
      </div>
    </div>
    <p className="leading-6 text-ink-secondary">{t("仅使用 {network} 网络。二维码只包含地址，扫码后请核对金额。",{network:chain.network})} {t("支付成功后自动到账，请勿重复付款。")}</p>
  </section>;
}

function Transaction({order}:{order:Order}) {
  const {t}=useI18n();
  if (!order.transaction_id) return null;
  return <div className="mt-4 border-t border-hairline pt-3 text-sm">
    <div className="flex items-center justify-between gap-2 text-ink-secondary">
      {t("链上交易编号")}<CopyButton value={order.transaction_id} label="复制交易编号" iconOnly/>
    </div>
    <code dir="ltr" className="block select-all break-all text-xs leading-5">{order.transaction_id}</code>
  </div>;
}

export function ConfirmingTransfer({order}:{order:Order}) {
  const {t}=useI18n();
  return <section className="my-4 rounded-card border border-hairline bg-canvas p-5">
    <div role="status">
      <h3 className="flex items-center gap-2 text-lg font-semibold">
        <LoaderCircle aria-hidden size={20} className="motion-safe:animate-spin text-brand-emphasis"/>{t("链上确认中")}
      </h3>
      <p className="mt-2 text-sm leading-6">{t("已检测到转账，请勿重复付款。您可以关闭此页面，确认后将自动处理到账。")}</p>
    </div>
    <Transaction order={order}/>
  </section>;
}

export function DeliveredPurchase({order}:{order:Order}) {
  const {t}=useI18n();
  const balance=useCredits();
  return <section className="my-4 rounded-card border border-success/30 bg-success/[0.05] p-5">
    <div role="status"><h3 className="flex items-center gap-2 text-lg font-semibold text-success">
      <CircleCheck aria-hidden size={21}/>{t("支付完成")}
    </h3></div>
    <dl className="mt-3">
      <Pair label="实际到账额度"><span className="text-lg font-semibold"><Money value={order.quantity} exact/></span></Pair>
      <Pair label="当前可用余额">{balance.isError ?
        <ErrorPanel error={balance.error} compact retry={balance.refetch}/> : balance.data && !balance.isFetching ?
        <Money value={balance.data.customer_atg.available} exact/> : "…"}</Pair>
    </dl>
    <Transaction order={order}/>
  </section>;
}
