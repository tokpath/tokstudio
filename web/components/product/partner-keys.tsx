"use client";

import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { request } from "@/lib/api-client";
import { canReadResource } from "@/lib/navigation";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { z } from "zod";
import { useProduct } from "./context";
import { CopyButton, useCustomerPendingGuard } from "./customer-ui";
import { Empty, ErrorPanel, Heading, Loading, Notice, Status, When, useCommand } from "./shared";

const Key = z.object({
  id: z.string(),
  name: z.string(),
  status: z.enum(["active", "revoked"]),
  created_at: z.string(),
  updated_at: z.string(),
  revoked_at: z.string().nullable(),
});
const KeyList = z.object({ items: z.array(Key), api_origin: z.string() });
const KeyResult = z.object({ key: Key, secret: z.string().nullable() });
type Credential = z.infer<typeof Key>;
type Action = { type: "create" } | { type: "rotate" | "revoke"; key: Credential };

export function PartnerKeysScreen({ operatorID }: { operatorID: string }) {
  const { t } = useI18n();
  const { session } = useProduct();
  const workspace = session?.kind === "staff" ? session.workspaces.find(item => item.operator.id === operatorID) : undefined;
  const allowed = canReadResource(workspace, "partner-keys");
  const endpoint = `/api/v1/operators/${encodeURIComponent(operatorID)}/partner-keys`;
  const list = useQuery({ queryKey: ["operator-partner-keys", endpoint], queryFn: ({ signal }) => request(endpoint, KeyList, { signal }), enabled: allowed });
  const [action, setAction] = useState<Action>();
  const [name, setName] = useState("");
  const command = useCommand(endpoint, KeyResult, "POST", { invalidateQueries: false });
  const blocked = useCustomerPendingGuard(command.busy || command.unresolved);
  const canIssue = workspace?.operator.lifecycle !== "terminated" && workspace?.operator.lifecycle !== "exiting" && !workspace?.transition;

  function select(next?: Action) {
    command.reset();
    setName("");
    setAction(next);
  }

  async function submit() {
    if (!action) return;
    const body = action.type === "create" ? { action: action.type, name: name.trim() } : { action: action.type, key_id: action.key.id };
    const result = await command.run(body);
    if (result) void list.refetch();
  }

  if (!allowed) return <Empty title={t("权限不足")} />;
  const titles = { create: "签发管理 Key", rotate: "轮换管理 Key", revoke: "撤销管理 Key" } as const;
  return <>
    <Heading
      title={t("经营方管理 Key")}
      description={t("在服务端调用经营方管理 API，管理本方直属客户、模型 Key 和外部 ATG。")}
      actions={<Button disabled={!canIssue || !!action} onClick={() => select({ type: "create" })}>{t(titles.create)}</Button>}
    />
    {list.data?.api_origin && <div className="mb-5 flex flex-wrap items-center gap-3">
      <code className="min-w-0 break-all text-sm">{list.data.api_origin}/api/partner/v1</code>
      <CopyButton value={`${list.data.api_origin}/api/partner/v1`} />
    </div>}
    {action && <Card className="mb-5">
      <h2 className="mb-4 font-semibold">{t(titles[action.type])}</h2>
      {command.result ? <div className="space-y-3">
        {command.result.secret ? <>
          <Notice>{t("管理密钥只显示一次，请立即保存到服务端。")}</Notice>
          <code className="block break-all rounded-control bg-canvas p-3 text-sm">{command.result.secret}</code>
          <CopyButton value={command.result.secret} />
        </> : <Notice>{t(action.type === "revoke" ? "操作已完成" : "操作已完成，原密钥响应无法再次读取。需要密钥时请轮换。")}</Notice>}
        <Button variant="ghost" onClick={() => select()}>{t("关闭")}</Button>
      </div> : <form className="space-y-4" onSubmit={event => { event.preventDefault(); void submit(); }}>
        {action.type === "create" ? <label className="block text-sm">{t("名称")}
          <Input className="mt-2 max-w-md" required maxLength={100} value={name} disabled={command.busy || command.unresolved} onChange={event => setName(event.target.value)} />
        </label> : <p className="text-sm leading-6">
          <span className="font-medium">{action.key.name}</span>{" · "}
          {t(action.type === "rotate" ? "轮换后原管理密钥立即失效。" : "撤销后此管理密钥立即失效。")}
        </p>}
        {!!command.error && <ErrorPanel error={command.error} />}
        {blocked && <Notice>{blocked}</Notice>}
        <div className="flex flex-wrap gap-3">
          <Button type="submit" variant={action.type === "revoke" ? "destructive" : "default"} disabled={command.busy || (action.type === "create" && !name.trim())}>
            {t(command.busy ? "提交中…" : command.unresolved ? "重试本次操作" : titles[action.type])}
          </Button>
          <Button type="button" variant="ghost" disabled={command.busy || command.unresolved} onClick={() => select()}>{t("取消")}</Button>
        </div>
      </form>}
    </Card>}
    {list.isPending ? <Loading /> : list.isError ? <ErrorPanel error={list.error} retry={() => void list.refetch()} /> :
      list.data.items.length === 0 ? <Empty title={t("尚无管理 Key")} /> :
        <div className="space-y-3">{list.data.items.map(key => <Card key={key.id}>
          <div className="flex flex-wrap items-center justify-between gap-4">
            <div>
              <div className="flex items-center gap-3"><h2 className="font-medium">{key.name}</h2><Status value={key.status} labels={{ active: t("有效"), revoked: t("已撤销") }} /></div>
              <p className="mt-1 text-xs text-ink-mute">{t("创建于")} <When value={key.created_at} /></p>
            </div>
            {key.status === "active" && <div className="flex flex-wrap gap-2">
              <Button variant="outline" size="sm" disabled={!canIssue || !!action} onClick={() => select({ type: "rotate", key })}>{t(titles.rotate)}</Button>
              <Button variant="ghost" size="sm" disabled={!!action} onClick={() => select({ type: "revoke", key })}>{t(titles.revoke)}</Button>
            </div>}
          </div>
        </Card>)}</div>}
  </>;
}
