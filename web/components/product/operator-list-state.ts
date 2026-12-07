import { isAuditList } from "./request-audit";

const auditRangeKeys = ["from", "to", "supplier", "currency", "basis", "accepted_month"] as const;
const supplierModelSortKeys = ["name", "supplier_name", "provider", "model"] as const;
export type SupplierModelSortKey = typeof supplierModelSortKeys[number];
export type ResourceFilter = { q: string; status: string; view: string; section?: string; include_auxiliary?: string; sort?: SupplierModelSortKey; direction?: "asc" | "desc" } & Partial<Record<typeof auditRangeKeys[number], string>>;
export type ResourceListState = ResourceFilter & { cursor: string; history: string[] };

export function isSupplierModelSortKey(key: string): key is SupplierModelSortKey {
  return supplierModelSortKeys.some(field => field === key);
}

export function withControlledView(state: ResourceListState, controlledView?: string): ResourceListState {
  return controlledView === undefined ? state : { ...state, view: controlledView };
}

// withdrawals and pending receipts are shown inside another page, so the
// address that owns their search is that page, not the data resource name.
export function resourceListPage(operatorID: string | undefined, resource: string, customer: boolean): string {
  const name = resource.split("/")[0];
  if (customer) return `/workspace/${name}`;
  const base = `/manage/${encodeURIComponent(operatorID || "")}`;
  if (name === "withdrawals") return `${base}/commissions`;
  if (name === "receipt-valuations") return `${base}/payments`;
  if (name === "procurement-invoices") return `${base}/invoices`;
  return `${base}/${name}`;
}

export function isForeignResourceList(path: string, owner: string): boolean {
  return path !== owner && /^\/(manage|workspace)\//.test(path);
}

export function resourceListLocation(controlledView?: string): string {
  if (typeof window === "undefined") return "";
  const { pathname, search } = window.location;
  if (controlledView === undefined) return pathname;
  const section = new URLSearchParams(search).get("section") || "";
  return `${pathname}?section=${encodeURIComponent(section)}`;
}

const parentSectionResources = new Set(["payments", "receipt-valuations", "commissions", "withdrawals", "invoices", "procurement-invoices"]);

// A new page starts empty. section stays only for pages that use it, such as
// 待核实收款. A search already on this page, including a refreshed link, stays.
export function arrivingListState(resource: string, controlledView: string | undefined, fromAnotherPage: boolean): ResourceListState {
  const read = readResourceListState();
  const name = resource.split("/")[0];
  if (!fromAnotherPage || name === "providers") {
    const oldFeeFilter = name === "payments" && ["pending", "confirmed"].includes(read.status);
    return withControlledView(oldFeeFilter ? { ...read, status: "", cursor: "", history: [] } : read, controlledView);
  }
  const section = name === "procurement" || parentSectionResources.has(name) ? read.section : undefined;
  return withControlledView({ q: "", status: "", view: "", cursor: "", history: [], ...(section ? { section } : {}) }, controlledView);
}

export function readResourceListState(): ResourceListState {
  let params = new URLSearchParams(typeof window === "undefined" ? "" : window.location.search);
  const returnTo = params.get("returnTo");
  if (typeof window !== "undefined" && params.has("record") && returnTo?.startsWith(window.location.pathname + "?")) params = new URLSearchParams(returnTo.slice(returnTo.indexOf("?") + 1));
  const cursor = params.get("cursor") || "";
  const sort = params.get("sort") || "";
  const direction = params.get("direction");
  const storedPage = typeof window === "undefined" ? undefined : window.history.state?.tokenhubAuditPage;
  const history = storedPage && storedPage.href === window.location.href && storedPage.cursor === cursor && Array.isArray(storedPage.previous)
    ? storedPage.previous as string[]
    : params.getAll("previous");
  const audit = Object.fromEntries(auditRangeKeys.flatMap(key => params.get(key) ? [[key, params.get(key)]] : []));
  return { ...audit, ...(isSupplierModelSortKey(sort) ? { sort, direction: direction === "desc" ? "desc" : "asc" } : {}), ...(params.get("include_auxiliary") === "true" ? {include_auxiliary:"true"} : {}), ...(params.has("section") ? {section:params.get("section") || "orders"} : {}), q: params.get("q") || "", status: params.get("status") || "", view: params.get("view") || "", cursor, history };
}

export function updateResourceListURL(state: ResourceListState, resourceName: string) {
  if (typeof window === "undefined" || !/^\/(manage|workspace)\//.test(window.location.pathname)) return;
  const url = new URL(window.location.href);
  const keys = ["q", "status", "view", "section", "cursor", "include_auxiliary", ...(resourceName === "providers" ? ["sort", "direction"] as const : []), ...(isAuditList(resourceName) ? auditRangeKeys : [])] as const;
  for (const key of keys) {
    if (key === "section" && parentSectionResources.has(resourceName)) continue;
    if (state[key]) url.searchParams.set(key, state[key]); else url.searchParams.delete(key);
  }
  url.searchParams.delete("previous");
  if (isAuditList(resourceName) && window.location.pathname.startsWith("/manage/")) {
    // A busy operator can page through thousands of requests. Only the current
    // cursor belongs in the shareable URL; retain the back stack in this tab.
    const saved = window.history.state?.tokenhubAuditPage;
    if (url.href !== window.location.href || saved?.href !== url.href || saved.previous.length !== state.history.length) {
      window.history.replaceState({ ...window.history.state, tokenhubAuditPage: { href: url.href, cursor: state.cursor, previous: state.history } }, "", url);
    }
    return;
  }
  state.history.forEach(cursor => url.searchParams.append("previous", cursor));
  if (url.href !== window.location.href) window.history.replaceState(window.history.state, "", url);
}

export function subjectURL(operatorID: string, resource: string, id: string, returnTo?: string): string {
  const params = new URLSearchParams({ record: id });
  if (returnTo && returnTo.startsWith(`/manage/${encodeURIComponent(operatorID)}/`) && !returnTo.startsWith("//")) params.set("returnTo", returnTo);
  return `/manage/${encodeURIComponent(operatorID)}/${resource}?${params}`;
}

export function subjectReturnURL(operatorID: string, resource: string): string {
  const fallback = `/manage/${encodeURIComponent(operatorID)}/${resource}`;
  if (typeof window === "undefined") return fallback;
  const target = new URLSearchParams(window.location.search).get("returnTo");
  if (target?.startsWith(`/manage/${encodeURIComponent(operatorID)}/`) && !target.includes("\\")) return target;
  const url = new URL(window.location.href);
  ["record", "returnTo"].forEach(key => url.searchParams.delete(key));
  return url.pathname.startsWith(fallback) ? `${url.pathname}${url.search}` : fallback;
}
