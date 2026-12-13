// @vitest-environment jsdom
import { cleanup } from "@testing-library/react";
import { afterEach,expect,it } from "vitest";
import type { Entity,ResourcePage } from "@/lib/contracts";
import { pricingRefetchInterval } from "./pricing-refresh";

afterEach(cleanup);
const pending = (enabled: boolean, needs_attention = false) => ({ kind: "listing", enabled, needs_attention, status: "announced", effective_at: "2030-01-01T00:00:00Z" });
it("refreshes an unfinished publication and stops after activation or a review blocker", () => {
 const page = (row: Entity): ResourcePage => ({ title: "模型与定价", description: "", items: [row], columns: [], operations: [], row_operations: [] });
 expect(pricingRefetchInterval(page({ id: "m", status: "not_listed", values: { pending_changes: [pending(true)] } }))).toBe(3000);
 expect(pricingRefetchInterval(page({ id: "m", status: "available", values: { pending_changes: [{ kind: "inherit_pool_pricing", status: "scheduled" }] } }))).toBe(3000);
 expect(pricingRefetchInterval(page({ id: "m", status: "available", values: { pending_changes: [] } }))).toBe(false);
 expect(pricingRefetchInterval(page({ id: "m", status: "not_listed", values: { pending_changes: [pending(true, true)] } }))).toBe(false);
});
