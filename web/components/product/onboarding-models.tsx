"use client";

import { useDeferredValue, useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { request } from "@/lib/api-client";
import { selectStyle, useOnboardingCommand } from "./onboarding-connections";
import { Inventory, SourceModel, modelOperations, type RowEdit } from "./onboarding-types";
import { ErrorPanel, Notice } from "./shared";
import { ReferenceSchema } from "./record-picker";

export function ReferenceModel({
  base,
  edit,
  onEdit,
}: {
  base: string;
  edit: RowEdit;
  onEdit: (patch: RowEdit) => void;
}) {
  const { t } = useI18n();
  const [term, setTerm] = useState("");
  const search = useDeferredValue(term.trim());
  const refs = useQuery({
    queryKey: ["official-models", base, search],
    queryFn: ({ signal }) =>
      request(base + "/references/official-models?q=" + encodeURIComponent(search), ReferenceSchema, {
        signal,
      }),
    enabled: search.length >= 2,
  });
  return (
    <div className="space-y-1">
      <label className="text-sm">
        {t("原厂参考模型")}
        <Input
          value={term}
          type="search"
          onChange={(e) => setTerm(e.target.value)}
          placeholder={edit.reference_model || t("搜索模型")}
        />
      </label>
      {edit.reference_model && (
        <p className="text-xs">
          {edit.reference_provider} / {edit.reference_model}
        </p>
      )}
      {refs.isError && <ErrorPanel error={refs.error} compact />}
      {search.length >= 2 && refs.data && (
        <div className="max-h-36 overflow-y-auto">
          {refs.data.items.map((item) => (
            <button
              className="block p-1 text-left text-sm text-brand-emphasis"
              key={item.value}
              onClick={() => {
                const slash = item.value.indexOf("/");
                onEdit({
                  reference_provider: item.value.slice(0, slash),
                  reference_model: item.value.slice(slash + 1),
                });
                setTerm("");
              }}
            >
              {item.label}
            </button>
          ))}
          {!refs.data.items.length && t("未找到匹配的模型")}
        </div>
      )}
    </div>
  );
}

const verifyLabels: Record<string, string> = {
  verified: "已验证",
  submitted: "供应商已受理",
  failed: "验证失败",
  invalid_response: "供应商返回的结果格式不符",
  unavailable: "暂时无法连接供应商",
  invalid_credential: "供应商拒绝了这条连接的凭据",
  permission_denied: "凭据无权调用此能力",
  insufficient_credit: "供应商余额不足",
  invalid_model: "供应商找不到此模型",
  unsupported: "供应商不支持此能力",
  rate_limited: "供应商请求频率受限",
  invalid_request: "供应商拒绝了验证请求",
  voice_unavailable: "没有可用于验证的声音",
  submission_accepted: "供应商正在处理媒体任务",
};
const pageSize = 50;
const maxSelectedModels = 200;
export function OnboardingModels({
  base,
  connectionID,
  audit,
  selected,
  setSelected,
  edits,
  changeEdit,
  items,
  setItems,
  disabled,
  onBusy,
  discoveryStatus,
}: {
  base: string;
  connectionID: string;
  audit: boolean;
  selected: string[];
  setSelected: (ids: string[]) => void;
  edits: Record<string, RowEdit>;
  changeEdit: (id: string, p: RowEdit) => void;
  items: SourceModel[];
  setItems: (items: SourceModel[]) => void;
  disabled: boolean;
  discoveryStatus: string;
  onBusy: (busy: boolean) => void;
}) {
  const { t } = useI18n();
  const path = base + "/supplier-connections/" + encodeURIComponent(connectionID);
  const [filter, setFilter] = useState(audit ? "existing" : "new");
  const [search, setSearch] = useState("");
  const [paste, setPaste] = useState("");
  const [op, setOp] = useState<string>("chat");
  const [allowMedia, setAllowMedia] = useState(false);
  const [checking, setChecking] = useState(false);
  const [lastStatus, setStatus] = useState("");
  const status = lastStatus || discoveryStatus;
  const [open, setOpen] = useState("");
  const command = useOnboardingCommand();
  const [page, setPage] = useState(0);
  useEffect(() => {
    onBusy(command.busy || checking);
    return () => onBusy(false);
  }, [onBusy, command.busy, checking]);
  const matches = items.filter(
    (row) =>
      (filter === "all" || (filter === "existing") === !!row.public_model_id) &&
      (row.model + " " + (row.public_model_id || "")).toLowerCase().includes(search.toLowerCase().trim()),
  );
  const lastPage = Math.max(0, Math.ceil(matches.length / pageSize) - 1);
  const currentPage = Math.min(page, lastPage);
  const visible = matches.slice(currentPage * pageSize, (currentPage + 1) * pageSize);
  const selectionAfterPage = [...new Set([...selected, ...visible.map((row) => row.id)])];
  async function inventory(action: "models" | "discover") {
    const updated = await command.post(
      path + "/" + action,
      Inventory,
      action === "models" ? { models: paste } : {},
    );
    if (updated) {
      setItems(updated.items);
      setStatus(updated.discovery_status || updated.connection.discovery_status || "");
      if (action === "models") {
        setPaste("");
        setFilter("all");
      }
    }
  }
  const media = ["image_generation", "image_edit", "speech", "transcription", "video_generation"].includes(
    op,
  );
  async function verify() {
    setChecking(true);
    try {
      let next = items;
      for (const id of selected) {
        const updated = await command.post(path + "/verify", SourceModel, {
          model_id: id,
          operation: op,
          allow_media: media && allowMedia,
        });
        if (!updated) break;
        next = next.map((row) => (row.id === updated.id ? updated : row));
        setItems(next);
      }
    } finally {
      setChecking(false);
    }
  }
  const stateLabel: Record<string, string> = {
    discovered: "已读取模型",
    empty: "此连接未返回模型",
    unsupported: "请粘贴上游模型 ID",
    unauthorized: "供应商拒绝了这条连接的凭据",
    failed: "读取模型失败",
    verified: "已验证",
    failed_verification: "验证失败",
  };
  return (
    <fieldset className="space-y-4" disabled={disabled || command.busy || checking}>
      <div className="flex items-center justify-between gap-2">
        <h3 className="font-semibold">{t("选择模型")}</h3>
        <Button variant="outline" onClick={() => void inventory("discover")}>
          {t("读取模型")}
        </Button>
      </div>
      {status && <Notice>{t(stateLabel[status] || status)}</Notice>}
      <details className="text-sm">
        <summary className="cursor-pointer">{t("粘贴上游模型 ID")}</summary>
        <textarea
          className={selectStyle + " mt-2"}
          rows={3}
          aria-label={t("上游模型 ID")}
          value={paste}
          onChange={(e) => setPaste(e.target.value)}
        />
        <Button size="sm" variant="outline" disabled={!paste.trim()} onClick={() => void inventory("models")}>
          {t("加入候选列表")}
        </Button>
      </details>
      <div className="flex flex-wrap gap-2">
        <Input
          className="min-w-40 flex-1"
          type="search"
          aria-label={t("搜索模型")}
          placeholder={t("搜索模型")}
          value={search}
          onChange={(e) => {
            setPage(0);
            setSearch(e.target.value);
          }}
        />
        <select
          className={selectStyle + " sm:w-40"}
          value={filter}
          aria-label={t("筛选")}
          onChange={(e) => {
            setPage(0);
            setFilter(e.target.value);
          }}
        >
          <option value="new">{t("尚未接入")}</option>
          <option value="existing">{t("已接入")}</option>
          <option value="all">{t("全部")}</option>
        </select>
        <Button
          size="sm"
          variant="outline"
          disabled={
            selectionAfterPage.length > maxSelectedModels || selectionAfterPage.length === selected.length
          }
          onClick={() => setSelected(selectionAfterPage)}
        >
          {t("选择本页")}
        </Button>
      </div>
      <div className="max-h-[26rem] overflow-auto divide-y divide-hairline rounded-control border border-hairline">
        {!visible.length && <p className="p-4 text-sm">{t("没有匹配的模型")}</p>}
        {visible.map((row) => (
          <div key={row.id} className="p-3">
            <div className="flex items-center justify-between gap-2">
              <label className="flex min-w-0 items-center gap-2">
                <input
                  type="checkbox"
                  className="accent-brand"
                  checked={selected.includes(row.id)}
                  disabled={!selected.includes(row.id) && selected.length >= maxSelectedModels}
                  onChange={(e) =>
                    setSelected(
                      e.target.checked ? [...selected, row.id] : selected.filter((id) => id !== row.id),
                    )
                  }
                />
                <span className="break-all">{row.model}</span>
              </label>
              <Button size="sm" variant="ghost" onClick={() => setOpen(open === row.id ? "" : row.id)}>
                {t("配置")}
              </Button>
            </div>
            {(row.public_model_id || row.verification_status) && (
              <p className="pl-5 text-xs text-ink-secondary">
                {row.public_model_id}{" "}
                {t(verifyLabels[row.verification_status || ""] || row.verification_status || "")}{" "}
                {row.verified_operation}{" "}
                {t(verifyLabels[row.verification_code || ""] || row.verification_code || "")}
              </p>
            )}
            {open === row.id && (
              <div className="mt-3 space-y-3 bg-canvas p-3">
                <label className="text-sm">
                  {t("公开模型 ID")}
                  <Input
                    value={edits[row.id]?.public_model_id ?? row.public_model_id ?? ""}
                    placeholder={row.model}
                    onChange={(e) => changeEdit(row.id, { public_model_id: e.target.value })}
                  />
                </label>
                {row.context_length || row.input_token_limit || row.output_token_limit ? (
                  <div className="text-xs text-ink-secondary">
                    {t("供应商目录")} ·{" "}
                    {[
                      row.context_length ? t("上下文 {count} Token", { count: row.context_length }) : "",
                      row.input_token_limit
                        ? t("输入上限 {count} Token", { count: row.input_token_limit })
                        : "",
                      row.output_token_limit
                        ? t("输出上限 {count} Token", { count: row.output_token_limit })
                        : "",
                    ]
                      .filter(Boolean)
                      .join(" · ")}
                  </div>
                ) : null}
                <ReferenceModel
                  base={base}
                  edit={{
                    reference_provider: row.reference_provider || undefined,
                    reference_model: row.reference_model || undefined,
                    ...edits[row.id],
                  }}
                  onEdit={(patch) => changeEdit(row.id, patch)}
                />
                <p className="text-sm">{t("调用能力")}</p>
                <div className="flex flex-wrap gap-3">
                  {modelOperations.map((value) => {
                    const ops =
                      edits[row.id]?.operations ??
                      Array.from(new Set(row.capabilities?.map((c) => c.operation) || []));
                    return (
                      <label key={value} className="text-sm">
                        <input
                          type="checkbox"
                          checked={ops.includes(value)}
                          onChange={(e) =>
                            changeEdit(row.id, {
                              operations: e.target.checked ? [...ops, value] : ops.filter((x) => x !== value),
                            })
                          }
                        />{" "}
                        {value}
                      </label>
                    );
                  })}
                </div>
                {(row.public_model_id || edits[row.id]?.public_model_id) && (
                  <label className="text-sm">
                    <input
                      type="checkbox"
                      checked={!!edits[row.id]?.update_existing}
                      onChange={(e) => changeEdit(row.id, { update_existing: e.target.checked })}
                    />{" "}
                    {t("允许调整已有定价")}
                  </label>
                )}
              </div>
            )}
          </div>
        ))}
      </div>
      {matches.length > pageSize && (
        <div className="flex items-center justify-end gap-3 text-sm">
          <Button variant="outline" disabled={currentPage === 0} onClick={() => setPage(currentPage - 1)}>
            {t("上一页")}
          </Button>
          {currentPage + 1} / {lastPage + 1}
          <Button
            variant="outline"
            disabled={currentPage === lastPage}
            onClick={() => setPage(currentPage + 1)}
          >
            {t("下一页")}
          </Button>
        </div>
      )}
      <details className="text-sm">
        <summary className="cursor-pointer">{t("验证所选线路")}</summary>
        <p className="my-2">{t("每个所选模型将发送一次真实请求，供应商可能收费。")}</p>
        <div className="flex flex-wrap items-center gap-3">
          <select
            className={selectStyle + " sm:w-48"}
            value={op}
            aria-label={t("调用能力")}
            onChange={(e) => {
              setOp(e.target.value);
              setAllowMedia(false);
            }}
          >
            {modelOperations.map((v) => (
              <option key={v}>{v}</option>
            ))}
          </select>
          {media && (
            <label>
              <input type="checkbox" checked={allowMedia} onChange={(e) => setAllowMedia(e.target.checked)} />{" "}
              {t("同意产生媒体调用费用")}
            </label>
          )}
          <Button
            variant="outline"
            disabled={!selected.length || (media && !allowMedia)}
            onClick={() => void verify()}
          >
            {t("验证所选线路")} ({selected.length})
          </Button>
        </div>
      </details>
      {command.error != null && <ErrorPanel error={command.error} />}
    </fieldset>
  );
}
