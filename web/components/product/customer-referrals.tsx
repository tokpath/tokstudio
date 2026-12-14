"use client";

import { HistoryButton } from "./atg-history";
import Link from "next/link";
import { useState } from "react";
import { useI18n } from "@/components/i18n";
import { Card } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { CommissionSchema, PayoutQuoteSchema, PayoutSchema, TermsSchema, percent, type Terms } from "@/lib/atg";
import { compareDecimal, ledgerAtoms } from "@/lib/decimal";
import { ErrorPanel, Heading, Loading, Money, Notice, Status, Table, When, useCommand } from "./shared";
import { ATGField, ATGPage, AmountInput, Conversion, Pair, RecordID, Segments, Done, fieldClass, me, payoutLabels, useATG, useCredits, useReferrals } from "./atg-ui";
import { CopyButton, useOrderDeadlineClock } from "./customer-ui";

export function CustomerReferrals() {
  const { t } = useI18n();
  const data = useReferrals();
  if (data.isPending) return <Loading/>;
  if (data.isError) return <ErrorPanel error={data.error} retry={data.refetch}/>;
  const r = data.data;
  // Render progress only. Qualification is always read from the server.
  const goal = ledgerAtoms(r.threshold_atg || "0", "");
  const progress = r.qualified ? 100 : goal ? Math.min(100, Number(ledgerAtoms(r.paid_atg, "")*100n/goal)) : 0;
  return <>
    <Heading title={t("邀请与收益")} actions={<Button asChild variant="outline"><Link href="/workspace/commissions">{t("佣金明细")}</Link></Button>}/>
    <div className="grid grid-cols-1 items-start gap-4 lg:grid-cols-2">
      <Card className="min-w-0">
        <h2 className="font-semibold">{t("邀请朋友")}</h2>
        <div className="my-4 flex flex-wrap items-center justify-between gap-2">
          <code className="text-2xl tracking-widest">{r.invite_code}</code><CopyButton value={r.invite_code} label="复制邀请码"/>
        </div>
        <div className="flex items-center gap-2 rounded-control bg-canvas p-3">
          <span className="min-w-0 flex-1 truncate text-sm" title={r.invite_url}>{r.invite_url}</span>
          <CopyButton value={r.invite_url} label="复制邀请链接"/>
        </div>
        <dl className="mt-4 divide-y divide-hairline">
          <Pair label="直接邀请">{r.direct_count}</Pair><Pair label="间接邀请">{r.indirect_count}</Pair>
          {r.invitee_atg!=="0" && <Pair label="受邀人注册奖励"><Money value={r.invitee_atg}/></Pair>}
          {r.inviter_atg!=="0" && <Pair label="邀请人奖励"><Money value={r.inviter_atg}/></Pair>}
        </dl>
      </Card>
      <Card>
        <div className="flex flex-wrap items-center justify-between gap-3">
          <h2 className="font-semibold">{r.qualified?t("已取得 KOL 资格"):t("KOL 资格进度")}</h2>
          {r.qualified && <Status value={r.function_status}/>}
        </div>
        <div className="mb-4 mt-5 space-y-3">
          <p className="text-sm text-ink-secondary">{t("累计有偿购买价值")}</p>
          <p className="text-xl font-semibold"><Money value={r.paid_atg}/>{!r.qualified && r.threshold_atg && <span className="text-base text-ink-secondary"> / <Money value={r.threshold_atg}/></span>}</p>
          {!r.qualified && (goal>0n ? <progress aria-label={t("KOL 资格进度")} className="block h-2 w-full accent-brand" max="100" value={progress}/> : <Notice>{t("暂未开放自动达标。")}</Notice>)}
        </div>
        <p className="text-sm leading-6 text-ink-secondary">{t("购买到账时按实付金额折算 ATG。折扣、赠送和外部发放不计入。")}</p>
        <dl className="my-4 border-y border-hairline py-2">
          <Pair label="直接分佣比例">{percent(r.direct_rate)}%</Pair>
          <Pair label="间接分佣比例">{percent(r.indirect_rate)}%</Pair>
        </dl>
        {r.qualified && r.activity && <Button asChild><Link href="/workspace/activities">{t("我的推广活动")}</Link></Button>}
      </Card>
    </div>
  </>;
}

function CommissionWallet({action=false}:{action?:boolean}) {
  const { t }=useI18n();
  const data=useCredits();
  if(data.isPending) return <Loading/>;
  if(data.isError) return <ErrorPanel error={data.error} retry={data.refetch}/>;
  const wallet=data.data.commission_atg;
  return <Card className="th-balance-card">
    <div className="flex flex-wrap items-center justify-between gap-4">
      <div><p className="mb-2 text-sm text-ink-secondary">{t("可用佣金")}</p>
        <p className="text-2xl font-semibold"><Money value={wallet.available} exact/></p></div>
      <div><p className="mb-2 text-sm text-ink-secondary">{t("提现预占")}</p><Money value={wallet.held}/></div>
      <div><p className="mb-2 text-sm text-ink-secondary">{t("累计已结算")}</p><Money value={wallet.settled} exact/></div>
      {action && <Button asChild><Link href="/workspace/withdrawals">{t("转入余额或提现")}</Link></Button>}
    </div>
  </Card>;
}
export function CustomerCommissions() {
  const { t } = useI18n();
  return <>
    <Heading title={t("佣金明细")} actions={<HistoryButton base={me} view="commissions"/>} description={t("下级购买到账时，按实付价值和有效分佣比例结算。")}/>
    <CommissionWallet action/>
    <Card className="mt-4"><ATGPage path={me+"/commissions"} schema={CommissionSchema}>{items=>
      <Table rows={items} getID={r=>r.id} columns={[
        {label:"入账时间",cell:r=><When value={r.created_at}/>},
        {label:"来源订单",cell:r=><RecordID value={r.order_id}/>},
        {label:"邀请关系",cell:r=>t(r.hop===1?"直接邀请":"间接邀请")},
        {label:"有偿购买价值",cell:r=><Money value={r.basis}/>,align:"right"},
        {label:"分佣比例",cell:r=>percent(r.rate)+"%",align:"right"},
        {label:"佣金",cell:r=><Money value={r.amount} exact/>,align:"right"}
      ]}/>}</ATGPage></Card>
  </>;
}

export function CustomerPayouts() {
  const {t} = useI18n();
  const terms=useATG(me+"/terms",TermsSchema);
  return <>
    <Heading title={t("转入余额或提现")} actions={<HistoryButton base={me} view="payouts"/>}/>
    <div className="grid items-start gap-4 lg:grid-cols-2">
      <CommissionWallet/>
      {terms.isPending ? <Loading/> : terms.isError ? <ErrorPanel error={terms.error} retry={terms.refetch}/> : <PayoutForm terms={terms.data}/>}
    </div>
    <Card className="mt-4"><h2 className="mb-4 font-semibold">{t("办理记录")}</h2>
      <ATGPage path={me+"/payouts"} schema={PayoutSchema}>{items=>
        <Table rows={items} getID={r=>r.id} columns={[
          {label:"申请时间",cell:r=><When value={r.created_at}/>},
          {label:"佣金",cell:r=><Money value={r.quantity}/>},
          {label:"到账金额",cell:r=><Money value={r.amount} unit={r.currency} exact/>},
          {label:"状态",cell:r=><Status value={r.status} labels={payoutLabels}/>},
          {label:"备注",cell:r=>r.note || "—"}
        ]}/>}</ATGPage>
    </Card>
  </>;
}
function PayoutForm({terms}:{terms:Terms}) {
  const {t}=useI18n();
  const [kind, setKind] = useState<"balance"|"withdraw">("balance");
  const [quantity,setQuantity]=useState("");
  const [currency,setCurrency]=useState(terms.currencies[0]);
  const [destination,setDestination]=useState("");
  const [confirm,setConfirm]=useState(false);
  const transfer=kind==="balance";
  const quote=useCommand(me+"/payout-quote",PayoutQuoteSchema,"POST",{invalidateQueries:false,isUnresolved:()=>false});
  const save=useCommand(me+"/payouts",PayoutSchema);
  const now=useOrderDeadlineClock([quote.result?.valid_until]);
  const expired=!!quote.result && now>=Date.parse(quote.result.valid_until);
  const locked=save.busy||save.unresolved||quote.busy;
  const preview=transfer ? confirm : !!quote.result && !expired;
  function reset(){setConfirm(false);quote.reset();save.reset();}
  async function submit(){
    if(!preview && !save.unresolved) {
      if(transfer) setConfirm(true);
      else await quote.run({quantity,currency});
      return;
    }
    // Missing token means conversion. Never fall back to that command on an expired withdrawal.
    if(!transfer && !quote.result?.token) return;
    if(await save.run(transfer?{quantity}:{quantity,destination,token:quote.result?.token})){
      setQuantity("");setDestination("");quote.reset();setConfirm(false);
    }
  }
  return <Card><form className="space-y-4" onSubmit={e=>{e.preventDefault();void submit();}}>
    <fieldset className="grid min-w-0 gap-4" disabled={locked}>
      <Segments choices={[["balance","转入调用余额"],["withdraw","佣金提现"]]} value={kind} change={k=>{reset(); setKind(k);}}/>
      {transfer ? <Notice>{t("按 1∶1 转入调用余额，转入后不可提现。")}</Notice> :
        <ATGField label="提现币种">
          <select className={fieldClass} value={currency} onChange={e=>{reset();setCurrency(e.target.value);}}>
            {terms.currencies.map(c=><option key={c}>{c}</option>)}
          </select>
        </ATGField>}
      <ATGField label="佣金数量" hint={!transfer && compareDecimal(terms.withdrawal_minimum,"0")>0 && <>{t("最低提现额度")} <Money value={terms.withdrawal_minimum}/></>}>
        <AmountInput unit="ATG" value={quantity} onChange={e=>{reset();setQuantity(e.target.value);}}/>
      </ATGField>
      {!transfer && <ATGField label="收款信息"><textarea required autoComplete="off" className={fieldClass} maxLength={1000} rows={3} value={destination} onChange={e=>{reset();setDestination(e.target.value);}}/></ATGField>}
    </fieldset>
    {quote.result && <dl><Conversion value={quote.result}/><Pair label="预计到账"><Money value={quote.result.amount} unit={quote.result.currency} exact/></Pair>
      {expired ? <Notice>{t("报价已过期，请重新报价。")}</Notice>: <Pair label="报价有效至"><When value={quote.result.valid_until}/></Pair>}
    </dl>}
    {confirm && <Notice>{t("确认转入")} <Money value={quantity} exact/>?</Notice>}
    {!!(quote.error || save.error) && <ErrorPanel compact error={quote.error||save.error}/>}
    {save.result && <Done message={transfer?"已转入调用余额":"提现申请已提交"}/>}
    <Button disabled={save.busy || quote.busy || !quantity}>{save.unresolved?t("重试本次操作"):transfer? (confirm?t("确认转入"):t("核对数量")) : preview?t("确认提现"):t("查看报价")}</Button>
  </form></Card>;
}
