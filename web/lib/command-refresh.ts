import type { QueryClient, QueryKey } from "@tanstack/react-query";
import type { Session } from "./contracts";

const operatorGroups = [
  ["orders", "order-context", "customer-context", "payments", "receipt-valuations", "refunds", "withdrawals", "balance-withdrawals", "ledger", "reconciliation", "reports", "procurement", "coverage", "overview"],
  ["plans", "pricing", "marketing", "commissions", "gifts", "customers", "customer-context", "coverage", "overview"],
  ["operators", "contracts", "procurement", "procurement-invoices", "coverage", "alerts", "overview"],
  ["requests", "order-context", "customer-context", "jobs", "supplier-costs", "reports", "overview"],
  ["catalog", "model-pools", "providers", "routes", "bifrost", "subscription-pools", "pricing", "public-model-batches", "supplier-model-batches", "supplier-connections"],
  ["takeovers", "exits", "business-status", "coverage", "overview"],
  ["branding", "channel-themes", "domains"],
];

const operatorAliases: Record<string, string> = {
  "financial-report": "reports", "data-exports": "exports", "channel-invitation": "customers",
  "notification-details": "notifications", "notification-unread": "notifications", "procurement-payment": "procurement",
};

const customerGroups = [
  ["orders", "order-detail", "topups", "plans", "subscriptions", "purchase-plans", "plan-offers", "credits", "credit-sources", "referrals", "commissions", "activities", "customer-activities"],
  ["withdrawals", "balance-withdrawals", "refunds", "refund-destinations", "credits", "commissions"],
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
  if (kind === "operator-home" || kind === "subscription-pools" || (typeof kind === "string" && kind in operatorAliases)) return encodeURIComponent(location);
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
    if (resource === "payment-methods" || resource === "coverage" || resource === "staff") affected.add("business-status");
    if (resource === "invoices" || resource === "procurement-invoices") affected.add("invoices");
    if (resource === "supplier-costs") affected.add("subscription-pools");
    if (resource === "requests" && action === "correct_charge") {
      affected.add("ledger");
      affected.add("commissions");
    }
    if (resource === "disputes") {
      affected.add("ledger");
      affected.add("reports");
      if (action !== "recover") affected.add("commissions");
      if (action === "restrict" || action === "resolve") {
        for (const item of ["payments", "customers", "customer-context", "orders", "order-context"]) affected.add(item);
      }
    }
    const takeoverExecuted = resource === "takeovers" && action === "execute";
    if (takeoverExecuted) {
      for (const item of ["customers", "customer-context", "orders", "order-context", "plans", "ledger", "commissions", "reports"]) affected.add(item);
    }
    const refreshSession = ["staff", "branding", "channel-themes", "domains", "takeovers", "operators"].includes(resource);
    const refreshPublic = [...affected].some(item => ["branding", "channel-themes", "domains", "business-status", "mail", "plans", "pricing", "catalog", "providers", "routes", "payment-methods"].includes(item));
    const [, route, routeOperator, routeResource] = currentPath.split("/");
    const session = cache.getQueryData<Session>(["session"]);
    const currentResource = route === "manage" && routeOperator === identifier && session?.kind === "staff"
      && session.workspaces.some(workspace => encodeURIComponent(workspace.operator.id) === identifier) ? routeResource : undefined;
    void cache.invalidateQueries({ predicate: query => {
      const { queryKey } = query;
      const [kind] = queryKey;
      if (kind === "session") return refreshSession;
      if (kind === "public-context" || kind === "public-plans" || kind === "public-models") return refreshPublic;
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
    if (identifier === "orders" && resource === "quotes") return;
    const affected = resourcesAffected(identifier, customerGroups);
    if (identifier === "orders" || identifier === "topups") affected.add("notification-unread");
    if (identifier === "account" && resource === "waive-credits") {
      affected.add("credits");
      affected.add("subscriptions");
      affected.add("credit-sources");
    }
    void cache.invalidateQueries({ predicate: ({ queryKey }) => {
      if (queryKey[0] === "session") return affected.has("account");
      return !operatorQueryScope(queryKey) && affected.has(queryResource(queryKey));
    } });
    return;
  }
  if (space === "monetary") {
    void cache.invalidateQueries({ predicate: ({ queryKey }) => ["monetary-settings", "public-context"].includes(String(queryKey[0])) || queryResource(queryKey) === "business-status" });
  }
}
