import type { QueryClient } from "@tanstack/react-query";
import { setCSRFToken } from "./api-client";
import type { Session } from "./contracts";

export const browserSessionChangeKey = "tokstudio:session-change";

export function sessionScope(session: Session) {
  if (session.kind === "customer") return JSON.stringify([session.kind, session.customer.id, session.brand.id, session.operator.id]);
  if (session.kind === "staff") {
    // Revoke cached records and in-progress editors when the same employee
    // loses a grant. Order-only changes in the session must not close editors.
    const scopes = session.workspaces.map(w => [w.operator.id, w.operator.brand_id, [...w.permissions].sort()] as const)
      .sort(([a],[b]) => a.localeCompare(b));
    return JSON.stringify([session.kind, session.staff.id, scopes, !!session.requires_password_change]);
  }
  return session.kind;
}

export function applySessionIdentity(cache: QueryClient, next: Session) {
  const current = cache.getQueryData<Session>(["session"]);
  if (current && sessionScope(current) !== sessionScope(next)) {
    const scoped = { predicate: (query: { queryKey: readonly unknown[] }) => !["session", "public-context"].includes(String(query.queryKey[0])) };
    void cache.cancelQueries(scoped);
    cache.removeQueries(scoped);
    void cache.invalidateQueries({ queryKey: ["public-context"], exact: true });
  }
  setCSRFToken(next.kind === "anonymous" ? undefined : next.csrf_token);
}

export function recordBrowserSession(cache: QueryClient, next: Session) {
  void cache.cancelQueries({ queryKey: ["session"], exact: true });
  applySessionIdentity(cache, next);
  cache.setQueryData(["session"], next);
  try { localStorage.setItem(browserSessionChangeKey, crypto.randomUUID()); } catch { /* A focus or failed request can still revalidate the session. */ }
}
