"use client";
import { type ReactNode,type InputHTMLAttributes } from "react";
import { useSearchParams } from "next/navigation";
import { setListQuery, useDrawerScroll } from "./list-location";
import { CustomerDrawer } from "./customer-drawer";
import { useQuery } from "@tanstack/react-query";
import { z } from "zod";
import { ChevronLeft,ChevronRight } from "lucide-react";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { request } from "@/lib/api-client";
import { subtractDecimal } from "@/lib/decimal";
import { percent,type Quote,type TrialSchema } from "@/lib/atg";
import { ReferralSchema } from "@/lib/contracts";
import { creditsQuery,resourceViewerKey } from "./resource-page-query";
import { useProduct } from "./context";
import { CopyButton } from "./customer-ui";
import { ErrorPanel,Loading,Money,When } from "./shared";

export const me = "/api/v1/me/atg";
export const fieldClass = "w-full rounded-control border border-hairline bg-canvas-raised px-3 py-2.5 text-sm text-ink focus:border-brand min-h-11";
export function useCredits() {
  return useQuery(creditsQuery(useProduct().session));
}
export function useReferrals() {
  const {session}=useProduct();
  return useQuery({ queryKey: ["referrals",resourceViewerKey(session)], queryFn: ({signal}) => request("/api/v1/me/referrals", ReferralSchema, {signal}) });
}
export function useATG<T>(path: string, schema: z.ZodType<T>, enabled = true) {
  const { session } = useProduct();
  const operator = path.startsWith("/api/v1/operators/") ? path.split("/")[4] : undefined;
  const identity=resourceViewerKey(session, session?.kind==="staff"?session.workspaces.find(w=>encodeURIComponent(w.operator.id)===operator):undefined);
  return useQuery({queryKey:["atg",path,identity], enabled,
    gcTime: path.endsWith("/destination") ? 0 : undefined,
    queryFn: ({signal}) => request(path, schema, {signal}) });
}

export function ATGPage<T>({ path, schema, children }: { path: string; schema: z.ZodType<T>; children: (rows:T[])=>ReactNode }) {
  return <PageBody key={path} path={path} schema={schema}>{children}</PageBody>;
}
function PageBody<T>({path, schema, children}: { path:string; schema:z.ZodType<T>; children:(rows:T[])=>ReactNode }) {
  const { t } = useI18n();
  const key=path.split("?")[0].split("/").at(-1)+"_page";
  const index=Number(useSearchParams()?.get(key));
  const offset=Number.isInteger(index)&&index>0&&index<=33333?index*30:0;
  const setOffset=(n:number)=>setListQuery({[key]:n>0?String(n/30):""});
  const page = useATG(path + (path.includes("?") ? "&" : "?") + "offset=" + offset, z.object({ items: z.array(schema), has_more: z.boolean() }));
  useDrawerScroll(!!page.data);
  if (page.isPending) return <Loading/>;
  if (page.isError) return <ErrorPanel error={page.error} retry={page.refetch}/>;
  return <>{children(page.data.items)}
    {(offset > 0 || page.data.has_more) && <div className="mt-4 flex items-center justify-end gap-2">
      <Button size="sm" variant="outline" disabled={offset === 0} onClick={()=>setOffset(offset-30)}><ChevronLeft/>{t("上一页")}</Button>
      <span className="px-2 text-sm tabular-nums">{offset/30+1}</span>
      <Button size="sm" variant="outline" disabled={!page.data.has_more} onClick={()=>setOffset(offset+30)}>{t("下一页")}<ChevronRight/></Button>
    </div>}</>;
}

export function ATGField({label, hint, children}: {label:string; hint?:ReactNode; children:ReactNode}) {
  const { t } = useI18n();
  return <label className="grid min-w-0 content-start gap-2 text-sm font-medium">{t(label)}{children}
    {hint && <span className="text-xs font-normal leading-5 text-ink-mute">{hint}</span>}</label>;
}
export function AmountInput({unit, ...props}: InputHTMLAttributes<HTMLInputElement> & {unit?: string}) {
  return <span className="relative block">
    <Input required autoComplete="off" inputMode="decimal" maxLength={39} pattern="(0|[1-9][0-9]{0,19})(\.[0-9]{1,18})?" {...props} className={unit ? "pr-16 font-mono tabular-nums" : "font-mono tabular-nums"}/>
    {unit && <span className="pointer-events-none absolute right-3 top-1/2 -translate-y-1/2 text-xs text-ink-mute">{unit}</span>}
  </span>;
}
export function RecordID({value}: {value:string}) {
  return <span className="inline-flex max-w-full items-center gap-1"><code title={value} className="truncate text-xs">{value.slice(0,8)}…</code><CopyButton iconOnly value={value}/></span>;
}
export function Pair({label, children}: {label:string; children:ReactNode}) {
  const { t } = useI18n();
  return <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1 py-2 text-sm">
    <dt className="text-ink-secondary">{t(label)}</dt>
    <dd className="min-w-0 break-words text-right font-medium tabular-nums [overflow-wrap:anywhere]">{children}</dd>
  </div>;
}

export function Conversion({value}:{value:{rate:string; currency:string; rate_date:string;rate_source?:string;fetched_at?:string|null;quoted_at?:string|null}}) {
  if (value.currency === "USD" || value.currency === "ATG") return null;
  if (value.currency === "USDT") return <Pair label="汇率">1 USDT = 1 USD</Pair>;
  const reference = value.rate_source === "Frankfurter" || (!value.rate_source && !value.quoted_at);
  // A reference date is a calendar day, not midnight in the viewer's timezone.
  const day = value.rate_date.slice(0, 10);
  return <Pair label={reference ? "参考汇率" : "汇率"}>
    1 USD = {value.rate} {value.currency}
    <span className="ml-2 text-xs text-ink-mute">{value.rate_source} {reference
      ? <time dateTime={day}>{day}</time>
      : <When value={value.quoted_at||value.rate_date} seconds/>}</span>
  </Pair>;
}
export function QuoteDetails({quote}:{quote:Quote|z.infer<typeof TrialSchema>}) {
  const { t } = useI18n();
  return <dl className="divide-y divide-hairline">
    {"method_name" in quote&&<Pair label="付款方式">{quote.method_name}</Pair>}
    {quote.segments.length > 1 && <div className="space-y-2 py-3 text-sm">
      {quote.segments.map((s,i)=><div key={i} className="flex flex-wrap justify-between gap-1">
        <dt className="text-ink-secondary"><Money value={s.quantity}/> × {percent(s.rate)}%</dt>
        <dd><Money value={s.subtotal}/></dd>
      </div>)}
    </div>}
    {"campaign_name" in quote&&quote.campaign_name && <Pair label="活动让利">{quote.campaign_name} · −{percent(quote.concession)}%</Pair>}
    <Conversion value={quote}/>
    {"match_increment" in quote && quote.match_increment && <>
      {quote.requested_quantity && <Pair label="所选 ATG 数量"><Money value={quote.requested_quantity} exact/></Pair>}
      <Pair label="基础付款金额"><Money value={quote.base_amount ?? subtractDecimal(quote.amount,quote.match_increment)} unit="USDT" exact/></Pair>
      <Pair label="用于识别订单的金额"><Money value={quote.match_increment} unit="USDT" exact/></Pair>
    </>}
    <Pair label="有偿购买价值"><Money value={quote.paid_atg} exact/></Pair>
    <Pair label="到账额度"><span className="text-lg font-semibold text-brand-emphasis"><Money value={quote.quantity} exact/></span></Pair>
    <Pair label={t("provider" in quote&&quote.provider==="kvoucher"?"购买金额（不含手续费）":"应付金额")}><span className="text-xl font-semibold"><Money value={quote.amount} unit={quote.currency} exact/></span></Pair>
  </dl>;
}

export function Segments<K extends string>({choices, value, change}: {choices: readonly (readonly [K,string])[]; value: K; change:(key:K)=>void}) {
  const { t } = useI18n();
  return <div className="inline-flex max-w-full flex-wrap gap-1 rounded-control bg-canvas p-1">
    {choices.map(([k, label])=><button type="button" key={k} aria-pressed={value===k} onClick={()=>change(k)}
      className={"min-h-9 rounded-control px-3 text-sm font-medium transition-colors "+(k===value?"bg-canvas-raised text-brand-emphasis shadow-sm":"text-ink-secondary hover:text-ink")}>{t(label)}</button>)}
  </div>;
}

export const paymentLabels = {unpaid:"未确认收款", confirming:"链上确认中", paid:"已确认收款", exception:"异常收款"};
export const deliveryLabels = {waiting:"待收款", processing:"交付中", delivered:"已到账", supplemented:"已补交付", closed:"已关闭"};
export const saleLabels = {pending:"待付款", completed:"已到账", closed:"已关闭", expired:"已过期"};
export const payoutLabels = {pending:"待办理", converted:"已转入调用余额", paid:"已付款", declined:"已拒绝"};

export function Done({message="已保存"}:{message?:string}) {
  const { t } = useI18n();
  return <p role="status" className="text-sm font-medium text-success">{t(message)}</p>;
}

export function ATGRecord<T extends {id:string}>({path,id,schema,close,children,param="id"}:{
  path:string;id:string;schema:z.ZodType<T>;close:()=>void;children:(r:T)=>ReactNode;param?:string;
}){
  const {t}=useI18n();
  const query=useATG(path+"?"+new URLSearchParams({[param]:id}),z.object({items:z.array(schema)}));
  const row=query.data?.items.find(v=>v.id===id);
  if(row)return children(row);
  return <CustomerDrawer title={t("详情")} close={close}>
    {query.isPending?<Loading/>:query.isError?<ErrorPanel error={query.error} retry={query.refetch}/>:<p>{t("未找到记录")}</p>}
  </CustomerDrawer>;
}
