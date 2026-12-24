"use client";
import { z } from "zod";
import { QRCodeSVG } from "qrcode.react";
import Link from "next/link";
import { useEffect,useState } from "react";
import { hashKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { request,newActionKey,APIError } from "@/lib/api-client";
import { useProduct } from "./context";
import { resourceViewerKey } from "./resource-page-query";
import { ArrowRight, Clock3, ListFilter, RotateCw } from "lucide-react";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { useSearchParams } from "next/navigation";
import { setListQuery } from "./list-location";
import { KVoucherCollector, PolicyLinks, TelegramSupport } from "@/components/legal/links";
import { GKashButton, KVAmounts } from "./kvoucher";
import { HistoricalOrders } from "./atg-history";
import { OrderSchema, PreviewSchema, TermsSchema, checkoutUSDT, percent, saleStatus, usdtNetwork, type Terms, type Order } from "@/lib/atg";
import { ATGField, ATGPage, AmountInput, Pair, QuoteDetails, Segments, fieldClass, me, saleLabels, useATG, useCredits } from "./atg-ui";
import { CustomerDrawer } from "./customer-drawer";
import { useCustomerRecord } from "./customer-records";
import { CopyButton, useOrderDeadlineClock } from "./customer-ui";
import { Empty, ErrorPanel, Heading, Loading, Money, Notice, Status, When, useCommand } from "./shared";

export function BuyATG() {
  const { t } = useI18n();
  const [record,setRecord]=useCustomerRecord();
  const [latest,setLatest]=useState<Order>();
  const terms = useATG(me+"/terms", TermsSchema);
  const balance = useCredits();
  return <>
    <Heading title={t("购买 ATG")} description={t("1 USD = 100 ATG，按下单时的汇率结算。")} actions={<Button variant="outline" asChild><Link href="/workspace/orders">{t("购买记录")}<ArrowRight/></Link></Button>}/>
    {terms.isPending ? <Loading/> : terms.isError ? <ErrorPanel error={terms.error} retry={terms.refetch}/> :
      <div className="grid items-start gap-5 lg:grid-cols-[minmax(0,1.5fr)_minmax(260px,1fr)]">
        {terms.data.open && terms.data.methods.length ? <BuyForm key={JSON.stringify(terms.data.methods)} terms={terms.data} opened={order=>{setLatest(order); setRecord(order.id);}}/> :
          <Card><Empty title={t(terms.data.methods.length?"暂未开放购买":"暂无可用的付款方式")}>{t("已到账的 ATG 仍可正常使用。")}</Empty></Card>}
        <div className="space-y-4">
          <Card className="th-balance-card">
            <p className="text-sm text-ink-secondary">{t("当前可用服务额度")}</p>
            {balance.data ? <p className="my-3 text-2xl font-semibold"><Money value={balance.data.customer_atg.available}/></p> :
              balance.isError && <ErrorPanel error={balance.error} retry={balance.refetch}/>}
            <Link href="/workspace/credit-sources" className="text-sm font-medium text-brand-emphasis">{t("额度来源")} →</Link>
          </Card>
          {terms.data.tiers.length > 0 && terms.data.open && <Card><h2 className="mb-3 font-semibold">{t("阶梯折扣")}</h2>
            <p className="mb-2 text-sm leading-6 text-ink-secondary">{t("单笔购买分段计价，只有超过门槛的部分才享受对应折扣。")}</p>
            <dl className="divide-y divide-hairline">
              {terms.data.tiers.map(tier=><Pair key={tier.after_atg} label={t("超过 {amount} ATG",{amount:tier.after_atg})}>{t("按 {rate}% 计价",{rate:percent(tier.rate)})}</Pair>)}
            </dl>
          </Card>}
        </div>
      </div>}
    {record && <CustomerOrderDrawer id={record} original={record===latest?.id?latest:undefined} close={()=>setRecord()}/>}
  </>;
}

function BuyForm({terms,opened}: {terms:Terms;opened:(order:Order)=>void}) {
  const { t } = useI18n();
  const [unit, setUnit] = useState<"quantity"|"amount">("quantity");
  const [amount, setAmount] = useState("");
  const [methodID,setMethodID]=useState(terms.methods[0].id);
  const method=terms.methods.find(m=>m.id===methodID) ?? terms.methods[0];
  const chain=usdtNetwork(method.provider);
  const [currency, setCurrency] = useState(method.currencies[0]);
  const [suggested]=useState(()=>typeof window==="undefined"?null:new URLSearchParams(window.location.search).get("campaign_id"));
  const [campaign,setCampaign]=useState(()=>terms.offers.find(item=>item.id===suggested)?.id||"");
  const body=JSON.stringify({method_id:method.id,currency,[unit]:amount,campaign_id:campaign});
  const [ready,setReady]=useState("");
  const valid=/^(0|[1-9][0-9]{0,19})(\.[0-9]{1,18})?$/.test(amount)&&/[1-9]/.test(amount);
  useEffect(()=>{
    if(!valid)return;
    const timer=setTimeout(()=>setReady(body),380);
    return ()=>clearTimeout(timer);
  },[body,valid]);
  const preview=useQuery({
    queryKey:["checkout",resourceViewerKey(useProduct().session),body],enabled:valid&&body===ready,
    retry:false,refetchOnWindowFocus:false,gcTime:0,
    queryFn:({signal})=>request(me+"/quote",PreviewSchema,{method:"POST",actionKey:newActionKey(),body:JSON.parse(body),signal}),
  });
  const accept = useCommand(me+"/orders", OrderSchema);
  const locked = accept.busy || accept.unresolved;
  const quote = valid && body===ready ? preview.data : undefined;
  const now = useOrderDeadlineClock([quote?.valid_until]);
  const expired = quote && (now >= Date.parse(quote.valid_until) || (accept.error instanceof APIError && accept.error.code==="quote_expired"));
  function change() { setReady(""); accept.reset(); }
  async function submit() {
    const next = await accept.run({token:quote?.token});
    if (next) { opened(next); change(); setAmount(""); setCampaign(""); }
  }
  return <Card className="min-w-0">
    <form className="space-y-5" onSubmit={e=>{e.preventDefault(); if (!locked&&valid) { if(body!==ready)setReady(body);else if(!preview.isFetching){accept.reset();void preview.refetch();} }}}>
      <fieldset className="grid min-w-0 gap-5" disabled={locked}>
        <Segments choices={[["quantity","按 ATG 数量"],["amount","按付款金额"]]} value={unit} change={v=>{ if (unit !== v) { change(); setAmount(""); setUnit(v); } }}/>
        <ATGField label="付款方式"><select className={fieldClass} value={method.id} onChange={e=>{
          const next=terms.methods.find(m=>m.id===e.target.value);
          if(next){change();setMethodID(next.id);if(!next.currencies.includes(currency))setCurrency(next.currencies[0]);}
        }}>{terms.methods.map(m=><option key={m.id} value={m.id}>{m.name} · {usdtNetwork(m.provider)?.network || m.currencies.join(" / ")}</option>)}</select></ATGField>
        <div className="grid grid-cols-[minmax(0,1fr)_minmax(100px,0.45fr)] gap-3">
          <ATGField label={unit==="quantity"?"购买数量":"付款金额"}><AmountInput unit={unit==="quantity"?"ATG":currency} value={amount} placeholder="0" onChange={e=>{change();setAmount(e.target.value);}}/></ATGField>
          <ATGField label="付款币种"><select className={fieldClass} value={currency} onChange={e=>{change();setCurrency(e.target.value);}}>{method.currencies.map(c=><option key={c}>{c}</option>)}</select></ATGField>
        </div>
        {method.provider==="kvoucher"&&<div><KVoucherCollector/><p className="text-sm leading-6 text-ink-secondary">{t("最低 1 MYR。GKash 可能另收手续费，手续费不兑换为 ATG。")}</p></div>}
        {chain && <p className="text-sm leading-6 text-ink-secondary">{t("请先确认钱包支持转账到小数点后 6 位。系统会加上不足 0.01 USDT 的识别尾数，一并兑换为 ATG。")}</p>}
        {unit==="quantity"&&<div className="flex flex-wrap gap-2">{["100","1000","10000","50000"].map(v=>
          <Button key={v} type="button" size="sm" aria-pressed={amount===v} variant={amount===v?"default":"outline"} onClick={()=>{if(amount!==v){change();setAmount(v);}}}>{v} ATG</Button>)}</div>}
        {suggested && !terms.offers.some(item=>item.id===suggested) && <Notice>{t("链接中的活动当前不可参加。请核对折扣和应付金额后再下单。")}</Notice>}
        {terms.offers.length>0 && <ATGField label="推广活动"><select className={fieldClass} value={campaign} onChange={e=>{change();setCampaign(e.target.value);}}>
          <option value="">{t("不参加活动")}</option>
          {terms.offers.map(o=><option value={o.id} key={o.id}>{o.name} · −{percent(o.concession)}%</option>)}
        </select></ATGField>}
        {(!quote || expired && !accept.unresolved) && <Button type="submit" disabled={!valid||preview.isFetching}>{preview.isFetching?t("正在计算"):quote?t("重新报价"):t("查看报价")}<ArrowRight/></Button>}
      </fieldset>
      {!!preview.error && <ErrorPanel compact error={preview.error}/>}
    </form>
    {quote && <div className="mt-5 border-t border-hairline pt-2" aria-live="polite">
      <QuoteDetails quote={quote}/>
      <p className="mb-3 mt-1 flex items-center gap-2 text-xs text-ink-mute"><Clock3 size={14}/>{expired?t("报价已过期，请重新报价。"):t("报价有效至")}{!expired && <When value={quote.valid_until} seconds/>}</p>
      <p className="mb-4 text-sm leading-6 text-ink-secondary">{t("下单后请在 15 分钟内完成付款。ATG 到账后永久有效，不支持退款。")}</p>
      <PolicyLinks checkout/>
      {!!accept.error && <ErrorPanel compact error={accept.error}/>}
      {(!expired || accept.unresolved) && <Button className="w-full" disabled={accept.busy||preview.isFetching} onClick={submit}>{accept.unresolved?t("重试本次操作"):t("确认下单")}</Button>}
    </div>}
  </Card>;
}

export function CustomerOrders() {
  const { t } = useI18n();
  const [record, setRecord] = useCustomerRecord();
  const filter=useSearchParams()?.get("status")||"";
  return <>
    <Heading title={t("购买记录")} actions={<Button asChild><Link href="/workspace/buy">{t("购买 ATG")}</Link></Button>}/>
    <Card>
      <label className="mb-4 flex w-fit items-center gap-2 text-sm"><ListFilter className="shrink-0" size={16}/>{t("状态")}
        <select className={fieldClass+" w-auto"} value={filter} onChange={e=>setListQuery({status:e.target.value,orders_page:"",history_page:"",old_order:""})}>
          <option value="">{t("全部")}</option>{Object.entries(saleLabels).map(([k,v])=><option key={k} value={k}>{t(v)}</option>)}
          <option value="history">{t("历史订单")}</option>
        </select>
      </label>
      {filter==="history" ? <HistoricalOrders base={me}/> : <ATGPage path={me+"/orders?status="+filter} schema={OrderSchema}>{rows=><OrderList orders={rows} view={setRecord}/>}</ATGPage>}
    </Card>
    {record && <CustomerOrderDrawer id={record} close={()=>setRecord()}/>}
  </>;
}

function OrderList({orders,view}:{orders:Order[];view:(id:string)=>void}) {
  const {t}=useI18n();
  const now = useOrderDeadlineClock(orders.flatMap(o=>[o.status==="pending"?o.expires_at:null,o.verification_until]));
  if (!orders.length) return <Empty/>;
  return <div className="divide-y divide-hairline">
    {orders.map(o=><button key={o.id} onClick={()=>view(o.id)} className="grid w-full grid-cols-2 items-center gap-3 py-4 text-left text-sm hover:text-brand-emphasis sm:grid-cols-[minmax(120px,1.7fr)_1fr_1fr_1fr_auto]">
      <span className="min-w-0"><When value={o.created_at}/><span className="mt-1 block truncate font-mono text-xs text-ink-mute">{o.id}</span></span>
      <span className="text-right font-semibold sm:text-left"><Money value={o.quantity}/></span>
      <Money value={o.amount} unit={o.currency} exact={o.currency==="USDT"}/>
      <span className="text-right sm:text-left"><OrderState o={o} now={now}/></span>
      <span className="hidden items-center gap-2 text-brand-emphasis sm:flex">{t("详情")}<ArrowRight size={14}/></span>
    </button>)}
  </div>;
}

function checkingDeposit(o:Order,now:number) {
  return !!o.verification_until && !o.completed_at && !o.has_exception && o.payment_status==="unpaid" &&
    saleStatus(o,now)==="expired" && now < Date.parse(o.verification_until);
}

function OrderState({o,now}:{o:Order;now:number}) {
  const {t}=useI18n();
  if(o.delivery_status==="supplemented")return <span className="text-success">{t("已补交付")}</span>;
  if(!o.completed_at&&o.has_exception)return <span>{t("异常收款")}</span>;
  if(!o.completed_at&&o.payment_status!=="paid"&&saleStatus(o,now)==="pending"&&o.kvoucher&&o.kvoucher.state!=="pending")return <span>{t("核实付款中")}</span>;
  if(!o.completed_at&&o.payment_status==="paid")return <span>{t("交付中")}</span>;
  if(checkingDeposit(o,now))return <span>{t("核对到账中")}</span>;
  return <Status value={saleStatus(o,now)} labels={saleLabels}/>;
}

function DepositInstructions({order}:{order:Order}) {
  const {t}=useI18n();
  const chain=usdtNetwork(order.quote?.provider);
  if(!chain || !order.address)return null;
  const amount=checkoutUSDT(order.amount);
  return <section className="my-4 space-y-4 rounded-control border border-hairline p-4 text-sm">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <h3 className="font-semibold">{chain.network}</h3>
      <span className="text-xs text-ink-secondary">{t("付款期限")} <When value={order.expires_at} seconds/></span>
    </div>
    <div className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-brand-soft p-3">
      <div className="min-w-0">
        <p className="mb-1 text-xs text-ink-secondary">{t("收款方需到账")}</p>
        <strong dir="ltr" className="select-all break-all font-mono text-xl tabular-nums">{amount} USDT</strong>
      </div>
      <CopyButton label="复制金额" value={amount}/>
    </div>
    <div className="flex flex-wrap items-center gap-4">
      <QRCodeSVG value={order.address} size={152} level="M" marginSize={4} title={t("收款地址二维码")} className="mx-auto shrink-0 rounded-control"/>
      <div className="min-w-0 flex-1 basis-44 space-y-2">
        <p className="text-xs text-ink-secondary">{t("收款地址")}</p>
        <code dir="ltr" className="block select-all break-all leading-6">{order.address}</code>
        <CopyButton label="复制地址" value={order.address}/>
      </div>
    </div>
    <p className="leading-6">{t("仅使用 {network} 网络转入 USDT。二维码只含地址，请保留全部 6 位小数，单笔足额到账，手续费另付。",{network:chain.network})}</p>
    <p className="leading-5 text-ink-secondary">{t("请在下单后 15 分钟内完成付款。")}{t("支付成功后自动到账，请勿重复付款。")}</p>
  </section>;
}

function CustomerOrderDrawer({id, original, close}:{id:string; original?:Order; close:()=>void}) {
  const {t}=useI18n();
  const cache=useQueryClient();
  const viewer=resourceViewerKey(useProduct().session);
  const owner=hashKey(viewer);
  const path=me+"/orders?order_id="+encodeURIComponent(id);
  const data=useQuery({
    queryKey:["atg",path,viewer],
    queryFn:({signal})=>request(path,z.object({items:z.array(OrderSchema)}).transform(page=>page.items[0] ?? null),{signal}),
    staleTime:0,gcTime:0,
    refetchOnWindowFocus:query=>!query.state.data?.completed_at,
    refetchInterval:query=>{
      const current=query.state.data;
      if(!current || current.has_exception || current.completed_at)return false;
      if(current.verification_until && saleStatus(current,Date.now())==="expired" &&
        Date.now()<Date.parse(current.verification_until)+120000)return 30000;
      if(saleStatus(current,Date.now())!=="pending")return false;
      if(current.quote?.provider==="kvoucher"&&!current.kvoucher?.generation)return false;
      if(current.payment_status!=="paid"&&(!current.quote||current.quote.provider==="offline"))return false;
      return 8000;
    },
  });
  const stop = useCommand(me+"/orders/"+encodeURIComponent(id)+"/close", OrderSchema);
  const [confirm,setConfirm]=useState(false);
  const [paying,setPaying]=useState(false);
  const o = data.data && data.data.status!=="pending" ? data.data : stop.result ?? data.data ?? original;
  const now = useOrderDeadlineClock([o?.expires_at,o?.verification_until]);
  const status = o && saleStatus(o,now);
  const unpaid=o?.payment_status==="unpaid" && !o.has_exception && status==="pending";
  useEffect(()=>{
    if(!o?.completed_at)return;
    // A callback can deliver in another tab. Refresh the wallet and any
    // list that still shows the old order, never the detail itself.
    void cache.invalidateQueries({predicate:({queryKey:k})=>
      (k[0]==="credits" || k[0]==="referrals") && Array.isArray(k[1]) && hashKey(k[1])===owner ||
      k[0]==="atg" && Array.isArray(k[2]) && hashKey(k[2])===owner && String(k[1]).startsWith(me+"/orders?status=")
    },{cancelRefetch:false});
  },[cache,owner,o?.completed_at]);
  return <CustomerDrawer title={t("订单详情")} close={close} blocked={stop.busy||paying}>
    {!!data.error && <ErrorPanel error={data.error} retry={data.refetch}/>}
    {o && status ? <>
      <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
        <OrderState o={o} now={now}/>
        <Button variant="outline" size="sm" disabled={data.isFetching || stop.busy} onClick={()=>void data.refetch()}><RotateCw/>{t("刷新状态")}</Button>
      </div>
      <dl><Pair label="订单编号"><span className="font-mono text-xs">{id}</span><CopyButton iconOnly value={id}/></Pair><Pair label="创建时间"><When value={o.created_at}/></Pair>
        {o.paid_at && <Pair label={o.kvoucher?"渠道核实时间":"实际付款时间"}><When value={o.paid_at} seconds/></Pair>}
        {o.completed_at && <Pair label="到账时间"><When value={o.completed_at}/></Pair>}
      </dl>
      {o.delivery_status==="supplemented"&&<Notice>{t("原订单已关闭，已按原条件补交付。")}</Notice>}
      {!o.completed_at&&(o.has_exception||o.payment_status==="paid")&&<Notice>{t(o.has_exception||status!=="pending"?"已收到款项，正在核实，请勿重复付款。":"已确认收款，正在交付 ATG，请勿重复付款。")}</Notice>}
      {unpaid && usdtNetwork(o.quote?.provider) && <DepositInstructions order={o}/>}
      {o.quote?.provider==="kvoucher"&&<KVoucherCollector/>}
      {unpaid && o.quote?.provider==="kvoucher"&&<GKashButton order={o} refresh={data.refetch} disabled={stop.busy||confirm} onBusy={setPaying}/>}
      {unpaid && o.quote?.provider!=="kvoucher" && !usdtNetwork(o.quote?.provider) && <div className="my-4 rounded-control bg-brand-soft p-4 text-sm leading-6">
        <h3 className="font-semibold">{t("付款说明")}</h3><p className="my-2 whitespace-pre-wrap break-words">{o.instructions}</p>
        <p className="font-semibold">{t("请在下单后 15 分钟内完成付款。")}</p>
        <p>{t("付款期限")} <When value={o.expires_at} seconds/></p>
        <p>{t(o.quote?.provider==="offline"?"已转账请勿重复付款，等待经营方确认到账。":"支付成功后自动到账，请勿重复付款。")}</p>
      </div>}
      {o.quote && <QuoteDetails quote={o.quote}/>}
      <KVAmounts order={o}/>
      <div className="mt-4 text-sm"><TelegramSupport/></div>
      <div className="mt-6 space-y-3">
        {unpaid && !paying && (!o.kvoucher||o.kvoucher.state==="pending") && (confirm ? <>
          <Notice>{t("仅在尚未付款时关闭订单。已付款请联系经营方。")}</Notice>
          <div className="flex gap-2"><Button variant="destructive" disabled={stop.busy} onClick={()=>void stop.run({})}>{t("确认未付款，关闭订单")}</Button>
            <Button variant="outline" onClick={()=>setConfirm(false)}>{t("返回")}</Button></div>
        </> : <Button variant="outline" onClick={()=>setConfirm(true)}>{t("关闭未付款订单")}</Button>)}
        {!!stop.error && <ErrorPanel error={stop.error}/>}
        {checkingDeposit(o,now) ? <Notice>{t("付款期限已过，请勿再转账。系统仍在核对到账，已付款请勿重复支付。")}</Notice> :
          !o.completed_at&&!o.has_exception&&o.payment_status==="unpaid"&&(status==="expired" || status==="closed") && <><Notice>{t("此订单已停止收款。如已转账，请联系经营方。")}</Notice><Button asChild><Link href="/workspace/buy">{t("重新购买")}</Link></Button></>}
      </div>
    </> : data.isPending ? <Loading/> : !data.error && <Empty title={t("订单不存在")}/>}
  </CustomerDrawer>;
}
