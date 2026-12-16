"use client";

import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus } from "lucide-react";
import { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { request } from "@/lib/api-client";
import { canReadResource } from "@/lib/navigation";
import { useProduct } from "./context";
import { CopyButton, useCustomerPendingGuard } from "./customer-ui";
import { OperatorPanel } from "./operator-resources";
import { Empty, ErrorPanel, Heading, Loading, Notice, Status, Table, When, useCommand } from "./shared";
import { methodTitle, Permissions } from "./operation-permissions";
import { ActivityLog, ActivityRows, ActivitySchema } from "./operator-activity";

export const CredentialSchema = z.object({
  id: z.string(),
  operator_id: z.string(),
  membership_id: z.string(),
  name: z.string(),
  hint: z.string(),
  status: z.enum(["active", "revoked", "disabled"]),
  version: z.number(),
  methods: z.array(z.string()),
  last_used_at: z.string().nullish(),
  created_at: z.string(),
  updated_at: z.string(),
});
const MethodSchema = z.object({
  method: z.string(),
  mode: z.string(),
  external: z.boolean(),
  paid: z.boolean(),
  dry_run: z.boolean(),
});
export const OperationKeysSchema = z.object({
  items: z.array(CredentialSchema),
  methods: z.array(MethodSchema),
  operator_id: z.string(),
  environment: z.string(),
  api_enabled: z.boolean(),
});
export const OperationKeyDetailSchema = z.object({
  key: CredentialSchema,
  grantor: z.object({ id: z.string(), name: z.string() }),
  effective_methods: z.array(z.string()),
  activity: z.array(ActivitySchema),
});
export const OperationKeyResultSchema = z.object({
  key: CredentialSchema.pick({ id: true, status: true, version: true }),
  secret: z.string().nullable(),
});
export type Method = z.infer<typeof MethodSchema>;
export type OperationKey = z.infer<typeof CredentialSchema>;

const titles = {
  create: "签发运营 Key",
  edit: "编辑权限",
  disable: "停用",
  enable: "恢复",
  rotate: "轮换",
  revoke: "撤销",
  get: "查看详情",
};
const labels = { revoked: "已撤销" };
const actionNotes = {
  disable: "停用后，工具无法再使用此 Key。可以随时恢复。",
  enable: "恢复后，工具可使用当前仍有效的权限。",
  rotate: "新密钥生效后，旧密钥立即失效。工具和操作记录保持不变。",
  revoke: "永久撤销此 Key，操作记录仍保留。此操作无法撤回。",
};
type Selection = { action: keyof typeof titles; row?: OperationKey };

export function OperationKeysScreen({ operatorID }: { operatorID: string }) {
  const { t } = useI18n();
  const { session } = useProduct();
  const workspace =
    session?.kind === "staff" ? session.workspaces.find((w) => w.operator.id === operatorID) : undefined;
  const base = `/api/v1/operators/` + encodeURIComponent(operatorID);
  const path = base + "/operation-keys";
  const allowed = canReadResource(workspace, "operation-keys");
  const key = ["operation-keys", path, session?.kind === "staff" ? session.staff.id : ""];
  const list = useQuery({
    queryKey: key,
    enabled: allowed,
    queryFn: ({ signal }) => request(path, OperationKeysSchema, { signal }),
  });
  const [logs, setLogs] = useState(false);
  const [selection, setSelection] = useState<Selection>();
  const available = !workspace?.transition && workspace?.operator.lifecycle === "active";
  if (!allowed) return <Empty title={t("权限不足")} />;
  if (list.isError) return <ErrorPanel error={list.error} retry={() => void list.refetch()} />;
  if (!list.data || list.data.operator_id !== operatorID) return <Loading />;
  const items = list.data.items;
  const endpoint = typeof window === "undefined" ? "/api/admin/v1" : window.location.origin + "/api/admin/v1";
  return (
    <>
      <Heading
        title={t("平台运营 API")}
        eyebrow={workspace?.operator.name}
        description={t("每把运营 Key 仅用于当前经营空间。请按工具实际需要分配权限。")}
        actions={
          <Button disabled={!available} onClick={() => setSelection({ action: "create" })}>
            <Plus aria-hidden />
            {t(titles.create)}
          </Button>
        }
      />
      {!list.data.api_enabled && <Notice>{t("运营接口已关闭。")}</Notice>}
      <div className="mb-5 flex flex-wrap items-center gap-x-3 gap-y-1 text-sm">
        <span className="font-medium">{list.data.environment}</span>
        <code className="break-all text-ink-secondary">POST {endpoint}</code>
        <CopyButton value={endpoint} />
      </div>
      <div className="mb-4 flex gap-2">
        <Button size="sm" variant={logs ? "ghost" : "secondary"} aria-pressed={!logs} onClick={() => setLogs(false)}>
          {t("运营 Key")} · {items.length}
        </Button>
        <Button size="sm" variant={logs ? "secondary" : "ghost"} aria-pressed={logs} onClick={() => setLogs(true)}>
          {t("操作记录")}
        </Button>
      </div>
      {logs ? (
        <ActivityLog base={base} tools={items} />
      ) : (
        <Table
          compact
          rows={items}
          getID={(k) => k.id}
          columns={[
            {
              label: t("工具名称"),
              cell: (k) => (
                <button className="text-left hover:underline" onClick={() => setSelection({ action: "get", row: k })}>
                  <strong className="break-all">{k.name}</strong>
                  <code className="mt-1 block text-xs text-ink-mute">{k.hint}</code>
                </button>
              ),
            },
            { label: t("状态"), cell: (k) => <Status value={k.status} labels={labels} /> },
            { label: t("允许的操作"), cell: (k) => k.methods.length },
            { label: t("最近使用"), cell: (k) => <When value={k.last_used_at || ""} /> },
            {
              label: t("操作"),
              cell: (k) => (
                <Button size="sm" variant="outline" onClick={() => setSelection({ action: "get", row: k })}>
                  {t("查看详情")}
                </Button>
              ),
            },
          ]}
        />
      )}
      {selection && (
        <KeyPanel
          key={selection.action + "-" + (selection.row?.id || "new")}
          selection={selection}
          path={path}
          methods={list.data.methods}
          available={available}
          space={workspace!.operator.name}
          select={setSelection}
        />
      )}
    </>
  );
}

function KeyPanel({
  selection,
  path,
  methods,
  available,
  space,
  select,
}: {
  selection: Selection;
  path: string;
  methods: Method[];
  available: boolean;
  space: string;
  select: (selection?: Selection) => void;
}) {
  const { t } = useI18n();
  const { action, row } = selection;
  const cache = useQueryClient();
  const [name, setName] = useState(row?.name || "");
  const [grants, setGrants] = useState(
    () => row?.methods || methods.filter((m) => m.method.startsWith("system.")).map((m) => m.method),
  );
  const detail = useQuery({
    queryKey: ["operation-key", path, row?.id],
    enabled: action === "get" && !!row,
    staleTime: 0,
    queryFn: ({ signal }) => request(path + "/" + row!.id, OperationKeyDetailSchema, { signal }),
  });
  const cmd = useCommand(path, OperationKeyResultSchema, "POST", { invalidateQueries: false });
  const blocked = useCustomerPendingGuard(cmd.busy);
  const disabled = cmd.busy || cmd.unresolved;
  const edit = action === "create" || action === "edit";
  const save = async () => {
    if (cmd.busy) return;
    const result = await cmd.run({
      action,
      ...(row ? { key_id: row.id, expected_version: row.version } : {}),
      ...(edit ? { name: name.trim(), methods: grants } : {}),
    });
    if (result) {
      void cache.invalidateQueries({ queryKey: ["operation-keys", path] });
      void cache.invalidateQueries({ queryKey: ["operation-key", path] });
      void cache.invalidateQueries({ queryKey: ["operator-activity"] });
    }
  };
  const info = detail.data;
  const go = (next: keyof typeof titles) => select({ action: next, row: info?.key });
  return (
    <OperatorPanel
      open
      title={action === "get" ? row!.name : t(titles[action])}
      description={space}
      blocked={!!blocked}
      close={() => select()}
    >
      {action === "get" ? (
        detail.isError ? (
          <ErrorPanel error={detail.error} retry={() => void detail.refetch()} />
        ) : !info || detail.isFetching ? (
          <Loading />
        ) : (
          <div className="space-y-5">
            <div className="flex flex-wrap items-center gap-3">
              <code>{info.key.hint}</code>
              <Status value={info.key.status} labels={labels} />
            </div>
            <p className="text-sm">
              {t("签发人")} · {info.grantor.name} · <When value={info.key.created_at} />
            </p>
            {info.key.status !== "revoked" && (
              <div className="flex flex-wrap gap-2">
                <Button disabled={!available} onClick={() => go("edit")}>
                  {t(titles.edit)}
                </Button>
                {info.key.status === "active" ? (
                  <Button variant="outline" onClick={() => go("disable")}>
                    {t("停用")}
                  </Button>
                ) : (
                  <Button variant="outline" disabled={!available} onClick={() => go("enable")}>
                    {t("恢复")}
                  </Button>
                )}
                <Button variant="outline" disabled={!available} onClick={() => go("rotate")}>
                  {t("轮换")}
                </Button>
                <Button variant="ghost" className="text-danger" onClick={() => go("revoke")}>
                  {t("撤销")}
                </Button>
              </div>
            )}
            <details>
              <summary className="cursor-pointer font-semibold">
                {t("有效权限")} · {info.effective_methods.length} / {info.key.methods.length}
              </summary>
              <ul className="mt-3 divide-y divide-hairline">
                {info.key.methods.map((m) => (
                  <li key={m} className="flex items-center justify-between gap-2 py-2 text-sm">
                    <span>
                      {methodTitle(t, m)}
                      <code className="block break-all text-xs text-ink-mute">{m}</code>
                    </span>
                    <Status value={info.effective_methods.includes(m) ? "active" : "disabled"} />
                  </li>
                ))}
              </ul>
            </details>
            <h3 className="font-semibold">{t("操作记录")}</h3>
            <ActivityRows base={path.slice(0, path.lastIndexOf("/"))} rows={info.activity} />
          </div>
        )
      ) : cmd.result ? (
        <div className="space-y-4">
          {cmd.result.secret ? (
            <>
              <Notice>{t("管理密钥只显示一次，请立即保存到服务端。")}</Notice>
              <code className="block break-all rounded-control bg-canvas p-4">{cmd.result.secret}</code>
              <CopyButton value={cmd.result.secret} />
            </>
          ) : (
            <Notice>
              {t(
                action === "create" || action === "rotate"
                  ? "操作已完成，原密钥响应无法再次读取。需要密钥时请轮换。"
                  : "操作已完成",
              )}
            </Notice>
          )}
          <Button onClick={() => select()}>{t("关闭")}</Button>
        </div>
      ) : (
        <form
          className="space-y-5"
          onSubmit={(e) => {
            e.preventDefault();
            void save();
          }}
        >
          {edit ? (
            <>
              <label className="block text-sm font-medium">
                {t("工具名称")}
                <Input
                  className="mt-2"
                  value={name}
                  maxLength={100}
                  disabled={disabled}
                  required
                  onChange={(e) => setName(e.target.value)}
                />
              </label>
              <Permissions disabled={disabled} methods={methods} value={grants} change={setGrants} />
            </>
          ) : (
            <>
              <p className="font-semibold">
                {row?.name} · <code>{row?.hint}</code>
              </p>
              <Notice>{t(actionNotes[action])}</Notice>
            </>
          )}
          {!!cmd.error && <ErrorPanel error={cmd.error} retry={() => void save()} />}
          <div className="th-permission-footer sticky bottom-0 z-10 -mx-5 flex flex-wrap gap-3 border-t border-hairline bg-canvas-raised px-5 pb-[max(0.75rem,env(safe-area-inset-bottom))] pt-3 sm:-mx-8 sm:px-8">
            <Button
              type="submit"
              variant={action === "revoke" ? "destructive" : "default"}
              disabled={disabled || (edit && (!name.trim() || !grants.length))}
            >
              {t(edit ? "保存" : titles[action])}
            </Button>
            <Button type="button" variant="outline" disabled={cmd.busy} onClick={() => select()}>
              {t("取消")}
            </Button>
          </div>
        </form>
      )}
    </OperatorPanel>
  );
}
