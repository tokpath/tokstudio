"use client";
import { useState } from "react";
import { Gift } from "lucide-react";
import { useI18n } from "@/components/i18n";
import { Card } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { useProduct } from "./context";
import { canReadResource } from "@/lib/navigation";
import { compareDecimal,subtractDecimal } from "@/lib/decimal";
import { StockSchema, CampaignSchema, CommissionSchema, GiftSchema, PolicySchema, percent, ratio } from "@/lib/atg";
import { ATGField, ATGPage, AmountInput, Done,Pair, RecordID, Segments, fieldClass, useATG } from "./atg-ui";
import { HistoryButton } from "./atg-history";
import { Party, PartyPicker, usePartyFilter, asText, atgScope } from "./atg-operator-shared";
import { CustomerDrawer } from "./customer-drawer";
import { CampaignTable } from "./customer-activities";
import type { RecordChoice } from "./record-picker";
import { ErrorPanel, Heading, Loading, Money, Notice, Table, When, useCommand } from "./shared";

export function PolicyEditor({operatorID,readOnly}:{operatorID:string;readOnly?:boolean}) {
  const {t}=useI18n();
  const path=atgScope(operatorID)+"/policy";
  const policy=useATG(path,PolicySchema);
  const save=useCommand(path,PolicySchema);
  if (policy.isPending) return <Loading/>;
  if (policy.isError) return <ErrorPanel error={policy.error} retry={policy.refetch}/>;
  const p=policy.data;
  async function submit(form:FormData) {
    await save.run({expected_version:p.version, invitee_atg:asText(form,"invitee"),inviter_atg:asText(form,"inviter"),
      threshold_atg:asText(form,"threshold"), direct_rate:ratio(asText(form,"direct")), indirect_rate:ratio(asText(form,"indirect")),
      kol_cross_activity_limit:Number(asText(form,"cross")), evidence:asText(form,"evidence")});
  }
  return <>
    <Heading title={t("邀请与分佣")} description={t("注册奖励和佣金从可售库存发放，模型调用不再产生佣金。")}/>
    <fieldset disabled={readOnly} className="min-w-0"><form key={p.version} className="space-y-5" onChange={()=>{if(save.result)save.reset();}} onSubmit={e=>{e.preventDefault();void submit(new FormData(e.currentTarget));}}>
      <fieldset className="grid min-w-0 items-start gap-4 lg:grid-cols-2" disabled={save.busy||save.unresolved}>
        <Card className="space-y-4">
          <h2 className="font-semibold">{t("注册奖励")}</h2>
          <p className="text-sm leading-6 text-ink-secondary">{t("填 0 表示不发放。赠送的 ATG 永久有效。")}</p>
          <ATGField label="受邀人注册奖励"><AmountInput unit="ATG" name="invitee" defaultValue={p.invitee_atg}/></ATGField>
          <ATGField label="邀请人奖励"><AmountInput unit="ATG" name="inviter" defaultValue={p.inviter_atg}/></ATGField>
        </Card>
        <Card className="space-y-4">
          <h2 className="font-semibold">{t("KOL 资格与分佣")}</h2>
          <ATGField label="累计有偿购买门槛" hint={t("0 表示关闭自动达标。已取得的资格保留。")}>
            <AmountInput unit="ATG" name="threshold" defaultValue={p.threshold_atg}/>
          </ATGField>
          <div className="grid gap-3 sm:grid-cols-2">
            <ATGField label="直接分佣比例"><AmountInput unit="%" pattern="(0|[1-9][0-9]{0,2})(\.[0-9]{1,16})?" name="direct" defaultValue={percent(p.direct_rate)}/></ATGField>
            <ATGField label="间接分佣比例"><AmountInput unit="%" pattern="(0|[1-9][0-9]{0,2})(\.[0-9]{1,16})?" name="indirect" defaultValue={percent(p.indirect_rate)}/></ATGField>
          </div>
          <p className="text-xs leading-5 text-ink-secondary">{t("下级购买到账时，按实付价值和有效分佣比例结算。")}</p>
          <ATGField label="每人参加同一 KOL 所有活动的次数上限" hint={t("跨活动合计，0 表示不限。")}>
            <Input type="number" step={1} min={0} max={2147483647} name="cross" required defaultValue={p.kol_cross_activity_limit}/>
          </ATGField>
        </Card>
      </fieldset>
      <div className="flex flex-wrap items-center gap-3">
        <Input className="max-w-sm" name="evidence" placeholder={t("变更说明")} aria-label={t("变更说明")} maxLength={500}/>
        <Button disabled={save.busy}>{save.unresolved?t("重试本次操作"):t("保存设置")}</Button>
        {save.result && <Done/>}
      </div>
      {!!save.error && <ErrorPanel error={save.error}/>}
    </form></fieldset>
  </>;
}

export function MarketingRecords({operatorID,resource,readOnly}:{operatorID:string;readOnly?:boolean;resource:"activities"|"commissions"|"gifts"}) {
  const {t}=useI18n();
  const [customer,setCustomer]=usePartyFilter(resource==="activities"?"campaigns":resource);
  const [open,setOpen]=useState(false);
  const path=atgScope(operatorID)+"/"+(resource==="activities"?"campaigns":resource)+(customer?"?customer="+encodeURIComponent(customer.value):"");
  return <>
    <Heading title={t(resource==="activities"?"推广活动":resource==="commissions"?"佣金明细":"赠送与补偿")}
      actions={resource==="commissions"?<HistoryButton base={atgScope(operatorID)} view="commissions"/>:!readOnly && resource==="gifts" && <Button onClick={()=>setOpen(true)}><Gift/>{t("发放 ATG")}</Button>}/>
    <Card>
      <div className="mb-4 max-w-sm"><PartyPicker operatorID={operatorID} selected={customer} change={setCustomer}/></div>
      {resource==="activities" && <ATGPage path={path} schema={CampaignSchema}>{rows=><CampaignTable rows={rows} staff/>}</ATGPage>}
      {resource==="gifts" && <ATGPage path={path} schema={GiftSchema}>{rows=>
        <Table rows={rows} getID={r=>r.id} columns={[
          {label:"发放时间",cell:r=><When value={r.created_at}/>},
          {label:"客户",cell:r=><Party name={r.party_name} id={r.customer_id}/>},
          {label:"类型",cell:r=>t(r.kind==="gift"?"定向赠送":"服务补偿")},
          {label:"发放数量",cell:r=><Money value={r.quantity} exact/>,align:"right"},
          {label:"原因",cell:r=>r.reason}
        ]}/>}</ATGPage>}
      {resource==="commissions" && <ATGPage path={path} schema={CommissionSchema}>{rows=>
        <Table rows={rows} getID={r=>r.id} columns={[
          {label:"入账时间",cell:r=><When value={r.created_at}/>},
          {label:"客户",cell:r=><Party name={r.party_name} id={r.customer_id}/>},
          {label:"来源订单",cell:r=><RecordID value={r.order_id}/>},
          {label:"邀请关系",cell:r=>t(r.hop===1?"直接邀请":"间接邀请")},
          {label:"有偿购买价值",cell:r=><Money value={r.basis}/>,align:"right"},
          {label:"分佣比例",cell:r=>percent(r.rate)+"%",align:"right"},
          {label:"佣金",cell:r=><Money value={r.amount} exact/>,align:"right"}
        ]}/>}</ATGPage>}
    </Card>
    {open && <GiftDrawer operatorID={operatorID} customer={customer} close={()=>setOpen(false)}/>}
  </>;
}

export function GiftDrawer({operatorID,customer,close}:{operatorID:string;customer?:RecordChoice;close:()=>void}) {
  const {t}=useI18n();
  const [target,setTarget]=useState(customer);
  const [kind,setKind]=useState<"gift"|"compensation">("gift");
  const [quantity,setQuantity]=useState("");
  const [reason,setReason]=useState("");
  const [confirm,setConfirm]=useState(false);
  const save=useCommand(atgScope(operatorID)+"/gifts",GiftSchema);
  const {session}=useProduct();
  const workspace=session?.kind==="staff"?session.workspaces.find(row=>row.operator.id===operatorID):undefined;
  const inventory=useATG(atgScope(operatorID)+"/inventory",StockSchema,confirm&&canReadResource(workspace,"procurement"));
  const available=inventory.data?.available;
  return <CustomerDrawer title={t("发放 ATG")} close={close} blocked={save.busy}>
    <form className="space-y-4" onSubmit={async e=>{
      e.preventDefault();
      if(!target) return;
      if(!confirm){setConfirm(true);return;}
      if(await save.run({customer_id:target.value,kind,quantity,reason}))close();
    }}>
      <fieldset className="grid min-w-0 gap-4" disabled={confirm}>
        <Segments value={kind} change={setKind} choices={[["gift","定向赠送"],["compensation","服务补偿"]]}/>
        <PartyPicker required disabled={confirm} operatorID={operatorID} selected={target} change={setTarget}/>
        <ATGField label="发放数量"><AmountInput unit="ATG" value={quantity} onChange={e=>setQuantity(e.target.value)}/></ATGField>
        <ATGField label="原因"><textarea required className={fieldClass} rows={3} maxLength={500} value={reason} onChange={e=>setReason(e.target.value)}/></ATGField>
      </fieldset>
      <Notice>{t("从可售库存等额扣减。永久有效，不计佣金或 KOL 达标金额。")}</Notice>
      {confirm&&target&&<dl className="divide-y divide-hairline">
        <Pair label="客户"><Party id={target.value} name={target.label}/></Pair>
        <Pair label="客户到账">+ <Money value={quantity} exact/></Pair>
        <Pair label="本方库存">− <Money value={quantity} exact/></Pair>
        {available&&<Pair label="可售库存"><Money value={available} exact/> → {compareDecimal(available,quantity)<0?
          <span className="text-danger">{t("可售库存不足")}</span>:<Money value={subtractDecimal(available,quantity)} exact/>}</Pair>}
      </dl>}
      {!!save.error && <ErrorPanel error={save.error}/>}
      <div className="flex gap-2"><Button disabled={save.busy||!target}>{save.unresolved?t("重试本次操作"):confirm?t("确认发放"):t("核对发放信息")}</Button>
        {confirm && <Button type="button" variant="outline" disabled={save.busy||save.unresolved} onClick={()=>{save.reset();setConfirm(false);}}>{t("返回修改")}</Button>}
      </div>
    </form>
  </CustomerDrawer>;
}
