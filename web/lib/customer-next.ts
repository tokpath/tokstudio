import { customerSections, operatorSections } from "./navigation";

const scopedID = /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/;

// Carry only supported customer tasks across authentication. Query parameters
// are rebuilt from a route-specific allowlist; invitation attribution stays in
// the registration flow and is never inferred from a continuation URL.
export function safeCustomerNext(value?: string | null): string | undefined {
  if (!value || value.length > 2048 || /[\u0000-\u0020\u007f\\#]/.test(value) || /%(?![\da-f]{2})/i.test(value)) return;
  const match = value.match(/^(\/workspace\/(models|plans|playground))(?:\?[^#]*)?$/);
  if (!match) return;
  const source = new URLSearchParams(value.split("?").slice(1).join("?"));
  const result = new URLSearchParams();
  const keys = match[2] === "plans" ? ["plan", "kol_activity"] : ["model", "pool_id", "key_id"];
  for (const key of keys) {
    const entry = source.get(key);
    if (!entry || /[\u0000-\u001f\u007f\\]/.test(entry)) continue;
    if ((key === "pool_id" || key === "key_id") && !scopedID.test(entry)) continue;
    result.set(key, entry);
  }
  return `${match[1]}${result.size ? `?${result}` : ""}`;
}

// A workspace opened before session expiry can be resumed after signing in.
// The selected account and its current permissions are checked after login.
export function safeWorkspaceNext(value?: string | null): string | undefined {
  const purchaseNext = safeCustomerNext(value);
  if (purchaseNext) return purchaseNext;
  if (!value || value.length > 2048 || /[\u0000-\u0020\u007f\\#]/.test(value) || /%(?![\da-f]{2})/i.test(value)) return;
  const [path, query] = value.split("?", 2);
  const customer = path === "/workspace" || customerSections.some(section => section.items.some(([resource]) => resource && path === `/workspace/${resource}`));
  const staff = /^\/manage\/[0-9a-z-]+\/([a-z-]+)$/i.exec(path);
  if (!customer && (!staff || !operatorSections.some(section => section.items.some(([resource]) => staff[1] === resource)))) return;
  const source = new URLSearchParams(query);
  const result = new URLSearchParams();
  for (const key of ["record", "section", "view"]) {
    const entry = source.get(key);
    if (entry && /^[0-9a-z_-]+$/i.test(entry)) result.set(key, entry);
  }
  return `${path}${result.size ? `?${result}` : ""}`;
}
export function authContinuation(path: string, next?: string, invite?: string) {
  const query = new URLSearchParams();
  if (next) query.set("next", next);
  if (invite) query.set("invite", invite);
  return `${path}${query.size ? `?${query}` : ""}`;
}
