"use client";

import { useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import { newActionKey, request, APIError } from "@/lib/api-client";
import { ErrorPanel } from "./shared";
import { adapters, Connection, ConnectionList } from "./onboarding-types";

export const selectStyle =
  "min-h-11 w-full rounded-control border border-hairline bg-canvas-raised px-3 text-sm";
export function useOnboardingCommand() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>();
  const pending = useRef(false);
  const previous = useRef<{ path: string; body: unknown; key: string } | null>(null);
  async function post<T>(path: string, schema: z.ZodType<T>, body: unknown): Promise<T | undefined> {
    if (pending.current) return;
    const last = previous.current;
    const key =
      last && last.path === path && JSON.stringify(last.body) === JSON.stringify(body)
        ? last.key
        : newActionKey();
    previous.current = { path, body, key };
    pending.current = true;
    setBusy(true);
    setError(undefined);
    try {
      const result = await request(path, schema, { method: "POST", body, actionKey: key, timeoutMs: 120000 });
      previous.current = null;
      return result;
    } catch (err) {
      if (err instanceof APIError && !err.retryable) previous.current = null;
      setError(err);
    } finally {
      pending.current = false;
      setBusy(false);
    }
  }
  return { post, busy, error };
}

export function OnboardingConnections({
  base,
  active,
  onChange,
  onSaved,
  disabled,
}: {
  base: string;
  active?: Connection;
  onChange: (connection: Connection | undefined) => void;
  onSaved: (connection: Connection) => Promise<void>;
  disabled: boolean;
}) {
  const { t } = useI18n();
  const list = useQuery({
    queryKey: ["supplier-connections", base],
    queryFn: ({ signal }) => request(base, ConnectionList, { signal }),
  });
  const [editing, setEditing] = useState<"new" | "edit" | null>(null);
  const [name, setName] = useState("");
  const [address, setAddress] = useState("");
  const [secret, setSecret] = useState("");
  const [adapter, setAdapter] = useState("");
  const command = useOnboardingCommand();
  function edit(mode: "new" | "edit") {
    setName(mode === "edit" ? active?.name || "" : "");
    setAddress(mode === "edit" ? active?.base_url || "" : "");
    setAdapter(mode === "edit" ? active?.adapter || "" : "");
    setSecret("");
    setEditing(mode);
  }
  async function save() {
    const existing = editing === "edit" ? active : undefined;
    const saved = await command.post(base, Connection, {
      ...(existing
        ? {
            id: existing.id,
            expected_version: existing.version,
            credential_id: existing.credential_id || existing.id,
          }
        : {}),
      name: name.trim(),
      base_url: address.trim(),
      api_key: secret,
      adapter,
    });
    if (saved) {
      setEditing(null);
      setSecret("");
      await onSaved(saved);
      void list.refetch();
    }
  }
  return (
    <fieldset disabled={disabled || command.busy} className="space-y-4">
      <legend className="mb-2 font-semibold">{t("供应商连接")}</legend>
      <div className="flex flex-wrap items-end gap-2">
        <label className="min-w-56 flex-1 text-sm">
          {t("已保存的连接")}
          <select
            className={selectStyle}
            value={active?.id || ""}
            onChange={(e) => {
              onChange(list.data?.items.find((i) => i.id === e.target.value));
              setEditing(null);
              setSecret("");
            }}
          >
            <option value="">{t("请选择")}</option>
            {list.data?.items.map((c) => (
              <option key={c.id} value={c.id}>
                {c.name}
              </option>
            ))}
          </select>
        </label>
        <Button variant="outline" onClick={() => edit("new")}>
          {t("添加连接")}
        </Button>
        {active && (
          <Button variant="outline" onClick={() => edit("edit")}>
            {t("编辑连接")}
          </Button>
        )}
      </div>
      {list.isError && <ErrorPanel error={list.error} retry={() => void list.refetch()} />}
      {editing && (
        <div className="grid gap-3 rounded-control border border-hairline p-4 sm:grid-cols-2">
          <label className="text-sm">
            {t("连接名称")}
            <Input value={name} maxLength={80} onChange={(e) => setName(e.target.value)} />
          </label>
          <label className="text-sm">
            API Base URL
            <Input type="url" value={address} onChange={(e) => setAddress(e.target.value)} />
          </label>
          <label className="text-sm">
            {t("供应商密钥")}
            <Input
              type="password"
              autoComplete="new-password"
              value={secret}
              onChange={(e) => setSecret(e.target.value)}
            />
          </label>
          <label className="text-sm">
            {t("接口协议")}
            <select className={selectStyle} value={adapter} onChange={(e) => setAdapter(e.target.value)}>
              <option value="">{t("自动识别")}</option>
              {adapters.map((id) => (
                <option key={id}>{id}</option>
              ))}
            </select>
          </label>
          <div className="flex gap-2">
            <Button
              disabled={!name.trim() || !address.trim() || (!secret.trim() && editing === "new")}
              onClick={() => void save()}
            >
              {t("保存并读取模型")}
            </Button>
            <Button
              variant="ghost"
              onClick={() => {
                setEditing(null);
                setSecret("");
              }}
            >
              {t("取消")}
            </Button>
          </div>
        </div>
      )}
      {active && !editing && (
        <p className="break-all text-xs text-ink-secondary">
          {active.adapter} · {active.base_url}
        </p>
      )}
      {command.error != null && <ErrorPanel error={command.error} />}
    </fieldset>
  );
}
