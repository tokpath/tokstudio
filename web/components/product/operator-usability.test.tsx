// @vitest-environment jsdom
import { cleanup,fireEvent,render,screen,waitFor,within } from "@testing-library/react";
import { useInsertionEffect,type ReactNode } from "react";
import { QueryClient,QueryClientProvider } from "@tanstack/react-query";
import { afterEach,expect,it,vi } from "vitest";
import type { Entity,Operation,ResourcePage,Session } from "@/lib/contracts";
import { ResourceCollection,ResourceScreen,resourceValueText } from "./operator-resources";
import { OperatorWorkflowScreen } from "./operator-workflows";
import { arrivingListState,readResourceListState,subjectReturnURL,subjectURL,updateResourceListURL } from "./operator-list-state";

let permissions = ["*"];
let operatorKind: "platform" | "oem" | "channel" = "oem";
vi.mock("./context", () => ({ useProduct: () => ({ session: { kind: "staff", staff: { id: "staff-1", email: "staff@example.test", display_name: "负责人" }, workspaces: [{ operator: { id: "operator-one", name: "经营方", kind: operatorKind, brand_id: "brand-one" }, permissions }] } as Session }) }));
afterEach(() => { cleanup(); vi.unstubAllGlobals(); window.history.replaceState(null, "", "/"); localStorage.clear(); permissions = ["*"]; operatorKind = "oem"; });
function page(items: Entity[], extra: Partial<ResourcePage> = {}): ResourcePage { return { search_supported: true, status_supported: true, title: "业务记录", description: "", columns: [{ key: "id", label: "编号", kind: "text" }], items: items.map(item => ({...item,presentation:item.presentation || {title: item.id, labels:{}}})), operations: [], row_operations: [], ...extra }; }
function show(children: React.ReactNode) { return render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>{children}</QueryClientProvider>); }
function response(data: unknown) { return new Response(JSON.stringify(data), { status: 200, headers: { "content-type": "application/json" } }); }

it("translates the model directory refresh error", () => {
  expect(resourceValueText("目录同步失败，系统将自动重试。上次成功同步的数据继续可用。", "sync_note", "en"))
    .toBe("Directory sync failed. The system will retry automatically. Data from the last successful sync remains available.");
});

it("opens a customer as a linked main page and restores the original search and pagination", async () => {
  window.history.replaceState(null, "", "/manage/operator-one/customers?q=lin&cursor=page-two&previous=");
  const customer = { id: "customer-a", values: { name: "林同学", email: "lin@example.test" } };
  const fetch = vi.fn(async (input: RequestInfo | URL) => response(String(input).includes("customer-context") ? { subject: customer, sections: [] } : page([customer])));
  vi.stubGlobal("fetch", fetch);
  show(<OperatorWorkflowScreen operatorID="operator-one" resource="customers" />);
  const inspect = await screen.findByRole("link", { name: "客户工作台" });
  expect(inspect.getAttribute("href")).toContain("record=customer-a");
  expect(String(fetch.mock.calls[0][0])).toContain("cursor=page-two&q=lin");
  fireEvent.click(inspect);
  await screen.findByRole("heading", { name: "林同学", level: 1 });
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(window.location.search).toContain("record=customer-a");
  fireEvent.click(screen.getByRole("button", { name: "返回原列表与筛选" }));
  expect((screen.getByRole("textbox", { name: "搜索记录" }) as HTMLInputElement).value).toBe("lin");
  expect(window.location.search).toContain("cursor=page-two");
  expect(window.location.search).not.toContain("record=");
  expect(fetch).toHaveBeenCalledTimes(2);
});

it("opens the exact priced model in a bookmarked link and returns to pool pricing", async () => {
  operatorKind = "platform";
  const path = "/api/v1/operators/operator-one/pricing";
  window.history.replaceState(null, "", "/manage/operator-one/pricing?record=model-two");
  const operations: Operation[] = [
    { name: "listing", label: "授权与上架", method: "POST", path, fields: [] },
    { name: "model_pricing", label: "编辑计费与价格", method: "POST", path, fields: [], permission: "sales.manage" },
  ];
  const model = { id: "model-two", version: 1, values: { call_name: "shared-model", pool_id: "second", pool_name: "第二模型池" } };
  const fetch = vi.fn(async (input: RequestInfo | URL) => {
    const parameters = new URL(String(input), "https://operator.test").searchParams;
    if (parameters.get("model_id") === model.id) return response(page([model], { operations }));
    return response({ ...page([], { operations }), pricing_pools: [{ id: "second", name: "第二模型池", model_count: 2, version: 1 }] });
  });
  vi.stubGlobal("fetch", fetch);
  show(<OperatorWorkflowScreen operatorID="operator-one" resource="pricing" record={model.id} />);
  const panel = within(await screen.findByRole("dialog", { name: "计费与价格" }));
  expect(await panel.findByRole("heading", { name: "shared-model" })).toBeTruthy();
  expect(panel.getByText("第二模型池")).toBeTruthy();
  expect(panel.getByRole("button", { name: "微调模型价格" })).toBeTruthy();
  expect(fetch.mock.calls.map(([input]) => String(input))).toContain(`${path}?model_id=model-two`);
  fireEvent.click(panel.getByRole("button", { name: "关闭办理面板" }));
  expect(window.location.search).toBe("");
  expect(await screen.findByRole("button", { name: "第二模型池 查看池内模型" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: "授权与上架" })).toBeNull();
  expect(screen.queryByRole("button", { name: "全模型默认跟随价" })).toBeNull();
});

it("keeps search authoritative across pages without saving filter presets", async () => {
  const calls: string[] = [];
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => { calls.push(String(input)); return response(page([{ id: "untrimmed-server-result", values: {} }], { next_cursor: "next" })); }));
  show(<ResourceScreen operatorID="operator-one" resource="payments" />);
  await screen.findByText("untrimmed-server-result");
  fireEvent.change(screen.getByRole("textbox"), { target: { value: "bank-a" } } ); fireEvent.click(screen.getByRole("button", { name: "查询", exact: true }));
  await screen.findByText("untrimmed-server-result"); await waitFor(() => expect(calls.at(-1)).toContain("q=bank-a"));
  expect(screen.queryByRole("button", { name: "保存常用筛选" })).toBeNull();
  expect(localStorage.getItem("resource-filters:staff-1:/api/v1/operators/operator-one:payments")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "下一页" }));
  await waitFor(() => expect(calls.at(-1)).toContain("cursor=next&q=bank-a"));
});

it("offers real domain statuses before any matching record has been loaded", async () => {
  const calls: string[] = [];
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => { calls.push(String(input)); return response(page([{ id: "active-customer", status: "active", values: {} }], { next_cursor: "later-page" })); }));
  const view = show(<ResourceScreen operatorID="operator-one" resource="customers" />);
  await screen.findByText("active-customer");
  const select = screen.getByRole("combobox", { name: "筛选状态" });
  expect(Array.from(select.querySelectorAll("option")).map(option => option.value)).toEqual(["", "active", "stopped", "closing", "closed", "anonymized", "suspended"]);
  fireEvent.change(select, { target: { value: "suspended" } });
  await waitFor(() => expect(calls.at(-1)).toContain("status=suspended"));
  view.unmount();
  show(<ResourceScreen operatorID="operator-one" resource="invoices" />);
  await screen.findByText("active-customer");
  const invoiceSelect = screen.getByRole("combobox", { name: "筛选状态" });
  expect(within(invoiceSelect).getByRole("option", { name: "已开具" }).getAttribute("value")).toBe("issued");
  fireEvent.change(invoiceSelect, { target: { value: "issued" } });
  await waitFor(() => expect(calls.at(-1)).toContain("status=issued"));
});

function MoveAddress({ href, children }: { href: string; children: ReactNode }) {
  useInsertionEffect(() => { window.history.replaceState(null, "", href); });
  return children;
}

it("does not copy one page's search onto the next page", async () => {
  window.history.replaceState(null, "", "/manage/operator-one/gifts?q=kol%40tokenhub.local&view=requests&section=requests");
  const fetch = vi.fn(async (input: RequestInfo | URL) => { expect(String(input)).not.toContain("q=kol"); return response(page([])); });
  vi.stubGlobal("fetch", fetch);
  show(<MoveAddress href="/manage/operator-one/orders?q=kol%40tokenhub.local&view=requests&section=requests"><ResourceScreen operatorID="operator-one" resource="orders" /></MoveAddress>);
  expect((await screen.findByRole("textbox", { name: "搜索记录" }) as HTMLInputElement).value).toBe("");
  const search = new URLSearchParams(window.location.search);
  expect(search.get("q")).toBeNull();
  expect(search.get("view")).toBeNull();
  expect(search.get("section")).toBeNull();
  expect(window.location.pathname).toBe("/manage/operator-one/orders");
});

it("keeps a search already present on the opened page", async () => {
  window.history.replaceState(null, "", "/manage/operator-one/orders?q=kept");
  vi.stubGlobal("fetch", vi.fn(async () => response(page([]))));
  show(<ResourceScreen operatorID="operator-one" resource="orders" />);
  expect((await screen.findByRole("textbox", { name: "搜索记录" }) as HTMLInputElement).value).toBe("kept");
  expect(new URLSearchParams(window.location.search).get("q")).toBe("kept");
});

it("drops carried search text but keeps a section the new page uses", () => {
  window.history.replaceState(null, "", "/manage/operator-one/payments?section=pending&q=kol%40tokenhub.local&view=requests");
  expect(arrivingListState("payments", undefined, true)).toEqual({ q: "", status: "", view: "", cursor: "", history: [], section: "pending" });
  expect(arrivingListState("gifts", undefined, true)).toEqual({ q: "", status: "", view: "", cursor: "", history: [] });
  window.history.replaceState(null, "", "/manage/operator-one/orders?q=kept");
  expect(arrivingListState("orders", undefined, false).q).toBe("kept");
});

it("restores deep-link filters and accepts only same-operator return destinations", () => {
  const original = "/manage/operator-one/customers?q=lin&cursor=page-two&previous=";
  window.history.replaceState(null, "", subjectURL("operator-one", "customers", "customer-a", original));
  expect(readResourceListState()).toEqual({ q: "lin", status: "", view: "", cursor: "page-two", history: [""] });
  expect(subjectReturnURL("operator-one", "customers")).toBe(original);
  window.history.replaceState(null, "", "/manage/operator-one/customers?record=customer-a&returnTo=https%3A%2F%2Foutside.test");
  expect(subjectReturnURL("operator-one", "customers")).toBe("/manage/operator-one/customers");
});

it("opens the same routed capability editor from a direct public model record", async () => {
  operatorKind = "platform";
  window.history.replaceState(null, "", "/manage/operator-one/catalog?record=gpt");
  const capabilities = [{ operation: "chat" }, { operation: "responses" }];
  const model = { id: "gpt", status: "configured", version: 2, presentation: { title: "GPT Sol", labels: {} }, values: {
    display_name: "GPT Sol", enabled: false, route_configured: true, capability_mode: "route",
    capabilities: [...capabilities, capabilities[0]], route_capabilities: capabilities,
  } };
  const fetch = vi.fn(async (_input: RequestInfo | URL) => response(page([model], {
    title: "公开模型", description: "说明",
    columns: [{ key: "display_name", label: "名称", kind: "text" }, { key: "capabilities", label: "能力", kind: "text" }, { key: "enabled", label: "开放模型", kind: "boolean" }],
    operations: [{ name: "save", label: "添加公开模型", method: "POST", path: "/api/v1/operators/operator-one/catalog", fields: [] }],
  })));
  vi.stubGlobal("fetch", fetch);
  show(<OperatorWorkflowScreen operatorID="operator-one" resource="catalog" record="gpt" />);
  const open = await screen.findByRole("button", { name: "编辑模型" });
  expect(screen.queryByRole("button", { name: "保存常用筛选" })).toBeNull();
  expect(screen.queryByRole("button", { name: "查看详情" })).toBeNull();
  expect(screen.getByText("对话、Responses")).toBeTruthy();
  expect(String(fetch.mock.calls[0][0])).toContain("record=gpt");
  fireEvent.click(open);
  const panel = await screen.findByRole("dialog", { name: "编辑模型" });
  expect(within(panel).getByText("跟随已启用的线路")).toBeTruthy();
  expect(within(panel).getByRole("button", { name: "手动调整能力" })).toBeTruthy();
  expect(within(panel).queryByRole("checkbox")).toBeNull();
});

it("opens a public model from the list only after a route exists", async () => {
  const closed = { id: "gpt", version: 3, values: { display_name: "GPT Sol", enabled: false, route_configured: false, capabilities: ["对话"] } };
  const ready = { id: "ready", version: 4, values: { display_name: "Ready Chat", enabled: false, route_configured: true, capabilities: ["对话"] } };
  const posts: unknown[] = [];
  vi.stubGlobal("fetch", vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") { posts.push(JSON.parse(String(init.body))); return response({ id: "ready", status: "saved" }); }
    return response({});
  }));
  show(<ResourceCollection operatorID="operator-one" resource="catalog" page={page([closed, ready], { columns: [{ key: "display_name", label: "名称", kind: "text" }, { key: "enabled", label: "开放模型", kind: "boolean", help: "在列表里打开后，客户才能调用。没有配置路由时不能打开。" }] })} />);
  const closedSwitch = within(screen.getByRole("row", { name: /gpt/ })).getByRole("switch", { name: "开放模型" });
  expect((closedSwitch as HTMLButtonElement).disabled).toBe(true);
  expect(screen.getByText("还没有配置路由，不能开放")).toBeTruthy();
  fireEvent.click(within(screen.getByRole("row", { name: /ready/ })).getByRole("switch", { name: "开放模型" }));
  await waitFor(() => expect(posts).toEqual([{ enabled: true, expected_version: 4 }]));
});

it("filters notification groups with localized type labels", () => {
  show(<ResourceCollection operatorID="operator-one" resource="notifications" embedded page={page([
    { id: "personal", values: { record_kind: "personal", unread_count: 1, total_count: 1, notices: [] } },
    { id: "catalog:one", values: { record_kind: "event", title: "价格变更", system_generated: false, created_at: "2026-10-30T08:33:00Z", unread_count: 1, total_count: 2, notices: [] } },
  ], { title: "通知管理", description: "", search_supported: false, status_supported: false })} />);
  expect(screen.getByRole("button", { name: "发给我的通知" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "通知事件" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: "personal" })).toBeNull();
  expect(screen.getByRole("heading", { name: "发给我的通知" })).toBeTruthy();
  expect(screen.getByRole("heading", { name: "价格变更" })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "发给我的通知" }));
  expect(screen.getByRole("heading", { name: "发给我的通知" })).toBeTruthy();
  expect(screen.queryByRole("heading", { name: "价格变更" })).toBeNull();
  expect(screen.queryByText("还没有发给其他人的通知事件")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "通知事件" }));
  expect(screen.queryByRole("heading", { name: "发给我的通知" })).toBeNull();
  expect(screen.getByRole("heading", { name: "价格变更" })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "全部" }));
  expect(screen.getByRole("heading", { name: "发给我的通知" })).toBeTruthy();
  expect(screen.getByRole("heading", { name: "价格变更" })).toBeTruthy();
});

it("keeps the request audit URL bounded while preserving the current tab's previous pages", () => {
  window.history.replaceState(null, "", "/manage/operator-one/requests");
  const state = { ...readResourceListState(), from: "2026-11-01T12:00:00Z", cursor: "current", history: Array.from({ length: 150 }, (_, page) => "cursor-" + page) };
  updateResourceListURL(state, "requests");
  expect(window.location.search).not.toContain("previous");
  expect(readResourceListState()).toEqual(state);
  window.history.replaceState(null, "", window.location.href);
  expect(readResourceListState()).toEqual({ ...state, history: [] });
});
