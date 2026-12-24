"use client";

import { useEffect, useState, type FormEvent } from "react";
import { z } from "zod";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { locales, localeNames, type Locale } from "@/lib/i18n";
import type { ModelPool } from "@/lib/model-pool-contracts";
import { poolText } from "@/lib/pool-text";
import { ErrorPanel, useCommand } from "./shared";

const Result = z.object({
  id: z.string(),
  version: z.number(),
  review_locales: z.array(z.string()).nullish(),
});
type Target = "group" | "pool_name" | "pool";

export function PoolContentEditor({
  operatorID,
  pool,
  onBlockedChange,
}: {
  operatorID: string;
  pool: ModelPool;
  onBlockedChange: (value: boolean) => void;
}) {
  const { t, locale } = useI18n();
  const [language, setLanguage] = useState<Locale>(locale);
  const [kind, setKind] = useState<Target>("pool");
  // Keep revision and source paired with the actual text the operator read.
  const [source, setSource] = useState(pool);
  const [drafts, setDrafts] = useState<Record<string, string>>({});
  const [saved, setSaved] = useState("");
  const command = useCommand(`/api/v1/operators/${encodeURIComponent(operatorID)}/model-group-content`, Result);
  const locked = command.busy || command.unresolved;
  useEffect(() => {
    onBlockedChange(command.busy);
    return () => onBlockedChange(false);
  }, [command.busy, onBlockedChange]);
  const group = kind === "group";
  const name = kind === "pool_name";
  const original = group ? source.group_name : name ? source.name : source.description;
  const values = group ? source.group_names : name ? source.names : source.descriptions;
  const review = group ? source.review_names : name ? source.review_pool_names : source.review_descriptions;
  const id = group ? source.group_id : source.id;
  const version = group ? source.group_version : source.version;
  const key = kind + "/" + language;
  const text = drafts[key] ?? values?.[language] ?? "";
  const limit = group ? 80 : name ? 200 : 1000;
  const dirty = !!text.trim() && (text.trim() !== values?.[language] || review?.includes(language));
  const stateLabel = (lang: Locale) => {
    if (review?.includes(lang)) return t("原文有变，请复核");
    if (values?.[lang]) return t("有译文");
    return original || values?.en ? t("使用回退") : t("缺失");
  };
  async function submit(e: FormEvent) {
    e.preventDefault();
    if (!id || !version || !dirty || command.busy) return;
    const result = await command.run(
      command.unresolved
        ? undefined
        : {
            kind,
            id,
            expected_version: version,
            replace: true,
            values: { [language]: text.trim() },
          },
    );
    if (!result) return;
    const translated = { ...values, [language]: text.trim() };
    setSource((current) =>
      group
        ? { ...current, group_names: translated, review_names: result.review_locales, group_version: result.version }
        : name ? { ...current, names: translated, review_pool_names: result.review_locales, version: result.version }
        : { ...current, descriptions: translated, review_descriptions: result.review_locales, version: result.version },
    );
    setSaved(key);
  }
  const change = (value: string) => {
    setSaved("");
    setDrafts((current) => ({ ...current, [key]: value }));
  };
  const shown = poolText(source, language);
  const fallback = group ? shown.group : name ? shown.name : shown.description;
  const labels = {group:t("分组名称"),pool_name:t("模型池名称"),pool:t("模型池简介")};
  return (
    <form className="max-w-2xl space-y-5" onSubmit={submit}>
      <fieldset disabled={locked} className="space-y-5">
        <div className="flex flex-wrap gap-2">
          {(["pool_name", "pool", "group"] as const).map((tab) => (
            <Button
              type="button"
              key={tab}
              size="sm"
              aria-pressed={kind === tab}
              variant={kind === tab ? "default" : "outline"}
              disabled={tab === "group" && !source.group_id}
              onClick={() => setKind(tab)}
            >
              {labels[tab]}
            </Button>
          ))}
        </div>
        <div className="space-y-1 border-l-2 border-hairline pl-3 text-sm">
          <p className="text-xs text-ink-mute">{t(group ? "分组原名 · 组内所有池共用" : name ? "模型池原名" : "模型池原简介")}</p>
          <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{original || "—"}</p>
        </div>
        <div className="grid grid-cols-2 gap-1.5 sm:grid-cols-4" role="group" aria-label={t("译文语言")}>
          {locales.map((lang) => (
            <button
              key={lang}
              type="button"
              aria-pressed={lang === language}
              className="rounded-control border border-hairline px-2.5 py-2 text-left text-sm hover:bg-canvas aria-pressed:border-brand aria-pressed:bg-brand/5"
              onClick={() => setLanguage(lang)}
            >
              <span>{localeNames[lang]}</span>
              <span className={review?.includes(lang) ? "block text-xs text-hold" : "block text-xs text-ink-secondary"}>
                {stateLabel(lang)}
              </span>
            </button>
          ))}
        </div>
        <label className="block space-y-2 text-sm">
          <span className="flex justify-between gap-2">
            {localeNames[language]} · {labels[kind]}
            <span className="text-xs text-ink-mute">
              {Array.from(text).length} / {limit}
            </span>
          </span>
          {group || name ? (
            <Input lang={language} value={text} maxLength={limit} onChange={(e) => change(e.target.value)} />
          ) : (
            <textarea
              lang={language}
              value={text}
              maxLength={limit}
              onChange={(e) => change(e.target.value)}
              className="min-h-32 w-full rounded-control border border-hairline bg-canvas-raised px-3 py-2"
            />
          )}
        </label>
        {!values?.[language] && !!fallback && (
          <p className="text-xs text-ink-secondary [overflow-wrap:anywhere]">
            {t("当前回退内容")} · {fallback}
          </p>
        )}
      </fieldset>
      {!!command.error && <ErrorPanel error={command.error} />}
      <div className="flex flex-wrap items-center gap-3">
        <Button type="submit" disabled={!dirty || command.busy}>
          {t(command.unresolved ? "重试本次操作" : "保存当前语言")}
        </Button>
        {saved === key && (
          <span role="status" className="text-sm text-success">
            {t("已保存")}
          </span>
        )}
      </div>
    </form>
  );
}
