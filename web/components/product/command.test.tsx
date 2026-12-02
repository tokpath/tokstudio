// @vitest-environment jsdom
import { act, renderHook } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import type { ReactNode } from "react";
import { useCommand } from "./shared";
import { CommandResultSchema } from "@/lib/contracts";
afterEach(() => vi.unstubAllGlobals());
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
