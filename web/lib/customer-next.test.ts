import { describe,expect,it } from "vitest";
import { authContinuation,safeCustomerNext,safeWorkspaceNext,staffSignInDestination } from "./customer-next";

it("resumes only authorized staff pages after a local sign-in, Casdoor or account linking", () => {
  const staff = {
    kind: "staff" as const, staff: { id: "staff", email: "owner@legacy.test", display_name: "Original" },
    workspaces: [
      { operator: { id: "platform", name: "Platform", brand_id: "p", kind: "platform" as const }, permissions: ["*"] },
      { operator: { id: "channel", name: "Channel", brand_id: "p", kind: "channel" as const }, permissions: ["customers.read"] },
    ],
  };
  expect(staffSignInDestination(staff, "/manage/channel/customers")).toBe("/manage/channel/customers");
  for (const path of ["/manage/unknown/customers", "/manage/channel/pricing", "/workspace/models", "https://other.example/"]) {
    expect(staffSignInDestination(staff, path)).toBe("/manage/platform/overview");
  }
  expect(staffSignInDestination({ ...staff, requires_password_change: true })).toBe("/change-password");
});

describe("authentication continuation allowlist", () => {
  it.each([
    ["/workspace/models?model=public-model", "/workspace/models?model=public-model"],
    ["/workspace/models?pool_id=00000000-0000-0000-0000-000000000002&model=shared%2Fchat&next=https%3A%2F%2Fevil.test", "/workspace/models?model=shared%2Fchat&pool_id=00000000-0000-0000-0000-000000000002"],
    ["/workspace/playground?model=public-model&key_id=00000000-0000-0000-0000-000000000003&pool_id=invalid", "/workspace/playground?model=public-model&key_id=00000000-0000-0000-0000-000000000003"],
    ["/workspace/buy?campaign_id=kol-one&invite=someone", "/workspace/buy?campaign_id=kol-one"],
    ["/workspace/playground?model=%E6%A8%A1%E5%9E%8B&next=https%3A%2F%2Fother.test", "/workspace/playground?model=%E6%A8%A1%E5%9E%8B"],
    ["/workspace/models?plan=unrelated", "/workspace/models"],
    ["/workspace/buy?campaign_id=first&campaign_id=second", "/workspace/buy?campaign_id=first"],
    ["/workspace/models?model=%5C%5Cevil.test", "/workspace/models"],
  ])("preserves only the supported task and query: %s", (input, expected) => expect(safeCustomerNext(input)).toBe(expected));
  it.each([undefined, "", "https://evil.test/workspace/models", "//evil.test/workspace/buy", "/\\evil.test/workspace/models", "/workspace/models\\evil", "/workspace/buy/../models", "/workspace%2fmodels", "/workspace/models/", "/workspace/orders", "/manage/operator/plans", "/workspace/models#//evil", "/workspace/models?model=%ZZ", "/workspace/models?model=bad\nvalue"])("rejects unsafe or unsupported continuations: %s", input => expect(safeCustomerNext(input)).toBeUndefined());
  it("keeps the invitation separate from the requested task when switching auth screens", () => {
    const url = authContinuation("/register", "/workspace/buy?campaign_id=kol-one", "original-inviter");
    const parsed = new URL(url, "https://brand.test");
    expect(parsed.searchParams.get("next")).toBe("/workspace/buy?campaign_id=kol-one");
    expect(parsed.searchParams.get("invite")).toBe("original-inviter");
  });
  it("resumes a known workspace route with only its safe record and section", () => {
    expect(safeWorkspaceNext("/workspace/requests?record=req-1&next=https://other.test")).toBe("/workspace/requests?record=req-1");
    expect(safeWorkspaceNext("/manage/operator-one/payments?section=pending&record=receipt-1")).toBe("/manage/operator-one/payments?record=receipt-1&section=pending");
    expect(safeWorkspaceNext("//other.test/manage/operator-one/payments")).toBeUndefined();
    expect(safeWorkspaceNext("/manage/operator-one/unknown")).toBeUndefined();
  });
});
