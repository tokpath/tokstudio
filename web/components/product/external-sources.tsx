"use client";
import { Database, RefreshCw } from "lucide-react";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import type { Entity, Operation, ResourcePage } from "@/lib/contracts";
import { Status, When } from "./shared";

export function ExternalSources({
  page,
  actions,
  open,
}: {
  page: ResourcePage;
  actions: (row: Entity) => Operation[];
  open: (operation: Operation, row: Entity) => void;
}) {
  const { t } = useI18n();
  return (
    <div className="overflow-hidden rounded-card border border-hairline bg-canvas-raised">
      <div className="divide-y divide-hairline">
        {page.items.map((row) => {
          const source = String(row.values.name || row.id);
          const pending = row.values.sync_requested === true;
          const time = (key: string) => (row.values[key] ? <When value={String(row.values[key])} /> : "—");
          return (
            <section key={row.id} aria-label={source} className="p-5 sm:p-6">
              <div className="flex flex-wrap items-center justify-between gap-3">
                <div className="flex items-center gap-3">
                  <Database className="size-5 text-ink-mute" aria-hidden />
                  <h2 className="text-lg font-semibold">{source}</h2>
                  <Status value={row.status || "not_synced"} labels={{ pending: "排队中" }} />
                </div>
                <div className="flex flex-wrap gap-2">
                  {actions(row).map((action) => {
                    const sync = action.name.startsWith("sync");
                    return (
                      <Button
                        key={action.name}
                        size="sm"
                        variant={sync ? "outline" : "ghost"}
                        disabled={sync && pending}
                        onClick={() => open(action, row)}
                      >
                        {sync && <RefreshCw aria-hidden size={14} />}
                        {t(sync ? "立即同步" : "设置同步间隔")}
                      </Button>
                    );
                  })}
                </div>
              </div>
              <dl className="mt-5 grid grid-cols-1 gap-4 text-sm sm:grid-cols-3">
                <div>
                  <dt className="text-ink-mute">{t("下次同步")}</dt>
                  <dd className="mt-1 font-semibold">{pending ? t("排队中") : time("next_sync_at")}</dd>
                </div>
                <div>
                  <dt className="text-ink-mute">{t("上次成功同步")}</dt>
                  <dd className="mt-1">{time("last_success_at")}</dd>
                </div>
                <div>
                  <dt className="text-ink-mute">{t("自动同步间隔（小时）")}</dt>
                  <dd className="mt-1">{t("每 {hours} 小时", { hours: String(row.values.sync_interval_hours) })}</dd>
                </div>
              </dl>
              {!!row.values.sync_note && (
                <p className="mt-4 break-words text-sm text-danger">{t(String(row.values.sync_note))}</p>
              )}
            </section>
          );
        })}
      </div>
      <details className="border-t border-hairline px-6 py-4 text-sm text-ink-secondary">
        <summary className="w-fit cursor-pointer font-medium">{t("版本与来源")}</summary>
        <dl className="mt-3 grid gap-2 break-all">
          {page.summary?.map((v) => (
            <div key={v.label}>
              <dt className="inline">{v.label}</dt> <dd className="inline font-mono">{v.value}</dd>
            </div>
          ))}
          {page.items.map((r) => (
            <div key={r.id}>
              <dt className="inline">{String(r.values.name)}</dt>{" "}
              <dd className="inline font-mono">
                {String(r.values.version_label || "—")} · {String(r.values.source_url || "")}
              </dd>
            </div>
          ))}
        </dl>
      </details>
    </div>
  );
}
