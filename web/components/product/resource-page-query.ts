import { queryOptions, type QueryClient } from "@tanstack/react-query";
import { request } from "@/lib/api-client";
import { collection, KeySchema, ModelSchema, PlanSchema, ResourcePageSchema, type Session } from "@/lib/contracts";
import { canReadResource } from "@/lib/navigation";
import type { ResourceListState } from "./operator-list-state";
import { isAuditList } from "./request-audit";

type StaffSession = Extract<Session, { kind: "staff" }>;
type StaffWorkspace = StaffSession["workspaces"][number];

export function resourceViewerKey(session?: Session, workspace?: StaffWorkspace) {
  if (session?.kind === "staff" && session.staff?.id && workspace) return [session.kind, session.staff.id, workspace.operator.brand_id, [...workspace.permissions].sort(), workspace.transition?.state];
  if (session?.kind === "customer" && session.customer?.id && session.brand?.id && session.operator?.id) return [session.kind, session.customer.id, session.brand.id, session.operator.id];
  return [];
}

export function resourcePageQuery(operatorID: string | undefined, resource: string, filters: Omit<ResourceListState, "history">, viewer: ReturnType<typeof resourceViewerKey>, record?: string) {
  const scope = operatorID ? `/api/v1/operators/${encodeURIComponent(operatorID)}` : "/api/v1/me";
  const resourceName = resource.split("/")[0];
  const parameters = new URLSearchParams();
  if (resourceName === "ledger" && filters.include_auxiliary === "true") parameters.set("include_auxiliary", "true");
  if (resourceName === "providers" && filters.sort) {
    parameters.set("sort", filters.sort);
    parameters.set("direction", filters.direction || "asc");
  }
  if (isAuditList(resourceName)) {
    for (const key of ["supplier", "currency", "basis", "accepted_month"] as const) {
      if (filters[key]) parameters.set(key, filters[key]);
    }
    if (!filters.q && !record) {
      if (filters.from) parameters.set("from", filters.from);
      if (filters.to) parameters.set("to", filters.to);
    }
  }
  if (filters.cursor) parameters.set("cursor", filters.cursor);
  if (filters.q) parameters.set("q", filters.q);
  if (filters.view) parameters.set("view", filters.view);
  if (filters.status) parameters.set("status", filters.status);
  if (record) parameters.set("record", record);
  else if (resourceName === "procurement") parameters.set("section", filters.section || "orders");
  const path = `${scope}/${resource}${parameters.size ? `?${parameters}` : ""}`;
  return queryOptions({ queryKey: ["resource", path, viewer] as const, queryFn: ({ signal }) => request(path, ResourcePageSchema, { signal }) });
}

// Only audited operator reads are speculative. Some GET handlers also advance
// business state, and specialized screens can use different query keys.
const prefetchable = new Set(["customers", "plans", "marketing", "commissions", "gifts", "orders", "payments", "withdrawals"]);

export function prefetchOperatorResource(cache: QueryClient, session: StaffSession, workspace: StaffWorkspace, resource: string, view = "") {
  if (session.requires_password_change || !prefetchable.has(resource) || !canReadResource(workspace, resource)) return;
  const viewer = resourceViewerKey(session, workspace);
  if (!viewer.length) return;
  const filters = { q: "", status: "", cursor: "", view };
  void cache.prefetchQuery(resourcePageQuery(workspace.operator.id, resource, filters, viewer));
}

export function customerKeyList(session?: Session) {
  return queryOptions({ queryKey: ["keys", resourceViewerKey(session)], queryFn: ({ signal }) => request("/api/v1/me/keys", collection(KeySchema), { signal }) });
}

export function publicModelList(featured = false) {
  const path = `/api/v1/public/models${featured ? "?featured=1" : ""}`;
  return queryOptions({ queryKey: featured ? ["public-models", "featured"] : ["public-models"], queryFn: ({ signal }) => request(path, collection(ModelSchema), { signal }) });
}

export function publicPlanList({ invite, featured }: { invite?: string; featured?: boolean } = {}) {
  const query = new URLSearchParams();
  if (invite) query.set("invite_code", invite);
  if (featured) query.set("featured", "1");
  const queryKey = ["public-plans", ...(featured ? ["featured"] : []), ...(invite ? ["invite", invite] : [])];
  const path = `/api/v1/public/plans${query.size ? `?${query}` : ""}`;
  return queryOptions({ queryKey, queryFn: ({ signal }) => request(path, collection(PlanSchema), { signal }) });
}
