"use client";

import { useQuery } from "@tanstack/react-query";
import { z } from "zod";
import { useProduct } from "./context";
import { useI18n } from "@/components/i18n";
import { resourcePageQuery, resourceViewerKey } from "./resource-page-query";
import { ErrorPanel, Loading, Status } from "./shared";

const attempts = z.array(z.object({
  id: z.string(), route_id: z.string(), wire: z.string(), adapter: z.string(), model: z.string(),
  direct: z.boolean(), state: z.string(), elapsed_ms: z.number(), source: z.string(), reason: z.string(),
  error_code: z.string(), provider_status: z.number(), reference: z.string(),
}));

export function RequestAttempts({ operatorID, id }: { operatorID: string; id: string }) {
  const { t } = useI18n();
  const { session } = useProduct();
  const workspace = session?.kind === "staff" ? session.workspaces.find(w => w.operator.id === operatorID) : undefined;
  const query = useQuery(resourcePageQuery(operatorID, "requests", { q: "", status: "", cursor: "", view: "" }, resourceViewerKey(session, workspace), id));
  if (query.error) return <ErrorPanel error={query.error} />;
  if (query.isPending) return <Loading />;
  const results = attempts.safeParse(query.data.items.find(row => row.id === id)?.values.attempts);
  if (!results.success || results.data.length === 0) return null;
  return <section className="mt-6 space-y-3 border-t border-hairline pt-4">
    <h3 className="font-medium">{t("上游调用明细")}</h3>
    {results.data.map((a, index) => <article key={a.id} className="space-y-1 break-words text-sm">
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <strong>#{index + 1} · {a.model}</strong>
        <span className="tabular-nums">{a.elapsed_ms} ms</span>
      </div>
      <p>{a.wire || "—"} → {a.direct ? a.wire || a.adapter : a.adapter} · {t(a.direct ? "直接转发" : "协议转换")}</p>
      {a.wire && <p className="text-ink-secondary">{t(a.direct ? "线路可直接接收此请求" : "使用协议适配器处理请求")}</p>}
      <p>{t("计量说明")} · {a.source === "normalized_quantities" ? t("按计费分项统计") : a.source || "—"} {a.reason && " · " + a.reason}</p>
      <div className="flex items-center gap-2"><Status value={a.state} /> {a.provider_status || ""} {a.error_code}</div>
      <p className="text-xs text-ink-secondary">{t("路由编号")} · <code>{a.route_id}</code></p>
      {a.reference && <p className="text-xs text-ink-secondary">{t("上游追踪编号")} · <code>{a.reference}</code></p>}
    </article>)}
  </section>;
}
