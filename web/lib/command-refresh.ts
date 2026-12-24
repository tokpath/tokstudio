import type { QueryClient, QueryKey } from "@tanstack/react-query";
import type { Session } from "./contracts";

const operatorGroups = [
  ["atg", "orders","commissions","gifts","marketing","customers", "customer-context", "payments", "withdrawals", "ledger", "reports", "procurement", "overview"],
  ["pricing", "marketing", "commissions", "gifts", "customers", "customer-context", "overview"],
  ["operators", "procurement", "procurement-invoices", "overview"],
  ["requests", "calls", "customer-context", "jobs", "supplier-costs", "reports", "overview"],
  ["catalog", "model-pools", "model-group-content", "providers", "routes", "supplier-quality", "bifrost", "pricing", "public-model-batches", "supplier-model-batches", "supplier-connections"],
  ["takeovers", "exits", "business-status", "overview"],
  ["branding", "channel-themes", "domains"],
];

const operatorAliases: Record<string, string> = {
  "supplier-quality": "supplier-quality", "calls": "calls", "operator-call": "calls",
  "financial-report": "reports", "data-exports": "exports", "channel-invitation": "customers",
  "notification-details": "notifications", "notification-unread": "notifications",
};

const customerGroups = [
  ["atg", "orders", "credits", "credit-sources", "referrals", "commissions", "activities"],
  ["notifications", "notification-unread"],
  ["account", "email", "closing"],
  ["keys", "models", "model-pools"],
];

function resourcesAffected(resource: string, groups: string[][]) {
  return new Set([resource, ...groups.filter(group => group.includes(resource)).flat()]);
}

export function operatorQueryScope(key: QueryKey): string | undefined {
  const [kind, location] = key;
  if (typeof location !== "string") return;
  if (location.startsWith("/api/v1/operators/")) return location.split("/")[4];
  if (location.startsWith("/api/v1/")) return;
  if (kind === "operator-home" || (typeof kind === "string" && kind in operatorAliases)) return encodeURIComponent(location);
}

function queryResource(key: QueryKey): string {
  const [kind, location, target] = key;
  if (kind === "operator-home") return String(target);
  if (kind === "invoice-files") return "invoices";
  if (kind === "notification-unread") return "notification-unread";
  if (typeof location === "string" && location.startsWith("/api/v1/operators/")) return location.split(/[/?]/)[5] || "";
  if (typeof location === "string" && location.startsWith("/api/v1/me/")) return location.split(/[/?]/)[4] || "";
  return operatorAliases[String(kind)] || String(kind);
}

export function refreshCommandQueries(cache: QueryClient, path: string, currentPath: string) {
  const [space, identifier, resource, , action] = path.split("?")[0].split("/").slice(3);
  if (space === "operators" && resource) {
    const affected = resourcesAffected(resource, operatorGroups);
    if (affected.has("notifications")) affected.add("notification-unread");
    if (resource === "staff") affected.add("business-status");
    if (resource === "invoices" || resource === "procurement-invoices") affected.add("invoices");
    if (resource==="requests" && action==="correct_charge") affected.add("ledger");
    const takeoverExecuted = resource === "takeovers" && action === "execute";
    if (takeoverExecuted) {
      for (const item of ["customers", "customer-context", "orders", "ledger", "commissions", "reports", "calls"]) affected.add(item);
    }
    const refreshSession = ["staff", "branding", "channel-themes", "domains", "takeovers", "operators"].includes(resource);
    const refreshPublic = [...affected].some(item => ["branding", "channel-themes", "domains", "business-status", "mail", "pricing", "catalog", "providers", "routes"].includes(item));
    const [, route, routeOperator, routeResource] = currentPath.split("/");
    const session = cache.getQueryData<Session>(["session"]);
    const currentResource = route === "manage" && routeOperator === identifier && session?.kind === "staff"
      && session.workspaces.some(workspace => encodeURIComponent(workspace.operator.id) === identifier) ? routeResource : undefined;
    void cache.invalidateQueries({ predicate: query => {
      const { queryKey } = query;
      const [kind] = queryKey;
      if (kind === "session") return refreshSession;
      if (kind === "public-context" || kind === "public-models") return refreshPublic;
      if (operatorQueryScope(queryKey) !== identifier) return false;
      const name = queryResource(queryKey);
      // A completed takeover transfers responsibilities across the workspace.
      // Inactive queries can read the transferred records when opened again.
      return affected.has(name) || kind === "references" || kind === "reference-label"
        || (query.isActive() ? name === currentResource : takeoverExecuted);
    } });
    return;
  }
  if (space === "me" && identifier) {
    const affected = resourcesAffected(identifier, customerGroups);
    if (identifier === "atg") affected.add("notification-unread");
    if (identifier === "account" && resource === "waive-credits") {
      affected.add("credits");
      affected.add("credit-sources");
    }
    void cache.invalidateQueries({ predicate: ({ queryKey }) => {
      if (queryKey[0] === "session") return affected.has("account");
      return !operatorQueryScope(queryKey) && affected.has(queryResource(queryKey));
    } });
    return;
  }
}
