"use client";
import { useI18n } from "@/components/i18n";
import Link from "next/link";

import { useQuery } from "@tanstack/react-query";
import { request } from "@/lib/api-client";
import { collection, NotificationSchema, CommandResultSchema } from "@/lib/contracts";
import { safeAssetURL } from "@/lib/decimal";
import { CustomerCredits } from "./customer-credits";
import { CustomerKeys } from "./customer-keys";
import { BuyATG, CustomerOrders } from "./customer-purchase";
import { CustomerModels } from "./customer-models";
import { CustomerOverview } from "./customer-overview";
import { CustomerRequests, CursorControls, RecordSearch, useCursor } from "./customer-records";
import { CustomerReferrals, CustomerCommissions, CustomerPayouts } from "./customer-referrals";
import { CustomerActivities } from "./customer-activities";
import { ResourceScreen } from "./management";
import { Playground } from "./playground";
import { Empty, ErrorPanel, Heading, Loading, Status, When, useCommand } from "./shared";
import { useUnreadNotifications } from "./notification-count";
import { CustomerDrawer } from "./customer-drawer";
import { useListRecord,useDrawerScroll } from "./list-location";
import { Button } from "@/components/ui/button";

export function CustomerPage({ section }: { section: string }) {
  const { t } = useI18n();
  let content: React.ReactNode;
  switch (section) {
    case "": content = <CustomerOverview />; break;
    case "models": content = <CustomerModels />; break;
    case "buy": content = <BuyATG />; break;
    case "keys": content = <CustomerKeys />; break;
    case "orders": content = <CustomerOrders />; break;
    case "requests": content = <CustomerRequests />; break;
    case "playground": content = <Playground />; break;
    case "referrals": content = <CustomerReferrals />; break;
    case "commissions": content = <CustomerCommissions />; break;
    case "activities": content = <CustomerActivities />; break;
    case "notifications": content = <Notifications />; break;
    case "withdrawals": content = <CustomerPayouts />; break;
    case "credit-sources": content=<CustomerCredits/>;break;
    case "invoices": case "account": content = <ResourceScreen resource={`${section}/workspace`} customer />; break;
    default: content = <Empty title={t("页面不存在")}><Link href="/workspace" className="underline">{t("返回概览")}</Link></Empty>;
  }
  return content;
}
export function Notifications() {
  const { t } = useI18n();
  const paging = useCursor("notifications");
  const data = useQuery({ queryKey: ["notifications", paging.cursor, paging.search], queryFn: ({signal}) => request(paging.path("/api/v1/me/notifications"), collection(NotificationSchema), {signal}) });
  const unread = useUnreadNotifications("/api/v1/me/notifications/unread-count");
  const markAll = useCommand("/api/v1/me/notifications/read-all", CommandResultSchema);
  const pageHasUnread = data.data?.items.some(item => !item.read_at) ?? false;
  const [record, open] = useListRecord();
  const current = data.data?.items.find(item=>item.id===record);
  useDrawerScroll(!!data.data);
  const older=useQuery({
    queryKey:["notifications","by-id",record],
    enabled:!!record && data.isSuccess && !current,
    queryFn:({signal})=>request("/api/v1/me/notifications?q="+encodeURIComponent("id:"+record),collection(NotificationSchema),{signal}),
  });
  const message=current || older.data?.items.find(item=>item.id===record);
  return <>
    <Heading title={t("通知")} description={t("在这里查看账户和服务通知。")} actions={unread > 0 || pageHasUnread ?
      <Button size="sm" variant="outline" disabled={markAll.busy} onClick={()=>void markAll.run({})}>
        {markAll.busy?t("正在提交，请稍候…"):t("全部标为已读")}</Button> : undefined} />
    {!!markAll.error && <div className="mb-4"><ErrorPanel error={markAll.error}/></div>}
    <RecordSearch paging={paging} placeholder="搜索通知标题或内容" />
    {data.isPending?<Loading/>:data.isError?<ErrorPanel error={data.error} retry={data.refetch}/>:
      !data.data.items.length?<Empty title={t("暂无通知")}/>:
      <ul className="divide-y divide-hairline rounded-card border border-hairline bg-canvas-raised">
        {data.data.items.map(item=><li className="flex flex-wrap items-center gap-x-4 gap-y-1 px-4 py-2" key={item.id}>
          <button className="min-h-12 min-w-0 flex-1 basis-52 py-1 text-left hover:text-brand-emphasis"
            aria-haspopup="dialog" onClick={()=>open(item.id)}>
            <span className={item.read_at?"text-sm text-ink-secondary":"text-sm font-semibold"}>
              {!item.read_at && <span className="mr-2 inline-block h-2 w-2 rounded-full bg-brand"/>}
              {item.system_generated?t(item.title):item.title}
            </span>
            <span className="mt-1 block truncate text-xs text-ink-secondary">{item.system_generated?t(item.body):item.body}</span>
          </button>
          <NotificationInfo item={item}/>
        </li>)}
      </ul>}
    <CursorControls paging={paging} next={data.data?.next_cursor}/>
    {record&&<CustomerDrawer title={message?(message.system_generated?t(message.title):message.title):t("通知")} close={()=>open()}>
      {message?<><NotificationInfo item={message}/>
        <p className="my-5 whitespace-pre-wrap text-sm leading-7 [overflow-wrap:anywhere]">{message.system_generated?t(message.body):message.body}</p>
        {safeAssetURL(message.action_url)&&<a className="text-sm text-brand-emphasis underline" href={safeAssetURL(message.action_url)}>{t("查看相关事项")}</a>}
      </>:data.isError?<ErrorPanel error={data.error} retry={data.refetch}/>:older.isError?<ErrorPanel error={older.error} retry={older.refetch}/>:
        older.isPending?<Loading/>:<Empty title={t("暂无通知")}/>}
    </CustomerDrawer>}
  </>;
}
function NotificationInfo({item}:{item:ReturnType<typeof NotificationSchema.parse>}) {
  const {t}=useI18n();
  const read=useCommand(`/api/v1/me/notifications/${item.id}/read`,CommandResultSchema);
  const delivery=item.delivery_status;
  const mailStatus=delivery&&["pending","processing","accepted","needs_attention"].includes(delivery)?delivery:undefined;
  return <div className="flex flex-wrap items-center gap-3 text-xs text-ink-mute">
    <When value={item.created_at}/><span>{t("站内")}</span>
    <span>{t(item.necessary?"必要业务通知":"营销通知")}</span>
    {mailStatus && <span>{t("邮件：")}<Status value={mailStatus}/></span>}
    {!item.read_at && <Button size="sm" variant="outline" disabled={read.busy} onClick={()=>void read.run({})}>{t("标为已读")}</Button>}
    {!!read.error && <ErrorPanel error={read.error} compact/>}
  </div>;
}
