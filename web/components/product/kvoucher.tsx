"use client";
import { useRef, useState } from "react";
import { ExternalLink, ShieldCheck } from "lucide-react";
import { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { newActionKey, request } from "@/lib/api-client";
import { SettingsSchema, type Order } from "@/lib/atg";
import { Decimal } from "@/lib/contracts";
import { ATGField, Pair, me } from "./atg-ui";
import { ErrorPanel, Money, Notice, When } from "./shared";

export function KVoucherSetup({path, version, connected, dirty, refresh}:{
  path:string; version:number; connected:boolean; dirty:boolean; refresh:()=>Promise<unknown>;
}) {
  const {t}=useI18n();
  const [busy,setBusy]=useState(false);
  const [error,setError]=useState<unknown>();
  async function connect(form:HTMLFormElement) {
    if(busy||dirty)return;
    const values=new FormData(form);
    setBusy(true);
    setError(undefined);
    try {
      await request(path,SettingsSchema,{method:"POST",actionKey:newActionKey(),timeoutMs:30000,body:{
        api_key:String(values.get("api_key")).trim(),api_secret:String(values.get("api_secret")).trim(),version
      }});
      form.reset();
      await refresh();
    } catch(e){setError(e);}
    finally {setBusy(false);}
  }
  return <details className="mt-5 rounded-control border border-hairline bg-canvas-raised px-5 py-4">
    <summary className="cursor-pointer text-sm font-semibold">{connected?t("更新 KVoucher 商户密钥"):t("接入 KVoucher 在线收款")}</summary>
    <form autoComplete="off" onSubmit={e=>{e.preventDefault();void connect(e.currentTarget);}} className="mt-4 space-y-4">
      <p className="text-sm leading-6 text-ink-secondary">{t("使用同一商户的完整权限密钥。核验成功后自动登记签名回调并启用 MYR 收款，不改变提现币种。")}</p>
      {dirty&&<Notice>{t("请先保存上方的销售设置。")}</Notice>}
      <fieldset disabled={busy||dirty} className="grid min-w-0 gap-4 sm:grid-cols-2">
        <ATGField label="KVoucher API Key"><Input name="api_key" required type="password" autoComplete="new-password" spellCheck={false} maxLength={512}/></ATGField>
        <ATGField label="KVoucher API Secret"><Input name="api_secret" required type="password" autoComplete="new-password" spellCheck={false} maxLength={1024}/></ATGField>
        <Button className="w-fit" type="submit"><ShieldCheck/>{t(busy?"正在核验商户…":"核验并启用收款")}</Button>
      </fieldset>
      {!!error&&<ErrorPanel compact error={error}/>}
    </form>
  </details>;
}

const signedForm=z.object({
  order_id:z.string(),generation:z.number().int(),gross:Decimal,expires_at:z.string(),
  action:z.string().url(),fields:z.record(z.string(),z.string()),
});

// Only a window handle survives a render. Never cache a signed form, even in
// session storage. A page reload must consult the original channel order.
const windows=new Map<string,Window>();
function active(id:string) {
  const handle=windows.get(id);
  try {if(handle&&!handle.closed)return handle;}catch{/* opener isolation */}
  windows.delete(id);
}
function postForm(tab:Window,form:z.infer<typeof signedForm>){
  const url=new URL(form.action);
  if(!["https://api.gkash.my","https://api.pay.asia","https://api-staging.pay.asia"].includes(url.origin)||
    url.username||url.password||url.search||url.hash||url.pathname.toLowerCase()!=="/api/paymentform.aspx")throw new Error("invalid target");
  const doc=tab.document;
  const el=doc.createElement("form");
  el.method="POST";
  el.action=form.action;
  for(const [key,value] of Object.entries(form.fields)) {
    const input=doc.createElement("input");
    input.type="hidden";
    input.name=key;
    input.value=value;
    el.append(input);
  }
  doc.body.append(el);
  HTMLFormElement.prototype.submit.call(el);
}

export function KVAmounts({order}:{order:Order}) {
  const kv=order.kvoucher;
  if(!kv)return null;
  return <dl className="divide-y divide-hairline">
    {kv.order_no&&<Pair label="KVoucher 订单号">{kv.order_no}</Pair>}
    {kv.generation>0&&<>
      {order.payer_fee!==undefined&&<Pair label="付款方手续费"><Money value={order.payer_fee} unit="MYR" exact/></Pair>}
      <Pair label="含费支付总额"><Money value={kv.gross} unit="MYR" exact/></Pair>
    </>}
  </dl>;
}

export function GKashButton({order,refresh,disabled,onBusy}:{
  order:Order;refresh:()=>Promise<unknown>;disabled:boolean;onBusy:(busy:boolean)=>void;
}) {
  const {t}=useI18n();
  const opening=useRef(false);
  const [busy,setBusy]=useState(false);
  const [error,setError]=useState<unknown>();
  const [message,setMessage]=useState("");
  const current=order.kvoucher?.generation??0;
  async function open() {
    if(disabled||opening.current||Date.now()>=Date.parse(order.expires_at))return;
    setError(undefined);setMessage("");
    for(const id of windows.keys())active(id);
    const old=active(order.id);
    if(old){try{old.focus();return;}catch{windows.delete(order.id);}}
    let tab:Window|null=null;
    try {
      tab=window.open("about:blank","_blank");
      if(!tab)throw new Error("blocked");
      tab.opener=null;
      tab.document.title="GKash";
      tab.document.body.textContent=t("正在打开 GKash 付款页…");
    }catch{
      tab?.close();
      setMessage("请允许此网站打开弹出窗口，再从原订单继续付款。");
      return;
    }
    opening.current=true;setBusy(true);onBusy(true);
    try {
      const form=await request(me+"/orders/"+encodeURIComponent(order.id)+"/gkash",signedForm,{
        method:"POST",body:{generation:current},actionKey:newActionKey(),timeoutMs:32000
      });
      if(form.order_id!==order.id||form.generation!==current+1||tab.closed||
        !(Date.now()<Math.min(Date.parse(order.expires_at),Date.parse(form.expires_at)))) {
        setMessage("请刷新原订单核实付款状态。已付款请勿重复支付。");
        return;
      }
      postForm(tab,form);
      windows.set(order.id,tab);
    }catch(e){setError(e);}
    finally{
      if(windows.get(order.id)!==tab)tab.close();
      await refresh();
      opening.current=false;setBusy(false);onBusy(false);
    }
  }
  if(order.kvoucher&&order.kvoucher.state!=="pending")return <Notice>{t("渠道正在核实付款，请勿重复支付。")}</Notice>;
  return <div className="my-4 space-y-3 rounded-control bg-brand-soft p-4 text-sm leading-6">
    <p>{t("请在下单后 15 分钟内完成付款。")} {t("付款期限")} <When value={order.expires_at} seconds/></p>
    <p>{t("请在 GKash 确认含手续费的总额。付款后返回本页，系统将自动核实并发放 ATG。")}</p>
    {order.instructions&&<p className="whitespace-pre-wrap">{order.instructions}</p>}
    <Button disabled={disabled||busy} onClick={()=>void open()}>{t(busy?"正在打开 GKash 付款页…":current?"重新打开 GKash 付款":"前往 GKash 付款")}<ExternalLink/></Button>
    {message&&<p role="alert">{t(message)}</p>}
    {!!error&&<ErrorPanel compact error={error}/>}
  </div>;
}
