"use client";

import { recordedPoolName } from "@/lib/pool-text";
import { useEffect, type FormEvent } from "react";
import { useQuery } from "@tanstack/react-query";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { APIError, request } from "@/lib/api-client";
import type { Entity, Operation } from "@/lib/contracts";
import { SupplierConnectionDeletePreviewSchema, SupplierConnectionDeleteResultSchema } from "@/lib/supplier-connection-contracts";
import { ErrorPanel, Loading, useCommand } from "./shared";

export function SupplierCredentialDeleteForm({ operation, row, onBlockedChange, onCancel, onDeleted }: {
  operation: Operation;
  row: Entity;
  onBlockedChange: (blocked: boolean) => void;
  onCancel: () => void;
  onDeleted: (name: string) => void;
}) {
  const { locale, t } = useI18n();
  const path = operation.path.replace("{id}", encodeURIComponent(row.id));
  const previewPath = path.replace(/\/delete$/, "/delete-preview");
  const preview = useQuery({
    queryKey: ["supplier-credential-delete-preview", { path: previewPath }],
    queryFn: ({ signal }) => request(previewPath, SupplierConnectionDeletePreviewSchema.refine(value => value.connection_id === row.id), { signal }),
    gcTime: 0,
    staleTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });
  const command = useCommand(path, SupplierConnectionDeleteResultSchema.refine(value => value.id === row.id), operation.method);
  useEffect(() => {
    onBlockedChange(command.busy);
    return () => onBlockedChange(false);
  }, [command.busy, onBlockedChange]);

  const impact = preview.isSuccess && !preview.isFetching ? preview.data : undefined;
  const needsPreview = command.error instanceof APIError && ["supplier_connection_delete_preview_changed", "supplier_connection_delete_in_use"].includes(command.error.code);
  const pendingRequests = impact?.pending_request_count ?? 0;
  const submitBlocked = needsPreview || pendingRequests > 0 || command.busy;
  const keyPreview = impact?.credential_version === row.version && typeof row.values.key_preview === "string" ? row.values.key_preview : undefined;
  const numbers = new Intl.NumberFormat(locale);

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!impact || submitBlocked) return;
    const result = await command.run(command.unresolved ? undefined : { confirmation_token: impact.confirmation_token });
    if (result) onDeleted(impact.name);
  }

  return <form className="max-w-2xl space-y-5" onSubmit={event => void submit(event)}>
    {preview.isFetching && <Loading />}
    {preview.isError && !preview.isFetching && <ErrorPanel error={preview.error} retry={() => void preview.refetch()} />}
    {impact && <>
      <dl className="grid gap-3 rounded-control border border-hairline p-4 text-sm sm:grid-cols-2">
        <div className="min-w-0"><dt className="text-ink-mute">{t("凭据名称")}</dt><dd className="mt-1 break-words font-medium">{impact.name}</dd></div>
        <div className="min-w-0"><dt className="text-ink-mute">{t("凭据引用")}</dt><dd className="mt-1 break-all font-mono text-xs">{impact.connection_id}</dd></div>
        {keyPreview && <div className="min-w-0"><dt className="text-ink-mute">{t("密钥掩码")}</dt><dd className="mt-1 break-all font-mono text-xs">{keyPreview}</dd></div>}
      </dl>
      <p className="text-sm font-medium text-danger">{t("将永久删除此密钥及下列关联配置。")}</p>
      <dl className="grid gap-3 text-sm sm:grid-cols-3">
        {([
          ["关联供应商模型", impact.supplier_model_count],
          ["关联路由", impact.route_count],
          ["已发现的模型记录", impact.directory_model_count],
        ] as const).map(([label, count]) => <div key={label}>
          <dt className="text-ink-secondary">{t(label)}</dt>
          <dd className="mt-1 text-base font-semibold tabular-nums">{numbers.format(count)}</dd>
        </div>)}
      </dl>
      {impact.public_model_count > 0 && <section>
        <h3 className="text-sm font-semibold">{t("受影响的公开模型（{count}）", { count: numbers.format(impact.public_model_count) })}</h3>
        <p className="mt-1 text-sm text-ink-secondary">{t("移除路由后，公开模型可能失去部分能力或停止受理新调用。")}</p>
        <ul className="mt-2 divide-y divide-hairline rounded-control border border-hairline">
          {impact.public_models.map(model => <li key={model.id} className="flex flex-wrap items-start justify-between gap-x-4 gap-y-1 px-4 py-3 text-sm">
            <div className="min-w-0 break-words">
              <p className="font-medium">{model.call_name}</p>
              <p className="text-xs text-ink-mute">{recordedPoolName(model,locale) || model.id}</p>
            </div>
            <div>
              <p className={model.remaining_enabled_routes === 0 ? "text-danger" : "text-ink-secondary"}>{model.remaining_enabled_routes === 0
                ? t("删除后没有已启用的路由") : t("删除后剩余 {count} 条已启用路由", { count: numbers.format(model.remaining_enabled_routes) })}</p>
              {model.remaining_routes > model.remaining_enabled_routes && <p className="text-xs text-ink-mute">{t("删除后共剩余 {count} 条路由", { count: numbers.format(model.remaining_routes) })}</p>}
            </div>
          </li>)}
        </ul>
      </section>}
    </>}
    {pendingRequests > 0 && <p role="status" className="rounded-control border border-danger/30 p-3 text-sm text-danger">{t("仍有 {count} 个请求或视频结果依赖此密钥。处理完成后请重新核对删除影响。", { count: numbers.format(pendingRequests) })}</p>}
    {!!command.error && <ErrorPanel error={command.error} />}
    <div className="flex flex-wrap gap-2">
      <Button type="button" variant="outline" disabled={command.busy} onClick={onCancel}>{t("取消")}</Button>
      {(needsPreview || pendingRequests > 0) && <Button type="button" variant="outline" onClick={() => { command.reset(); void preview.refetch(); }}>{t("重新核对删除影响")}</Button>}
      <Button type="submit" variant="destructive" disabled={!impact || submitBlocked}>
        {t(command.busy ? "正在提交，请稍候…" : command.unresolved && !needsPreview ? "重试本次操作" : "确认删除")}
      </Button>
    </div>
  </form>;
}
