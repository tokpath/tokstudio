"use client";
import { useI18n } from "@/components/i18n";
import { Decimal, type Entity, type JSONValue } from "@/lib/contracts";
import { compareDecimal, subtractDecimal } from "@/lib/decimal";
import { type ReactNode } from "react";
import { useMonetary } from "./monetary";
import { Money, Status, When } from "./shared";

export const receiptChannelFeeFields = new Set([
  "fee_status", "fee_money", "original_fee_amount", "channel_fee_amount", "channel_fee_currency",
]);

function verifiedAmount(amount: JSONValue | undefined, currency: JSONValue | undefined) {
  if (typeof currency !== "string" || !currency) return undefined;
  const parsed = Decimal.safeParse(amount);
  return parsed.success ? { value: parsed.data, unit: currency } : undefined;
}

export function ReceiptFeeDetails({ row, settlementCurrency, confirmation }: { row: Entity; settlementCurrency?: string; confirmation?: ReactNode }) {
  const { t } = useI18n();
  const monetary = useMonetary();
  const { values } = row;
  const currency = settlementCurrency || monetary.currency;
  const payerFee = verifiedAmount(values.payment_fee_money, currency);
  const settlementFee = values.fee_status === "confirmed" ? verifiedAmount(values.fee_money, currency) : undefined;
  const channelFee = verifiedAmount(values.original_fee_amount, values.currency)
    ?? verifiedAmount(values.channel_fee_amount, values.channel_fee_currency)
    ?? settlementFee;
  const provider = typeof values.provider === "string" ? values.provider : "";
  const gross = verifiedAmount(values.original_amount, values.currency);
  const registered = verifiedAmount(values.received_amount, values.received_currency);
  const registeredGross = !channelFee && values.original_net_amount == null && (provider === "manual" || provider.startsWith("manual:"))
    && gross && registered && gross.unit === registered.unit && compareDecimal(gross.value, registered.value) === 0;
  const feeEvidence = typeof values.receipt_fee_evidence === "string" ? values.receipt_fee_evidence : undefined;
  const verifiedAt = typeof values.receipt_fee_verified_at === "string" ? values.receipt_fee_verified_at : undefined;
  const verifiedBy = row.presentation?.labels.receipt_fee_verified_by || values.receipt_fee_verified_by;
  return <section aria-label={t("手续费")} className="mt-6 rounded-control border border-hairline p-4">
    <h3 className="mb-4 text-sm font-semibold">{t("手续费")}</h3>
    <dl className="grid gap-4 text-sm sm:grid-cols-2">
      <div>
        <dt className="mb-2 text-xs text-ink-mute">{t("向付款方收取的手续费")}</dt>
        <dd>{payerFee ? <Money {...payerFee} /> : t("未记录")}</dd>
      </div>
      <div>
        <dt className="mb-2 text-xs text-ink-mute">{t("收款方承担的银行／支付通道费")}</dt>
        <dd className="flex flex-wrap items-center gap-2">
          {channelFee ? <><Status value="confirmed" /><Money {...channelFee} /></> : <span className="text-ink-secondary">{t("金额未知")}</span>}
        </dd>
        {channelFee && settlementFee && channelFee.unit !== settlementFee.unit && <dd className="mt-2 text-xs text-ink-secondary">{t("已核实结算币金额")} <Money {...settlementFee} /></dd>}
      </div>
    </dl>
    {registeredGross && <p className="mt-4 text-xs leading-6 text-ink-secondary">{t("银行／支付通道费尚未知，到账金额暂按收款总额登记。确认费用后显示扣费后的金额。")}</p>}
    {feeEvidence && <dl className="mt-4 space-y-2 border-t border-hairline pt-3 text-xs">
      <div><dt className="text-ink-mute">{t("核实依据")}</dt><dd className="mt-1 whitespace-pre-wrap break-words">{feeEvidence}</dd></div>
      {typeof verifiedBy === "string" && <div><dt className="text-ink-mute">{t("核实人")}</dt><dd className="mt-1">{verifiedBy}</dd></div>}
      {verifiedAt && <div><dt className="text-ink-mute">{t("核实时间")}</dt><dd className="mt-1"><When value={verifiedAt} /></dd></div>}
    </dl>}
    <p className="mt-4 text-xs leading-6 text-ink-mute">{t("付款方另付给其银行的费用独立结算，无需填写。")}</p>
    {confirmation && <div className="mt-3">{confirmation}</div>}
  </section>;
}

export function ReceiptAmounts({ gross, fee, confirmed, currency = "MONEY", original = false }: { gross: string; fee: string; confirmed: boolean; currency?: string; original?: boolean }) {
  const { t } = useI18n();
  const valid = (value: string) => Decimal.safeParse(value).success && (value.split(".")[1]?.length || 0) <= 18;
  const known = confirmed && valid(gross) && valid(fee);
  const exceeds = known && compareDecimal(fee, gross) > 0;
  const title = t(original ? "原币收款金额核对" : "收款金额核对");
  return <section aria-label={title} className="rounded-control border border-hairline bg-canvas p-4">
    <h3 className="mb-4 text-sm font-semibold">{title}</h3>
    <dl className="grid gap-4 text-sm sm:grid-cols-3">
      <div><dt className="mb-2 text-ink-secondary">{t("收款总额（扣手续费前）")}</dt><dd>{valid(gross) ? <Money value={gross} unit={currency} /> : "—"}</dd></div>
      <div><dt className="mb-2 text-ink-secondary">{t("己方收款手续费")}</dt><dd>{confirmed && valid(fee) ? <Money value={fee} unit={currency} /> : t(confirmed ? "待填写" : "待核实")}</dd></div>
      <div><dt className="mb-2 text-ink-secondary">{t("净到账金额")}</dt><dd className="font-semibold">{known && !exceeds ? <Money value={subtractDecimal(gross, fee)} unit={currency} /> : "—"}</dd></div>
    </dl>
    <p className={`mt-4 text-xs leading-6 ${exceeds ? "text-danger" : "text-ink-mute"}`}>{t(exceeds ? "己方收款手续费不能超过收款总额。" : !confirmed ? "手续费待核实，净到账金额暂不确定。" : original ? "原币净到账金额＝原币收款总额－原币手续费；订单交付按已核实结算金额计算。" : "净到账金额＝收款总额－己方收款手续费；订单交付仍按扣手续费前的收款总额计算。")}</p>
  </section>;
}
