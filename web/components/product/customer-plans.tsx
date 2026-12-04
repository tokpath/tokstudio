"use client";
import { useI18n } from "@/components/i18n";
import Link from "next/link";
import { CollectionFeeBreakdown } from "./collection-fee";
import { useEffect, useRef, useState, useSyncExternalStore, type FormEvent } from "react";
import { useQuery } from "@tanstack/react-query";
import { z } from "zod";
import { ArrowRight, Check, CheckCircle2 } from "lucide-react";
import { loadStripe, type Stripe, type StripeElements } from "@stripe/stripe-js";
import { request } from "@/lib/api-client";
import { collection, CreditsSchema, OfferSchema, PlanSchema, SubscriptionSchema, QuoteSchema, OrderSchema, CommandResultSchema, Decimal, type Order, type Plan, type Quote } from "@/lib/contracts";
import { customerOrderRecordHref } from "@/lib/customer-order-navigation";
import { customerOrderStatus, customerOrderStatusLabels, paymentDeadlinePassed } from "@/lib/customer-order-status";
import { compareDecimal, formatLedgerAtoms, ledgerAtoms, ledgerScale, purchasedCreditAtoms, safeAssetURL } from "@/lib/decimal";
import { useProduct } from "./context";
import { useMonetary } from "./monetary";
import { Card } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { AlertText, Empty, ErrorPanel, Heading, Loading, Money, Notice, Status, When, useCommand } from "./shared";
import { ContextHelp, CopyButton, DetailPairs, useCustomerPendingGuard, useOrderDeadlineClock } from "./customer-ui";
import { CursorControls, useCursor } from "./customer-records";
import { FieldHelp } from "./field-help";
import { fundingPreview, fundingSuggestion, isPurchasablePlan, planPeriods, totalCredits } from "./customer-finance";
import { GkashPay, useGkashLaunch, type GkashLaunchState } from "./gkash-pay";
import { CustomerOrderRefunds } from "./customer-refunds";
import { publicPlanList } from "./resource-page-query";
import { closePaymentWindow, customerGkashOpenPath, paymentWindowState, reservePaymentWindow, shouldRefreshPayment, watchPaymentWindow } from "@/lib/payment-window";

export function CustomerPlans({ initialPlan }: { initialPlan?: string }) {
  const { t } = useI18n();
  const monetary = useMonetary();
  const [selected, setSelected] = useState(initialPlan || ""), [purchaseLocked, setPurchaseLocked] = useState(false);
  const catalog = useQuery({ queryKey: ["purchase-plans"], queryFn: () => request("/api/v1/me/plans/catalog", collection(PlanSchema)) });
  const paging = useCursor("subscriptions");
  const subscriptions = useQuery({ queryKey: ["subscriptions", paging.cursor, paging.search], queryFn: ({ signal }) => request(paging.path("/api/v1/me/plans"), collection(SubscriptionSchema), { signal }), refetchOnWindowFocus: true });
  const purchasable = (catalog.data?.items || []).filter(isPurchasablePlan);
  const currentPlan = purchasable.find(item => item.id === selected), pendingPlan = useRef<Plan | undefined>(undefined);
  if (!purchaseLocked) pendingPlan.current = currentPlan;
  const plan = purchaseLocked ? pendingPlan.current : currentPlan;
  return <><Heading title={t("套餐")} description={t("选择通用额度套餐，确认本次权益与支付方式。购买后可接入任一已开放模型。")} actions={<Button asChild variant="outline"><Link href="/workspace/orders">{t("查看订单与到账")}</Link></Button>} />
    <nav aria-label={t("套餐页面导航")} className="mb-6 flex flex-wrap gap-2 border-b border-hairline pb-4"><Button asChild variant="outline"><a href="#buy-plans">{t("购买通用套餐")}</a></Button><Button asChild variant="ghost"><a href="#my-plans">{t("我的套餐与续费")}</a></Button></nav>
    <section className="mb-10 scroll-mt-6" id="buy-plans"><div className="mb-5 flex flex-wrap items-center justify-between gap-3"><h2 className="text-xl font-semibold">{t("购买通用套餐")}</h2><p className="text-xs text-ink-mute">{t("可直接购包，无须预先充值")}</p></div>{catalog.isPending ? <Loading /> : catalog.isError ? <ErrorPanel error={catalog.error} retry={() => void catalog.refetch()} /> : !purchasable.length ? <Empty title={t("暂无可购买套餐")}>{t("经营方完成商品、收款及履约配置后开放购买，已有权益仍可在下方查询。")}</Empty> : <><div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">{purchasable.map(item => <Card key={item.id} className={item.id === selected ? "border-brand bg-brand-soft/20" : ""}><div className="flex items-start justify-between gap-3"><h3 className="font-semibold">{t(item.name)}</h3>{item.id === selected && <Check className="h-4 w-4 text-brand-emphasis" />}</div>{item.arbitrary_amount ? <div className="mt-5 space-y-3 text-sm text-ink-secondary"><p>{t("自填金额，按基础比例购买 ATG。")}</p><p>{t(planPeriods[item.validity])} · {t("单次购买")}</p></div> : <><p className="mb-1 mt-5 text-xs text-ink-mute">{t("合计服务额度")}</p><p className="break-words text-3xl font-semibold"><Money value={totalCredits(item.purchase_atg, item.gift_atg)} /></p><p className="my-4 text-lg font-medium"><Money value={item.price_money} unit="MONEY" /><span className="ml-2 text-xs font-normal text-ink-secondary">{t(planPeriods[item.validity])}</span></p><div className="space-y-2 border-t border-hairline pt-4 text-xs text-ink-secondary"><p>{t("购买额度")} <Money value={item.purchase_atg} /> · {t("套餐赠送")} <Money value={item.gift_atg} /></p><p>{item.auto_renew_available ? t("可授权到期续费") : t("单次购买")}</p></div></>}{(item.terms_summary || item.description) && <details className="mt-4 border-t border-hairline pt-3 text-xs text-ink-secondary"><summary className="w-fit cursor-pointer py-1 font-medium">{t("服务条款")}</summary><div className="mt-2 space-y-2 leading-6">{(item.terms_summary || item.description || "").split("\n").map((line, index) => <p key={index}>{t(line)}</p>)}</div></details>}<Button className="mt-5 w-full" variant={item.id === selected ? "default" : "outline"} disabled={purchaseLocked} onClick={() => { setSelected(item.id); setTimeout(() => document.getElementById("purchase-checkout")?.scrollIntoView({ behavior: "smooth", block: "start" }), 0); }}>{item.id === selected ? t("已选择 · 查看本次购买") : t("选择此套餐")}</Button></Card>)}</div>{initialPlan && !plan && <p className="mt-4 text-sm text-hold">{t("链接中的套餐当前不可购买，请选择目录中的可用套餐。")}</p>}</>}{plan && (plan.arbitrary_amount ? <ArbitraryPurchase key={plan.id} plan={plan} lock={setPurchaseLocked} /> : <Purchase key={plan.id} plan={plan} lock={setPurchaseLocked} />)}</section>
    <section id="my-plans" className="scroll-mt-6"><div className="mb-5 flex flex-wrap items-center justify-between gap-3"><h2 className="text-xl font-semibold">{t("我的套餐与续费")}</h2><Link href="/workspace/credit-sources" className="text-sm text-brand-emphasis underline">{t("查看所有额度来源")}</Link></div>{subscriptions.isPending ? <Loading /> : subscriptions.isError ? <ErrorPanel error={subscriptions.error} retry={() => void subscriptions.refetch()} /> : !subscriptions.data.items.length ? <Empty title={t("还没有已交付套餐")}>{t("完成付款并交付后，剩余额度、有效期与续费设置会显示在这里。")}</Empty> : <div className="space-y-4">{subscriptions.data.items.map(item => <Card key={item.id}><div className="grid gap-6 lg:grid-cols-[1fr_1fr]"><div><div className="mb-5 flex flex-wrap items-center gap-3"><h3 className="font-semibold">{item.name}</h3><Status value={item.status} /></div><DetailPairs items={[{ label: t("购买剩余"), value: <Money value={item.purchase_remaining_atg} /> }, { label: t("赠送剩余"), value: <Money value={item.gift_remaining_atg} /> }, { label: t("生效时间"), value: <When value={item.effective_at} /> }, { label: t("到期时间"), value: item.expires_at ? <When value={item.expires_at} /> : t("不限时") }]} /></div><Renewal item={item} /></div></Card>)}</div>}<CursorControls paging={paging} next={subscriptions.data?.next_cursor} /></section><nav aria-label={t("资金与记录")} className="mt-6 flex flex-wrap gap-x-6 gap-y-3 border-t border-hairline pt-5 text-sm text-brand-emphasis"><Link href="/workspace/topups" className="underline">{t("充值支付余额")}</Link><Link href="/workspace/credit-sources" className="underline">{t("额度与到期记录")}</Link><Link href="/workspace/refunds" className="underline">{t("余额提现")}</Link></nav><div className="mt-6"><ContextHelp title={t("购买、到期与退款规则")}><p>{t("每次成功交付形成独立权益和有效期。月、季、年按交付日起的日历期间计算；多份套餐可以并存，正常到期余量不结转，提前用完不会提前自动续费。")}</p><p>{t("套餐不提供一般性退款。重复、错误交易、未交付或无法履约的问题通过异常流程办理；未使用且未占用的 结算币种 支付余额可申请退回。")}</p></ContextHelp></div>
  </>;
}
function arbitraryCreditPreview(amount: string, currency: string, ratio: string): string | undefined {
  try {
    const digits = new Intl.NumberFormat("en", { style: "currency", currency }).resolvedOptions().maximumFractionDigits ?? 2;
    const atoms = ledgerAtoms(amount, "请输入有效的购买金额。");
    if (atoms % (ledgerScale / 10n ** BigInt(digits)) !== 0n) return;
    return formatLedgerAtoms(purchasedCreditAtoms(atoms, ratio).paid);
  } catch {
    return undefined;
  }
}

function ArbitraryPurchase({ plan, lock }: { plan: Plan; lock: (value: boolean) => void }) {
  const { t } = useI18n();
  const monetary = useMonetary();
  const [amount, setAmount] = useState("");
  const [accepted, setAccepted] = useState<Quote>();
  const [checkoutLocked, setCheckoutLocked] = useState(false);
  const quote = useCommand("/api/v1/me/orders/quotes", QuoteSchema);
  const blockedNavigation = useCustomerPendingGuard(quote.busy || quote.unresolved);
  useEffect(() => { lock(quote.busy || quote.unresolved || checkoutLocked); }, [quote.busy, quote.unresolved, checkoutLocked, lock]);
  const preview = arbitraryCreditPreview(amount.trim(), monetary.currency, monetary.atg_per_unit);
  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (quote.busy || (!quote.unresolved && !preview)) return;
    const value = await quote.run(quote.unresolved ? undefined : { plan_id: plan.id, amount_money: amount.trim() });
    if (value) setAccepted(value);
  }
  return <Card id="purchase-checkout" className="mt-6 scroll-mt-6 border-brand/50">
    <h3 className="mb-4 text-lg font-semibold">{t("确认本次购买")}</h3>
    {accepted ? <Checkout key={accepted.id} quote={accepted} supportsRenewal={false} changeOffers={() => setAccepted(undefined)} lock={setCheckoutLocked} /> :
      <form onSubmit={submit} className="space-y-4">
        <fieldset disabled={quote.busy || quote.unresolved} className="max-w-sm space-y-2">
          <label className="block text-sm font-medium" htmlFor="arbitrary-purchase-amount">{t("购买金额 结算币种")}</label>
          <Input id="arbitrary-purchase-amount" inputMode="decimal" value={amount} onChange={event => setAmount(event.target.value)} />
          {preview ? <p className="text-sm text-ink-secondary">{t("购买额度")} <Money value={preview} /></p> :
            amount.trim() && <p className="text-sm text-hold">{t("请输入有效的购买金额。")}</p>}
        </fieldset>
        <Button type="submit" disabled={quote.busy || (!quote.unresolved && !preview)}>
          {quote.busy ? t("正在核实报价…") : quote.unresolved ? t("重试原报价") : t("继续，核对成交条款")}<ArrowRight />
        </Button>
        {!!quote.error && <ErrorPanel error={quote.error} />}
        {quote.unresolved && <p className="text-xs text-hold">{t("本次报价结果待核实，重试将沿用原选择。")}</p>}
        {blockedNavigation && <div role="alert"><Notice>{blockedNavigation}</Notice></div>}
      </form>}
  </Card>;
}

function Purchase({ plan, lock }: { plan: Plan; lock: (value: boolean) => void }) {
  const { t } = useI18n();
  const monetary = useMonetary();
  const [operatorOffer, setOperatorOffer] = useState(""), [kolOffer, setKOLOffer] = useState(""), [acceptedQuote, setAcceptedQuote] = useState<Quote>(), [checkoutLocked, setCheckoutLocked] = useState(false);
  const offers = useQuery({ queryKey: ["plan-offers", plan.id], queryFn: () => request(`/api/v1/me/plans/${encodeURIComponent(plan.id)}/offers`, collection(OfferSchema)) });
  const quote = useCommand("/api/v1/me/orders/quotes", QuoteSchema);
  const blockedNavigation = useCustomerPendingGuard(quote.busy || quote.unresolved);
  useEffect(() => { lock(quote.busy || quote.unresolved || checkoutLocked); }, [quote.busy, quote.unresolved, checkoutLocked, lock]);
  const [linkedOffer, setLinkedOffer] = useState<string | null>(null);
  useEffect(() => { const params = new URLSearchParams(window.location.search); if (params.get("plan") === plan.id) setLinkedOffer(params.get("kol_activity")); }, [plan.id]);
  const [linkedStatus, setLinkedStatus] = useState<"pending" | "applied" | "unavailable">("pending");
  useEffect(() => {
    if (!linkedOffer || linkedStatus !== "pending" || offers.isPending) return;
    const eligible = offers.data?.items.some(item => item.kind === "kol" && item.id === linkedOffer);
    if (eligible) setKOLOffer(linkedOffer);
    setLinkedStatus(eligible ? "applied" : "unavailable");
  }, [linkedOffer, linkedStatus, offers.data, offers.isPending]);
  const linkedPending = !!linkedOffer && linkedStatus === "pending";
  const selectedOperator = offers.data?.items.find(item => item.id === operatorOffer);
  const combinationBlocked = !!operatorOffer && !!kolOffer && (!selectedOperator?.allow_combination || !selectedOperator.compatible_campaign_ids?.includes(kolOffer));
  return <Card id="purchase-checkout" className="mt-6 scroll-mt-6 border-brand/50"><ol aria-label={t("购买进度")} className="mb-6 flex flex-wrap gap-x-6 gap-y-2 text-xs"><li className="text-success">{t("1 · 已选")} {plan.name}</li><li className={acceptedQuote ? "text-success" : "text-brand-emphasis"}>{t("2 · 核对活动与成交条款")}</li><li className={acceptedQuote ? "text-brand-emphasis" : "text-ink-mute"}>{t("3 · 确认支付与到账")}</li></ol><h3 className="mb-2 text-lg font-semibold">{t("确认本次购买")}</h3><p className="mb-5 text-sm text-ink-secondary">{t("活动可选。核实报价后统一展示最终价格、权益和有效期。")}</p>
    {!acceptedQuote ? <><fieldset disabled={quote.busy || quote.unresolved} className="grid gap-5 sm:grid-cols-2">{["operator", "kol"].map(kind => <label key={kind} className="block text-sm">{kind === "operator" ? t("经营方套餐活动") : t("直属邀请 KOL 活动")}<select className="mt-2 h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3" value={kind === "operator" ? operatorOffer : kolOffer} onChange={e => kind === "operator" ? setOperatorOffer(e.target.value) : setKOLOffer(e.target.value)}><option value="">{t("不使用本类活动")}</option>{offers.data?.items.filter(item => item.kind === kind).map(item => <option key={item.id} value={item.id}>{t(item.name)} · {t(item.description)}</option>)}</select></label>)}</fieldset>{offers.isPending && <p className="mt-3 text-xs text-ink-mute">{linkedPending ? t("正在核实分享活动，请稍候。") : t("正在加载可用活动，也可以不使用活动继续购买。")}</p>}{offers.isError && <div className="mt-4"><ErrorPanel error={offers.error} retry={() => void offers.refetch()} compact /><p className="mt-2 text-xs text-ink-mute">{t("活动暂不可用，可重试或按不使用活动的条款继续。")}</p></div>}{linkedOffer && linkedStatus === "unavailable" && <p role="status" className="mt-3 text-xs leading-6 text-hold">{t("链接中的活动当前不可用，可按当前可用条款继续购买。")}</p>}{combinationBlocked && <AlertText className="mt-3 text-sm text-danger">{t("所选活动未开放组合，请只保留一种。")}</AlertText>}<Button className="mt-5" disabled={quote.busy || (!quote.unresolved && (combinationBlocked || linkedPending))} onClick={async () => { const value = await quote.run(quote.unresolved ? undefined : { plan_id: plan.id, ...(operatorOffer ? { operator_activity_id: operatorOffer } : {}), ...(kolOffer ? { kol_activity_id: kolOffer } : {}) }); if (value) setAcceptedQuote(value); }}>{quote.busy ? t("正在核实报价…") : quote.unresolved ? t("重试原报价") : t("继续，核对成交条款")}<ArrowRight /></Button>{!!quote.error && <div className="mt-4"><ErrorPanel error={quote.error} /></div>}{quote.unresolved && <p className="mt-3 text-xs text-hold">{t("本次报价结果待核实，重试将沿用原选择。")}</p>}{blockedNavigation && <div role="alert" className="mt-4"><Notice>{blockedNavigation}</Notice></div>}</> : <Checkout key={acceptedQuote.id} quote={acceptedQuote} supportsRenewal={plan.auto_renew_available} changeOffers={() => setAcceptedQuote(undefined)} lock={setCheckoutLocked} />}
  </Card>;
}
export function Checkout({ quote, supportsRenewal, changeOffers, lock }: { quote: Quote; supportsRenewal: boolean; changeOffers: () => void; lock?: (value: boolean) => void }) {
  const { t, locale } = useI18n();
  const { context } = useProduct();
  const credits = useQuery({ queryKey: ["credits"], queryFn: () => request("/api/v1/me/credits", CreditsSchema) });
  const [balance, setBalance] = useState("0"), [commission, setCommission] = useState("0"), [useCommission, setUseCommission] = useState(false), [manual, setManual] = useState(false), [method, setMethod] = useState(""), [autoRenew, setAutoRenew] = useState(false), [allowCommission, setAllowCommission] = useState(false), [agree, setAgree] = useState(false), [validation, setValidation] = useState<string>(), [now, setNow] = useState(Date.now());
  const order = useCommand("/api/v1/me/orders", OrderSchema);
  const gkash = useGkashLaunch();
  const submitting = useRef(false);
  const locked = order.busy || order.unresolved || !!gkash.state?.busy;
  const blockedNavigation = useCustomerPendingGuard(locked);
  useEffect(() => { lock?.(locked); }, [locked, lock]);
  const availableBalance = credits.data?.money_balance.available, availableCommission = credits.data?.commission_money.available;
  const readyMethods = context?.payment_methods.filter(item => item.status === "ready" && item.settlement_supported !== false) || [];
  const preview = fundingPreview(quote.amount_money, balance, useCommission ? commission : "0", availableBalance, availableCommission, locale);
  const expired = new Date(quote.expires_at).getTime() <= now;
  const needsExternal = preview.external !== undefined && compareDecimal(preview.external, "0") > 0;
  const selectedMethod = readyMethods.find(item => item.id === method);
  useEffect(() => { const timer = setInterval(() => setNow(Date.now()), 10000); return () => clearInterval(timer); }, []);
  useEffect(() => { if (!manual && !order.busy && !order.unresolved && !order.result && availableBalance !== undefined) { const value = fundingSuggestion(quote.amount_money, availableBalance, availableCommission, useCommission); setBalance(value.balance); setCommission(value.commission); } }, [availableBalance, availableCommission, useCommission, manual, quote.amount_money, order.busy, order.unresolved, order.result]);
  useEffect(() => { if (!method && readyMethods.length) setMethod(readyMethods[0].id); }, [method, readyMethods]);
  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (submitting.current || order.result || (!order.unresolved && (!agree || preview.error || expired || (needsExternal && !selectedMethod)))) return;
    submitting.current = true;
    const payWindow = selectedMethod?.name === "kvoucher" && (needsExternal || order.unresolved) ? reservePaymentWindow() : null;
    try {
      setValidation(undefined);
      const created = await order.run(order.unresolved ? undefined : {
        quote_id: quote.id,
        terms_version: quote.terms_version,
        funding: {
          money_balance: Decimal.parse(balance),
          commission_money: useCommission ? Decimal.parse(commission) : "0",
          ...(needsExternal && method ? { external_method_id: method, fee_rule_id: selectedMethod?.fee_rule_id } : {}),
        },
        auto_renew: autoRenew,
        allow_commission: autoRenew && allowCommission,
      });
      if (created?.payment_action?.kind === "form" && !created.payment_action.gkash_opened && !paymentDeadlinePassed(created)) await gkash.run(created, payWindow);
      else closePaymentWindow(payWindow);
    } catch {
      closePaymentWindow(payWindow);
      setValidation("请检查本次支付来源金额。");
    } finally {
      submitting.current = false;
    }
  }
  if (order.result) return <><div className="mb-5 flex items-center gap-3 rounded-control bg-brand-soft/30 p-4"><CheckCircle2 className="h-5 w-5 shrink-0 text-success" /><p className="text-sm">{t("订单已建立。请按下方状态完成支付与到账核实。")}</p></div><PaymentAction order={order.result} automaticGkash={gkash.state} creatingOrder={order.busy} onRestartOrder={() => {
    order.reset();
    changeOffers();
    document.getElementById("buy-plans")?.scrollIntoView({ behavior: "smooth", block: "start" });
  }} /></>;
  return <div className="grid gap-7 lg:grid-cols-[1fr_1.15fr]"><div className="space-y-5 rounded-control bg-canvas p-5"><div><p className="text-xs text-ink-mute">{t("本次成交摘要")}</p><h4 className="mt-2 text-lg font-semibold">{t(quote.plan_name)}</h4><p className="mt-4 text-3xl font-semibold"><Money value={quote.amount_money} unit="MONEY" /></p><p className="mt-2 text-xs text-ink-mute">{t("含相关税费 · 实际经营方")} {quote.operator_name}</p></div><dl className="space-y-3 border-t border-hairline pt-4 text-sm">{[{ label: t("购买额度"), value: quote.purchase_atg }, { label: t("套餐赠送"), value: quote.plan_gift_atg }, { label: t("经营方活动赠送"), value: quote.operator_gift_atg }, { label: t("KOL 活动加赠"), value: quote.kol_gift_atg }].filter((_, index) => !quote.arbitrary_amount || index === 0).map(item => <div className="flex flex-wrap justify-between gap-2" key={item.label}><dt className="text-ink-secondary">{item.label}</dt><dd><Money value={item.value} /></dd></div>)}<div className="flex flex-wrap justify-between gap-2 border-t border-hairline pt-3 font-semibold"><dt>{t("合计服务额度")}</dt><dd><Money value={quote.total_atg} /></dd></div></dl><div className="space-y-2 text-xs leading-6 text-ink-secondary"><p>{t("权益期限：")}{t(planPeriods[quote.validity] || quote.validity)}</p><p>{t("付款并成功交付后生效，精确时间见交付记录。")}</p><p>{t("报价有效至")} <When value={quote.expires_at} /></p><div className="space-y-2 border-t border-hairline pt-3"><p className="font-medium">{t("服务约定")}</p>{quote.terms_summary?.split("\n").map((line, index) => <p key={index}>{t(line)}</p>)}</div></div>{quote.warnings.map((warning, i) => <Notice key={i}>{t(warning)}</Notice>)}<Button type="button" variant="link" onClick={changeOffers} disabled={order.busy || order.unresolved}>{expired ? t("报价已到期，重新核实") : quote.arbitrary_amount ? t("返回修改金额") : t("返回调整活动或重新报价")}</Button></div>
    <form className="space-y-5" onSubmit={submit}>
      <fieldset disabled={order.busy || order.unresolved} className="space-y-5"><div><h4 className="font-semibold">{t("选择付款来源")}</h4><p className="mt-2 text-xs leading-6 text-ink-mute">{t("优先建议使用 结算币种 支付余额，剩余直接付款。佣金由你主动选择。")}</p></div>{credits.isPending && <p className="text-sm text-ink-mute">{t("正在读取可用余额…")}</p>}{credits.isError && <><ErrorPanel error={credits.error} retry={() => void credits.refetch()} compact /><p className="text-xs text-ink-mute">{t("余额暂未读取，可不使用内部资金直接付款。")}</p></>}
      <div className="space-y-4 rounded-control border border-hairline p-4"><div className="flex flex-wrap items-center justify-between gap-3 text-sm"><span className="inline-flex items-center gap-1.5">{t("余额优先组合")}<FieldHelp title={t("本次支付如何组合")}><p>{t("例如：套餐 10 结算币种，余额 3 结算币种，默认用余额抵扣 3 结算币种，再直接支付 7 结算币种。勾选使用佣金后，才会用可用佣金继续补足。")}</p><p>{t("本次使用佣金不会授权未来续费使用佣金。")}</p></FieldHelp></span><span className="text-xs text-ink-mute">{t("可用余额")} {availableBalance !== undefined ? <Money value={availableBalance} unit="MONEY" /> : t("尚未读取")}</span></div><div className="flex flex-wrap justify-between gap-2 text-sm"><span>{t("本次余额抵扣")}</span><Money value={balance} unit="MONEY" /></div><label className="flex items-start gap-2 text-sm leading-6"><input type="checkbox" className="mt-1" checked={useCommission} onChange={e => { setUseCommission(e.target.checked); setManual(false); if (!e.target.checked) setCommission("0"); }} />{t("使用可用佣金补足")}{availableCommission !== undefined && <span className="text-xs text-ink-mute">{t("（可用")} <Money value={availableCommission} unit="MONEY" />）</span>}</label>{useCommission && <div className="flex flex-wrap justify-between gap-2 text-sm"><span>{t("本次佣金抵扣")}</span><Money value={commission} unit="MONEY" /></div>}<details className="border-t border-hairline pt-3"><summary className="cursor-pointer text-xs text-brand-emphasis">{t("精确调整抵扣金额")}</summary><div className="mt-4 space-y-4"><label className="block text-sm">{t("本次使用 结算币种 支付余额")}<Input className="mt-2" inputMode="decimal" value={balance} onChange={e => { setManual(true); setBalance(e.target.value); }} required /></label>{useCommission && <label className="block text-sm">{t("本次使用可用佣金 结算币种")}<Input className="mt-2" inputMode="decimal" value={commission} onChange={e => { setManual(true); setCommission(e.target.value); }} required /></label>}{manual && <Button type="button" size="sm" variant="link" disabled={availableBalance === undefined} onClick={() => setManual(false)}>{t("恢复建议分配")}</Button>}</div></details></div>
      {preview.external !== undefined && <div className="space-y-3"><div className="flex flex-wrap justify-between gap-2 text-sm font-medium"><span>{t("其余直接支付")}</span><Money value={preview.external} unit="MONEY" /></div>{needsExternal ? <label className="block text-sm">{t("支付方式")}<select required value={method} onChange={e => setMethod(e.target.value)} className="mt-2 h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3"><option value="">{t("选择已就绪的支付方式")}</option>{readyMethods.map(item => <option value={item.id} key={item.id}>{(item.display_name ? t(item.display_name) : "") || ({ stripe: "Stripe", alipay: t("支付宝"), wechat: t("微信支付"), manual: t("人工核实付款"), kvoucher: "KVoucher" } as Record<string, string>)[item.name] || item.name}</option>)}</select>{selectedMethod?.instructions && <span className="mt-2 block text-xs leading-6 text-ink-mute">{t(selectedMethod.instructions)}</span>}{!readyMethods.length && <span role="status" className="mt-2 block text-xs leading-6 text-hold">{t("经营方尚未提供已就绪的外部支付方式。可使用足额内部余额，或联系经营方完成配置。")}</span>}</label> : <p className="text-xs text-success">{t("本次由所选内部资金支付，无须进入外部通道。")}</p>}<p className="text-xs leading-6 text-ink-mute">{t("分配仅为付款建议，以服务端核实和订单实际收款为准。可以直接购包，无须先充值。")}</p></div>}
      {supportsRenewal && <div className="space-y-3 border-t border-hairline pt-4"><div className="flex items-center justify-between gap-3"><span className="text-sm font-medium">{t("未来续费")}</span><FieldHelp title={t("到期自动续费如何扣款")}><p>{t("例如：月套餐到期时，用足额 结算币种 余额购买下一份套餐；只有单独授权后才用佣金补足。不会自动从外部钱包扣款，余额不足时不续费。")}</p><p>{t("提前用完不会提前续费，当前套餐到期余量不结转；续费条件变差时须重新确认。")}</p></FieldHelp></div><label className="flex items-start gap-2 text-sm"><input type="checkbox" className="mt-1" checked={autoRenew} onChange={e => { setAutoRenew(e.target.checked); if (!e.target.checked) setAllowCommission(false); }} />{t("授权到期自动续费")}</label>{autoRenew && <><p className="text-xs leading-6 text-ink-mute">{t("到期时优先用 结算币种 支付余额，不会自动向外部钱包扣款。条件变差时须重新授权，提前用完不触发提前续费。")}</p><label className="flex items-start gap-2 text-sm"><input type="checkbox" className="mt-1" checked={allowCommission} onChange={e => setAllowCommission(e.target.checked)} />{t("未来续费也允许使用可用佣金补足")}</label></>}</div>}
      <label className="flex items-start gap-2 text-sm leading-7"><input type="checkbox" required checked={agree} onChange={e => setAgree(e.target.checked)} className="mt-2" />{t("我确认本次价格、购赠组成、有效期和服务约定。套餐无一般退款；续费条件变差须重新授权。")}</label></fieldset>
      {!order.unresolved && (validation || preview.error) && <AlertText>{t(validation || preview.error || "")}</AlertText>}{expired && !order.unresolved && <Notice>{t("报价已到期，请返回重新核实价格与权益。")}</Notice>}{!!order.error && <ErrorPanel error={order.error} />}{order.unresolved && <Notice>{t("订单结果待核实，支付选择已锁定。请重试原操作，避免再次付款。")}<Link href="/workspace/orders" target="_blank" rel="noreferrer" className="ml-2 underline">{t("在新窗口核对订单记录")}</Link></Notice>}{blockedNavigation && <div role="alert"><Notice>{blockedNavigation}</Notice></div>}<Button className="w-full" type="submit" disabled={order.busy || (!order.unresolved && (!agree || expired || !!preview.error || (needsExternal && !selectedMethod)))}>{order.busy ? t("正在建立订单…") : order.unresolved ? t("重试原订单操作") : needsExternal ? t("确认订单，继续支付") : t("确认购买并核实到账")}<ArrowRight /></Button>
    </form>
  </div>;
}
function Renewal({ item }: { item: z.infer<typeof SubscriptionSchema> }) {
  const { t } = useI18n();
  const monetary = useMonetary();
  const plans = useQuery({ ...publicPlanList(), enabled: !!item.requires_current_plan });
  const [planID, setPlanID] = useState(""), [enabled, setEnabled] = useState(item.auto_renew), [commission, setCommission] = useState(item.allow_commission), [confirm, setConfirm] = useState(false);
  const command = useCommand(`/api/v1/me/plans/${item.id}/renewal`, CommandResultSchema, "PATCH");
  const blockedNavigation = useCustomerPendingGuard(command.busy || command.unresolved);
  const renewablePlans = plans.data?.items.filter(
    (plan): plan is Exclude<Plan, { arbitrary_amount: true }> => !plan.arbitrary_amount && plan.auto_renew_available,
  );
  const chosenPlan = renewablePlans?.find(plan => plan.id === planID);
  useEffect(() => { setEnabled(item.auto_renew); setCommission(item.allow_commission); }, [item.version, item.auto_renew, item.allow_commission]);
  const renewalQuote = item.requires_current_plan ? chosenPlan : item.renewal_quote;
  const renewalQuoteID = item.requires_current_plan ? chosenPlan?.quote_id : item.renewal_quote?.quote_id;
  useEffect(() => { setConfirm(false); }, [renewalQuoteID]);
  if (!item.auto_renew_available && !item.auto_renew) return <div className="rounded-control border border-hairline bg-canvas/50 p-4 text-sm leading-7 text-ink-secondary">{t(item.renewal_unavailable_reason || "此套餐当前不支持续费，已购权益不受影响。")}</div>;
  return <div className="rounded-control border border-hairline bg-canvas/50 p-4"><div className="mb-3 flex items-center gap-2"><h4 className="text-sm font-medium">{t("到期续费设置")}</h4><FieldHelp title={t("到期自动续费如何扣款")}><p>{t("例如：月套餐到期时，用足额 结算币种 余额购买下一份套餐；只有单独授权后才用佣金补足。不会自动从外部钱包扣款，余额不足时不续费。")}</p><p>{t("提前用完不会提前续费，当前套餐到期余量不结转；续费条件变差时须重新确认。")}</p></FieldHelp></div>{item.requires_confirmation && <div className="mb-4 space-y-3 text-xs text-hold"><p className="font-medium">{t("续费条件已变化，需要你重新确认")}</p>{item.changed_terms?.map((term, i) => <p key={i} className="leading-6">{t(term)}</p>)}{item.requires_current_plan && <label className="block text-sm">{t("接管后续费套餐")}<select aria-label={t("接管后续费套餐")} value={planID} onChange={event => { setPlanID(event.target.value); setConfirm(false); }} disabled={command.busy || command.unresolved} className="mt-2 h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3"><option value="">{t("选择当前品牌方套餐")}</option>{renewablePlans?.map(p => <option key={p.id} value={p.id}>{p.name} · {p.price_money} {monetary.currency} · {p.purchase_atg}+{p.gift_atg} ATG · {t(planPeriods[p.validity])}</option>)}</select></label>}{plans.isPending && item.requires_current_plan && <p>{t("正在读取可续费套餐…")}</p>}{plans.isError && <ErrorPanel error={plans.error} retry={() => void plans.refetch()} />}</div>}
    {renewalQuote && <div className="mb-4 rounded-control border border-hairline bg-canvas p-3 text-sm"><p className="mb-2 font-medium">{t("下次续费")} · {renewalQuote.name}</p><p><Money value={renewalQuote.price_money} unit="MONEY" /> · <Money value={totalCredits(renewalQuote.purchase_atg, renewalQuote.gift_atg)} /> · {t(planPeriods[renewalQuote.validity] || renewalQuote.validity)}</p><p className="mt-2 text-xs text-ink-secondary">{t("购买额度")} <Money value={renewalQuote.purchase_atg} /> · {t("套餐赠送")} <Money value={renewalQuote.gift_atg} /></p>{renewalQuote.terms_summary && <details className="mt-3 text-xs leading-6 text-ink-secondary"><summary className="cursor-pointer">{t("续费服务约定")}</summary>{renewalQuote.terms_summary.split("\n").map((line, index) => <p key={index}>{t(line)}</p>)}</details>}{item.next_renewal_at && <p className="mt-2 text-xs text-ink-mute">{t("续费时间")} <When value={item.next_renewal_at} /></p>}</div>}
    {item.requires_confirmation && enabled && <label className="mb-4 flex items-start gap-2 text-sm leading-6"><input type="checkbox" className="mt-1" checked={confirm} disabled={command.busy || command.unresolved} onChange={e => setConfirm(e.target.checked)} />{t("确认以上新条款")}</label>}
    {!item.auto_renew_available && <p className="mb-3 text-xs leading-6 text-hold">{t(item.renewal_unavailable_reason || "此套餐当前不支持续费，已购权益不受影响。")}</p>}
    {item.status === "needs_funds" && <p className="mb-3 text-xs leading-6 text-hold">{t("续费余额不足，请补足 结算币种 余额后等待系统重试，或停止续费。")}</p>}
    <fieldset disabled={command.busy || command.unresolved} className="space-y-3"><label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={enabled} disabled={!item.auto_renew_available && !enabled && !item.auto_renew} onChange={e => { setEnabled(e.target.checked); if (!e.target.checked) setCommission(false); }} />{t("到期自动续费")}</label><label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={commission} disabled={!enabled || !item.auto_renew_available} onChange={e => setCommission(e.target.checked)} />{t("续费可用佣金补足")}</label></fieldset><p className="my-4 text-xs leading-6 text-ink-mute">{t("续费优先使用 结算币种 支付余额；佣金须单独授权。可停止未来续费，当前权益按原期限保留。")}</p>{item.terms_summary && <details className="mb-4 text-xs leading-6 text-ink-mute"><summary className="cursor-pointer">{t("原成交服务约定")}</summary><div className="mt-2 space-y-2">{item.terms_summary.split("\n").map((line, index) => <p key={index}>{t(line)}</p>)}</div></details>}<Button size="sm" variant="outline" disabled={command.busy || (!command.unresolved && enabled && !item.auto_renew_available) || (!command.unresolved && enabled && item.requires_confirmation && (!confirm || (item.requires_current_plan && !planID)))} onClick={() => void command.run({ auto_renew: enabled, allow_commission: enabled && commission, version: item.version, confirmed_changed_terms: confirm, plan_id: planID, ...(enabled && renewalQuoteID ? { quote_id: renewalQuoteID } : {}) })}>{command.busy ? t("保存中…") : command.unresolved ? t("重试原授权") : t("保存续费设置")}</Button>{!!command.error && <div className="mt-3"><ErrorPanel error={command.error} /></div>}{command.result && <p role="status" className="mt-3 text-xs text-success">{t("续费设置已保存")}</p>}{command.unresolved && <p className="mt-3 text-xs text-hold">{t("授权结果待核实，请重试原授权；当前选择已锁定。")}</p>}{blockedNavigation && <div role="alert" className="mt-3"><Notice>{blockedNavigation}</Notice></div>}
  </div>;
}
const closedOrderStates = ["closed", "cancelled", "canceled", "refunded", "expired"];
export function PaymentAction({ order: initialOrder, onChangeMethod, gkashOpenPath, automaticGkash, creatingOrder, onRestartOrder }: {
  order: Order;
  onChangeMethod?: () => void;
  gkashOpenPath?: string;
  automaticGkash?: GkashLaunchState;
  creatingOrder?: boolean;
  onRestartOrder?: () => void;
}) {
  const { t } = useI18n();
  const monetary = useMonetary();
  const { session } = useProduct();
  const latest = useQuery({
    queryKey: ["order-detail", initialOrder.id],
    queryFn: () => request(`/api/v1/me/orders/${encodeURIComponent(initialOrder.id)}`, OrderSchema),
    enabled: session?.kind === "customer",
    initialData: initialOrder,
    refetchInterval: query => {
      const order = query.state.data;
      return order && shouldRefreshPayment(order, paymentWindowState(order) !== "unopened") ? 5000 : false;
    },
  });
  const [cancelled, setCancelled] = useState<Order>();
  const order = cancelled ?? (session?.kind === "customer" ? latest.data : initialOrder);
  const gkashWindow = useSyncExternalStore(watchPaymentWindow, () => paymentWindowState(order), () => "unopened" as const);
  const gkashLaunch = useGkashLaunch();
  const gkashFeedback = gkashLaunch.state ?? automaticGkash;
  const gkashBusy = !!(creatingOrder || automaticGkash?.busy || gkashLaunch.state?.busy);
  const reconcile = useCommand(`/api/v1/me/orders/${order.id}/reconcile`, CommandResultSchema);
  const orderCurrency = order.monetary_snapshot?.currency || monetary.currency;
  const action = order.payment_action, href = safeAssetURL(action?.url);
  const now = useOrderDeadlineClock([order.expires_at, order.hold_expires_at, action?.payment_quote?.expires_at]);
  const customerOrder = order.kind !== "procurement";
  const status = customerOrder ? customerOrderStatus(order, now) : order.status;
  const exceptionNotice = status === "exception" ? order.payment_notice : undefined;
  const closed = closedOrderStates.includes(status);
  const expired = customerOrder && status === "expired";
  const delivered = !closed && (!!order.delivered_at || ["fulfilled", "completed"].includes(status));
  const paid = compareDecimal(order.paid_money, order.amount_money) >= 0;
  const reservationClosed = customerOrder && order.reservation_closed === true;
  const reservationEnded = reservationClosed || (customerOrder && Date.parse(order.hold_expires_at ?? "") <= now);
  const showReservationDeadline = customerOrder && order.hold_expires_at && !reservationClosed && !delivered && !paid && (!closed || expired);
  const fundsRecorded = order.has_verified_receipt || compareDecimal(order.paid_money, "0") > 0 || order.payment_state === "awaiting_settlement";
  const paymentExpired = paymentDeadlinePassed(order, now);
  const checkoutUnavailable = ["executing", "outcome_unknown", "failed", "closed"].includes(order.payment_state || "");
  const receiptPending = order.has_verified_receipt || ["pending_verification", "unknown", "exception", "awaiting_settlement"].includes(status) || order.payment_state === "awaiting_settlement";
  const canPay = !checkoutUnavailable && !receiptPending && !paid && !delivered && !closed && !paymentExpired &&
    !["paid", "paid_pending_delivery"].includes(status) && (!customerOrder || status !== "partially_paid") &&
    (action?.kind !== "form" || compareDecimal(order.paid_money, "0") === 0);
  const canReconcile = !reservationEnded && !delivered && (!closed || expired) && (order.can_reconcile_payment ?? (!checkoutUnavailable && !receiptPending && !closed));
  const canRestart = expired && !fundsRecorded && (reservationClosed || !order.hold_expires_at);
  const topup = order.kind === "topup";
  const restartLabel = t(topup ? "重新充值" : "重新选择套餐");
  const reconciliationMessage = !exceptionNotice && !reservationEnded && reconcile.result && (paymentExpired && reconcile.result.status === "pending_payment"
    ? "原通道尚未确认这笔收款。付款期限已过。若已付款，请稍后刷新原订单。"
    : reconcile.result.message || "已提交原通道核实，最新结果将更新到本订单记录。");
  let expiredMessage = "付款期限已过。如已付款，请保留付款凭证并核实原订单。";
  if (order.hold_expires_at) expiredMessage = "付款期限已过，原订单仍在保留期内。若已付款，请保留付款凭证，勿重复付款。";
  if (reservationEnded) expiredMessage = "订单保留期已结束。如已付款，请凭原订单编号和付款凭证联系经营方核实。";
  if (reservationClosed) expiredMessage = fundsRecorded
    ? "订单占用已释放，已记录的款项将按异常收款处理。请凭原订单编号和付款凭证联系经营方。"
    : "原订单已关闭，占用已释放。如已付款，请凭原订单编号和付款凭证联系经营方核实异常款项。";
  return <div className="space-y-5"><div className="th-payment-summary"><div className="mb-5 flex flex-wrap items-start justify-between gap-3"><div><h3 className="font-semibold">{order.plan_name || (topup ? t("结算币种 支付余额充值") : t("本次订单"))}</h3><p className="mt-2 break-all font-mono text-xs text-ink-mute">{order.id}</p></div><Status value={status} labels={customerOrder ? customerOrderStatusLabels : undefined} /></div>{!expired && order.status !== "expired" && <ol aria-label={t("订单状态")} className="mb-6 grid grid-cols-3 gap-2 text-xs">{[{ label: t("订单已建立"), done: true }, { label: paid ? t("收款已核实") : t("等待足额核实"), done: paid }, { label: delivered ? t("资产已交付") : t("等待交付"), done: delivered }].map((step, i) => <li key={step.label} className={`border-t-2 pt-3 ${step.done ? "border-success text-success" : "border-hairline text-ink-mute"}`}>{i + 1} · {step.label}</li>)}</ol>}<DetailPairs items={[{ label: t("订单本金"), value: <span className="text-2xl font-semibold"><Money value={order.amount_money} unit={orderCurrency} /></span> }, { label: t("已核实本金"), value: <Money value={order.paid_money} unit={orderCurrency} /> }, { label: t("实际经营方"), value: order.operator_name }, { label: t("订单建立"), value: <When value={order.created_at} /> }, ...(order.monetary_snapshot ? [{ label: t("订单冻结基础比例"), value: t("每 1 {currency} = {ratio} ATG（版本 {version}）", { currency: order.monetary_snapshot.currency, ratio: order.monetary_snapshot.atg_per_unit, version: order.monetary_snapshot.version }) }] : []), ...(order.expires_at ? [{ label: t("付款截止"), value: <When value={order.expires_at} /> }] : []), ...(showReservationDeadline ? [{ label: t("占用保留至"), value: <When value={order.hold_expires_at} /> }] : []), ...(order.delivered_at ? [{ label: t("交付时间"), value: <When value={order.delivered_at} /> }] : []), ...(order.purchase_atg !== undefined ? [{ label: t("购买服务额度"), value: <Money value={order.purchase_atg} /> }] : []), ...(order.gift_atg !== undefined ? [{ label: t("赠送服务额度"), value: <Money value={order.gift_atg} /> }] : [])]} />
      {delivered ? <div className="mt-5 rounded-control bg-brand-soft/40 p-4 text-sm"><p className="font-medium text-success">{topup ? t("结算币种 余额已到账，可继续购买套餐。") : t("服务额度已到账，可以开始使用。")}</p><div className="mt-4 flex flex-wrap gap-3"><Button asChild><Link href={topup ? "/workspace/plans" : "/workspace/keys"}>{topup ? t("选择套餐") : t("创建或管理 Key")}<ArrowRight /></Link></Button><Button asChild variant="outline"><Link href="/workspace/models">{t("查看接入代码")}</Link></Button><Button asChild variant="outline"><Link href="/workspace/requests">{t("查看用量账单")}</Link></Button></div></div> : expired ? <div className="mt-5 space-y-4">
        <Notice>{t(expiredMessage)}</Notice>
        {(reservationEnded || canRestart) && <div className="flex flex-wrap items-center gap-3">
          {reservationEnded && <CopyButton value={order.id} label="复制订单编号" />}
          {canRestart && (onRestartOrder ? <Button type="button" disabled={gkashBusy} onClick={onRestartOrder}>{restartLabel}<ArrowRight /></Button> : <Button asChild><Link href={topup ? "/workspace/topups?create=1" : "/workspace/plans#buy-plans"}>{restartLabel}<ArrowRight /></Link></Button>)}
        </div>}
      </div> : closed ? <div className="mt-5"><Notice>{t("此订单已结束。若已实际付款且仍未到账，请凭本订单联系经营方核实，勿重新向原订单转账。")}</Notice></div>
        : exceptionNotice ? <div className="mt-5"><Notice>{t(exceptionNotice)}</Notice></div>
        : paid ? <div className="mt-5"><Notice>{t("已足额核实收款，正在处理资产交付。请保留本订单，经营方会继续办理，无须再次付款。")}</Notice></div>
        : status === "partially_paid" || receiptPending ? <p className="mt-5 text-sm leading-7 text-ink-secondary">{t(status === "partially_paid" ? "目前仅核实部分款项，请按原订单核对付款。" : "付款结果正在核实，请保留原订单及付款依据。")}</p>
        : paymentExpired ? <div className="mt-5"><Notice>{t("付款期限已过，请先刷新原订单并核实收款状态，勿继续向原指引付款。已实际付款的款项仍按原订单处理。")}</Notice></div>
        : <p className="mt-5 text-sm leading-7 text-ink-secondary">{t("订单尚未足额核实付款，完成支付后在此查看到账与交付。")}</p>}
    </div>
    {!!order.refunds?.length && <CustomerOrderRefunds refunds={order.refunds} currency={orderCurrency} />}
    {!paymentExpired && action?.kind === "offline" && order.fee_quote && <CollectionFeeBreakdown amount={order.fee_quote.amount_money} fee={order.fee_quote.fee_money} total={order.fee_quote.total_money} currency={order.fee_quote.currency}/>}
    {!exceptionNotice && order.payment_notice && <Notice>{t(order.payment_notice)}</Notice>}
    {!paymentExpired && !delivered && !paid && gkashFeedback?.message && <Notice>{t(gkashFeedback.message)}</Notice>}
    {!paymentExpired && !delivered && !paid && !!gkashFeedback?.error && <ErrorPanel error={gkashFeedback.error} />}
    {checkoutUnavailable && order.cancel_allowed && !receiptPending && !paid && !closed && !paymentExpired && <CancelUnpaidOrder orderID={order.id} onCancelled={setCancelled} />}
    {cancelled && <Notice>{t("订单已取消。请不要再向原收款信息付款。")}</Notice>}
    {canPay && <div className="th-payment-action"><div className="mb-4 flex flex-wrap items-start justify-between gap-3"><div><h4 className="font-semibold">{t("完成本订单付款")}</h4><p className="mt-2 text-xs leading-6 text-ink-mute">{t("请在下单后 20 分钟内付款。付款未核实的订单最迟保留至下单后 1 小时。")}</p></div>{order.cancel_allowed && <CancelUnpaidOrder orderID={order.id} onCancelled={setCancelled} />}</div>{action?.kind === "offline" && !order.fee_quote && action.fee_quote && <CollectionFeeBreakdown amount={action.fee_quote.amount_money} fee={action.fee_quote.fee_money} total={action.fee_quote.total_money} currency={action.fee_quote.currency}/>} {action?.kind === "offline" && !action.fee_quote && action.settlement_money && <p className="text-sm">{t("本单结算应付")} <Money value={action.settlement_money.amount} unit={action.settlement_money.currency} /></p>}{action?.instructions && <p className="whitespace-pre-wrap text-sm leading-7">{t(action.instructions)}</p>}{action?.kind === "redirect" && href && <Button asChild><a href={href} rel="noreferrer" onClick={event => { if (paymentDeadlinePassed(order)) event.preventDefault(); }}>{t("前往支付通道")}<ArrowRight /></a></Button>}{action?.kind === "form" && <GkashPay key={order.id} order={order} windowState={gkashWindow} openPath={gkashOpenPath ?? (order.kind === "procurement" ? undefined : customerGkashOpenPath(order.id))} launch={gkashLaunch} busy={gkashBusy} onChangeMethod={onChangeMethod} />}{action?.kind === "stripe" && action.client_secret && action.publishable_key && <StripeCheckout order={order} clientSecret={action.client_secret} publishableKey={action.publishable_key} />}{action?.kind === "offline" && <div className="space-y-4 text-sm"><DetailPairs items={[{ label: t("付款币种"), value: action.currency || t("以本订单收款说明为准") }, { label: t("应付原币金额"), value: action.amount ? <Money value={action.amount} unit={action.currency || t("原币")} /> : t("以本订单收款说明为准") }]} />{action.address && <div><p className="mb-2 text-xs text-ink-mute">{t("收款信息")}</p><code className="mb-3 block break-all text-xs">{action.address || t("收款信息见本订单付款说明")}</code>{action.address && <CopyButton value={action.address} label={t("复制收款信息")} />}</div>}</div>}{!action && <Notice>{t("本订单尚未提供外部付款指引。可刷新记录或联系经营方核实，确认原订单状态后再付款。")}</Notice>}{action?.kind === "stripe" && (!action.client_secret || !action.publishable_key) && <Notice>{t("支付组件尚未就绪，请联系经营方检查配置，勿重复创建订单。")}</Notice>}{action?.kind === "redirect" && !href && <Notice>{t("支付链接暂不可用，请刷新原订单或联系经营方。")}</Notice>}</div>}
    {session?.kind === "customer" && <div className="flex flex-wrap items-center gap-3"><Button variant="outline" onClick={() => void latest.refetch()} disabled={latest.isFetching}>{latest.isFetching ? t("更新中…") : t("刷新订单记录")}</Button>{canReconcile && <Button variant="outline" disabled={reconcile.busy} onClick={() => void reconcile.run({})}>{reconcile.busy ? t("正在核实原交易…") : reconcile.unresolved ? t("重试原状态核实") : t("我已付款，核实原通道")}</Button>}<Button asChild variant="ghost"><Link href={topup ? "/workspace/topups" : "/workspace/orders"}>{t(topup ? "充值记录" : "全部订单")}</Link></Button></div>}{latest.isError && session?.kind === "customer" && <ErrorPanel error={latest.error} retry={() => void latest.refetch()} compact />}{!!reconcile.error && <ErrorPanel error={reconcile.error} />}{reconciliationMessage && <Notice>{t(reconciliationMessage)}</Notice>}<ContextHelp title={t("付款与到账为什么分开显示")}><p>{t("支付通道成功不等于权益已交付，资产以本订单的核实与交付记录为准。少付、多付、迟付和已收款未交付均处理原订单；重复查询不会再扣款。")}</p></ContextHelp>
  </div>;
}
export function CancelUnpaidOrder({ orderID, onCancelled }: { orderID: string; onCancelled: (order: Order) => void }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const cancel = useCommand(`/api/v1/me/orders/${encodeURIComponent(orderID)}/cancel`, OrderSchema);
  return <div className="rounded-control border border-hairline p-4">{!open ? <Button type="button" variant="outline" onClick={() => setOpen(true)}>{t("取消订单")}</Button> : <div className="space-y-3"><p className="text-sm leading-7">{t("这张订单还没有记录到付款。取消后请不要再按本订单付款；已经占用的余额和活动名额会释放。如果已经转账，请不要取消。")}</p><div className="flex flex-wrap gap-3"><Button type="button" variant="destructive" disabled={cancel.busy} onClick={async () => { const value = await cancel.run({}); if (value) onCancelled(value); }}>{cancel.busy ? t("正在取消订单…") : cancel.unresolved ? t("重试原取消") : t("确认取消订单")}</Button>{!cancel.busy && !cancel.unresolved && <Button type="button" variant="ghost" onClick={() => setOpen(false)}>{t("留下这张订单")}</Button>}</div>{!!cancel.error && <ErrorPanel error={cancel.error} />}</div>}</div>;
}
function StripeCheckout({ order, clientSecret, publishableKey }: { order: Order; clientSecret: string; publishableKey: string }) {
  const { t, locale } = useI18n();
  // Stripe's Payment Element does not offer Hindi; local UI copy stays Hindi.
  const paymentLocale = locale === "hi" ? "en" : locale;
  const mount = useRef<HTMLDivElement>(null), ready = useRef<{ stripe: Stripe; elements: StripeElements } | undefined>(undefined);
  const currentLocale = useRef(paymentLocale);
  currentLocale.current = paymentLocale;
  useEffect(() => { ready.current?.elements.update({ locale: paymentLocale }); }, [paymentLocale]);
  const [error, setError] = useState<string>(), [busy, setBusy] = useState(false), [isReady, setIsReady] = useState(false), [submitted, setSubmitted] = useState(false);
  useEffect(() => { let cancelled = false; let destroy: (() => void) | undefined; void loadStripe(publishableKey).then(stripe => { if (!stripe || cancelled || !mount.current) return; const elements = stripe.elements({ clientSecret, locale: currentLocale.current }); const element = elements.create("payment"); element.mount(mount.current); element.on("ready", () => setIsReady(true)); ready.current = { stripe, elements }; destroy = () => element.destroy(); }).catch(e => setError(e instanceof Error ? e.message : t("支付组件加载失败"))); return () => { cancelled = true; destroy?.(); ready.current = undefined; }; }, [clientSecret, publishableKey]);
  return <div className="mt-5 space-y-4"><div ref={mount} />{error && <AlertText>{t(error)}</AlertText>}{submitted && <Notice>{t("支付已提交，服务端将继续核实收款与交付，请刷新原订单记录。")}</Notice>}<Button disabled={busy || !isReady || submitted} onClick={async () => { if (!ready.current || paymentDeadlinePassed(order)) return; setBusy(true); setError(undefined); try { const result = await ready.current.stripe.confirmPayment({ elements: ready.current.elements, confirmParams: { return_url: `${window.location.origin}${order.kind === "procurement" ? "/workspace/orders" : customerOrderRecordHref(order.kind, order.id)}` }, redirect: "if_required" }); if (result.error) setError(result.error.message || t("支付未完成")); else setSubmitted(true); } catch { setError("支付提交结果待核实，请刷新原订单核对收款状态。"); setSubmitted(true); } finally { setBusy(false); } }}>{busy ? t("正在提交支付…") : t("确认通道支付")}</Button></div>;
}
