"use client";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Decimal, SignedDecimal } from "@/lib/contracts";
import { Pair, RecordID, fieldClass, useATG, useCredits } from "./atg-ui";
import { CustomerDrawer } from "./customer-drawer";
import { CursorControls, useCursor } from "./customer-records";
import { useDrawerScroll, useListRecord } from "./list-location";
import { ErrorPanel, Heading, Loading, Money, Table, When } from "./shared";

const movement=z.object({
  id:z.string(),created_at:z.string(),journal_id:z.string(),wallet:z.enum(["ordinary_atg","external_atg"]),
  amount_atg:SignedDecimal,balance_after_atg:Decimal,kind:z.string(),request_id:z.string().optional(),
  order_id:z.string().optional(),historical:z.boolean().optional()
});
const page=z.object({ items:z.array(z.object({values:movement})),next_cursor:z.string().nullish() });
const endpoint="/api/v1/me/credit-sources/workspace?";
type Row=z.infer<typeof movement>;

const labels:Record<string,string>={
  registration_gift:"注册赠送",invitation_gift:"邀请奖励",paid:"购买 ATG",purchased:"购买 ATG",purchase:"购买 ATG",
  manual_gift:"定向赠送",operator_gift:"经营方赠送",merchant_gift:"经营方赠送",compensation:"服务补偿",
  commission:"佣金转入余额",usage:"模型调用",usage_correction:"调用冲正",external_usage_reversal:"调用冲正",
  external_wallet_credit:"管理 API 发放",external_wallet_debit:"管理 API 回收",
  customer_responsibility_in:"服务接管转入",customer_responsibility_out:"服务接管转出",
  external_wallet_waiver:"主动放弃",credit_waiver:"主动放弃",expiry:"历史到期",expire:"历史到期",
  plan_gift:"套餐赠送",package_gift:"套餐赠送",mixed:"历史购买",grant:"历史发放",gift:"赠送额度"
};
function label(r:Row){return labels[r.kind]||(r.amount_atg.startsWith("-")?"其他支出":"其他转入");}
function wallet(r:Row){return r.wallet==="external_atg"?"外部余额":"普通余额";}
function Delta({row:r}:{row:Row}){
  const debit=r.amount_atg.startsWith("-");
  return <span className={debit?"font-semibold":"font-semibold text-success"}>{!debit&&"+"}<Money exact value={r.amount_atg}/></span>;
}

export function CustomerCredits(){
  const {t}=useI18n();
  const params=useSearchParams(), paging=useCursor("credit-sources");
  const direction=params?.get("direction")||"",account=params?.get("wallet")||"";
  const [id,select]=useListRecord();
  const credits=useCredits();
  const balance=credits.data?.customer_atg;
  const list=useATG(endpoint+new URLSearchParams({direction,wallet:account,cursor:paging.cursor}),page);
  const rows=list.data?.items.map(i=>i.values)??[];
  useDrawerScroll(!!list.data);
  return <>
    <Heading title={t("余额明细")} actions={<Button asChild><Link href="/workspace/buy">{t("购买 ATG")}</Link></Button>}/>
    {credits.isError&&<ErrorPanel error={credits.error} retry={credits.refetch}/>}
    <div className="th-metrics">
      {([["当前可用",balance?.available],["在途预占",balance?.held],["普通余额",balance?.ordinary_remaining],["外部余额",balance?.external_remaining]] as const).map(([title,v])=>
        <div key={title}><small>{t(title)}</small><strong>{v==null?"—":<Money value={v}/>}</strong></div>)}
    </div>
    <Card>
      <div className="mb-4 flex flex-wrap items-center gap-3">
        <select aria-label={t("账户")} className={fieldClass+" sm:max-w-44"} value={account} onChange={e=>paging.setSearch("",{wallet:e.target.value})}>
          <option value="">{t("全部账户")}</option><option value="ordinary_atg">{t("普通余额")}</option><option value="external_atg">{t("外部余额")}</option>
        </select>
        <select aria-label={t("变动方向")} className={fieldClass+" sm:max-w-44"} value={direction} onChange={e=>paging.setSearch("",{direction:e.target.value})}>
          <option value="">{t("全部变动")}</option><option value="in">{t("转入")}</option><option value="out">{t("转出")}</option>
        </select>
        <p className="text-xs text-ink-secondary">{t("余额包含在途预占。调用时优先使用外部余额。")}</p>
      </div>
      {list.isPending?<Loading/>:list.isError?<ErrorPanel error={list.error} retry={list.refetch}/>:<>
        <Table rows={rows} getID={r=>r.id} columns={[
          {label:"发生时间",cell:r=><When value={r.created_at} seconds/>},
          {label:"账户",cell:r=>t(wallet(r))},{label:"变动类型",cell:r=>t(label(r))},
          {label:"变动金额",align:"right",cell:r=><Delta row={r}/>},
          {label:"该账户变动后余额",align:"right",cell:r=><Money exact value={r.balance_after_atg}/>},
          {label:"操作",align:"right",cell:r=><Button variant="outline" size="sm" onClick={()=>select(r.id)}>{t("详情")}</Button>}
        ]}/>
        <CursorControls paging={paging} next={list.data.next_cursor}/>
      </>}
    </Card>
    {id&&<CreditDetail id={id} row={rows.find(r=>r.id===id)} close={()=>select()}/>}
  </>;
}

function CreditDetail({id,row,close}:{id:string;row?:Row;close:()=>void}){
  const {t}=useI18n();
  const lookup=useATG(endpoint+new URLSearchParams({record:id}),page,!row);
  const r=row||lookup.data?.items.find(v=>v.values.id===id)?.values;
  return <CustomerDrawer title={t("余额明细")} close={close}>
    {r?<dl className="divide-y divide-hairline">
      <Pair label="变动类型">{t(label(r))}</Pair><Pair label="账户">{t(wallet(r))}</Pair>
      <Pair label="变动金额"><Delta row={r}/></Pair>
      <Pair label="该账户变动后余额"><Money value={r.balance_after_atg} exact/></Pair>
      <Pair label="发生时间"><When value={r.created_at} seconds/></Pair>
      <Pair label="流水编号"><RecordID value={r.journal_id}/></Pair>
      {r.order_id&&<Pair label="来源订单"><Link className="break-all text-brand-emphasis underline" href={"/workspace/orders?"+new URLSearchParams(r.historical?{status:"history",old_order:r.order_id}:{record:r.order_id})}>{r.order_id}</Link></Pair>}
      {r.request_id&&<Pair label="请求编号"><Link className="break-all text-brand-emphasis underline" href={"/workspace/requests?record="+encodeURIComponent(r.request_id)}>{r.request_id}</Link></Pair>}
    </dl>:lookup.isPending?<Loading/>:lookup.isError?<ErrorPanel error={lookup.error} retry={lookup.refetch}/>:<p>{t("未找到记录")}</p>}
  </CustomerDrawer>;
}
