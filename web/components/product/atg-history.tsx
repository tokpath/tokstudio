"use client";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { HistoricalOrderSchema,HistoricalDetailSchema,HistoryFactSchema,percent } from "@/lib/atg";
import { ATGPage, Pair, RecordID, useATG } from "./atg-ui";
import { CustomerDrawer } from "./customer-drawer";
import { ErrorPanel, Loading, Money, Status, Table, When } from "./shared";
import { useListRecord } from "./list-location";
import type { z } from "zod";

type View="orders"|"incoming"|"payouts"|"commissions"|"receipts"|"events";
const titles={orders:"历史订单",incoming:"历史采购",payouts:"历史提现",commissions:"历史佣金",receipts:"历史收款",events:"历史调整"};
const labels: Record<string,string>={
  allocation:"收款分配",receipt:"实际收款",commission:"历史佣金",withdrawal:"历史提现",case:"售后处理",
  refund_leg:"退款办理",refund_payment:"退款付款",refund_closure:"退款结果",refund_fee:"退款手续费",
  channel_payment:"渠道支付",channel_review:"渠道复核",channel_refund:"渠道退款",
  chargeback:"拒付",recovery:"追回",qualification_source:"资格贡献",gift:"赠送",campaign:"推广活动",
  wallet_refund:"历史退款",stock_delivery:"采购入库",stock_reversal:"采购冲正",usage_cost:"历史供应成本",
  commission_offset:"佣金抵扣",commission_use:"佣金使用",commission_restore:"佣金退回",
  commission_hold:"佣金冻结",commission_block:"佣金限制",contribution_dispute:"贡献争议",
  source_block:"来源限制",order_block:"订单限制",refund_route:"退款路径",
  refund_failure:"退款失败",refund_match:"退款核销",chargeback_claim:"拒付认领",
  chargeback_event:"拒付处理",chargeback_hold:"拒付冻结",wallet_source:"历史余额来源",
  wallet_use:"历史余额抵扣",stock_removal:"历史库存调减",replenishment:"历史补货",
  responsibility:"责任移交",reconciliation:"历史差异",refund_proposal:"退款提议",
  refund_reservation:"退款预留",supply_position:"历史采购结存",invoice_source:"发票来源",
  valuation:"历史汇率",stock_commitment:"历史库存预留",sale_audit:"销售记录",
  purchase_contract:"采购合同",channel_refund_closure:"渠道退款结案",channel_refund_link:"渠道退款核销",
  policy_terms:"历史推广规则",qualification_balance:"历史达标进度",reward_terms:"历史奖励规则",
  provider_statement:"历史供应商账单",correction_value:"历史调用纠错金额",takeover_value:"历史移交金额",
  supplier_charge:"历史供应商报费",supplier_reference:"历史参考成本",supply_hold:"历史采购预占",
  payment_valuation:"收款计价",commission_correction:"佣金调整",review:"复核",subscription:"历史订阅",
};
type Fact=z.infer<typeof HistoryFactSchema>;
function FactAmount({v}:{v:Fact}){
  const {t}=useI18n();
  if(v.amount!=null) return v.currency?<Money value={v.amount} unit={v.currency} exact/>:<>{v.amount} · {t("币种未记录")}</>;
  return v.quantity!=null?<Money value={v.quantity} exact/>:<>—</>;
}

function Facts({rows}:{rows:Fact[]}){
  const {t}=useI18n();
  return <ul className="divide-y divide-hairline">
    {rows.map(v=><li className="py-3 text-sm" key={v.kind+"/"+v.id}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <b>{t(labels[v.kind]||(v.kind.startsWith("channel_")?"渠道核实记录":"历史调整"))}</b>
        <FactAmount v={v}/>
      </div>
      <div className="mt-2 flex flex-wrap items-center gap-2 text-xs text-ink-secondary">
        {v.status&&<Status value={v.status}/>}<When value={v.occurred_at||v.created_at} seconds/>
      </div>
      <details className="mt-1">
        <summary className="cursor-pointer py-2 text-brand-emphasis">{t("关联记录")}</summary>
        <dl className="divide-y divide-hairline break-all">
          <Pair label="记录编号"><RecordID value={v.id}/></Pair>
          {v.order_id&&<Pair label="订单编号"><RecordID value={v.order_id}/></Pair>}
          {v.receipt_id&&<Pair label="收款编号"><RecordID value={v.receipt_id}/></Pair>}
          {v.parent_ref&&<Pair label="来源编号"><RecordID value={v.parent_ref}/></Pair>}
          {v.reference&&<Pair label="流水号">{v.reference}</Pair>}
          {v.evidence_ref&&<Pair label="凭证编号">{v.evidence_ref}</Pair>}
          {v.basis&&<Pair label="佣金基数">{v.basis} {v.currency||t("币种未记录")}</Pair>}
          {v.rate&&<Pair label="佣金比例">{percent(v.rate)}%</Pair>}
          {v.reversed&&<Pair label="已冲正">{v.reversed} {v.currency||t("币种未记录")}</Pair>}
          {v.fee&&<Pair label="本方收款手续费">{v.fee} {v.currency||t("币种未记录")}</Pair>}
          <Pair label="发生时间">{v.occurred_at?<When value={v.occurred_at} seconds/>:t("历史未记录")}</Pair>
          <Pair label="登记时间"><When value={v.created_at} seconds/></Pair>
        </dl>
      </details>
    </li>)}
    {!rows.length&&<li className="py-8 text-center text-sm text-ink-mute">{t("暂无记录")}</li>}
  </ul>;
}

function OlderOrder({path,id}:{path:string;id:string}){
  const {t}=useI18n();
  const q=useATG(path+"&record="+encodeURIComponent(id),HistoricalDetailSchema);
  if(q.isPending)return <Loading/>;
  if(q.isError)return <ErrorPanel error={q.error} retry={q.refetch}/>;
  const {order:o,facts}=q.data;
  return <>
    <dl className="divide-y divide-hairline">
      <Pair label="订单编号"><RecordID value={o.id}/></Pair>
      {o.seller&&<Pair label="原经营方">{o.seller}</Pair>}
      {o.name&&<Pair label="名称">{o.name}</Pair>}
      <Pair label="状态"><Status value={o.status}/></Pair>
      <Pair label="订单金额">{o.amount} {o.currency||t("币种未记录")}</Pair>
      <Pair label="订单数量"><Money value={o.quantity} exact/></Pair>
      {o.bonus_atg!=="0"&&<Pair label="其中赠送"><Money value={o.bonus_atg} exact/></Pair>}
      <Pair label="创建时间"><When value={o.created_at} seconds/></Pair>
      {o.completed_at&&<Pair label="完成时间"><When value={o.completed_at} seconds/></Pair>}
      {o.closed_at&&<Pair label="关闭时间"><When value={o.closed_at} seconds/></Pair>}
      {o.terms&&<Pair label="成交条款">{o.terms}</Pair>}
      {o.terms_ref&&<Pair label="条款编号">{o.terms_ref}</Pair>}
      {o.contract_id&&<Pair label="合同编号"><RecordID value={o.contract_id}/></Pair>}
    </dl>
    <h3 className="mt-6 font-semibold">{t("关联记录")}</h3><Facts rows={facts}/>
  </>;
}

export function HistoricalOrders({base,view="orders"}:{base:string;view?:"orders"|"incoming"}){
  const {t}=useI18n();
  const path=base+"/history?view="+view;
  const [id,select]=useListRecord("old_order");
  return <>
    <ATGPage path={path} schema={HistoricalOrderSchema}>{rows=><Table rows={rows} getID={o=>o.id} columns={[
      {label:"创建时间",cell:o=><When value={o.created_at}/>},
      {label:"原经营方",cell:o=>o.seller||"—"},
      {label:"状态",cell:o=><Status value={o.status}/>},
      {label:"订单金额",align:"right",cell:o=><>{o.amount} {o.currency||t("币种未记录")}</>},
      {label:"订单数量",align:"right",cell:o=><Money value={o.quantity}/>},
      {label:"操作",cell:o=><Button variant="outline" size="sm" onClick={()=>select(o.id)}>{t("详情")}</Button>}
    ]}/>}</ATGPage>
    {id&&<CustomerDrawer title={t(titles[view])} close={()=>select()}><OlderOrder path={path} id={id}/></CustomerDrawer>}
  </>;
}

export function HistoryButton({base,view}:{base:string;view:View}){
  const {t}=useI18n();
  const [archive,open]=useListRecord("archive");
  const title=t(titles[view]);
  return <>
    <Button type="button" variant="outline" size="sm" onClick={()=>open(view)}>{title}</Button>
    {archive===view&&<CustomerDrawer title={title} close={()=>open()}>
      {view==="orders"||view==="incoming"?<HistoricalOrders base={base} view={view}/>:
       <ATGPage path={base+"/history?view="+view} schema={HistoryFactSchema}>{rows=><Facts rows={rows}/>}</ATGPage>}
    </CustomerDrawer>}
  </>;
}
