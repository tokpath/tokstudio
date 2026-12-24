"use client";
import { recordedPoolName, poolText } from "@/lib/pool-text";
import { useSearchParams } from "next/navigation";
import { useI18n } from "@/components/i18n";
import Link from "next/link";
import { useEffect, useId, useRef, useState, type FormEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { z } from "zod";
import { ArrowRight, Check, Copy, KeyRound } from "lucide-react";
import { APIError, request } from "@/lib/api-client";
import { KeySchema, KeySecretSchema, KeyRevealSchema, CommandResultSchema, Decimal, type APIKey, type KeyInput } from "@/lib/contracts";
import { useCredits } from "./atg-ui";
import { showRecord,hideRecord,setListQuery,useDrawerScroll } from "./list-location";
import { compareDecimal,subtractDecimal } from "@/lib/decimal";
import { defaultModelPoolID } from "@/lib/model-pool-contracts";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Card } from "@/components/ui/card";
import { AlertText, Empty, ErrorPanel, Heading, Loading, Money, Notice, Status, Table, When, useCommand } from "./shared";
import { ContextHelp, CopyButton, useCustomerPendingGuard } from "./customer-ui";
import { CustomerDrawer } from "./customer-drawer";
import { CustomerPoolPicker, CustomerPoolSummary } from "./customer-pool-picker";
import { customerKeyList, customerModelList, customerModelPools } from "./resource-page-query";
import { useProduct } from "./context";
import { FieldHelp } from "./field-help";
const budgetPeriods = { lifetime: "不限时累计", month: "自然月", quarter: "自然季", year: "自然年" };


const canChange=(key:APIKey)=>key.status==="active"||key.status==="disabled";

export function keyAvailable(key:APIKey,account?:string){
  if(key.status!=="active")return canChange(key)||key.status==="deleted"?"0":undefined;
  if(account===undefined)return undefined;
  const {limit_atg,spent_atg,held_atg}=key.budget;
  if(compareDecimal(account,"0")<=0)return "0";
  if(limit_atg===null)return account;
  const remaining=subtractDecimal(subtractDecimal(limit_atg,spent_atg),held_atg);
  return compareDecimal(remaining,"0")<0?"0":compareDecimal(remaining,account)<0?remaining:account;
}

export function CustomerKeys() {
  const { t, locale } = useI18n();
  const { session, context } = useProduct();
  const baseURL = session?.kind === "customer" ? session.brand.api_base_url : context?.brand.api_base_url;
  const params=useSearchParams();
  const [editor,setEditor]=useState<string|undefined>(()=>params?.get("create")==="1"?"new":params?.get("record")||undefined);
  useEffect(()=>{
    function restore(){
      const url=new URL(window.location.href);
      setEditor(url.searchParams.get("create")==="1"?"new":url.searchParams.get("record")||undefined);
    }
    window.addEventListener("popstate",restore);
    return ()=>window.removeEventListener("popstate",restore);
  },[]);
  const [acting, setActing] = useState<string>();
  const listHeading = useRef<HTMLDivElement>(null);
  const editorTrigger = useRef<HTMLButtonElement>(null);
  const data = useQuery(customerKeyList(session));
  const pools = useQuery(customerModelPools(session));
  const credits=useCredits();
  const keys=data.data?.items??[];
  useDrawerScroll(!!data.data);
  const editing=editor==="new"?null:keys.find(k=>k.id===editor&&canChange(k));
  const poolNames = new Map(pools.data?.items.map(pool => [pool.id, poolText(pool, locale).name]));
  function openEditor(key: APIKey | null, trigger: HTMLButtonElement) {
    editorTrigger.current = trigger;
    setEditor(key?.id||"new");
    showRecord(key?.id||"new");
  }
  function closeEditor(){
    setEditor(undefined);
    if(params?.get("create"))setListQuery({create:"",pool_id:"",record:"",model:""});
    else hideRecord();
  }
  return <><div ref={listHeading} tabIndex={-1}><Heading title="API Key" description={t("为应用创建访问凭据，按需设置预算和模型范围。")} actions={<Button disabled={editing !== undefined || !!acting} onClick={event => openEditor(null, event.currentTarget)}><KeyRound />{t("创建 Key")}</Button>} /></div>
    {!baseURL && <div className="mb-5"><Notice>{t("品牌 API 入口尚未配置，请联系经营方完成域名接入。")}</Notice></div>}
    <div className="mb-5 flex flex-wrap items-center justify-between gap-3 text-sm text-ink-secondary"><span className="inline-flex items-center gap-1.5">{t("所有 Key 使用同一个账号额度池")}<FieldHelp title={t("Key 预算如何生效")}><p>{t("例如：账号有 100 ATG，给某个 Key 设置每月 20 ATG 预算，该 Key 当月最多使用 20 ATG；创建时不会划走这 20 ATG，其他 Key 仍共享账号可用额度。")}</p><p>{t("调整预算、停用或重置密钥都不清零当前已用与预占。停用后不再受理新请求，已受理请求继续结算。")}</p></FieldHelp></span><Link href="/workspace/models" className="inline-flex items-center gap-2 text-brand-emphasis">{t("复制 Base URL 与接入代码")}<ArrowRight className="h-4 w-4" /></Link></div>
    {editor&&editing===undefined&&data.data&&<CustomerDrawer title={t("编辑 Key 配置")} close={closeEditor}><Notice>{t("未找到记录")}</Notice></CustomerDrawer>}
    {editing !== undefined && <KeyEditor key={editing?.id || "new"} existing={editing || undefined} initialPoolID={params?.get("pool_id")||undefined} close={closeEditor}
      initialModelIDs={params?.get("create") && params.get("model") ? [params.get("model")!] : undefined}
      drawerReturnFocus={() => editorTrigger.current?.isConnected ? editorTrigger.current : listHeading.current} />}
    {data.isPending ? <Loading /> : data.isError ? <ErrorPanel error={data.error} retry={() => void data.refetch()} /> : !data.data.items.length ? <Empty title={t("为第一个应用创建 Key")}><p>{t("完整密钥可以随时从列表复制。你可以随时停用、重置或调整预算。")}</p><Button className="mt-5" disabled={editing !== undefined} onClick={event => openEditor(null, event.currentTarget)}>{t("创建第一个 Key")}</Button></Empty> : <Card className="th-key-list">
      <Table rows={keys} getID={k=>k.id} columns={[
        {label:"名称",cell:k=><div className="min-w-32">
          <div className="flex flex-wrap items-center gap-2"><h2 className="max-w-52 break-all font-semibold">{k.name}</h2><Status value={k.status}/></div>
          <div className="mt-1 flex items-center gap-1 font-mono text-xs text-ink-mute"><span>{k.prefix}…</span>{canChange(k)&&<KeyCopy key={k.version} keyID={k.id}/>}</div>
        </div>},
        {label:"模型池与范围",cell:k=><div className="min-w-28 max-w-64 break-words">
          <div className="font-medium">{poolNames.get(k.pool_id||defaultModelPoolID)||recordedPoolName(k,locale)||"—"}</div>
          <details className="mt-1 text-xs text-ink-secondary">
            <summary className="cursor-pointer py-1">{k.model_ids===null?t("池内全部可用模型"):k.model_ids.length?t("已限定 {count} 个模型",{count:k.model_ids.length}):t("未允许任何模型")}</summary>
            {!!k.model_ids?.length&&<div className="break-all leading-6">{k.model_ids.join(", ")}</div>}
            <div>{k.rate_limit_rpm===null?t("不额外限频"):t("{value0} 次/分钟",{value0:k.rate_limit_rpm})} · {k.concurrency_limit===null?t("不额外限并发"):t("{value0} 并发",{value0:k.concurrency_limit})}</div>
            <div>{t("创建于")} <When value={k.created_at}/></div>
          </details>
        </div>},
        {label:"预算上限",align:"right",cell:k=><>
          {k.budget.limit_atg===null?t("不额外限额"):<Money value={k.budget.limit_atg}/>}
          {k.budget.limit_atg!==null&&<details className="mt-1 text-xs text-ink-secondary">
            <summary className="cursor-pointer py-1">{t(budgetPeriods[k.budget.period])}</summary>
            {k.budget.timezone}{k.budget.window_end&&<> {t("· 本窗口至")} <When value={k.budget.window_end}/></>}
          </details>}
        </>},
        {label:"已用",align:"right",cell:k=><>
          <Money value={k.budget.spent_atg}/>
          {compareDecimal(k.budget.overage_atg,"0")>0&&<div className="text-xs text-hold">{t("实际超额")} <Money value={k.budget.overage_atg}/></div>}
        </>},
        {label:"在途预占",align:"right",cell:k=><Money value={k.budget.held_atg}/>},
        {label:"当前可用",help:"取整户可用额度与当前预算剩余量的较小值。",align:"right",cell:k=>{
          const amount=keyAvailable(k,credits.data?.customer_atg.available);
          return amount===undefined?"—":<strong><Money value={amount}/></strong>;
        }},
        {label:"操作",align:"right",cell:k=>k.status==="deleted"?<span className="text-ink-mute">{t("密钥已永久失效，历史继续保留")}</span>:canChange(k)?
          <div className="min-w-36">
            <Button size="sm" variant="ghost" disabled={editing!==undefined||!!acting} onClick={e=>openEditor(k,e.currentTarget)}>{t("编辑配置")}</Button>
            <KeyActions apiKey={k} disabled={editing!==undefined||!!acting&&acting!==k.id} onActiveChange={setActing}/>
          </div>:<Button variant="outline" size="sm" onClick={()=>void data.refetch()} disabled={data.isFetching}>{t("状态待核实，刷新记录")}</Button>}
      ]}/>
    </Card>}
    {credits.isError&&<div className="flex flex-wrap items-center gap-2 text-sm text-ink-secondary">{t("暂时无法获取可用额度。")}<Button variant="outline" size="sm" onClick={()=>void credits.refetch()}>{t("重试")}</Button></div>}
    <div className="mt-6"><ContextHelp title={t("预算、重置和在途请求如何处理")}><p>{t("月、季、年预算按经营时区的自然周期重置；不限时累计预算不重置。预算重置不改变 ATG 余额。")}</p><p>{t("调整预算、停用或重置 Key 都不会清零已用和预占。停用后只结算已受理的请求。可在「使用记录」核对预占和实扣。")}</p><Link href="/workspace/requests" className="text-brand-emphasis underline">{t("查看请求与用量")}</Link></ContextHelp></div>
  </>;
}
export function KeyEditor({ item, existing = item, close, initialModelIDs, initialPoolID, onLockChange, drawerReturnFocus }: {
  item?: APIKey;
  existing?: APIKey;
  close: () => void;
  initialModelIDs?: string[];
  initialPoolID?: string;
  onLockChange?: (locked: boolean) => void;
  drawerReturnFocus?: () => HTMLElement | null;
}) {
  const { t } = useI18n();
  const { session } = useProduct();
  const budgetID = useId();
  const restrictions = useRef<HTMLDetailsElement>(null);
  const pools = useQuery(customerModelPools(session));
  const choices = pools.data?.items ?? [];
  const [chosenPoolID, setChosenPoolID] = useState(initialPoolID || "");
  const poolCandidate = choices.find(pool => pool.id === chosenPoolID) ?? (!chosenPoolID && choices.length === 1 ? choices[0] : undefined);
  const poolID = existing ? existing.pool_id || defaultModelPoolID : poolCandidate?.id;
  const selectedPool = choices.find(pool => pool.id === poolID);
  const [name, setName] = useState(existing?.name || "");
  const [allModels, setAllModels] = useState(existing ? existing.model_ids === null : initialModelIDs === undefined);
  const [selected, setSelected] = useState<string[]>(existing ? existing.model_ids ?? [] : initialModelIDs ?? []);
  const [limit, setLimit] = useState(existing?.budget.limit_atg || "");
  const [period, setPeriod] = useState<KeyInput["budget"]["period"]>(existing?.budget.period || "month");
  const [rpm, setRPM] = useState(existing?.rate_limit_rpm?.toString() || "");
  const [concurrency, setConcurrency] = useState(existing?.concurrency_limit?.toString() || "");
  const [validation, setValidation] = useState<string>();
  const models = useQuery({ ...customerModelList(session, { poolID }), enabled: !!poolID && !allModels });
  const canCreate = !!poolID && !pools.isError;
  const create = useCommand("/api/v1/me/keys", KeySecretSchema);
  const update = useCommand(`/api/v1/me/keys/${existing?.id || "new"}`, KeySchema, "PATCH");
  const command = existing ? update : create;
  const replay = useCompletedKeyCommand(command.error);
  const blockedNavigation = useCustomerPendingGuard(command.busy);
  useEffect(() => { onLockChange?.(command.busy || !!create.result); }, [command.busy, create.result, onLockChange]);
  useEffect(() => () => onLockChange?.(false), [onLockChange]);

  function counter(value: string) { return value ? z.coerce.number().int().positive().parse(value) : null; }

  function choosePool(id: string) {
    if (id === poolID) return;
    setChosenPoolID(id);
    setSelected([]);
    setValidation(undefined);
  }

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (command.unresolved) { await command.run(undefined); return; }
    if (!existing && !canCreate) return;
    setValidation(undefined);
    try {
      const body: KeyInput = {
        name: name.trim(), model_ids: allModels ? null : selected,
        budget: { limit_atg: limit ? Decimal.parse(limit) : null, period },
        rate_limit_rpm: counter(rpm), concurrency_limit: counter(concurrency),
      };
      if (!body.name) { setValidation("请为 Key 填写便于识别的名称。"); return; }
      if (existing) await update.run({ ...body, version: update.result?.version ?? existing.version });
      else await create.run({ ...body, pool_id: poolID });
    } catch {
      if (restrictions.current) restrictions.current.open = true;
      setValidation("请检查预算金额；请求和并发上限须为正整数，留空表示不额外限制。");
    }
  }

  const title = t(existing ? "编辑 Key 配置" : "创建新的 API Key");
  const showExistingRestrictions = existing && (existing.budget.limit_atg !== null || existing.budget.period !== "month" ||
    existing.model_ids !== null || existing.rate_limit_rpm !== null || existing.concurrency_limit !== null);
  const resultKey = create.result?.key;
  const resultParams = new URLSearchParams(resultKey ? { key_id: resultKey.id } : undefined);
  if (resultKey?.model_ids?.length === 1) resultParams.set("model", resultKey.model_ids[0]);

  const content = <>
    {!drawerReturnFocus && <div className="mb-5 flex items-center justify-between gap-3">
      <h2 className="text-lg font-semibold">{title}</h2>
      {!create.result && <Button variant="ghost" size="sm" onClick={close} disabled={command.busy}>{t("关闭")}</Button>}
    </div>}
    {create.result ? <>
      <Secret secret={create.result.secret} />
      <div className="mt-5 flex flex-wrap gap-3">
        <Button asChild><Link href={`/workspace/models?${resultParams}`} onClick={close}>{t("已保存密钥，查看接入指南")}<ArrowRight /></Link></Button>
        <Button variant="outline" onClick={close}>{t("关闭")}</Button>
      </div>
    </> : replay ? <div className="space-y-4">
      <Notice>{t("本次 Key 操作已完成。你可以复制当前密钥。")}</Notice>
      {replay.keyID && <KeyCopy keyID={replay.keyID} />}
      <Button variant="outline" onClick={close}>{t("返回 Key 列表")}</Button>
    </div> : <form className="space-y-5" onSubmit={event => void save(event)}>
      <fieldset disabled={command.busy || command.unresolved} className="space-y-5">
        {existing ? <div>
          <p className="mb-1 text-xs text-ink-mute">{t("模型池")}</p>
          <CustomerPoolSummary names={selectedPool?.names??existing.pool_names} name={existing.pool_name || selectedPool?.name || t("模型池暂不可用")} description={selectedPool?.description} descriptions={selectedPool?.descriptions} group_name={selectedPool?.group_name} group_names={selectedPool?.group_names} />
        </div> : pools.isPending ? <Loading /> : pools.isError ? <ErrorPanel error={pools.error} retry={() => void pools.refetch()} compact /> :
          !choices.length ? <Notice>{t("暂无可选择的模型池")}</Notice> : <>
            {chosenPoolID && !selectedPool && <Notice>{t("模型池暂不可用")}</Notice>}
            <CustomerPoolPicker pools={choices} selected={selectedPool} onChoose={choosePool} />
          </>}
        <label className="block text-sm">{t("名称")}
          <Input autoFocus={!drawerReturnFocus && !!poolID} value={name} onChange={event => setName(event.target.value)} required maxLength={80} placeholder={t("例如：生产应用、开发测试、个人 Agent")} className="mt-2" />
        </label>
        {!allModels && <div className="flex flex-wrap items-baseline gap-x-2 text-xs text-ink-secondary">
          <span>{t("访问范围")}</span>
          <span className="font-medium [overflow-wrap:anywhere]">{selected.length === 1 ? selected[0] :
            selected.length ? t("已限定 {count} 个模型", { count: selected.length }) : t("未允许任何模型")}</span>
        </div>}
        <details ref={restrictions} open={showExistingRestrictions ? true : undefined} className="rounded-control border border-hairline">
          <summary className="cursor-pointer rounded-control px-4 py-3 text-sm font-medium focus-visible:outline-brand">{t("预算与访问限制（可选）")}</summary>
          <div className="space-y-4 border-t border-hairline px-4 py-4">
            <div className="grid gap-4 sm:grid-cols-2">
              <div>
                <div className="flex items-center gap-2">
                  <label htmlFor={budgetID} className="text-sm">{t("ATG 预算上限")}</label>
                  <FieldHelp title={t("Key 预算如何生效")}><p>{t("例如：账号有 100 ATG，给某个 Key 设置每月 20 ATG 预算，该 Key 当月最多使用 20 ATG；创建时不会划走这 20 ATG，其他 Key 仍共享账号可用额度。")}</p></FieldHelp>
                </div>
                <Input id={budgetID} value={limit} onChange={event => setLimit(event.target.value)} inputMode="decimal" placeholder={t("留空表示不额外限额")} className="mt-2" />
              </div>
              <label className="block text-sm">{t("预算窗口")}
                <select className="mt-2 h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3" value={period} onChange={event => setPeriod(event.target.value as KeyInput["budget"]["period"])}>
                  {Object.entries(budgetPeriods).map(([value, label]) => <option key={value} value={value}>{t(label)}</option>)}
                </select>
              </label>
            </div>
            <p className="text-xs leading-6 text-ink-mute">
              {t("Key 与其他 Key 共享账号额度。")} {existing ? t("预算时区：{value0}。", { value0: existing.budget.timezone }) : t("自然周期以经营方配置的时区为准，创建后可查看。")}
            </p>
            <div className="grid gap-4 sm:grid-cols-2">
              <label className="block text-sm">{t("每分钟请求上限")}<Input inputMode="numeric" value={rpm} onChange={event => setRPM(event.target.value)} className="mt-2" placeholder={t("留空表示不额外限制")} /></label>
              <label className="block text-sm">{t("并发上限")}<Input inputMode="numeric" value={concurrency} onChange={event => setConcurrency(event.target.value)} className="mt-2" placeholder={t("留空表示不额外限制")} /></label>
            </div>
            <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={allModels} onChange={event => setAllModels(event.target.checked)} />{t("不额外限定模型")}</label>
            {!allModels && <div>
              {!poolID ? <p className="text-sm text-ink-mute">{t("请先选择模型池")}</p> :
                models.isPending ? <Loading /> : models.isError ? <ErrorPanel error={models.error} retry={() => void models.refetch()} /> :
                  !models.data.items.length ? <Empty title={t("当前没有可授权模型")} /> :
                    <fieldset className="grid gap-3 sm:grid-cols-2">
                      <legend className="mb-3 text-sm">{t("允许访问的模型（不勾选即无模型访问）")}</legend>
                      {models.data.items.map(model => <label key={model.id} className="flex min-w-0 items-center gap-2 text-sm">
                        <input type="checkbox" checked={selected.includes(model.id)} onChange={event => setSelected(previous => event.target.checked ? [...previous, model.id] : previous.filter(id => id !== model.id))} />
                        <span className="min-w-0 [overflow-wrap:anywhere]">{model.name || model.id}{model.name && model.name !== model.id && <span className="mt-1 block text-xs text-ink-mute">{model.id}</span>}</span>
                      </label>)}
                    </fieldset>}
              {selected.filter(id => models.isSuccess && !models.data.items.some(model => model.id === id)).map(id => <label key={id} className="mt-3 flex items-center gap-2 text-xs text-hold">
                <input type="checkbox" checked onChange={() => setSelected(old => old.filter(value => value !== id))} />{id} {t("· 当前目录不可用，可取消保留限制")}
              </label>)}
            </div>}
          </div>
        </details>
      </fieldset>
      {blockedNavigation && <div role="alert"><Notice>{blockedNavigation}</Notice></div>}
      {validation && <AlertText>{t(validation)}</AlertText>}
      {!!command.error && <ErrorPanel error={command.error} />}
      {command.unresolved && <Notice>{t("操作结果待核实，配置已锁定，再次提交会重试原请求。")}</Notice>}
      <div className="flex flex-wrap gap-3">
        <Button type="submit" disabled={command.busy || !existing && !canCreate && !command.unresolved}>{command.busy ? t("提交中…") : command.unresolved ? t("重试本次操作") : existing ? t("保存配置") : t("创建 Key")}</Button>
        <Button type="button" variant="ghost" onClick={close} disabled={command.busy}>{t("取消")}</Button>
      </div>
      {update.result && <Notice>{t("配置已保存，Key 历史和预算记录继续保留。")}</Notice>}
    </form>}
  </>;

  if (drawerReturnFocus) {
    return <CustomerDrawer title={title} description={existing?.name} close={close} returnFocus={drawerReturnFocus} blocked={command.busy || !!create.result}>
      {content}
    </CustomerDrawer>;
  }
  return <Card className="mb-7 border-brand/50" aria-label={title}>{content}</Card>;
}
function KeyActions({ apiKey, disabled, onActiveChange }: { apiKey: APIKey; disabled: boolean; onActiveChange: (id: string | undefined) => void }) {
  const { t } = useI18n();
  const [action, setAction] = useState<"reset" | "disable" | "enable" | "delete">();
  useEffect(() => () => onActiveChange(undefined), [onActiveChange]);
  function choose(next: "reset" | "disable" | "enable" | "delete") { setAction(next); onActiveChange(apiKey.id); }
  return <div><div className="flex flex-wrap justify-end gap-x-3 gap-y-1"><button type="button" className="min-h-8 text-xs text-brand-emphasis hover:underline disabled:opacity-50" disabled={disabled || !!action} onClick={() => choose("reset")}>{t("重置密钥")}</button><button type="button" className="min-h-8 text-xs text-brand-emphasis hover:underline disabled:opacity-50" disabled={disabled || !!action} onClick={() => choose(apiKey.status === "disabled" ? "enable" : "disable")}>{apiKey.status === "disabled" ? t("恢复使用") : t("停用")}</button><button type="button" className="min-h-8 text-xs text-danger hover:underline disabled:opacity-50" disabled={disabled || !!action} onClick={() => choose("delete")}>{t("删除")}</button></div>{action && <KeyAction key={action} apiKey={apiKey} action={action} close={() => { setAction(undefined); onActiveChange(undefined); }} />}</div>;
}
function KeyAction({ apiKey, action, close }: { apiKey: APIKey; action: "reset" | "disable" | "enable" | "delete"; close: () => void }) {
  const { t } = useI18n();
  const reset = useCommand(`/api/v1/me/keys/${apiKey.id}/reset`, KeySecretSchema);
  const change = useCommand(`/api/v1/me/keys/${apiKey.id}${action === "delete" ? "" : `/${action}`}`, CommandResultSchema, action === "delete" ? "DELETE" : "POST");
  const command = action === "reset" ? reset : change;
  const replay = useCompletedKeyCommand(command.error);
  const blockedNavigation = useCustomerPendingGuard(command.busy);
  const text = { reset: t("重置后旧密钥立即停止受理新请求，配置与当前预算保留。"), disable: t("停用后停止受理新请求，已受理请求继续结算。"), enable: t("恢复后继续使用当前预算记录。"), delete: t("删除后永久失效，必要账务历史继续保留。") }[action];
  return <div className="mt-4 max-w-xl space-y-3 rounded-control border border-hairline bg-canvas p-4"><h3 className="text-sm font-medium">{t("确认{action}「{name}」", { action: ({ reset: t("重置"), disable: t("停用"), enable: t("恢复"), delete: t("删除") })[action], name: apiKey.name })}</h3><p className="text-xs leading-6">{text}</p>{!!command.error && !replay && <ErrorPanel error={command.error} />}{command.unresolved && <p className="text-xs text-hold">{t("结果待核实，请沿用原操作重试。")}</p>}{blockedNavigation && <div role="alert"><Notice>{blockedNavigation}</Notice></div>}<div className="flex gap-2">{!command.result && !replay && <Button size="sm" variant={action === "delete" ? "destructive" : "outline"} disabled={command.busy} onClick={() => void (action === "reset" ? reset.run({ version: apiKey.version }) : change.run({ version: apiKey.version }))}>{command.busy ? t("处理中…") : command.unresolved ? t("重试原操作") : t("确认")}</Button>}<Button size="sm" variant="ghost" disabled={command.busy} onClick={close}>{t("关闭")}</Button></div>{replay && <><Notice>{t("本次 Key 操作已完成。你可以复制当前密钥。")}</Notice><KeyCopy keyID={replay.keyID || apiKey.id} /></>}{reset.result && <Secret secret={reset.result.secret} />}{change.result && <p className="text-xs text-success">{t("操作已完成")}</p>}</div>;
}
function KeyCopy({ keyID }: { keyID: string }) {
  const { t } = useI18n();
  const [copied, setCopied] = useState(false);
  const [error, setError] = useState<string>();
  const [manual, setManual] = useState<string>();
  const [busy, setBusy] = useState(false);
  async function copy() {
    if (busy) return;
    setBusy(true);
    setCopied(false);
    setError(undefined);
    setManual(undefined);
    const secret = request(`/api/v1/me/keys/${encodeURIComponent(keyID)}/secret`, KeyRevealSchema);
    try {
      // WebKit requires the write itself to begin during the click. Its data
      // may arrive later, after the authenticated reveal request finishes.
      if (typeof ClipboardItem !== "undefined" && navigator.clipboard?.write) {
        const blob = secret.then(value => new Blob([value.secret], { type: "text/plain" }));
        void blob.catch(() => {}); // A denied write may never consume the item.
        await navigator.clipboard.write([new ClipboardItem({ "text/plain": blob })]);
      } else {
        await navigator.clipboard.writeText((await secret).secret);
      }
      setCopied(true);
    } catch {
      try {
        setManual((await secret).secret);
        setError(t("复制失败，请选中文本手动复制。"));
      } catch (reason) {
        setError(reason instanceof APIError ? t(reason.message) : t("无法读取密钥，请重试。"));
      }
    } finally {
      setBusy(false);
    }
  }
  return <span className="inline-flex flex-wrap items-center gap-2">
    <button type="button" disabled={busy} aria-label={t("复制密钥")} className="inline-flex size-7 shrink-0 items-center justify-center rounded-control text-ink-secondary hover:bg-canvas hover:text-ink" onClick={() => void copy()}>{copied ? <Check size={15} /> : <Copy size={15} />}</button>
    {error && <span role="alert" className="text-xs text-danger">{error}</span>}
    {manual && <><input readOnly aria-label={t("复制密钥")} value={manual} onFocus={event => event.currentTarget.select()} className="rounded-control border bg-canvas p-1 font-mono text-xs" /><button type="button" onClick={() => { setManual(undefined); setError(undefined); }}>{t("关闭")}</button></>}
  </span>;
}
function Secret({ secret }: { secret: string }) {
  const { t } = useI18n();
  const { session, context } = useProduct();
  const baseURL = session?.kind === "customer" ? session.brand.api_base_url : context?.brand.api_base_url;
  return <div className="rounded-card border border-hold/40 bg-canvas p-5"><p className="mb-3 text-sm font-medium text-hold">{t("密钥已创建，列表中也可以随时复制。")}</p><p className="mb-3 text-xs leading-6 text-ink-secondary">{t("请保存在应用的环境变量中，避免放进网页代码或公开仓库。")}</p><code className="mb-4 block break-all text-xs">{secret}</code><CopyButton value={secret} label={t("复制密钥")} />{baseURL ? <div className="mt-5 border-t border-hairline pt-4"><p className="mb-2 text-xs text-ink-mute">{t("品牌 API Base URL")}</p><code className="mb-3 block break-all text-xs">{baseURL}</code><CopyButton value={baseURL} label={t("复制 Base URL")} /><p className="mt-3 text-xs leading-6 text-ink-secondary">{t("把 Base URL 和此 Key 填入应用，再选择模型 ID 即可开始调用。")}</p></div> : <div className="mt-5"><Notice>{t("品牌 API 入口尚未配置，请联系经营方完成域名接入。")}</Notice></div>}</div>;
}

function useCompletedKeyCommand(error: unknown) {
  const cache = useQueryClient();
  const replay = error instanceof APIError && error.code === "secret_already_displayed" ? error : undefined;
  useEffect(() => { if (replay) void cache.invalidateQueries({ queryKey: ["keys"] }); }, [cache, replay]);
  return replay;
}
