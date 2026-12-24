// @vitest-environment jsdom
import { act,renderHook } from "@testing-library/react";
import { QueryClient,QueryClientProvider,useQueries } from "@tanstack/react-query";
import { afterEach,expect,it,vi } from "vitest";
import type { ReactNode } from "react";
import { useCommand } from "./shared";
import { CommandResultSchema,type Session } from "@/lib/contracts";
import { refreshCommandQueries } from "@/lib/command-refresh";
afterEach(() => { vi.unstubAllGlobals(); window.history.replaceState(null, "", "/"); });
it("retries the same unknown operation with its exact body, then gives a new action a new key", async () => {
  const fetch = vi.fn().mockRejectedValueOnce(new TypeError("connection lost")).mockImplementation(async () => new Response(JSON.stringify({ id: "order-1", status: "pending" }), { status: 200 })); vi.stubGlobal("fetch", fetch);
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
  const { result } = renderHook(() => useCommand("/api/v1/me/orders", CommandResultSchema), { wrapper });
  await act(async () => { await result.current.run({ amount_money: "1.000000000000000001" }); }); expect(result.current.unresolved).toBe(true);
  await act(async () => { await result.current.run({ amount_money: "999" }); });
  expect(fetch.mock.calls[0][1].headers.get("Idempotency-Key")).toBe(fetch.mock.calls[1][1].headers.get("Idempotency-Key")); expect(fetch.mock.calls[1][1].body).toBe(fetch.mock.calls[0][1].body);
  await act(async () => { await result.current.run({ amount_money: "2" }); }); expect(fetch.mock.calls[2][1].headers.get("Idempotency-Key")).not.toBe(fetch.mock.calls[1][1].headers.get("Idempotency-Key"));
});

it("refreshes related queries within the affected operating space", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({ id: "receipt-1", status: "recorded" })));
  const cache = new QueryClient();
  const operatorPayments = ["resource", "/api/v1/operators/one/payments"];
  const operatorOverview = ["operator-home", "one", "overview"];
  const otherPayments = ["resource", "/api/v1/operators/two/payments"];
  const publicContext = ["public-context"];
  for (const key of [operatorPayments, operatorOverview, otherPayments, publicContext]) cache.setQueryData(key, {});
  const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
  const command = renderHook(() => useCommand("/api/v1/operators/one/payments", CommandResultSchema), { wrapper });
  await act(async () => { await command.result.current.run({}); });
  expect(cache.getQueryState(operatorPayments)?.isInvalidated).toBe(true);
  expect(cache.getQueryState(operatorOverview)?.isInvalidated).toBe(true);
  expect(cache.getQueryState(otherPayments)?.isInvalidated).toBe(false);
  expect(cache.getQueryState(publicContext)?.isInvalidated).toBe(false);
  cache.clear();
});

it("also refreshes the active resource in the current staff workspace", async () => {
  window.history.replaceState(null, "", "/manage/one/invoices");
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({ id: "receipt-1", status: "recorded" })));
  const cache = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
  cache.setQueryData<Session>(["session"], {
    kind: "staff",
    staff: { id: "staff", email: "staff@example.test", display_name: "Staff" },
    workspaces: ["one", "two"].map(id => ({ operator: { id, name: id, kind: "oem", brand_id: "brand" }, permissions: ["*"] })),
  });
  const readCurrent = vi.fn(async () => "updated");
  const readUnrelated = vi.fn(async () => "updated");
  const queries = [
    { queryKey: ["resource", "/api/v1/operators/one/invoices"], queryFn: readCurrent },
    { queryKey: ["resource", "/api/v1/operators/one/restrictions"], queryFn: readUnrelated },
    { queryKey: ["resource", "/api/v1/operators/two/invoices"], queryFn: readUnrelated },
  ];
  const inactiveList = ["resource", "/api/v1/operators/one/invoices?cursor=next"];
  for (const key of [...queries.map(query => query.queryKey), inactiveList]) cache.setQueryData(key, "cached");
  const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={cache}>{children}</QueryClientProvider>;
  const command = renderHook(() => {
    useQueries({ queries });
    return useCommand("/api/v1/operators/one/payments", CommandResultSchema);
  }, { wrapper });
  await act(async () => { await command.result.current.run({}); });
  expect(readCurrent).toHaveBeenCalledTimes(1);
  expect(readUnrelated).not.toHaveBeenCalled();
  expect(cache.getQueryState(inactiveList)?.isInvalidated).toBe(false);
  command.unmount();
  cache.clear();
});

it.each([
  {
    action: "/api/v1/me/account/waive-credits",
    otherAction: "/api/v1/me/account/email-changes",
    keys: [["credits"], ["credit-sources"]],
  },
  {
    action: "/api/v1/operators/one/supplier-connections/credential-one",
    otherAction: "/api/v1/operators/two/supplier-connections/credential-two",
    keys: [["supplier-quality", "one", "staff", "7d"], ["supplier-quality", "one", "staff", "24h"]],
  },
  {
    action: "/api/v1/operators/one/requests/request-one/correct_charge",
    otherAction: "/api/v1/operators/two/requests/request-one/correct_charge",
    keys: [["resource", "/api/v1/operators/one/ledger"], ["resource", "/api/v1/operators/one/reports"],
      ["calls","one","",""], ["operator-call","one","staff","request-one"]],
  },
  {
    action: "/api/v1/operators/one/takeovers/takeover-one/execute",
    otherAction: "/api/v1/operators/two/takeovers/takeover-one/execute",
    keys: [
      ["resource", "/api/v1/operators/one/customers"], ["resource", "/api/v1/operators/one/orders"],
      ["calls","one","",""], ["operator-call","one","staff","request-one"],
      ["resource", "/api/v1/operators/one/atg/settings"], ["resource", "/api/v1/operators/one/ledger"],
      ["resource", "/api/v1/operators/one/commissions"], ["resource", "/api/v1/operators/one/gifts"],
    ],
  },
  {
    action:"/api/v1/operators/one/atg/receive",otherAction:"/api/v1/operators/two/atg/receive",
    keys:[["operator-subject","/api/v1/operators/one/customer-context/customer-one"],["resource","/api/v1/operators/one/atg/inventory"],["financial-report","one"]]
  },
])("invalidates dependent records after $action", ({ action, otherAction, keys }) => {
  const cache = new QueryClient();
  for (const key of keys) cache.setQueryData(key, {});
  refreshCommandQueries(cache, otherAction, "");
  for (const key of keys) expect(cache.getQueryState(key)?.isInvalidated).toBe(false);
  refreshCommandQueries(cache, action, "");
  for (const key of keys) expect(cache.getQueryState(key)?.isInvalidated).toBe(true);
  cache.clear();
});
