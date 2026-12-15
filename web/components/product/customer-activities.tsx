"use client";
import { useState } from "react";
import { Plus } from "lucide-react";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { CampaignSchema, percent, ratio, type Campaign } from "@/lib/atg";
import { localDateTime } from "@/lib/date-time";
import { ATGField, ATGPage, AmountInput, me, useReferrals } from "./atg-ui";
import { CustomerDrawer } from "./customer-drawer";
import {activityShareURL} from "./customer-discovery";
import {CopyButton,useOrderDeadlineClock} from "./customer-ui";
import { ErrorPanel, Heading, Loading, Notice, Status, Table, When, useCommand } from "./shared";

export function CustomerActivities() {
  const { t } = useI18n();
  const data = useReferrals();
  const [edit, setEdit]=useState<Campaign|"new">();
  if(data.isPending) return <Loading/>;
  if(data.isError) return <ErrorPanel error={data.error} retry={data.refetch}/>;
  const r=data.data;
  const canPublish=r.qualified && r.activity && r.function_status==="active" && r.direct_rate!=="0";
  return <>
    <Heading title={t("我的推广活动")} description={t("受邀客户购买 ATG 时可选一个活动。让利比例从你的直接分佣比例中扣除。")}
      actions={canPublish && <Button onClick={()=>setEdit("new")}><Plus/>{t("创建活动")}</Button>}/>
    {!canPublish && <div className="mb-4"><Notice>{t("发布活动需要有效 KOL 资格、已开放的活动权限和直接分佣比例。")}</Notice></div>}
    <Card><ATGPage path={me+"/campaigns"} schema={CampaignSchema}>{rows=>
      <CampaignTable rows={rows} edit={canPublish?setEdit:undefined} invite={canPublish?r.invite_url:undefined}/>
    }</ATGPage></Card>
    {edit && <CampaignForm item={edit==="new"?undefined:edit} rate={r.direct_rate} close={()=>setEdit(undefined)}/>}
  </>;
}

export function CampaignTable({rows,edit,staff=false,invite}:{rows:Campaign[];invite?:string;edit?:(row:Campaign)=>void;staff?:boolean}) {
  const {t}=useI18n();
  const now=useOrderDeadlineClock(rows.flatMap(r=>[r.starts_at,r.ends_at]));
  return <Table rows={rows} getID={r=>r.id} columns={[
    {label:"活动名称", cell:r=><div className="space-y-1"><p className="font-semibold">{r.name}</p>{staff && <p className="font-mono text-xs text-ink-mute">{r.promoter_id}</p>}</div>},
    {label:"活动时间",cell:r=><><When value={r.starts_at}/><br/><When value={r.ends_at}/></>},
    {label:"让利比例",cell:r=>percent(r.concession)+"%"},
    {label:"每人上限",cell:r=>r.per_customer},
    {label:"总次数",cell:r=>r.max_uses||t("不限")},
    {label:"状态",cell:r=><Status labels={{disabled:"已停用",upcoming:"未开始",active:"进行中",ended:"已结束"}}
      value={!r.enabled?"disabled":now>=Date.parse(r.ends_at)?"ended":now<Date.parse(r.starts_at)?"upcoming":"active"}/>},
    ...(edit?[{label:"操作",cell:(r:Campaign)=>{
     const link=invite && r.enabled && now<Date.parse(r.ends_at) && activityShareURL(invite,r.id);
     return <div className="flex flex-wrap gap-2">{link && <CopyButton value={link} label={t("复制活动链接")}/>}<Button size="sm" variant="outline" onClick={()=>edit(r)}>{t("编辑")}</Button></div>
    }}]:[])
  ]}/>;
}

function CampaignForm({item,rate,close}:{item?:Campaign;rate:string;close:()=>void}) {
  const { t }=useI18n();
  const save=useCommand(me+"/campaigns",CampaignSchema);
  function submit(data:FormData) {
    const val=(name:string)=>String(data.get(name));
    void save.run({id:item?.id, version:item?.version, name:val("name").trim(),
      starts_at:new Date(val("start")).toISOString(), ends_at:new Date(val("end")).toISOString(),
      concession:ratio(val("percent")), per_customer:Number(val("per_customer")),max_uses:Number(val("max_uses")),
      enabled:data.has("enabled")}).then(row=>{if(row) close();});
  }
  const [start] = useState(()=>new Date(item?.starts_at || Date.now()));
  const [end] = useState(()=>new Date(item?.ends_at || Date.now()+7*86400000));
  return <CustomerDrawer title={item?t("编辑活动"):t("创建活动")} close={close} blocked={save.busy}>
    <form className="space-y-5" onSubmit={e=>{e.preventDefault();submit(new FormData(e.currentTarget));}}>
      <fieldset disabled={save.busy||save.unresolved} className="grid min-w-0 gap-4 sm:grid-cols-2">
        <ATGField label="活动名称"><Input required name="name" maxLength={100} defaultValue={item?.name}/></ATGField>
        <ATGField label="让利比例" hint={t("上限 {rate}%",{rate:percent(rate)})}>
          <AmountInput name="percent" unit="%" defaultValue={item && percent(item.concession)} pattern="(0|[1-9][0-9]?)(\.[0-9]{1,16})?"/>
        </ATGField>
        <ATGField label="开始时间"><Input name="start" type="datetime-local" required defaultValue={localDateTime(start)}/></ATGField>
        <ATGField label="结束时间"><Input name="end" type="datetime-local" required defaultValue={localDateTime(end)}/></ATGField>
        <ATGField label="每人上限"><Input name="per_customer" type="number" required min={1} max={2147483647} defaultValue={item?.per_customer??1}/></ATGField>
        <ATGField label="总次数" hint={t("0 表示不限。")}><Input name="max_uses" type="number" required min={0} max={2147483647} defaultValue={item?.max_uses??0}/></ATGField>
        <label className="flex min-h-11 items-center gap-2 text-sm"><input type="checkbox" name="enabled" defaultChecked={item?.enabled??true}/>{t("启用活动")}</label>
      </fieldset>
      <Notice>{t("时间按当前设备时区填写。未付款订单关闭或到期后会归还名额。")}</Notice>
      {!!save.error && <ErrorPanel error={save.error}/>}
      <Button disabled={save.busy}>{save.unresolved?t("重试本次操作"):t("保存活动")}</Button>
    </form>
  </CustomerDrawer>;
}
