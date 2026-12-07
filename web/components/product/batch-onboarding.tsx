"use client";

import { useEffect, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { billingLabel } from "@/lib/model-billing";
import type { Translator } from "@/lib/i18n";
import { useI18n } from "@/components/i18n";
import { restoreDraft, saveDraft } from "./onboarding-draft";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { request } from "@/lib/api-client";
import { OnboardingConnections, useOnboardingCommand } from "./onboarding-connections";
import { OnboardingModels } from "./onboarding-models";
import { OnboardingPrices, targets, type Policy } from "./onboarding-prices";
import { Connection, Inventory, Preview, Published, type RowEdit } from "./onboarding-types";
import { ErrorPanel, Loading, Notice, When } from "./shared";

const statusLabels: Record<string, string> = {
  ready: "可发布",
  needs_review: "需要核对",
  blocked: "需补齐配置",
  existing: "已符合",
  published: "已发布",
  can_complete: "可补齐配置",
  proposed: "拟授权",
  authorized: "已授权",
  unavailable: "不可用",
  unlisted: "未上架",
  listed: "已上架",
  skipped: "已跳过",
  scheduled: "待生效",
  unchanged: "已符合",
  conflict: "版本冲突",
  failed: "失败",
  available: "可用",
};

const evidenceLabels: Record<string, string> = {
  probe: "已验证",
  probe_failed: "验证失败",
  manual: "人工选择",
  configured: "已有配置",
  catalog_suggestion: "原厂目录与连接协议匹配",
  supplier_and_official: "供应商和原厂目录一致",
  supplier: "供应商目录",
  official: "原厂目录",
};
const priceMethods: Record<string, string> = {
  official: "按参考价计算",
  manual: "人工定价",
  preserved: "保留原价",
  manual_required: "请填写单价",
};
function reviewMessages(
  t: Translator,
  details: { template: string; params?: Record<string, string> }[] | null | undefined,
  fallback: string[] | null | undefined,
) {
  return details?.length
    ? details.map((detail) => t(detail.template, detail.params))
    : (fallback || []).map((message) => t(message));
}

export function BatchOnboarding({
  operatorID,
  staffID,
  canPrice,
}: {
  operatorID: string;
  staffID: string;
  canPrice: boolean;
}) {
  const { t } = useI18n();
  const [mode, setMode] = useState<"import" | "audit" | null>(null);
  return (
    <div className="mb-6">
      {mode ? (
        <OnboardingProcess
          key={mode}
          draftKey={["tokstudio", "onboarding", operatorID, staffID, mode].join(":")}
          base={"/api/v1/operators/" + encodeURIComponent(operatorID)}
          canPrice={canPrice}
          audit={mode === "audit"}
          close={() => setMode(null)}
        />
      ) : (
        <div className="flex flex-wrap gap-2">
          <Button onClick={() => setMode("import")}>{t("批量接入模型")}</Button>
          {canPrice && (
            <Button variant="outline" onClick={() => setMode("audit")}>
              {t("核对已有模型")}
            </Button>
          )}
        </div>
      )}
    </div>
  );
}

function OnboardingProcess({
  base,
  audit,
  canPrice,
  close,
  draftKey,
}: {
  base: string;
  audit: boolean;
  canPrice: boolean;
  close: () => void;
  draftKey: string;
}) {
  const { t } = useI18n();
  const cache = useQueryClient();
  const [draft] = useState(() => restoreDraft(draftKey));
  const [connection, setConnection] = useState<Connection | undefined>(draft?.connection);
  const [selected, setSelected] = useState<string[]>(draft?.selected || []);
  const [edits, setEdits] = useState<Record<string, RowEdit>>(draft?.edits || {});
  const [policy, setPolicy] = useState<Policy>(
    draft?.policy || { retail: "0.75", list: true, buyers: [], date: "" },
  );
  const [preparingChanges, setPreparingChanges] = useState(false);
  const auditOnly = audit && !preparingChanges;
  const [preview, setPreview] = useState<Preview>();
  const [result, setResult] = useState<Published>();
  const [revised, setRevised] = useState(false);
  useEffect(
    () => saveDraft(draftKey, { connection, selected, edits, policy }),
    [draftKey, connection, selected, edits, policy],
  );
  const command = useOnboardingCommand();
  const [inventoryBusy, setInventoryBusy] = useState(false);
  const busy = command.busy || inventoryBusy;
  const path = base + "/supplier-connections/" + encodeURIComponent(connection?.id || "") + "/models";
  const models = useQuery({
    queryKey: ["connection-inventory", path],
    queryFn: ({ signal }) => request(path, Inventory, { signal }),
    enabled: !!connection,
  });
  function invalidate() {
    setRevised(true);
    setResult(undefined);
  }
  function selectConnection(v: Connection | undefined) {
    setConnection(v);
    setSelected([]);
    setEdits({});
    setPreview(undefined);
    invalidate();
  }
  async function discoverSaved(saved: Connection) {
    selectConnection(saved);
    const endpoint = base + "/supplier-connections/" + encodeURIComponent(saved.id);
    const updated = await command.post(endpoint + "/discover", Inventory, {});
    if (!updated) return;
    const key = ["connection-inventory", endpoint + "/models"];
    await cache.cancelQueries({ queryKey: key });
    cache.setQueryData(key, updated);
  }
  function edit(id: string, patch: RowEdit) {
    setEdits((old) => ({ ...old, [id]: { ...old[id], ...patch } }));
    invalidate();
  }
  async function calculate(reviewOnly = auditOnly) {
    if (!connection) return;
    const targetPrices = targets(policy.buyers);
    const rows = selected.map((id) => {
      const { buyerPrices, ...options } = edits[id] || {};
      const customized = buyerPrices
        ? targetPrices.map((b) => ({ ...b, overrides: buyerPrices[b.operator_id] }))
        : undefined;
      return { model_id: id, ...options, targets: customized };
    });
    const p = await command.post(base + "/onboarding/preview", Preview, {
      connection_id: connection.id,
      audit: reviewOnly,
      defaults: {
        retail_multiplier: policy.retail,
        list: policy.list,
        targets: targetPrices,
        effective_at: policy.date ? new Date(policy.date).toISOString() : undefined,
      },
      rows,
    });
    if (p) {
      setPreview(p);
      setRevised(false);
      setResult(undefined);
    }
  }
  const tooManyTargets = selected.length * policy.buyers.length > 200;
  const ready = preview?.rows.filter((row) => row.status === "ready") || [];
  async function publish() {
    if (!preview || revised || !ready.length) return;
    const r = await command.post(base + "/onboarding/publish", Published, {
      preview_id: preview.preview_id,
      model_ids: ready.map((row) => row.model_id),
    });
    if (r) {
      setResult(r);
      const completed = new Set(
        r.rows
          .filter((row) => ["published", "scheduled", "unchanged"].includes(row.status))
          .map((row) => row.model_id),
      );
      setSelected((ids) => ids.filter((id) => !completed.has(id)));
      setEdits((old) => Object.fromEntries(Object.entries(old).filter(([id]) => !completed.has(id))));
      await cache.invalidateQueries({ queryKey: ["connection-inventory", path] });
      await cache.invalidateQueries({
        predicate: (q) => q.queryKey[0] === "resource" && String(q.queryKey[1]).startsWith(base + "/"),
      });
    }
  }
  function priceOverride(row: string, buyer: string, component: string, amount: string) {
    const e = edits[row] || {};
    const changed = { ...(buyer ? e.buyerPrices?.[buyer] : e.overrides) };
    if (amount === "") delete changed[component];
    else changed[component] = amount;
    edit(row, buyer ? { buyerPrices: { ...e.buyerPrices, [buyer]: changed } } : { overrides: changed });
  }
  return (
    <Card className="space-y-6 border-brand/35">
      <header className="flex items-center justify-between">
        <h2 className="text-xl font-semibold">{t(auditOnly ? "核对已有模型" : "批量接入模型")}</h2>
        <Button size="sm" variant="ghost" disabled={busy} onClick={close}>
          {t("关闭")}
        </Button>
      </header>
      <OnboardingConnections
        base={base + "/supplier-connections"}
        active={connection}
        onSaved={discoverSaved}
        onChange={selectConnection}
        disabled={busy}
      />
      {connection && (
        <>
          <hr />
          <OnboardingModels
            key={connection.id + ":" + connection.version}
            base={base}
            connectionID={connection.id}
            audit={audit}
            selected={selected}
            setSelected={(ids) => {
              setSelected(ids);
              invalidate();
            }}
            edits={edits}
            changeEdit={edit}
            items={models.data?.items || []}
            discoveryStatus={models.data?.discovery_status || models.data?.connection.discovery_status || ""}
            onBusy={setInventoryBusy}
            setItems={(items) => {
              cache.setQueryData<InventoryData>(["connection-inventory", path], (old) => ({
                ...old,
                connection,
                items,
              }));
              invalidate();
            }}
            disabled={command.busy}
          />
          {models.isPending && <Loading />}
          {models.isError && <ErrorPanel error={models.error} retry={() => void models.refetch()} />}
          <hr />
          {canPrice && (
            <>
              <OnboardingPrices
                base={base}
                value={policy}
                change={(value) => {
                  setPolicy(value);
                  invalidate();
                }}
                disabled={busy}
              />
              {tooManyTargets && <Notice>{t("每批最多处理 200 个模型与下级的组合，请减少选择。")}</Notice>}
              <Button onClick={() => void calculate()} disabled={busy || !selected.length || tooManyTargets}>
                {t("预览变更")} ({selected.length})
              </Button>
            </>
          )}
        </>
      )}
      {command.error != null && <ErrorPanel error={command.error} />}
      {preview && (
        <section className="space-y-3 border-t border-hairline pt-4">
          <h3 className="font-semibold">{t("变更预览")}</h3>
          {preview.expires_at && (
            <p className="text-xs text-ink-mute">
              {t("预览有效至")} <When value={preview.expires_at} />
            </p>
          )}
          {preview.fx_issue && (
            <Notice>
              {preview.fx_issue_detail
                ? t(preview.fx_issue_detail.template, preview.fx_issue_detail.params)
                : t(preview.fx_issue)}
            </Notice>
          )}
          {preview.fx_quote && (
            <p className="text-sm">
              {preview.fx_quote.base_currency} → {preview.fx_quote.quote_currency} · {preview.fx_quote.rate} ·{" "}
              {preview.fx_quote.source} {preview.fx_quote.as_of && <When value={preview.fx_quote.as_of} />}
            </p>
          )}
          {preview.rows.map((row) => (
            <details
              key={row.model_id}
              className="rounded-control border border-hairline p-3"
              open={row.status === "blocked" || row.status === "needs_review" ? true : undefined}
            >
              <summary className="cursor-pointer text-sm font-medium">
                {row.public_model_id ||
                  models.data?.items.find((m) => m.id === row.model_id)?.model ||
                  row.model_id}{" "}
                · {t(statusLabels[row.status] || row.status)}
              </summary>
              {reviewMessages(t, row.issue_details, row.issues).map((m, i) => (
                <p key={i} className="mt-1 text-sm text-danger">
                  {m}
                </p>
              ))}
              {reviewMessages(t, row.difference_details, row.differences).map((m, i) => (
                <p key={i} className="mt-1 text-sm">
                  {m}
                </p>
              ))}
              <p className="text-xs text-ink-mute">
                {[row.reference_provider, row.reference_model].filter(Boolean).join("/")}{" "}
                {row.operations
                  ?.map((op) =>
                    [op, t(evidenceLabels[row.capability_evidence?.[op] || ""] || "")]
                      .filter(Boolean)
                      .join(" · "),
                  )
                  .join(" / ")}
              </p>
              {row.official && (
                <p className="text-xs text-ink-secondary">
                  {row.official.source} · {t("目录同步时间")} <When value={row.official.synced_at} /> ·{" "}
                  {row.official.input_modalities?.join(", ")} → {row.official.output_modalities?.join(", ")}
                  {row.official.limits.context > 0 &&
                    " · " + t("上下文 {count} Token", { count: row.official.limits.context })}
                  {row.official.limits.output > 0 &&
                    " · " + t("输出上限 {count} Token", { count: row.official.limits.output })}
                </p>
              )}
              {row.targets?.map((target) => (
                <p key={target.operator_id} className="text-xs">
                  {target.name || target.operator_id} ·{" "}
                  {t(statusLabels[target.authorization || ""] || target.authorization || "")} ·{" "}
                  {t(statusLabels[target.listing || ""] || target.listing || "")}
                </p>
              ))}
              {!!row.prices?.length && (
                <div className="mt-2 overflow-x-auto">
                  <table className="w-full text-left text-sm">
                    <thead>
                      <tr>
                        {["定价对象", "计费项目", "参考单价", "原 ATG 单价", "ATG 单价"].map((k) => (
                          <th key={k} className="p-1">
                            {t(k)}
                          </th>
                        ))}
                      </tr>
                    </thead>
                    <tbody>
                      {row.prices.map((p) => {
                        const buyer = p.buyer_id || "",
                          id = row.model_id,
                          override = buyer
                            ? edits[id]?.buyerPrices?.[buyer]?.[p.component]
                            : edits[id]?.overrides?.[p.component];
                        return (
                          <tr key={buyer + ":" + p.component}>
                            <td className="p-1">
                              {buyer
                                ? policy.buyers.find((b) => b.value === buyer)?.label || buyer
                                : t("客户零售价")}
                            </td>
                            <td>
                              {billingLabel(p.label || p.component, t, p.component)} / {p.per} {p.unit}
                            </td>
                            <td>
                              {p.source_price ?? "—"} {p.source_currency}
                              <small className="block text-ink-mute">
                                {[p.source, p.source_provider, p.source_model, p.source_component]
                                  .filter(Boolean)
                                  .join(" · ")}
                              </small>
                            </td>
                            <td>{p.previous_atg ?? "—"}</td>
                            <td>
                              <small>{t(priceMethods[p.method || ""] || "")}</small>
                              <Input
                                aria-label={t("ATG 单价") + " " + p.component + " " + buyer}
                                inputMode="decimal"
                                disabled={busy}
                                value={override ?? p.amount_atg ?? ""}
                                onChange={(e) => priceOverride(id, buyer, p.component, e.target.value)}
                              />
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              )}
            </details>
          ))}
          {revised && <Notice>{t("配置已变更，请重新预览。")}</Notice>}
          {auditOnly && (
            <Button
              variant="outline"
              disabled={busy || revised || !selected.length}
              onClick={() => {
                setPreparingChanges(true);
                setPreview(undefined);
                void calculate(false);
              }}
            >
              {t("根据核对结果准备变更")}
            </Button>
          )}
          {!auditOnly && (
            <Button disabled={busy || !ready.length || revised || !!result} onClick={() => void publish()}>
              {t("发布已就绪模型")} ({ready.length})
            </Button>
          )}
        </section>
      )}
      {result && (
        <section aria-live="polite">
          <h3 className="font-semibold">{t("发布结果")}</h3>
          {result.rows.map((r) => (
            <div key={r.model_id} className="mt-2 text-sm">
              <strong>
                {r.public_model_id ||
                  models.data?.items.find((m) => m.id === r.model_id)?.model ||
                  r.model_id}
              </strong>{" "}
              · {t(statusLabels[r.status] || r.status)}
              {r.targets?.map((target) => (
                <p key={target.operator_id}>
                  {target.name ||
                    policy.buyers.find((b) => b.value === target.operator_id)?.label ||
                    target.operator_id}{" "}
                  · {t(statusLabels[target.authorization || ""] || target.authorization || "")} ·{" "}
                  {t(statusLabels[target.listing || ""] || target.listing || "")}
                </p>
              ))}
              {[
                ...reviewMessages(t, r.issue_details, r.issues),
                ...reviewMessages(t, r.difference_details, r.differences),
              ].map((s, i) => (
                <p key={i}>{s}</p>
              ))}
            </div>
          ))}
        </section>
      )}
    </Card>
  );
}
type InventoryData = import("zod").infer<typeof Inventory>;
