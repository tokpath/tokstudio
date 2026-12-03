"use client";
import { billingLabel } from "@/lib/model-billing";
import { useI18n } from "@/components/i18n";
import { localizeNumberText } from "@/lib/i18n";
import { customerOrderRecordHref, customerOrderSection, type CustomerOrderSection } from "@/lib/customer-order-navigation";
import Link from "next/link";
import { useRouter, useSearchParams } from "next/navigation";
import { useEffect, useId, useRef, useState } from "react";
import { useIsFetching, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowRight, Search } from "lucide-react";
import { downloadCSV, request } from "@/lib/api-client";
import { collection, OrderSchema, RequestSchema } from "@/lib/contracts";
import { compareDecimal } from "@/lib/decimal";
import { customerRequestReason, pendingRequestStatuses as inFlight } from "@/lib/customer-request";
import { customerOrderStatus, customerOrderStatusLabels, paymentDeadlinePassed } from "@/lib/customer-order-status";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Empty, ErrorPanel, Heading, Loading, Money, Notice, Status, statusLabels, Table, When } from "./shared";
import { ContextHelp, CopyButton, DetailPairs, useOrderDeadlineClock } from "./customer-ui";
import { CustomerDrawer } from "./customer-drawer";
import { useProduct } from "./context";
import { modelTerm } from "./customer-models";
import { CancelUnpaidOrder, PaymentAction } from "./customer-plans";
import { CustomerRequestResult } from "./customer-request-result";
import { ReportPeriod, monthRange, type ReportRange } from "./report-period";
import { resourceViewerKey } from "./resource-page-query";

export function useCursor(namespace: string) {
  const cache = useQueryClient();
  const [cursor, setCursor] = useState(""), [history, setHistory] = useState<string[]>([]), [search, setSearch] = useState("");
  const refreshing = useIsFetching({ queryKey: [namespace, cursor, search], exact: true }) > 0;
  return { cursor, history, search, refreshing, setSearch: (value: string) => {
    void cache.invalidateQueries({ queryKey: [namespace, "", value], exact: true });
    setCursor(""); setHistory([]); setSearch(value);
  }, path: (base: string) => { const params = new URLSearchParams(); if (cursor) params.set("cursor", cursor); if (search) params.set("q", search); return `${base}${params.size ? `?${params}` : ""}`; }, next: (value: string) => { setHistory(previous => [...previous, cursor]); setCursor(value); }, previous: () => { const prior = [...history]; setCursor(prior.pop() || ""); setHistory(prior); } };
}
export function RecordSearch({ paging, placeholder = "搜索业务编号、模型或关联记录", statuses, statusNames, hint }: { paging: ReturnType<typeof useCursor>; placeholder?: string; statuses?: string[]; statusNames?: Record<string, string>; hint?: string }) {
  const { t } = useI18n();
  const [value, setValue] = useState(paging.search);
  const hintID = useId();
  useEffect(() => { setValue(paging.search); }, [paging.search]);
  return <div className="mb-5"><form role="search" className="flex flex-wrap gap-3" onSubmit={event => { event.preventDefault(); paging.setSearch(value.trim()); }}><div className="relative min-w-0 flex-1 sm:max-w-xl"><Search aria-hidden="true" className="absolute left-3 top-3.5 h-4 w-4 text-ink-mute" /><Input type="search" aria-label={t("搜索明细")} aria-describedby={hint ? hintID : undefined} placeholder={t(placeholder)} className="pl-10" maxLength={200} value={value} onChange={event => setValue(event.target.value)} /></div><Button type="submit" variant="outline" aria-busy={paging.refreshing}>{t("查询")}</Button>{statuses && <select aria-label={t("快捷查询状态")} className="h-11 max-w-full rounded-control border border-hairline bg-canvas-raised px-3 text-sm" value={statuses.includes(paging.search) ? paging.search : ""} onChange={event => paging.setSearch(event.target.value)}><option value="">{t("快捷查询状态")}</option>{statuses.map(status => <option key={status} value={status}>{t(statusNames?.[status] || statusLabels[status] || status)}</option>)}</select>}{(paging.search || value) && <Button type="button" variant="ghost" onClick={() => { setValue(""); paging.setSearch(""); }}>{t("清除")}</Button>}</form>{hint && <p id={hintID} className="mt-2 text-xs leading-6 text-ink-mute">{t(hint)}</p>}</div>;
}
export function CursorControls({ paging, next }: { paging: ReturnType<typeof useCursor>; next?: string | null }) {
  const { t } = useI18n();
  return paging.history.length || next ? <div className="mt-5 flex items-center justify-end gap-3"><span className="text-xs text-ink-mute">{t("第 {page} 页", { page: paging.history.length + 1 })}</span>{!!paging.history.length && <Button variant="outline" onClick={paging.previous}>{t("上一页")}</Button>}{next && <Button variant="outline" onClick={() => paging.next(next)}>{t("下一页")}</Button>}</div> : null;
}
export function useCustomerRecord() {
  const selected = useSearchParams()?.get("record") || undefined;
  return [selected, (value?: string) => {
    const url = new URL(window.location.href);
    if (value) url.searchParams.set("record", value);
    else url.searchParams.delete("record");
    window.history.replaceState(null, "", url);
  }] as const;
}
export function CustomerOrders() {
  const { t } = useI18n();
  const paging = useCursor("orders"), [selected, setSelected] = useCustomerRecord();
  const data = useQuery({ queryKey: ["orders", paging.cursor, paging.search], queryFn: ({signal}) => request(paging.path("/api/v1/me/orders"), collection(OrderSchema), {signal}), refetchInterval: query => query.state.data?.items.some(item => ["pending", "pending_payment", "partially_paid", "paid", "paid_pending_delivery", "pending_verification"].includes(item.status)) ? 5000 : false });
  const now = useOrderDeadlineClock(data.data?.items.flatMap(item => [item.expires_at, item.payment_action?.payment_quote?.expires_at]) || []);
  return <>
    <Heading title={t("订单与到账")} description={t("从付款到交付，核对每笔套餐购买和续费。已收款未交付时继续处理原订单。余额充值记录在充值页面查看。")} actions={<Button asChild><Link href="/workspace/plans">{t("购买套餐")}</Link></Button>} />
    <RecordSearch paging={paging} placeholder={t("搜索订单编号、订单类型或状态")} statuses={["pending_payment", "paid_pending_delivery", "fulfilled", "pending_verification", "expired", "refunded"]} statusNames={customerOrderStatusLabels} hint={t("查询套餐购买和续费；选择状态会替换当前关键词。")} />
    <OrderDetailDrawer section="orders" orderID={selected} onClose={setSelected} />
    {data.isPending ? <Loading /> : data.isError ? <ErrorPanel error={data.error} retry={() => void data.refetch()} /> : !data.data.items.length ? <Empty title={paging.search ? t("没有找到匹配订单") : t("还没有购买记录")}>{paging.search ? t("检查订单编号或清除搜索后重试。") : <><p>{t("购买套餐后，订单会显示在这里。余额充值记录在充值页面查看。")}</p><Button asChild variant="outline" className="mt-4"><Link href="/workspace/plans">{t("查看可购买套餐")}</Link></Button></>}</Empty> : <div className="space-y-3">
      {data.data.items.map(item => {
        const status = customerOrderStatus(item, now);
        const deadlinePassed = paymentDeadlinePassed(item, now);
        const canContinuePayment = ["pending", "pending_payment", "awaiting_payment"].includes(status) && !deadlinePassed;
        return <Card key={item.id} className={item.id === selected ? "border-brand" : ""}>
          <div className="flex flex-wrap items-start justify-between gap-4">
            <div className="min-w-0">
              <h2 className="font-medium">{item.plan_name || t("套餐订单")}</h2>
              <p className="mt-2 break-all font-mono text-xs text-ink-mute">{item.id}</p>
              <p className="mt-2 text-xs text-ink-secondary">{item.operator_name} · <When value={item.created_at} /></p>
            </div>
            <Status value={status} labels={customerOrderStatusLabels} />
          </div>
          <div className="mt-5 flex flex-wrap items-end justify-between gap-4 border-t border-hairline pt-4">
            <div className="flex flex-wrap gap-x-8 gap-y-3">
              <div><p className="mb-1 text-xs text-ink-mute">{t("订单本金")}</p><Money value={item.amount_money} unit={item.monetary_snapshot?.currency || "MONEY"} /></div>
              <div><p className="mb-1 text-xs text-ink-mute">{t("已核实本金")}</p><Money value={item.paid_money} unit={item.monetary_snapshot?.currency || "MONEY"} /></div>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              {item.cancel_allowed && !deadlinePassed && !item.has_verified_receipt && <CancelUnpaidOrder orderID={item.id} onCancelled={() => { setSelected(item.id); void data.refetch(); }} />}
              <Button variant="outline" size="sm" onClick={() => setSelected(item.id)}>{canContinuePayment ? t("继续付款 / 查看详情") : t("查看订单详情")}<ArrowRight /></Button>
            </div>
          </div>
        </Card>;
      })}
    </div>}
    <CursorControls paging={paging} next={data.data?.next_cursor} />
    <div className="mt-6"><ContextHelp title={t("付款成功后为什么还未到账")}><p>{t("足额付款和资产交付是两个步骤。请先刷新原订单记录；已收款未交付不需要重新支付。金额、时间或币种存在差异时，经营方将保留异常记录继续核实。")}</p></ContextHelp></div>
  </>;
}
export function OrderDetailDrawer({ section, orderID, onClose }: { section: CustomerOrderSection; orderID?: string; onClose: () => void }) {
  const { t } = useI18n();
  const router = useRouter();
  const detail = useQuery({ queryKey: ["order-detail", orderID], queryFn: ({ signal }) => request(`/api/v1/me/orders/${encodeURIComponent(orderID || "")}`, OrderSchema, { signal }), enabled: !!orderID });
  const order = detail.data;
  const destination = order && customerOrderSection(order.kind) !== section ? customerOrderRecordHref(order.kind, order.id) : undefined;
  useEffect(() => {
    if (destination) router.replace(destination);
  }, [destination, router]);
  if (!orderID || destination) return null;
  const topup = section === "topups";
  const description = detail.isPending ? t("正在加载当前记录…") : topup ? t("结算币种 余额充值") : t("从付款到交付，核对每笔套餐购买和续费。已收款未交付时继续处理原订单。余额充值记录在充值页面查看。");
  return <CustomerDrawer title={t("订单详情")} description={description} close={onClose} closeLabel={t("收起详情")}>
    {detail.isPending ? <Loading /> : detail.isError ? <ErrorPanel error={detail.error} retry={() => void detail.refetch()} /> : order && <PaymentAction key={order.id} order={order} />}
    {order && <div className="mt-5 flex flex-wrap gap-5 text-sm text-brand-emphasis">
      <a href={`/api/v1/me/orders/${encodeURIComponent(order.id)}/voucher/order`} className="underline" download>{t("下载订单凭证")}</a>
      {order.receipt_voucher_available && <a href={`/api/v1/me/orders/${encodeURIComponent(order.id)}/voucher/receipt`} className="underline" download>{t("下载收款凭证")}</a>}
    </div>}
    <div className="mt-5 flex flex-wrap gap-5 border-t border-hairline pt-5 text-sm text-brand-emphasis">{!topup && <><Link href="/workspace/credit-sources" className="underline">{t("额度与到期记录")}</Link><Link href="/workspace/invoices" className="underline">{t("开票与交易凭证")}</Link></>}<Link href="/workspace/refunds" className="underline">{t("余额提现")}</Link></div>
  </CustomerDrawer>;
}
const creditSourceLabels: Record<string, string> = { paid: "购买额度", purchase: "购买额度", purchased: "购买额度", package_gift: "套餐赠送", plan_gift: "套餐赠送", merchant_gift: "经营方赠送", operator_gift: "经营方赠送", kol_gift: "KOL 赠送", registration_gift: "注册赠送", manual_gift: "独立赠送", gift: "赠送额度" };
function CustomerStatement() {
  const { t } = useI18n();
  const [range] = useState(monthRange);
  const [busy, setBusy] = useState(false), [error, setError] = useState<unknown>();
  async function download(period: ReportRange) {
    setBusy(true);
    setError(undefined);
    try {
      await downloadCSV("/api/v1/me/statement?" + new URLSearchParams(period), "statement.csv");
    } catch (error) {
      setError(error);
    } finally {
      setBusy(false);
    }
  }
  return <details className="mb-5 rounded-card border border-hairline bg-canvas-raised p-4">
    <summary className="cursor-pointer font-medium">{t("下载对账单")}</summary>
    <div className="mt-4">
      <ReportPeriod range={range} autoApply={false} label="下载对账单" disabled={busy} onApply={download} />
      {!!error && <ErrorPanel error={error} />}
    </div>
  </details>;
}
export function CustomerRequests() {
  const { t } = useI18n();
  const { session } = useProduct();
  const viewer = resourceViewerKey(session);
  const paging = useCursor("requests"), [selected, setSelected] = useCustomerRecord();
  const cache = useQueryClient();
  const listHeading = useRef<HTMLDivElement>(null);
  const detailTrigger = useRef<{ id: string; button: HTMLButtonElement }>(null);
  const latest = !paging.cursor && !paging.search;
  const detail = useQuery({ queryKey: ["request-detail", selected, viewer], queryFn: ({ signal }) => request(`/api/v1/me/requests/${encodeURIComponent(selected || "")}`, RequestSchema, { signal }), enabled: !!selected, refetchInterval: query => query.state.data && inFlight.includes(query.state.data.status) ? 3000 : false });
  const data = useQuery({ queryKey: ["requests", paging.cursor, paging.search], queryFn: ({signal}) => request(paging.path("/api/v1/me/requests"), collection(RequestSchema), {signal}), refetchInterval: query => latest && query.state.data?.items.some(item => (item.id !== selected || detail.isError) && inFlight.includes(item.status)) ? 5000 : false });
  useEffect(() => {
    const current = detail.data;
    if (!current || inFlight.includes(current.status)) return;
    if (data.data?.items.some(item => item.id === current.id && inFlight.includes(item.status))) {
      void cache.invalidateQueries({ queryKey: ["requests"] }, { cancelRefetch: false });
    }
  }, [cache, data.data, detail.data]);
  return <><div ref={listHeading} tabIndex={-1}><Heading title={t("用量与账单")} description={t("按请求核对模型、Key 和费用，获取尚在保留期的异步结果。")} actions={<Button variant="outline" onClick={() => void data.refetch()} disabled={data.isFetching}>{t("刷新记录")}</Button>} /></div><RecordSearch paging={paging} placeholder={t("搜索请求编号、模型 ID 或状态")} statuses={["completed", "accepted", "executing", "submitted", "awaiting_usage", "failed", "free", "cancelled"]} hint={t("查询全部调用；选择状态会替换当前关键词。")} />
    <CustomerStatement />
    {selected && <CustomerDrawer title={t("本次请求如何计费")} close={() => setSelected()} closeLabel={t("收起详情")}
      returnFocus={() => {
        const trigger = detailTrigger.current;
        detailTrigger.current = null;
        return trigger?.id === selected && trigger.button.isConnected ? trigger.button : listHeading.current;
      }}>
      {detail.isPending ? <Loading /> : detail.isError ? <ErrorPanel error={detail.error} requestIdLabel="HTTP 追踪编号" retry={() => void detail.refetch()} /> : <RequestDetail key={JSON.stringify([viewer, detail.data.id])} item={detail.data} />}
    </CustomerDrawer>}
    {data.isPending ? <Loading /> : data.isError ? <ErrorPanel error={data.error} requestIdLabel="HTTP 追踪编号" retry={() => void data.refetch()} /> : !data.data.items.length ? <Empty title={paging.search ? t("没有找到匹配请求") : t("还没有模型调用")}>{paging.search ? t("检查请求编号或清除搜索后重试。") : <div className="mt-4 flex flex-wrap justify-center gap-3"><Button asChild variant="outline"><Link href="/workspace/models">{t("接入应用")}</Link></Button><Button asChild><Link href="/workspace/playground">{t("体验模型")}</Link></Button></div>}</Empty> : <div className="space-y-3">{data.data.items.map(item => <Card key={item.id} className={item.id === selected ? "border-brand" : ""}><div className="flex flex-wrap items-start justify-between gap-4"><div className="min-w-0"><h2 className="break-all font-medium">{item.model_id}</h2><p className="mt-2 text-xs text-ink-secondary">{item.key_name} · {item.source && <>{t(item.source === "playground" ? "网页体验" : "API 调用")} · </>}<When value={item.created_at} /></p><p className="mt-2 break-all font-mono text-xs text-ink-mute">{item.id}</p></div><Status value={item.status} /></div><div className="mt-5 flex flex-wrap items-end justify-between gap-4 border-t border-hairline pt-4"><div className="flex flex-wrap gap-x-8 gap-y-3"><div><p className="mb-1 text-xs text-ink-mute">{t("实际净扣费")}</p><Money value={item.net_charged_atg ?? item.charged_atg} /></div><div><p className="mb-1 text-xs text-ink-mute">{t("在途预占")}</p><Money value={item.held_atg} /></div></div><Button size="sm" variant="outline" onClick={event => { detailTrigger.current = { id: item.id, button: event.currentTarget }; setSelected(item.id); }}>{t("费用明细与结果")}<ArrowRight /></Button></div>{item.reason && <p className="mt-3 text-xs leading-6 text-hold">{t(customerRequestReason(item.reason, item.status))}</p>}</Card>)}</div>}<CursorControls paging={paging} next={data.data?.next_cursor} /><div className="mt-6"><ContextHelp title={t("预占、实际费用与内容保留")}><p>{t("预占是请求执行中的临时占用，实际结算后释放差额；重复查询或取得同一结果不会新增调用费。模型价格在受理时锁定，账单保留元数据及纠正关联。")}</p><p>{t("不提供长期会话或请求内容存储。暂存结果请在显示期限内取得，到期清理不会撤销已正确发生的费用。")}</p></ContextHelp></div></>;
}
const cacheWritePriceBasisLabels = {
  cache_write_unified: "统一缓存写入价",
  cache_write_highest_tier: "最高缓存写入档价",
  cache_write_input: "普通输入价",
};

function RequestDetail({ item }: { item: ReturnType<typeof RequestSchema.parse> }) {
  const { t, locale } = useI18n();
  const corrected = item.corrected_atg !== undefined && compareDecimal(item.corrected_atg, "0") > 0;
  return <div className="space-y-6"><div className="flex flex-wrap items-center justify-between gap-3"><Status value={item.status} /><CopyButton value={item.id} label={t("复制请求编号")} /></div><DetailPairs items={[{ label: t("请求编号"), value: <code className="break-all text-xs">{item.id}</code> }, { label: t("受理时间"), value: <When value={item.created_at} /> }, { label: t("公开模型"), value: item.model_id }, { label: t("使用 Key"), value: item.key_name }, ...(item.source ? [{ label: t("调用来源"), value: t(item.source === "playground" ? "网页体验" : "API 调用") }] : [])]} />{item.reason && <Notice>{t(customerRequestReason(item.reason, item.status))}</Notice>}
    <div className="grid gap-4 rounded-control bg-canvas p-5 sm:grid-cols-3"><div><p className="mb-2 text-xs text-ink-mute">{t("实际净扣费")}</p><p className="text-lg font-semibold"><Money value={item.net_charged_atg ?? item.charged_atg} /></p></div><div><p className="mb-2 text-xs text-ink-mute">{t("在途预占")}</p><Money value={item.held_atg} /></div><div><p className="mb-2 text-xs text-ink-mute">{t("实际用量计价")}</p>{item.net_actual_atg !== undefined || item.actual_atg !== undefined ? <Money value={item.net_actual_atg ?? item.actual_atg!} /> : <span className="text-sm text-ink-mute">{t("尚未结算")}</span>}</div></div>
    {item.merchant_shortfall_atg !== undefined && compareDecimal(item.merchant_shortfall_atg, "0") > 0 && <Notice>{t("实际用量超出可扣服务额度的部分，由经营方承担")} <Money value={item.merchant_shortfall_atg} />{t("，此部分未从你的其他资产扣除。")}</Notice>}
    {corrected && <ContextHelp title={t("此请求有费用纠正，查看原始与净额")}><DetailPairs items={[{ label: t("原始用量计价"), value: <Money value={item.actual_atg || "0"} /> }, { label: t("原始实扣"), value: <Money value={item.charged_atg} /> }, { label: t("已纠正计价"), value: <Money value={item.corrected_atg!} /> }, { label: t("已返还实扣"), value: <Money value={item.corrected_charged_atg || "0"} /> }]} /><p>{t("以下明细保留原始受理和扣减事实，纠正不会覆盖原记录。")}</p></ContextHelp>}
    <section>
      <h3 className="mb-3 text-sm font-semibold">{t("价格快照与计量")}</h3>
      {item.components?.length ? <Table rows={item.components} getID={component => component.component} columns={[
        { label: t("计量组成"), cell: component => component.component === "precision_carry" ? t("累计精度调整") : component.label ? billingLabel(component.label, t, component.component) : modelTerm(component.component, t) },
        { label: t("实际用量"), cell: component => `${localizeNumberText(component.quantity, locale)} ${modelTerm(component.unit, t)}` },
        { label: t("受理时单价"), cell: component => {
          const rate = component.price_description ? t(component.price_description) : component.price_atg ? <Money value={component.price_atg} /> : t("未提供");
          if (!component.price_basis) return rate;
          const basis = t(cacheWritePriceBasisLabels[component.price_basis]);
          const pricedBy = component.price_component && billingLabel(component.price_label || component.price_component, t, component.price_component);
          return <div className="space-y-1"><div>{rate}</div><div className="text-xs text-ink-secondary">{pricedBy ? `${basis} · ${pricedBy}` : basis}</div></div>;
        } },
        { label: t("金额"), cell: component => <Money value={component.amount_atg} /> },
      ]} /> : <p className="text-sm text-ink-mute">{inFlight.includes(item.status) ? t("请求仍在处理，结算后展示计量及价格依据。") : t("该请求尚无计量明细。")}</p>}
    </section>
    <section><h3 className="mb-3 text-sm font-semibold">{t("扣减了哪些额度")}</h3>{item.allocations?.length ? <div className="space-y-3">{item.allocations.map((allocation, index) => { const orderID = allocation.source_name.startsWith("订单 ") ? allocation.source_name.slice(3) : undefined; return <div key={`${allocation.source_name}:${index}`} className="rounded-control border border-hairline p-4"><div className="flex flex-wrap justify-between gap-3"><p className="break-all text-sm">{orderID || allocation.source_name.startsWith("权益来源 ") ? t(allocation.source_name) : allocation.source_name}</p><Money value={allocation.amount_atg} /></div><div className="mt-3 flex flex-wrap gap-x-5 gap-y-2 text-xs text-ink-secondary">{allocation.sources?.length ? allocation.sources.map((source, i) => <span key={i}>{t(creditSourceLabels[source.kind] || source.kind)} <Money value={source.amount_atg} /></span>) : <span>{allocation.kind.split(" + ").map(kind => t(creditSourceLabels[kind] || kind)).join(" + ")}</span>}<span>{t("有偿基数")} <Money value={allocation.paid_basis_money} unit="MONEY" /></span></div>{orderID && <Link href={`/workspace/orders?record=${encodeURIComponent(orderID)}`} className="mt-3 inline-block text-xs text-brand-emphasis underline">{t("查看来源订单与交付")}</Link>}</div>; })}</div> : <p className="text-sm text-ink-mute">{t("尚无额度扣减来源记录。")}</p>}</section>
    {(item.result_url || item.result_expires_at || ["completed", "succeeded"].includes(item.status)) && <CustomerRequestResult requestID={item.id} resultURL={item.result_url} expiresAt={item.result_expires_at} />}
  </div>;
}
