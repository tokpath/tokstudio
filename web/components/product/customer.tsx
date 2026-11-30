"use client";
import { useI18n } from "@/components/i18n";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { useQuery } from "@tanstack/react-query";
import { request } from "@/lib/api-client";
import { collection, NotificationSchema, CommandResultSchema } from "@/lib/contracts";
import { safeAssetURL } from "@/lib/decimal";
import { WorkspaceShell } from "./workspace-shell";
import { CustomerKeys } from "./customer-keys";
import { CustomerPlans } from "./customer-plans";
import { CustomerModels } from "./customer-models";
import { CustomerOverview } from "./customer-overview";
import { CustomerOrders, CustomerRequests, CursorControls, OrderDetailDrawer, RecordSearch, useCursor, useCustomerOrderRecord } from "./customer-records";
import { CustomerReferrals, CustomerCommissions } from "./customer-referrals";
import { CustomerActivities } from "./customer-activities";
import { ResourceScreen } from "./management";
import { Playground } from "./playground";
import { Empty, ErrorPanel, Heading, Loading, Status, When, useCommand } from "./shared";
import { useUnreadNotifications } from "./notification-count";
import { Card } from "@/components/ui/card";
import { Button } from "@/components/ui/button";

export function CustomerPage({ section, initialPlan }: { section: string; initialPlan?: string }) {
  const { t } = useI18n();
  let content: React.ReactNode;
  switch (section) {
    case "": content = <CustomerOverview />; break;
    case "models": content = <CustomerModels />; break;
    case "plans": content = <CustomerPlans initialPlan={initialPlan} />; break;
    case "keys": content = <CustomerKeys />; break;
    case "orders": content = <CustomerOrders />; break;
    case "requests": content = <CustomerRequests />; break;
    case "playground": content = <Playground />; break;
    case "referrals": content = <CustomerReferrals />; break;
    case "commissions": content = <CustomerCommissions />; break;
    case "activities": content = <CustomerActivities />; break;
    case "notifications": content = <Notifications />; break;
    case "topups": content = <CustomerTopups />; break;
    case "withdrawals": case "refunds": case "invoices": case "account": case "credit-sources": content = <ResourceScreen resource={`${section}/workspace`} customer />; break;
    default: content = <Empty title={t("页面不存在")}><Link href="/workspace" className="underline">{t("返回概览")}</Link></Empty>;
  }
  return <WorkspaceShell>{content}</WorkspaceShell>;
}
function CustomerTopups() {
  const [record, setRecord] = useCustomerOrderRecord();
  const createTopup = useSearchParams()?.get("create") === "1" && !record;
  return <>
    <ResourceScreen resource="topups/workspace" customer createTopup={createTopup} onCreateTopupOpen={() => {
      const url = new URL(window.location.href);
      url.searchParams.delete("create");
      window.history.replaceState(null, "", url);
    }} />
    <OrderDetailDrawer section="topups" orderID={record} onClose={setRecord} />
  </>;
}
export function Notifications() {
  const { t } = useI18n();
  const paging = useCursor("notifications");
  const data = useQuery({ queryKey: ["notifications", paging.cursor, paging.search], queryFn: ({signal}) => request(paging.path("/api/v1/me/notifications"), collection(NotificationSchema), {signal}) });
  const unread = useUnreadNotifications("/api/v1/me/notifications/unread-count");
  const markAll = useCommand("/api/v1/me/notifications/read-all", CommandResultSchema);
  const pageHasUnread = data.data?.items.some(item => !item.read_at) ?? false;
  return <><Heading title={t("通知")} description={t("日常通知在站内查看。自动续费资金不足时会向已验证邮箱发送提醒。需要重新授权的事项会提供确认操作。")} actions={unread > 0 || pageHasUnread ? <Button size="sm" variant="outline" disabled={markAll.busy} onClick={() => void markAll.run({})}>{markAll.busy ? t("正在提交，请稍候…") : t("全部标为已读")}</Button> : undefined} />{!!markAll.error && <div className="mb-4"><ErrorPanel error={markAll.error} /></div>}<RecordSearch paging={paging} />{data.isPending ? <Loading /> : data.isError ? <ErrorPanel error={data.error} retry={() => void data.refetch()} /> : !data.data.items.length ? <Empty title={t("暂无通知")} /> : <div className="space-y-4">{data.data.items.map(item => <Notification key={item.id} item={item} />)}</div>}<CursorControls paging={paging} next={data.data?.next_cursor} /></>;
}
function Notification({ item }: { item: ReturnType<typeof NotificationSchema.parse> }) {
  const { t } = useI18n();
  const read = useCommand(`/api/v1/me/notifications/${item.id}/read`, CommandResultSchema);
  const href = safeAssetURL(item.action_url);
  const delivery = item.delivery_status;
  const mailStatus = delivery && ["pending", "processing", "accepted", "needs_attention"].includes(delivery) ? delivery : undefined;
  return <Card><div className="flex justify-between gap-5"><h2 className="font-semibold">{!item.read_at && <span className="mr-2 inline-block h-2 w-2 rounded-full bg-brand" />}{item.system_generated ? t(item.title) : item.title}</h2><span className="text-xs text-ink-mute">{item.necessary ? t("必要业务通知") : t("营销通知")}</span></div><p className="mt-4 whitespace-pre-wrap text-sm leading-7 text-ink-secondary">{item.system_generated ? t(item.body) : item.body}</p><div className="mt-5 flex flex-wrap items-center gap-4 text-xs text-ink-mute"><When value={item.created_at} /><span>{t("站内")}</span>{mailStatus && <span>{t("邮件：")}<Status value={mailStatus} /></span>}{href && <a href={href} className="text-brand-emphasis underline">{t("查看相关事项")}</a>}{!item.read_at && <Button size="sm" variant="outline" disabled={read.busy} onClick={() => void read.run({})}>{t("标为已读")}</Button>}</div>{!!read.error && <div className="mt-3"><ErrorPanel error={read.error} /></div>}</Card>;
}
