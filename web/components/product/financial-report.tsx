"use client";
import { useState } from "react";
import Link from "next/link";
import { useQuery } from "@tanstack/react-query";
import { useI18n } from "@/components/i18n";
import { request } from "@/lib/api-client";
import { FinancialReportSchema, type PerformanceRow } from "@/lib/contracts";
import { canReadResource } from "@/lib/navigation";
import { Card } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { useProduct } from "./context";
import { Heading, Empty, Loading, ErrorPanel, Money, Table } from "./shared";
import { ReportPeriod, monthRange, type ReportRange } from "./report-period";
import { CustomerDrawer } from "./customer-drawer";
import { Pair } from "./atg-ui";

function initialRange(): ReportRange {
  if (typeof window !== "undefined") {
    const params = new URLSearchParams(window.location.search);
    const from=params.get("from"),to=params.get("to");
    if (from && to) {
      const duration=Date.parse(to)-Date.parse(from);
      if (duration>0 && duration<=366*86400000 && Date.parse(to)<=Date.now()) return {from,to};
    }
  }
  return monthRange();
}
export function FinancialReportScreen({operatorID}:{operatorID:string}) {
  const {t}=useI18n();
  const {session}=useProduct();
  const workspace=session?.kind==="staff" ? session.workspaces.find(w=>w.operator.id===operatorID) : undefined;
  const [range,setRange]=useState(initialRange);
  const [subject,setSubject]=useState("");
  const [filter,setFilter]=useState("");
  const base="/manage/"+encodeURIComponent(operatorID);
  const allowed=canReadResource(workspace,"reports");
  const data=useQuery({queryKey:["financial-report",operatorID,range], enabled:allowed,queryFn:({signal})=>
    request("/api/v1/operators/"+encodeURIComponent(operatorID)+"/reports/financial?"+new URLSearchParams(range),FinancialReportSchema,{signal})});
  const r=data.data;
  const detail=r?.operators.find(item=>item.operator_id===subject);
  const names=new Map(r?.operators.map(o=>[o.operator_id,o.name]));
  if (!allowed) return <Empty title={t("没有查看权限")}/>;
  return <>
    <Heading title={t("经营报表")} description={t("按原币分别统计收付。库存与客户数显示当前值，其余按所选期间统计。")}
      actions={<>{canReadResource(workspace,"supplier-costs") && <Button asChild variant="outline"><Link href={base+"/supplier-costs"}>{t("登记供应商成本")}</Link></Button>}
        {canReadResource(workspace,"exports") && (workspace?.permissions.includes("*") || workspace?.permissions.includes("reports.view")) && <Button asChild variant="outline"><Link href={base+"/exports?"+new URLSearchParams({kind:"financial",...range})}>{t("导出本期数据")}</Link></Button>}</>}/>
    <div className="mb-5">
      <ReportPeriod range={range} onApply={next=>{
        if(next.from===range.from&&next.to===range.to) void data.refetch();
        else setRange(next);
      }} disabled={data.isFetching}/>
    </div>
    {data.isPending?<Loading/>:data.isError?<ErrorPanel error={data.error} retry={data.refetch}/>:r && <>
      <PerformanceSummary row={r.self}/>
      {r.operators.length>0 && <Card className="mt-4">
        <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
          <h2 className="font-semibold">{t("下级经营情况")}</h2>
          <Input aria-label={t("搜索经营方")} type="search" placeholder={t("搜索经营方")} value={filter} className="max-w-xs" onChange={e=>setFilter(e.target.value)}/>
        </div>
        <Table getID={o=>o.operator_id} rows={r.operators.filter(o=>o.name.toLowerCase().includes(filter.toLowerCase().trim()))} columns={[
          {label:"经营方",cell:o=><><b>{o.name}</b><span className="mt-1 block text-xs text-ink-secondary">
            {o.kind==="oem"?"OEM":o.parent_id===operatorID?t("直属渠道"):names.get(o.parent_id)}</span></>},
          {label:"客户数",cell:o=>o.customers,align:"right"},
          {label:"可售库存",cell:o=><Money value={o.stock}/>,align:"right"},
          {label:"售出 ATG",cell:o=><Money value={o.sold_atg} showUnit={false}/>,align:"right"},
          {label:"外部净发放",cell:o=><Money value={o.external_atg}/>,align:"right"},
          {label:"请求数",cell:o=>o.requests,align:"right"},
          {label:"调用扣费",cell:o=><Money value={o.charged_atg}/>,align:"right"},
          {label:"操作",cell:o=><Button variant="outline" size="sm" onClick={()=>setSubject(o.operator_id)}>{t("详情")}</Button>}
        ]}/>
      </Card>}
      {detail && <CustomerDrawer title={detail.name} close={()=>setSubject("")}><PerformanceSummary row={detail} compact/></CustomerDrawer>}
    </>}
  </>;
}

function PerformanceSummary({row:r,compact=false}:{row:PerformanceRow;compact?:boolean}) {
  const {t}=useI18n();
  const platform=r.kind==="platform";
  return <div className="space-y-4">
    <Card>
      <h2 className="mb-4 font-semibold">{t("原币收支")}</h2>
      <Table rows={r.money} getID={item=>item.currency} emptyTitle={t("本期暂无收付记录")} columns={[
        {label:"币种",cell:v=><b>{v.currency}</b>},
        {label:"实收金额",align:"right",cell:v=><Money value={v.income} unit={v.currency} showUnit={false} exact/>},
        ...(platform?[{label:"已登记供应商成本",align:"right" as const,cell:(v:PerformanceRow["money"][number])=>v.cost_entries?<Money value={v.cost} unit={v.currency} showUnit={false} exact/>:t("未登记")}]:[
          {label:"采购支出",align:"right" as const,cell:(v:PerformanceRow["money"][number])=><Money value={v.purchases} unit={v.currency} showUnit={false} exact/>},
          {label:"佣金提现",align:"right" as const,cell:(v:PerformanceRow["money"][number])=><Money value={v.payouts} unit={v.currency} showUnit={false} exact/>}
        ])
      ]}/>
      {platform && <p className="mt-4 text-xs leading-5 text-ink-secondary">{t("成本按供应商账单服务期结束日归集。未登记时不估算成本。")}</p>}
    </Card>
    <div className={compact||platform?"grid gap-4":"grid gap-4 md:grid-cols-2"}>
      <Card>
        <h2 className="mb-2 font-semibold">{t("ATG 流转")}</h2>
        <dl className="divide-y divide-hairline">
          {r.kind!=="channel" && <Pair label="对下级供货"><Money value={r.supplied_atg}/></Pair>}
          {!platform && <>
            <Pair label="售出 ATG"><Money value={r.sold_atg}/></Pair>
            <Pair label="赠送与补偿"><Money value={r.gift_atg}/></Pair>
            <Pair label="外部净发放"><Money value={r.external_atg}/></Pair>
            <Pair label="购买分佣"><Money value={r.commission_atg}/></Pair>
            <Pair label="可售库存"><Money value={r.stock}/></Pair>
            <Pair label="待交付预留"><Money value={r.held}/></Pair>
          </>}
        </dl>
      </Card>
      {!platform && <Card>
        <h2 className="mb-2 font-semibold">{t("模型调用")}</h2>
        <dl className="divide-y divide-hairline">
          <Pair label="客户数">{r.customers}</Pair>
          <Pair label="请求数">{r.requests}</Pair>
          <Pair label="失败请求">{r.errors}</Pair>
          <Pair label="估算扣费">{r.estimated}</Pair>
          <Pair label="无法计量">{r.unmetered}</Pair>
          <Pair label="调用扣费"><Money value={r.charged_atg} exact/></Pair>
        </dl>
      </Card>}
    </div>
  </div>;
}
