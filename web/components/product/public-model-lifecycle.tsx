"use client";

import { useEffect, useState, type FormEvent } from "react";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { APIError } from "@/lib/api-client";
import { CommandResultSchema, type Entity, type JSONValue } from "@/lib/contracts";
import { billingOperationNames, pricingObject } from "./model-pricing-config";
import { ErrorPanel, Notice, useCommand } from "./shared";

export function publicModelOperations(value?: JSONValue) {
  if (!Array.isArray(value)) return [];
  const operations = value.map(item => typeof item === "string" ? item : pricingObject(item).operation);
  return [...new Set(operations.filter((operation): operation is string => typeof operation === "string" && !!operation))];
}

export function PublicModelLifecycleForm({ action, operatorID, model, onBlockedChange, onSaved }: {
  action: "archive" | "restore";
  operatorID: string;
  model: Entity;
  onBlockedChange: (blocked: boolean) => void;
  onSaved: () => void;
}) {
  const { t } = useI18n();
  const path = `/api/v1/operators/${encodeURIComponent(operatorID)}/catalog/${encodeURIComponent(model.id)}/${action}`;
  const command = useCommand(path, CommandResultSchema);
  const locked = command.busy || command.unresolved;
  useEffect(() => { onBlockedChange(locked); return () => onBlockedChange(false); }, [locked, onBlockedChange]);

  const archiving = action === "archive";
  const version = typeof model.values.archive_version === "number" ? model.values.archive_version : 0;
  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (command.busy) return;
    if (await command.run(command.unresolved ? undefined : { expected_version: version })) onSaved();
  }

  return <form className="max-w-xl space-y-4" onSubmit={event => void submit(event)}>
    <p className="text-sm leading-6 text-ink-secondary">{t(archiving
      ? "归档后，模型立即从客户目录隐藏并停止受理新调用。模型 ID 仍保留在此池，原线路、价格和历史记录保留。"
      : "恢复原模型和线路配置。恢复后模型保持停用，需要在池内模型列表手动开放。")}</p>
    {!!command.error && <ErrorPanel error={command.error} />}
    <Button type="submit" variant={archiving ? "destructive" : "default"} disabled={command.busy}>
      {t(command.busy ? "正在提交，请稍候…" : command.unresolved ? "重试本次操作" : archiving ? "确认归档" : "确认恢复")}
    </Button>
  </form>;
}

type CapabilityMode = "route" | "manual";

export function PublicModelCapabilityForm({ operatorID, model, onBlockedChange }: {
  operatorID: string;
  model: Entity;
  onBlockedChange: (blocked: boolean) => void;
}) {
  const { t } = useI18n();
  const available = publicModelOperations(model.values.route_capabilities);
  const current = publicModelOperations(model.values.capabilities);
  const mode: CapabilityMode = model.values.capability_mode === "manual" ? "manual" : "route";
  const originalForwarding=String(model.values.forwarding || "inherit");
  const [forwarding,setForwarding]=useState(originalForwarding);
  const [draftMode, setDraftMode] = useState<CapabilityMode>();
  const [picked, setPicked] = useState<string[]>([]);
  const [startsAt, setStartsAt] = useState("");
  const command = useCommand(`/api/v1/operators/${encodeURIComponent(operatorID)}/catalog`, CommandResultSchema);
  const locked = command.busy || command.unresolved;
  useEffect(() => { onBlockedChange(locked); return () => onBlockedChange(false); }, [locked, onBlockedChange]);

  const choices = [...new Set([...available, ...(mode === "manual" ? current : [])])];
  const needsTime = model.values.capability_effective_at_required === true || command.error instanceof APIError && command.error.code === "effective_time_required";
  const changedForwarding=forwarding!==originalForwarding;
  const draftChanged = changedForwarding || draftMode && (draftMode !== mode || picked.length !== current.length || picked.some(operation => !current.includes(operation)));
  const editing=changedForwarding || !!draftMode;
  const canSave = !!model.version && draftChanged && (draftMode !== "manual" || picked.length > 0) && (!needsTime || !!startsAt);

  function start(next: CapabilityMode) {
    setDraftMode(next);
    setPicked(mode === "manual" ? current : available);
    setStartsAt("");
    command.reset();
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (command.busy) return;
    if (command.unresolved) { await command.run(undefined); return; }
    if (!canSave) return;
    await command.run({ configuration: {
      model: { id: model.id, forwarding,capability_mode: draftMode || mode,
        ...((draftMode || mode) === "manual" && { capabilities: (draftMode?picked:current).map(operation => ({ operation })) }),
      },
      expected_version: model.version,
      ...(startsAt && { effective_at: new Date(startsAt).toISOString() }),
    } });
  }

  if (command.result) return <div role="status"><Notice>{t(startsAt ? "变更已安排生效" : "模型设置已保存")}</Notice></div>;

  const displayedMode = draftMode ?? mode;
  const displayed = draftMode === "route" ? available : current;
  return <form className="max-w-xl space-y-4" onSubmit={event => void submit(event)}>
    <fieldset className="space-y-3" disabled={locked}>
      <legend className="mb-2 text-sm font-semibold">{t("对客户开放的能力")}</legend>
      <p className="text-sm text-ink-secondary">{t(displayedMode === "route" ? "跟随已启用的线路" : "手动选择")}</p>
      {draftMode === "manual" ? <div className="grid gap-2 sm:grid-cols-2">
        {choices.map(operation => <label key={operation} className="flex min-h-11 items-center gap-2 rounded-control border border-hairline px-3 text-sm">
          <input type="checkbox" className="size-4 shrink-0 accent-brand" checked={picked.includes(operation)} onChange={event => {
            setPicked(old => event.target.checked ? [...old, operation] : old.filter(item => item !== operation));
          }} />
          <span>{t(billingOperationNames[operation] || operation)}{!available.includes(operation) && <span className="block text-xs text-ink-mute">{t("未配置可用线路")}</span>}</span>
        </label>)}
        {!picked.length && <p className="text-xs text-ink-mute sm:col-span-2">{t("手动调整时至少选择一项能力。")}</p>}
      </div> : displayed.length ? <ul className="flex flex-wrap gap-x-4 gap-y-2 text-sm">
        {displayed.map(operation => <li key={operation}>{t(billingOperationNames[operation] || operation)}</li>)}
      </ul> : <p className="text-sm text-ink-mute">{t("已启用的线路尚未提供能力")}</p>}
      {!draftMode && <div className="flex flex-wrap gap-2">
        {choices.length > 0 && <Button type="button" variant="outline" onClick={() => start("manual")}>{t("手动调整能力")}</Button>}
        {mode === "manual" && <Button type="button" variant="ghost" onClick={() => start("route")}>{t("回到随路由")}</Button>}
      </div>}
      <ForwardingControl value={forwarding} change={setForwarding} inherit/>
      {editing && <label className="block max-w-xs text-sm font-medium">{t("生效时间")}
        <Input type="datetime-local" className="mt-2" required={needsTime} value={startsAt} onChange={event => setStartsAt(event.target.value)} />
      </label>}
    </fieldset>
    {!!command.error && <ErrorPanel error={command.error} />}
    {editing && <div className="flex flex-wrap gap-2">
      <Button type="submit" disabled={command.busy || !canSave && !command.unresolved}>
        {t(command.busy ? "正在提交，请稍候…" : command.unresolved ? "重试本次操作" : "保存")}
      </Button>
      <Button type="button" variant="ghost" disabled={locked} onClick={() => { setForwarding(originalForwarding);setDraftMode(undefined); command.reset(); }}>{t("取消")}</Button>
    </div>}
  </form>;
}

export function ForwardingControl({value,change,inherit=false}:{value:string;change:(v:string)=>void;inherit?:boolean}){
 const {t}=useI18n();
 return <div className="grid gap-2">
  <label className="block text-sm font-medium">{t("转发方式")}
   <select className="mt-2 block min-h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3 text-sm" value={value} onChange={e=>change(e.target.value)}>
    {inherit && <option value="inherit">{t("跟随模型池")}</option>}
    <option value="standard">{t("协议转换")}</option>
    <option value="direct">{t("直接转发")}</option>
   </select>
  </label>
  <p className="text-xs leading-5 text-ink-secondary">{t(value==="direct"?"保留请求协议与参数，只替换服务地址、模型名和认证信息。请确认供应商支持客户使用的接口。":value==="standard"?"使用 Bifrost 在不同协议之间转换请求和响应。":"转发方式随模型池设置更新。")}</p>
 </div>
}
