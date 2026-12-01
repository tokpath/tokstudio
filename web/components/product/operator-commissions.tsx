"use client";

import { useEffect, useId, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { useSearchParams } from "next/navigation";
import { useI18n } from "@/components/i18n";
import { canReadResource } from "@/lib/navigation";
import { allowNavigation } from "@/lib/navigation-guard";
import { Button } from "@/components/ui/button";
import { useProduct } from "./context";
import { ResourceScreen } from "./operator-resources";
import { prefetchOperatorResource } from "./resource-page-query";
import { Empty, Heading } from "./shared";

const sections = [
  { id: "rules", label: "分佣规则", resource: "commissions", view: "", description: "设置注册赠送、KOL 资格门槛、两级分佣和最低提现金额。" },
  { id: "requests", label: "提现申请", resource: "withdrawals", view: "requests", description: "先审批，再登记实际付款。登记完成后申请结束。如果确认没有付款，可以终止申请并释放占用。" },
] as const;

function location(record?: string) {
  const params = new URLSearchParams(typeof window === "undefined" ? "" : window.location.search);
  return { section: params.get("section") || "", record: params.get("record") || record };
}

export function OperatorCommissionsScreen({ operatorID, record }: { operatorID: string; record?: string }) {
  const { t } = useI18n();
  const { session } = useProduct();
  const cache = useQueryClient();
  const workspace = session?.kind === "staff" ? session.workspaces.find(item => item.operator.id === operatorID) : undefined;
  const search = useSearchParams();
  const [local, setLocal] = useState(() => location(record));
  const current = search ? { section: search.get("section") || "", record: search.get("record") || undefined } : local;
  const panel = useId();
  const available = sections.filter(item => canReadResource(workspace, item.resource));
  const selected = available.find(item => item.id === current.section) || available.find(item => item.id === "rules") || available.find(item => item.id === "requests");
  useEffect(() => {
    if (search) return;
    const restore = () => setLocal(location());
    window.addEventListener("popstate", restore);
    return () => window.removeEventListener("popstate", restore);
  }, [search]);
  useEffect(() => { if (!search) setLocal(location(record)); }, [operatorID, record, search]);
  useEffect(() => {
    if (!selected) return;
    const url = new URL(window.location.href);
    if (url.pathname !== `/manage/${encodeURIComponent(operatorID)}/commissions` || (url.searchParams.get("section") || "") !== current.section) return;
    url.searchParams.delete("view");
    url.searchParams.set("section", selected.id);
    if (url.href !== window.location.href) window.history.replaceState(null, "", url);
  }, [current.section, operatorID, selected?.id]);
  if (!selected) return <Empty title={t("没有查看权限")}>{t("此页面需要当前经营方明确授予相应权限。")}</Empty>;
  const prepare = (item: typeof sections[number]) => {
    if (item.id !== selected.id && workspace && session?.kind === "staff") prefetchOperatorResource(cache, session, workspace, item.resource, item.view);
  };
  const select = (item: typeof sections[number]) => {
    if (item.id === selected.id || !allowNavigation()) return;
    prepare(item);
    const url = new URL(window.location.href);
    for (const key of ["q", "status", "cursor", "previous", "view", "record", "returnTo"]) url.searchParams.delete(key);
    url.searchParams.set("section", item.id);
    window.history.pushState(null, "", url);
    if (!search) setLocal({ section: item.id, record: undefined });
  };
  return <>
    <Heading eyebrow={t("营销与推广")} title={t("邀请与分佣")} description={t("注册奖励、分佣规则和佣金提现在此统一管理。")}/>
    <div role="tablist" aria-label={t("邀请与分佣事项")} className="mb-5 flex flex-wrap gap-2">{available.map(item => <Button key={item.id} id={`${panel}-${item.id}`} role="tab" aria-selected={selected.id === item.id} aria-controls={panel} variant={selected.id === item.id ? "default" : "outline"} onMouseEnter={() => prepare(item)} onFocus={() => prepare(item)} onClick={() => select(item)}>{t(item.label)}</Button>)}</div>
    <section role="tabpanel" id={panel} aria-labelledby={`${panel}-${selected.id}`}>
      <p className="mb-5 text-sm leading-7 text-ink-secondary">{t(selected.description)}</p>
      <ResourceScreen key={`${operatorID}:${selected.id}:${current.record || "all"}`} operatorID={operatorID} resource={selected.resource} controlledView={selected.view} embedded record={selected.id === "requests" ? current.record : undefined}/>
    </section>
  </>;
}
