"use client";

import { useEffect, useState } from "react";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Heading } from "./shared";
import { ResourceScreen } from "./operator-resources";

export function FinanceReceiptsScreen({ operatorID }: { operatorID: string }) {
  const { t } = useI18n();
  type Section = "receipts" | "pending" | "kvoucher-review";
  const [section, setSection] = useState<Section>("receipts");
  useEffect(() => {
    const read = () => {
      const section = new URLSearchParams(window.location.search).get("section");
      setSection(section === "pending" || section === "kvoucher-review" ? section : "receipts");
    };
    read(); window.addEventListener("popstate", read); return () => window.removeEventListener("popstate", read);
  }, []);
  function select(value: Section) {
    setSection(value);
    const url = new URL(window.location.href); url.search = "";
    if (value !== "receipts") url.searchParams.set("section", value);
    window.history.pushState(window.history.state, "", url);
  }
  return <>
    <Heading title={t("收款办理")} description={t(section === "kvoucher-review" ? "KVoucher 已返回终态。请按原订单和通道编号核对实际收款及退款。" : "核实到账、关联订单并跟进交付。原币尚未核实的款项在同一处继续办理。")} />
    <div className="mb-6 flex flex-wrap gap-2" aria-label={t("收款视图")}>
      <Button variant={section === "receipts" ? "default" : "outline"} onClick={() => select("receipts")}>{t("已入账收款")}</Button>
      <Button variant={section === "pending" ? "default" : "outline"} onClick={() => select("pending")}>{t("待核实收款")}</Button>
      <Button variant={section === "kvoucher-review" ? "default" : "outline"} onClick={() => select("kvoucher-review")}>{t("KVoucher 通道复核")}</Button>
    </div>
    <ResourceScreen key={section} resource={section === "pending" ? "receipt-valuations" : "payments"} controlledView={section === "kvoucher-review" ? section : undefined} operatorID={operatorID} embedded inspectionLinks />
  </>;
}

export function PaymentMethodsScreen({ operatorID }: { operatorID: string }) {
  const { t } = useI18n();
  return <>
    <Heading title={t("支付方式与手续费")} description={t("每种支付方式只设置一套手续费，统一用于它支持的收款、余额提现和佣金提现。")} />
    <div className="mb-6 grid gap-4 md:grid-cols-3">{[
      ["收款：本金之外另加", "订单本金为 100，向付款方加收手续费 2，付款方共支付 102，客户权益按本金 100 交付。银行若另向收款方扣费 1，收款方净收 101。付款方另付给其银行的费用独立结算。"],
      ["提现：申请总额内扣", "余额和佣金提现共用同一规则。申请 100、手续费 2 时，账户扣除 100，经营方按净应付 98 办理付款。"],
      ["保存后影响哪些交易", "只影响新确认的付款和提现。已确认的金额保持不变；内部余额和佣金抵扣不收费。异常退款会退回本金及已收支付手续费。"]
    ].map(([title,detail])=><div key={title} className="rounded-control border border-hairline p-4"><h3 className="font-medium">{t(title)}</h3><p className="mt-2 text-sm leading-7 text-ink-secondary">{t(detail)}</p></div>)}</div>
    <ResourceScreen operatorID={operatorID} resource="payment-methods" embedded layout="cards" inspectionLinks />
  </>;
}
