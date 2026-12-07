import { queryOptions, type QueryClient } from "@tanstack/react-query";
import { request } from "@/lib/api-client";
import { collection, KeySchema, ModelSchema, PlanSchema, ResourcePageSchema, type Session } from "@/lib/contracts";
import { canReadResource } from "@/lib/navigation";
import { ModelPoolOptionSchema, ModelPoolSchema } from "@/lib/model-pool-contracts";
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

const keyChoices = collection(KeySchema.pick({ id: true, name: true, prefix: true, status: true, pool_id: true, pool_name: true }).extend({
  budget: KeySchema.shape.budget.pick({ limit_atg: true }).optional(),
}));

export function customerKeyChoices(session?: Session) {
  const path = "/api/v1/me/keys";
  return queryOptions({
    queryKey: ["keys", path, resourceViewerKey(session)],
    queryFn: async ({ signal }) => {
      const keys = new Map<string, Awaited<ReturnType<typeof keyChoices.parse>>["items"][number]>();
      const cursors = new Set<string>();
      let cursor: string | null | undefined;
      do {
        const page = await request(cursor ? `${path}?${new URLSearchParams({ cursor })}` : path, keyChoices, { signal });
        for (const key of page.items) keys.set(key.id, key);
        cursor = page.next_cursor;
        if (cursor && cursors.has(cursor)) throw new Error("Repeated cursor");
        if (cursor) cursors.add(cursor);
      } while (cursor);
      return [...keys.values()];
    },
  });
}

export function customerModelPools(session?: Session) {
  const path = "/api/v1/me/model-pools";
  return queryOptions({ queryKey: ["customer-model-pools", path, resourceViewerKey(session)], queryFn: ({ signal }) => request(path, collection(ModelPoolOptionSchema), { signal }) });
}

export function customerModelList(session: Session | undefined, scope: { poolID?: string; keyID?: string }) {
  const params = new URLSearchParams();
  if (scope.keyID) params.set("key_id", scope.keyID);
  else if (scope.poolID) params.set("pool_id", scope.poolID);
  const path = `/api/v1/me/models${params.size ? `?${params}` : ""}`;
  return queryOptions({ queryKey: ["customer-models", path, resourceViewerKey(session)], queryFn: ({ signal }) => request(path, collection(ModelSchema), { signal }) });
}

export function operatorModelPools(operatorID: string, viewer: ReturnType<typeof resourceViewerKey>, query = "", cursor = "") {
  const params = new URLSearchParams();
  if (query) params.set("q", query);
  if (cursor) params.set("cursor", cursor);
  const path = `/api/v1/operators/${encodeURIComponent(operatorID)}/model-pools${params.size ? `?${params}` : ""}`;
  return queryOptions({ queryKey: ["model-pools", path, viewer], queryFn: ({ signal }) => request(path, collection(ModelPoolSchema), { signal }) });
}

export function publicModelPools() {
  const path = "/api/v1/public/model-pools";
  return queryOptions({ queryKey: ["public-models", "pools"], queryFn: ({ signal }) => request(path, collection(ModelPoolOptionSchema), { signal }) });
}

export function publicModelList(featured = false, poolID?: string) {
  const params = new URLSearchParams();
  if (featured) params.set("featured", "1");
  if (poolID) params.set("pool_id", poolID);
  const path = `/api/v1/public/models${params.size ? `?${params}` : ""}`;
  return queryOptions({ queryKey: ["public-models", ...(featured ? ["featured"] : []), ...(poolID ? [poolID] : [])], queryFn: ({ signal }) => request(path, collection(ModelSchema), { signal }) });
}

export function publicPlanList({ invite, featured }: { invite?: string; featured?: boolean } = {}) {
  const query = new URLSearchParams();
  if (invite) query.set("invite_code", invite);
  if (featured) query.set("featured", "1");
  const queryKey = ["public-plans", ...(featured ? ["featured"] : []), ...(invite ? ["invite", invite] : [])];
  const path = `/api/v1/public/plans${query.size ? `?${query}` : ""}`;
  return queryOptions({ queryKey, queryFn: ({ signal }) => request(path, collection(PlanSchema), { signal }) });
}
