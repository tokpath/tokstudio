"use client";

import { useEffect, useId, useState, type FormEvent } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { refreshCommandQueries } from "@/lib/command-refresh";
import { ErrorPanel } from "./shared";
import { useModelSetupCommand } from "./use-model-setup-command";

const BatchResult = z.object({
  items: z.array(z.object({ id: z.string(), call_name: z.string().optional(), status: z.enum(["created", "existing", "archived"]) })),
});

export function PublicModelBatchForm({ operatorID, poolID, onBlockedChange, onArchivedModel }: {
  operatorID: string;
  poolID: string;
  onBlockedChange: (blocked: boolean) => void;
  onArchivedModel?: (name: string) => void;
}) {
  const { t } = useI18n();
  const helpID = useId();
  const [text, setText] = useState("");
  const [result, setResult] = useState<z.infer<typeof BatchResult>>();
  const command = useModelSetupCommand();
  const cache = useQueryClient();
  const ids = [...new Set(text.split(/\r?\n/).map(id => id.trim()).filter(Boolean))];
  const invalid = ids.find(
    id => id === "*" || /[\s\p{Cc}]/u.test(id) || new TextEncoder().encode(id).length > 255,
  );
  const limitExceeded = ids.length > 200;
  const busy = command.busy;

  useEffect(() => {
    onBlockedChange(busy);
    return () => onBlockedChange(false);
  }, [busy, onBlockedChange]);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (!ids.length || invalid || limitExceeded || busy) return;
    const path = `/api/v1/operators/${encodeURIComponent(operatorID)}/public-model-batches`;
    const response = await command.post(path, BatchResult, { pool_id: poolID, model_ids: ids });
    if (response) {
      setResult(response);
      setText("");
      refreshCommandQueries(cache, path, window.location.pathname);
    }
  }

  return <form className="max-w-2xl space-y-4" onSubmit={event => void submit(event)}>
    <p id={helpID} className="text-sm text-ink-secondary">
      {t("每行填写一个公开模型 ID，最多 200 个。能力默认跟随已启用的线路。")}
    </p>
    <label className="block text-sm font-medium">
      {t("公开模型 ID")}
      <textarea
        data-pool-view-autofocus
        aria-describedby={helpID}
        aria-invalid={!!invalid || limitExceeded}
        className="mt-2 min-h-36 w-full rounded-control border border-hairline bg-canvas-raised p-3 font-mono text-sm"
        value={text}
        disabled={busy}
        onChange={event => {
          setText(event.target.value);
          setResult(undefined);
          command.clearError();
        }}
        spellCheck={false}
      />
    </label>
    {invalid && <p role="alert" className="text-sm text-danger">{t("模型 ID 无效：{id}", { id: invalid })}</p>}
    {limitExceeded && <p role="alert" className="text-sm text-danger">{t("每次最多添加 200 个公开模型。")}</p>}
    {command.error != null && <ErrorPanel error={command.error} />}
    <Button type="submit" disabled={busy || !ids.length || !!invalid || limitExceeded}>
      {t("添加")} ({ids.length})
    </Button>
    <div aria-live="polite">
      {result && <ul className="space-y-1 text-sm">
        {result.items.map(item => {
          const name = item.call_name || item.id;
          return <li key={item.id} className="[overflow-wrap:anywhere]">
            <code>{name}</code> · {item.status === "archived" && onArchivedModel
              ? <Button type="button" variant="link" size="sm" className="px-0" onClick={() => onArchivedModel(name)}>{t("已归档，可在已归档中恢复")}</Button>
              : t(item.status === "created" ? "已添加" : item.status === "archived" ? "已归档，可在已归档中恢复" : "已存在，已跳过")}
          </li>;
        })}
      </ul>}
    </div>
  </form>;
}
