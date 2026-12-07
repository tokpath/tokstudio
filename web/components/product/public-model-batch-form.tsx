"use client";

import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { refreshCommandQueries } from "@/lib/command-refresh";
import type { ModelPoolOption } from "@/lib/model-pool-contracts";
import { ErrorPanel } from "./shared";
import { useModelSetupCommand } from "./use-model-setup-command";

const BatchResult = z.object({
  items: z.array(z.object({ id: z.string(), call_name: z.string().optional(), status: z.enum(["created", "existing"]) })),
});

export function PublicModelBatchForm({ operatorID, pool }: { operatorID: string; pool: ModelPoolOption }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const [text, setText] = useState("");
  const [result, setResult] = useState<z.infer<typeof BatchResult>>();
  const command = useModelSetupCommand();
  const cache = useQueryClient();
  const ids = [
    ...new Set(
      text
        .split(/\r?\n/)
        .map((id) => id.trim())
        .filter(Boolean),
    ),
  ];
  const invalid = ids.find(
    (id) => id === "*" || /[\s\p{Cc}]/u.test(id) || new TextEncoder().encode(id).length > 255,
  );
  const limitExceeded = ids.length > 200;
  async function submit() {
    if (!ids.length || invalid || limitExceeded || command.busy) return;
    const path = "/api/v1/operators/" + encodeURIComponent(operatorID) + "/public-model-batches";
    const response = await command.post(path, BatchResult, { pool_id: pool.id, model_ids: ids });
    if (response) {
      setResult(response);
      setText("");
      refreshCommandQueries(cache, path, window.location.pathname);
    }
  }
  return (
    <div>
      <Dialog
        open={open}
        onOpenChange={(next) => {
          if (!command.busy) {
            setOpen(next);
            if (next) {
              setResult(undefined);
              command.clearError();
            }
          }
        }}
      >
        <DialogTrigger asChild>
          <Button>{t("批量添加公开模型")}</Button>
        </DialogTrigger>
        <DialogContent className="max-h-[85vh] overflow-y-auto">
          <DialogHeader>
            <DialogTitle>{t("批量添加公开模型")}</DialogTitle>
            <DialogDescription>
              {t("每行填写一个公开模型 ID，最多 200 个。首次配置路由时，系统会带入所选线路的能力。")}
            </DialogDescription>
          </DialogHeader>
          <p className="text-sm text-ink-secondary">{t("模型池")} · <strong className="font-medium text-ink">{pool.name}</strong></p>
          <label className="block text-sm font-medium">
            {t("公开模型 ID")}
            <textarea
              className="mt-2 min-h-36 w-full rounded-control border border-hairline bg-canvas-raised p-3 font-mono text-sm"
              value={text}
              disabled={command.busy}
              aria-invalid={!!invalid || limitExceeded}
              onChange={(event) => {
                setText(event.target.value);
                setResult(undefined);
                command.clearError();
              }}
              spellCheck={false}
            />
          </label>
          {invalid && (
            <p role="alert" className="text-sm text-danger">
              {t("模型 ID 无效：{id}", { id: invalid })}
            </p>
          )}
          {limitExceeded && (
            <p role="alert" className="text-sm text-danger">
              {t("每次最多添加 200 个公开模型。")}
            </p>
          )}
          {command.error != null && <ErrorPanel error={command.error} />}
          {result && (
            <ul aria-live="polite" className="space-y-1 text-sm">
              {result.items.map((item) => (
                <li key={item.id}>
                  <code>{item.call_name || item.id}</code> · {t(item.status === "created" ? "已添加" : "已存在，已跳过")}
                </li>
              ))}
            </ul>
          )}
          <DialogFooter>
            <Button variant="outline" disabled={command.busy} onClick={() => setOpen(false)}>
              {t("关闭")}
            </Button>
            <Button
              disabled={command.busy || !ids.length || !!invalid || limitExceeded}
              onClick={() => void submit()}
            >
              {t("添加")} ({ids.length})
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
}
