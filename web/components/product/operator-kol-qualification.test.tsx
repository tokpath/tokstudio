// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import { OperatorWorkflowScreen } from "./operator-workflows";

vi.mock("./context", () => ({ useProduct: () => ({ session: {
  kind: "staff", staff: { id: "staff-a", email: "staff@example.test", display_name: "经营人员" },
  workspaces: [{ operator: { id: "operator-a", name: "经营方", kind: "oem", brand_id: "brand-a" }, permissions: ["customers.read", "marketing.manage"] }],
} }) }));
afterEach(() => { cleanup(); vi.unstubAllGlobals(); window.history.replaceState(null, "", "/"); });

it("asks for the grant reason in customer promotion and refreshes the qualification after submission", async () => {
  window.history.replaceState(null, "", "/manage/operator-a/customers?record=customer-a");
  const endpoint = "/api/v1/operators/operator-a/marketing/customers/customer-a/kol-qualification";
  const grantedAt = "2026-12-01T09:00:00Z";
  const subject = { id: "customer-a", status: "active", values: { name: "测试客户" } };
  const page = { title: "客户记录", description: "", items: [], columns: [], operations: [], row_operations: [] };
  let qualified = false;
  const submissions: { path: string; body: unknown; key: string | null }[] = [];
  vi.stubGlobal("fetch", vi.fn(async (url: RequestInfo | URL, init?: RequestInit) => {
    const path = String(url);
    if (init?.method === "POST") {
      submissions.push({ path, body: JSON.parse(String(init.body)), key: new Headers(init.headers).get("Idempotency-Key") });
      qualified = true;
      return Response.json({ id: subject.id, status: "qualified" });
    }
    if (!path.includes("/customer-context/")) return Response.json(page);
    return Response.json({ subject, sections: [
      { resource: "orders", title: "购买与交付", page },
      { resource: "commissions", title: "推广收益", manual_kol_granted_at: qualified ? grantedAt : undefined, page: {
        ...page,
        summary: [{ label: "分佣资格", value: qualified ? "已正式取得" : "尚未取得" }],
        operations: qualified ? [] : [{ name: "grant_kol", label: "授予 KOL 资格", method: "POST", path: endpoint, permission: "marketing.manage",
          fields: [{ name: "evidence", label: "授予原因", kind: "textarea", required: true }], confirmation: "确认授予当前客户 KOL 资格？" }],
      } },
    ] });
  }));
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={cache}><OperatorWorkflowScreen operatorID="operator-a" resource="customers" record="customer-a" /></QueryClientProvider>);

  const tab = await screen.findByRole("tab", { name: "推广收益" });
  expect(screen.queryByRole("button", { name: "授予 KOL 资格" })).toBeNull();
  fireEvent.click(tab);
  fireEvent.click(screen.getByRole("button", { name: "授予 KOL 资格" }));
  const dialog = within(await screen.findByRole("dialog", { name: "授予 KOL 资格" }));
  const reason = dialog.getByRole("textbox", { name: "授予原因" }) as HTMLTextAreaElement;
  expect(reason.required).toBe(true);
  fireEvent.change(reason, { target: { value: "合作创作者" } });
  fireEvent.click(dialog.getByRole("button", { name: "授予 KOL 资格" }));
  expect(submissions).toHaveLength(0);
  fireEvent.click(dialog.getByRole("checkbox", { name: "确认授予当前客户 KOL 资格？" }));
  fireEvent.click(dialog.getByRole("button", { name: "授予 KOL 资格" }));
  await dialog.findByRole("button", { name: "本次操作已完成，关闭后查看最新记录" });
  expect(submissions).toEqual([{ path: endpoint, body: { evidence: "合作创作者" }, key: expect.stringMatching(/^[0-9a-f-]{36}$/i) }]);
  fireEvent.click(dialog.getByRole("button", { name: "关闭办理面板" }));
  const manualGrant = await screen.findByText("经营方已授予 KOL 资格");
  expect(manualGrant.parentElement?.querySelector("time")?.dateTime).toBe(grantedAt);
  expect(screen.getByText("已正式取得")).toBeTruthy();
  await waitFor(() => expect(screen.queryByRole("button", { name: "授予 KOL 资格" })).toBeNull());
});
