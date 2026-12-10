// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import { ResourceCollection, ResourceScreen } from "./operator-resources";
import type { ResourcePage } from "@/lib/contracts";

vi.mock("./context", () => ({ useProduct: () => ({ session: { kind: "staff", staff: { id: "staff-search" }, workspaces: [{ operator: { id: "operator-search", kind: "channel" }, permissions: ["*"] }] } }) }));
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });
const result = (items: { id: string; values: Record<string, string> }[], next_cursor = "", search_supported = true) => new Response(JSON.stringify({ search_supported, status_supported: search_supported, title: "业务记录", description: "真实范围", items: items.map(item => ({...item,presentation:{title:item.id,labels:{}}})), columns: [{ key: "id", label: "编号", kind: "text" }, { key: "reference", label: "凭证", kind: "text" }], operations: [], row_operations: [], next_cursor }), { status: 200, headers: { "content-type": "application/json" } });
function show(resource: string) { const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } }); render(<QueryClientProvider client={cache}><ResourceScreen operatorID="operator-search" resource={resource} /></QueryClientProvider>); }

it("searches invoices on the server so records outside the loaded page can be found", async () => {
  const fetch = vi.fn(async (input: RequestInfo | URL) => result(String(input).includes("q=older-invoice") ? [{ id: "older-invoice", values: { reference: "original-proof" } }] : [{ id: "recent-invoice", values: {} }]));
  vi.stubGlobal("fetch", fetch); show("invoices");
  await screen.findByText("recent-invoice");
  fireEvent.change(screen.getByLabelText("搜索记录"), { target: { value: "older-invoice" } });
  fireEvent.click(screen.getByRole("button", { name: "查询", exact: true }));
  await screen.findByText("older-invoice");
  expect(screen.queryByText("recent-invoice")).toBeNull();
  expect(fetch.mock.calls.some(call => String(call[0]).endsWith("/invoices?q=older-invoice"))).toBe(true);
  expect(screen.getByText("在当前权限范围内检索记录，结果按当前列表规则分页。")).toBeTruthy();
});

it("labels the unlisted pricing filter and sends its status code", async () => {
  const page: ResourcePage = {
    status_supported: true, title: "模型与定价", description: "", columns: [], operations: [], row_operations: [],
    items: [{ id: "unlisted-model", status: "not_listed", values: { name: "待上架模型" } }],
  };
  const fetch = vi.fn(async (_input: RequestInfo | URL) => Response.json(page));
  vi.stubGlobal("fetch", fetch);
  show("pricing");

  const option = await screen.findByRole<HTMLOptionElement>("option", { name: "尚未上架" });
  expect(option.value).toBe("not_listed");
  fireEvent.change(screen.getByRole("combobox", { name: "筛选状态" }), { target: { value: option.value } });
  await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/v1/operators/operator-search/pricing?status=not_listed", expect.anything()));
  expect((await screen.findByRole<HTMLSelectElement>("combobox", { name: "筛选状态" })).value).toBe("not_listed");
});

it("does not advertise filtering for a source that has no complete-scope search", async () => {
  const fetch = vi.fn(async (input: RequestInfo | URL) => String(input).includes("cursor=next-page") ? result([{ id: "evidence-c", values: { reference: "Alpha page two" } }], "", false) : result([{ id: "evidence-a", values: {} }], "next-page", false));
  vi.stubGlobal("fetch", fetch); show("evidence");
  await screen.findByText("evidence-a");
  expect(screen.queryByRole("textbox", { name: "搜索记录" })).toBeNull();
  expect(screen.queryByRole("combobox", { name: "筛选状态" })).toBeNull();
  expect(screen.queryByText("在当前权限范围内检索记录，结果按当前列表规则分页。")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "下一页", exact: true }));
  await screen.findByText("evidence-c");
  expect(String(fetch.mock.calls[1][0])).toBe("/api/v1/operators/operator-search/evidence?cursor=next-page");
});

it("groups Chinese refund types by their exact case and leg IDs and keeps future record types", () => {
  const page: ResourcePage = { title: "退款办理", description: "原退款记录", items: [
    { id: "refund-case", values: { record_kind: "case" } },
    { id: "refund-leg", values: { record_kind: "leg", case_id: "refund-case" } },
    { id: "refund-payment", values: { record_kind: "actual_refund_payment", leg_id: "refund-leg" } },
    { id: "refund-extension", values: { record_kind: "future_record_kind" } },
  ], columns: [{ key: "id", label: "编号", kind: "text" }, { key: "record_kind", label: "记录类型", kind: "text" }], operations: [], row_operations: [] };
  render(<ResourceCollection operatorID="operator-search" resource="refunds" page={page} record="refund-case" />);
  for (const label of ["退款事项", "退款分项", "实际退款付款", "future_record_kind"]) expect(screen.getByText(label, { exact: true })).toBeTruthy();
  const refund = screen.getByText("退款事项", {exact:true}).closest("section")!;
  expect(refund.textContent).toContain("实际退款付款");
  expect(refund.textContent).not.toContain("future_record_kind");
  expect(refund.querySelector("details")).toBeNull();
  expect(screen.getByText("本页其他关联记录")).toBeTruthy();
  expect(page.items[2].values.record_kind).toBe("actual_refund_payment");
});

it("shows effective endpoints and masked credentials on the supplier tables", () => {
  const page: ResourcePage = { title: "模型供应商", description: "", columns: [
    { key: "name", label: "名称", kind: "text" },
    { key: "supplier_name", label: "供应商", kind: "text" },
    { key: "provider", label: "协议", kind: "text" },
    { key: "model", label: "供应商模型", kind: "text" },
    { key: "effective_base_url", label: "API Base URL", kind: "text" },
    { key: "key_preview", label: "密钥掩码", kind: "text" },
  ], items: [
    { id: "cred", values: { record_kind: "credential", name: "onerouter", key_preview: "sk-A••••7890" }, presentation: { title: "onerouter", labels: {} } },
    { id: "model-a", values: { record_kind: "supplier_model", name: "gpt-6.1-sol", supplier_name: "onerouter", provider: "openai", model: "gpt-6.1-sol", effective_base_url: "https://gateway.example/proxy/v1", key_preview: "sk-A••••7890" }, presentation: { title: "gpt-6.1-sol", labels: {} } },
    { id: "model-b", values: { record_kind: "supplier_model", name: "gpt-6.1-sol", supplier_name: "官方 OpenAI", provider: "openai", model: "gpt-6.1-sol", effective_base_url: "https://api.openai.com/v1", credential_mismatch: true }, presentation: { title: "gpt-6.1-sol", labels: {} } },
    { id: "subscription-model", values: { record_kind: "supplier_model", subscription_kind: "codex", effective_base_url: "https://chatgpt.com/backend-api/codex" } },
  ], operations: [], row_operations: [] };
  render(<ResourceCollection operatorID="operator-search" resource="providers" page={page} />);
  const models = screen.getByRole("heading", { name: "供应商模型" }).closest("section")!;
  expect(within(models).getByRole("columnheader", { name: "供应商" })).toBeTruthy();
  expect(within(models).getByText("onerouter")).toBeTruthy();
  expect(within(models).getByText("官方 OpenAI")).toBeTruthy();
  expect(within(models).getByRole("columnheader", { name: "API Base URL" })).toBeTruthy();
  expect(within(models).getByRole("columnheader", { name: "密钥掩码" })).toBeTruthy();
  expect(within(models).getByText("https://gateway.example/proxy/v1").closest("tr")?.textContent).toContain("sk-A••••7890");
  expect(within(models).getByText("https://api.openai.com/v1").closest("tr")?.textContent).toContain("与凭据地址不匹配");
  expect(within(models).getByText("https://chatgpt.com/backend-api/codex").closest("tr")?.textContent).toContain("订阅账号池");
  const keys = screen.getByRole("heading", { name: "供应商密钥" }).closest("section")!;
  expect(within(keys).queryByRole("columnheader", { name: "供应商" })).toBeNull();
  expect(within(keys).queryByRole("columnheader", { name: "API Base URL" })).toBeNull();
  expect(within(keys).getByRole("columnheader", { name: "密钥掩码" })).toBeTruthy();
  expect(within(keys).getByText("sk-A••••7890")).toBeTruthy();
});

it("shows one search and hides the legacy add actions on the provider page", () => {
  const page: ResourcePage = { search_supported: true, title: "模型供应商", description: "", items: [], columns: [], operations: [
    { name: "credential", label: "添加供应商密钥", method: "POST", path: "/api/v1/operators/operator-search/providers", fields: [] },
    { name: "model", label: "添加供应商模型", method: "POST", path: "/api/v1/operators/operator-search/providers", fields: [] },
  ], row_operations: [] };
  render(<ResourceCollection operatorID="operator-search" resource="providers" page={page} toolbar={<input aria-label="搜索记录" />} />);
  expect(screen.getByRole("heading", { name: "供应商密钥" })).toBeTruthy();
  expect(screen.getAllByRole("textbox", { name: "搜索记录" })).toHaveLength(1);
  expect(screen.queryByRole("button", { name: "添加供应商密钥", exact: true })).toBeNull();
  expect(screen.queryByRole("button", { name: "添加供应商模型", exact: true })).toBeNull();
});

it("forwards refund queries to the server and preserves its complete case context", async () => {
  const page: ResourcePage = { search_supported: true, status_supported: true, title: "退款办理", description: "原退款记录", items: [
    { id: "refund-case", values: { record_kind: "case" } },
    { id: "refund-leg", values: { record_kind: "leg", case_id: "refund-case" } },
    { id: "refund-payment", values: { record_kind: "actual_refund_payment", leg_id: "refund-leg" } },
  ], columns: [{ key: "id", label: "编号", kind: "text" }], operations: [], row_operations: [] };
  const fetch = vi.fn(async () => new Response(JSON.stringify(page), { status: 200, headers: { "content-type": "application/json" } }));
  vi.stubGlobal("fetch", fetch); show("refunds");
  await screen.findByText("退款事项", {exact:true});
  fireEvent.change(screen.getByLabelText("搜索记录"), { target: { value: "original-bank-proof" } });
  fireEvent.click(screen.getByRole("button", { name: "查询", exact: true }));
  await waitFor(() => expect(String(fetch.mock.calls.at(-1)?.[0])).toContain("q=original-bank-proof"));
  await screen.findByText("退款事项", {exact:true});
  expect(screen.getByText("当前页 1 条")).toBeTruthy();
  expect(screen.queryByText("实际退款付款", {exact:true})).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "查看详情" }));
  expect(within(screen.getByRole("dialog")).getByText("退款分项", {exact:true})).toBeTruthy();
  expect(within(screen.getByRole("dialog")).getByText("实际退款付款", {exact:true})).toBeTruthy();
  expect(page.items.map(item => item.values.record_kind)).toEqual(["case", "leg", "actual_refund_payment"]);
});

it("puts the invoice file on the same page as the issue result", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ items: [] }), { status: 200, headers: { "content-type": "application/json" } })));
  const page: ResourcePage = { title: "票据办理", description: "", columns: [{ key: "id", label: "编号", kind: "text" }], items: [{ id: "invoice-one", status: "requested", values: {}, presentation: { title: "客户发票", labels: {} } }], operations: [], row_operations: [{ name: "register", label: "登记实际开票结果", method: "POST", path: "/api/v1/operators/operator-search/invoices/{id}/register", fields: [{ name: "state", label: "实际办理状态", kind: "select", required: true, options: [{ value: "issued", label: "外部开具已完成" }] }] }] };
  const cache = () => new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { unmount } = render(<QueryClientProvider client={cache()}><ResourceCollection operatorID="operator-search" resource="invoices" page={page} /></QueryClientProvider>);
  expect(screen.queryByRole("button", { name: "文件与下载" })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "登记实际开票结果", exact: true }));
  const dialog = await screen.findByRole("dialog");
  expect(within(dialog).getByRole("heading", { name: "申请资料与票据" })).toBeTruthy();
  expect(within(dialog).getByLabelText("票据文件（PDF/PNG/JPEG，不超过10MiB）")).toBeTruthy();
  unmount();
  render(<QueryClientProvider client={cache()}><ResourceCollection operatorID="operator-search" resource="invoices" customer page={page} /></QueryClientProvider>);
  expect(screen.queryByRole("button", { name: "文件与下载", exact: true })).toBeNull();
});

it("tells the ledger search which visible fields it accepts", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => result([])));
  show("ledger");
  expect(await screen.findByPlaceholderText("搜索主体名称、邮箱、账户用途或单位")).toBeTruthy();
});
