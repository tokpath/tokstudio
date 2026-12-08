// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useInsertionEffect, type ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import type { Entity, Operation, ResourcePage, Session } from "@/lib/contracts";
import { ResourceCollection, ResourceScreen, recordTitle, resourceValueText } from "./operator-resources";
import { OperatorOverview, OperatorWorkflowScreen } from "./operator-workflows";
import { arrivingListState, readResourceListState, subjectReturnURL, subjectURL, updateResourceListURL } from "./operator-list-state";

let permissions = ["*"];
let operatorKind: "platform" | "oem" | "channel" = "oem";
vi.mock("./context", () => ({ useProduct: () => ({ session: { kind: "staff", staff: { id: "staff-1", email: "staff@example.test", display_name: "负责人" }, workspaces: [{ operator: { id: "operator-one", name: "经营方", kind: operatorKind, brand_id: "brand-one" }, permissions }] } as Session }) }));
afterEach(() => { cleanup(); vi.unstubAllGlobals(); window.history.replaceState(null, "", "/"); localStorage.clear(); permissions = ["*"]; operatorKind = "oem"; });
function page(items: Entity[], extra: Partial<ResourcePage> = {}): ResourcePage { return { search_supported: true, status_supported: true, title: "业务记录", description: "", columns: [{ key: "id", label: "编号", kind: "text" }], items: items.map(item => ({...item,presentation:item.presentation || {title: item.id, labels:{}}})), operations: [], row_operations: [], ...extra }; }
function show(children: React.ReactNode) { return render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>{children}</QueryClientProvider>); }
function response(data: unknown) { return new Response(JSON.stringify(data), { status: 200, headers: { "content-type": "application/json" } }); }

it("translates the activity delivery exception in order facts", () => {
  expect(resourceValueText("activity_place_already_used", "exception_reason", "en")).toBe("Promotion slot already used");
});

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

it("keeps the full order page and its original uncertain operation mounted for a precise retry", async () => {
  window.history.replaceState(null, "", "/manage/operator-one/orders?record=order-a");
  const order = { id: "order-a", status: "pending_payment", values: { due_money: "3" } };
  const attempts: { key: string | null; body: unknown }[] = [];
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") { attempts.push({ key: new Headers(init.headers).get("Idempotency-Key"), body: JSON.parse(String(init.body)) }); if (attempts.length === 1) throw new TypeError("connection reset"); return response({ id: "receipt-a", status: "allocated" }); }
    return response(String(input).includes("order-context") ? { subject: order, sections: [{ resource: "payments", title: "原收款", page: page([], { operations: [{ name: "allocate", label: "分配原收款", method: "POST", path: "/api/v1/operators/operator-one/order-context/order-a/allocate", fields: [{ name: "amount_money", label: "分配 结算币种", kind: "decimal", required: true }] }] }) }] } : page([order]));
  }));
  show(<OperatorWorkflowScreen operatorID="operator-one" resource="orders" record="order-a" />);
  fireEvent.click(await screen.findByRole("button", { name: "分配原收款" }));
  fireEvent.change(screen.getByLabelText("分配 结算币种", { exact: false }), { target: { value: "3.000000000000000001" } });
  fireEvent.click(screen.getByRole("button", { name: "分配原收款", exact: true }));
  await screen.findByRole("button", { name: "重试本次操作" });
  await waitFor(() => expect((screen.getByRole("button", { name: "返回原列表与筛选", hidden: true }) as HTMLButtonElement).disabled).toBe(true));
  expect(screen.getAllByRole("dialog")).toHaveLength(1);
  fireEvent.click(screen.getByRole("button", { name: "重试本次操作" }));
  await screen.findByRole("button", { name: "本次操作已完成，关闭后查看最新记录" });
  expect(attempts).toHaveLength(2);
  expect(attempts[1]).toEqual(attempts[0]);
  expect(attempts[0].body).toEqual({ amount_money: "3.000000000000000001" });
});

it.each(["关闭办理面板", "关闭并核对状态"])("refreshes a model listing after leaving an uncertain attempt through %s", async closeLabel => {
  window.history.replaceState(null, "", "/manage/operator-one/pricing");
  const path = "/api/v1/operators/operator-one/pricing";
  const listing: Operation = { name: "listing", label: "授权与上架", method: "POST", path, fields: [{ name: "configuration", label: "配置 JSON", kind: "json", required: true }] };
  const attempts: { key: string | null; body: RequestInit["body"] }[] = [];
  let listed = false;
  let finish!: (response: Response) => void;
  const inFlight = new Promise<Response>(resolve => { finish = resolve; });
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") {
      attempts.push({ key: new Headers(init.headers).get("Idempotency-Key"), body: init.body });
      if (attempts.length === 1) return inFlight;
      throw new TypeError("connection dropped during retry");
    }
    if (String(input).includes("/references/models")) return response({ items: [{ value: "model-one", label: "业务模型一", defaults: { model_enabled: true, can_enable: true, listing_enabled: listed, listing_version: listed ? 1 : 0 } }] });
    return response(page([{ id: "model-one", status: listed ? "available" : "not_listed", values: { name: "业务模型一" } }], { operations: [listing] }));
  }));
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 60_000, refetchOnWindowFocus: false } } });
  render(<QueryClientProvider client={cache}><ResourceScreen operatorID="operator-one" resource="pricing" /></QueryClientProvider>);
  expect(await screen.findByText("尚未上架，可先准备计费与价格")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "授权与上架" }));
  const dialog = within(screen.getByRole("dialog"));
  const model = await dialog.findByRole<HTMLInputElement>("checkbox", { name: "业务模型一" });
  const headerClose = dialog.getByRole<HTMLButtonElement>("button", { name: "关闭办理面板" });
  fireEvent.click(model);
  const submit = dialog.getByRole<HTMLButtonElement>("button", { name: "授权与上架" });
  await waitFor(() => expect(submit.disabled).toBe(false));
  fireEvent.submit(submit.form!);
  fireEvent.submit(submit.form!);
  expect(attempts).toHaveLength(1);
  expect(headerClose.disabled).toBe(true);
  fireEvent.click(headerClose);
  expect(screen.getByRole("dialog")).toBeTruthy();
  const unloading = new Event("beforeunload", { cancelable: true });
  window.dispatchEvent(unloading);
  expect(unloading.defaultPrevented).toBe(true);

  listed = true;
  finish(Response.json({ error: { code: "internal_error", message: "处理失败，请沿用本次操作编号重试", request_id: "listing-unknown", retryable: true } }, { status: 500 }));
  fireEvent.click(await dialog.findByRole("button", { name: "重试本次操作" }));
  await dialog.findByRole("button", { name: "重试本次操作" });
  expect(attempts).toHaveLength(2);
  expect(attempts[1]).toEqual(attempts[0]);
  expect(JSON.parse(String(attempts[0].body)).configuration).toEqual({ action: "listing_batch", enabled: true, targets: [{ model_id: "model-one", expected_version: 0 }] });
  expect(model.disabled).toBe(true);
  await waitFor(() => {
    expect(headerClose.disabled).toBe(false);
    const leaving = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(leaving);
    expect(leaving.defaultPrevented).toBe(false);
  });

  fireEvent.click(dialog.getByRole("button", { name: closeLabel }));
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(await screen.findByText("已上架", { exact: true })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "授权与上架" }));
  const reopened = await within(screen.getByRole("dialog")).findByRole<HTMLInputElement>("checkbox", { name: "业务模型一" });
  await waitFor(() => expect(document.getElementById(reopened.getAttribute("aria-describedby")!)?.textContent).toBe("已上架"));
  expect(attempts).toHaveLength(2);
});

it("authorizes several public models for several buyers with their independently verified revisions", async () => {
  const path = "/api/v1/operators/operator-one/pricing";
  const listing: Operation = { name: "listing", label: "授权与上架", method: "POST", path, fields: [] };
  const posts: unknown[] = [];
  let release!: () => void;
  const verifying = new Promise<void>(resolve => { release = resolve; });
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") {
      posts.push(JSON.parse(String(init.body)));
      return response({ id: "batch-plan", status: "announced", message: "已预约所选模型的变更。" });
    }
    const url = new URL(String(input), "http://tokstudio.test");
    if (url.pathname.endsWith("/references/buyers")) return response({ items: [
      { value: "buyer-one", label: "直属下级一" }, { value: "buyer-two", label: "直属下级二" },
    ] });
    const buyers = url.searchParams.getAll("buyer_id");
    const selectedModels = url.searchParams.getAll("model_id");
    if (buyers.length > 1 && selectedModels.length) await verifying;
    return response({ items: ["model-one", "model-two"].filter(model => !selectedModels.length || selectedModels.includes(model)).map(value => ({
      value, label: value, defaults: { can_enable: true, model_enabled: true, authorizations: Object.fromEntries(buyers.map(buyer => [buyer, {
        version: buyer === "buyer-two" ? value === "model-one" ? 7 : 9 : 0, enabled: false,
      }])) },
    })) });
  });
  vi.stubGlobal("fetch", fetch);
  show(<ResourceCollection operatorID="operator-one" resource="pricing" embedded page={page([], { operations: [listing] })} />);
  fireEvent.click(screen.getByRole("button", { name: "授权与上架", exact: true }));
  const dialog = within(screen.getByRole("dialog"));
  const modelReads = () => fetch.mock.calls.filter(([input]) => String(input).includes("/references/models"));
  const readCount = modelReads().length;
  fireEvent.change(dialog.getByRole("combobox", { name: "办理事项" }), { target: { value: "authorization" } });
  expect(dialog.getByText("请先选择至少一个直属下级。")).toBeTruthy();
  expect(modelReads()).toHaveLength(readCount);
  fireEvent.click(await dialog.findByRole("checkbox", { name: "直属下级一" }));
  fireEvent.click(await dialog.findByRole("checkbox", { name: "model-one" }));
  fireEvent.click(dialog.getByRole("checkbox", { name: "model-two" }));
  const submit = dialog.getByRole<HTMLButtonElement>("button", { name: "授权与上架", exact: true });
  await waitFor(() => expect(submit.disabled).toBe(false));
  fireEvent.click(dialog.getByRole("checkbox", { name: "直属下级二" }));
  expect(dialog.getByRole<HTMLInputElement>("checkbox", { name: "model-one" }).checked).toBe(true);
  expect(submit.disabled).toBe(true);
  expect(posts).toHaveLength(0);
  release();
  await waitFor(() => expect(submit.disabled).toBe(false));
  const time = dialog.getByLabelText<HTMLInputElement>("生效时间");
  expect(time.required).toBe(true);
  fireEvent.click(submit);
  expect((await dialog.findByRole("alert")).textContent).toContain("请选择生效时间。");
  fireEvent.change(time, { target: { value: "2030-01-02T03:04" } });
  fireEvent.click(submit);
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toEqual({ configuration: {
    action: "authorization_batch", enabled: true, effective_at: new Date("2030-01-02T03:04").toISOString(), targets: [
      { model_id: "model-one", buyer_id: "buyer-one", expected_version: 0 }, { model_id: "model-one", buyer_id: "buyer-two", expected_version: 7 },
      { model_id: "model-two", buyer_id: "buyer-one", expected_version: 0 }, { model_id: "model-two", buyer_id: "buyer-two", expected_version: 9 },
    ],
  } });
  expect(await dialog.findByText("已预约所选模型的变更。")).toBeTruthy();
});

it("lets a channel refresh a conflicted batch before submitting its selected listings again", async () => {
  operatorKind = "channel";
  const listing: Operation = { name: "listing", label: "上架与下架", method: "POST", path: "/api/v1/operators/operator-one/pricing", fields: [] };
  const posts: unknown[] = [];
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") {
      posts.push(JSON.parse(String(init.body)));
      if (posts.length > 1) return response({ id: "model-two", status: "configured" });
      return Response.json({ error: { code: "version_conflict", message: "请刷新后重试。", request_id: "revision-conflict", retryable: false, model_id: "model-one" } }, { status: 409 });
    }
    const ids = new URL(String(input), "http://tokstudio.test").searchParams.getAll("model_id");
    return response({ items: ["model-one", "model-two"].filter(id => !ids.length || ids.includes(id)).map(id => {
      const externallyListed = id === "model-one" && posts.length > 0;
      return { value: id, label: id === "model-one" ? "业务模型一" : "业务模型二", defaults: {
        model_enabled: true, can_enable: true, listing_enabled: externallyListed, listing_version: externallyListed ? 1 : 0,
      } };
    }) });
  });
  vi.stubGlobal("fetch", fetch);
  show(<ResourceCollection operatorID="operator-one" resource="pricing" embedded page={page([], { operations: [listing] })} />);
  fireEvent.click(screen.getByRole("button", { name: "上架与下架" }));
  const dialog = within(screen.getByRole("dialog"));
  expect(dialog.queryByRole("combobox", { name: "办理事项" })).toBeNull();
  fireEvent.click(await dialog.findByRole("button", { name: "全选当前结果" }));
  const submit = dialog.getByRole<HTMLButtonElement>("button", { name: "上架与下架", exact: true });
  await waitFor(() => expect(submit.disabled).toBe(false));
  fireEvent.click(submit);
  expect((await dialog.findByRole("alert")).textContent).toContain("请刷新后重试。");
  expect(dialog.getAllByText("业务模型一", { exact: true })).toHaveLength(2);
  expect(submit.disabled).toBe(true);
  fireEvent.click(dialog.getByRole("button", { name: "重试读取" }));
  await waitFor(() => expect(submit.disabled).toBe(false));
  fireEvent.click(submit);
  await waitFor(() => expect(posts).toHaveLength(2));
  expect(posts[1]).toEqual({ configuration: { action: "listing_batch", enabled: true, targets: [
    { model_id: "model-one", expected_version: 1 }, { model_id: "model-two", expected_version: 0 },
  ] } });
  expect(fetch.mock.calls.some(([input]) => String(input).includes("/references/buyers"))).toBe(false);
});

it("shows which procurement order holds supplier inventory and who can release it", () => {
  show(<ResourceCollection operatorID="operator-one" resource="procurement" businessView="supplier" embedded page={page([
    { id: "order-open", status: "awaiting_payment", values: { record_kind: "order", name: "月度采购", reserved_atg: "120", reserved_note: "待整笔付款，未核实足额原付款时最多预占 1 小时。", expires_at: "2026-12-02T12:20:00Z", hold_expires_at: "2026-12-02T13:00:00Z" }, allowed_actions: ["cancel"] },
    { id: "order-done", status: "completed", values: { record_kind: "order", name: "已完成采购", reserved_atg: "80", reserved_note: "已释放，不再占用供货库存", payment_hold: "订单已结束，不再等待付款" }, allowed_actions: [] },
  ], {
    description: "每笔采购订单须在创建后 20 分钟内完成整笔付款。系统最多预占供货库存 1 小时用于核实原付款，足额核实后交付。关闭后收到的款项按异常办理。",
    summary: [{ label: "未付款占用", value: "120", unit: "ATG", detail: "付款限 20 分钟。无冲突的原通道确认拒绝或过期时立即释放，最多预占 1 小时核实付款。" }, { label: "待交付占用", value: "0", unit: "ATG" }, { label: "正在占用的订单", value: "1" }],
    columns: [{ key: "reserved_atg", label: "占用供货库存", kind: "atg" }, { key: "reserved_note", label: "占用说明", kind: "text" }, { key: "payment_hold", label: "付款期限", kind: "text" }],
    row_operations: [{ name: "cancel", label: "取消未付款订单", method: "POST", path: "/api/v1/operators/operator-one/procurement/{id}/cancel", fields: [{ name: "evidence", label: "取消原因", kind: "textarea", required: true }], confirmation: "确认取消这笔尚未分配收款的订单？取消后立即释放它占用的供货库存。" }],
  })} />);
  expect(screen.getByText("未付款占用")).toBeTruthy();
  expect(screen.getAllByLabelText("120 ATG")).toHaveLength(2);
  const hold = screen.getByText("待整笔付款，未核实足额原付款时最多预占 1 小时。");
  expect(hold.parentElement?.className).toContain("text-danger");
  expect(screen.getByText("已释放，不再占用供货库存")).toBeTruthy();
  expect(screen.getByText("付款截止")).toBeTruthy();
  expect(screen.getByText("预占截止")).toBeTruthy();
  expect(screen.getByText("付款后自动发放采购额度；未付款订单可取消。")).toBeTruthy();
  expect(screen.getAllByRole("button", { name: "取消未付款订单" })).toHaveLength(1);
  expect(screen.getByText("供货订单列出每笔采购占用的库存。付款限 20 分钟，核实原付款最多预占 1 小时。")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "发布供货报价" })).toBeNull();
});

it("separates procurement quotes, orders, authorizations and attempts", () => {
  show(<ResourceCollection operatorID="operator-one" resource="procurement" businessView="buyer" embedded page={page([
    { id: "quote-a", values: { record_kind: "quote" } }, { id: "purchase-a", values: { record_kind: "order" } }, { id: "authorization-a", values: { record_kind: "authorization" } }, { id: "attempt-a", values: { record_kind: "replenishment_attempt" } },
  ])} />);
  expect(screen.getByText("purchase-a")).toBeTruthy(); expect(screen.queryByText("quote-a")).toBeNull();
  expect(screen.queryByRole("button", { name: "立即补货" })).toBeNull();
  fireEvent.click(screen.getByRole("tab", { name: "采购报价" }));
  expect(screen.getByText("quote-a")).toBeTruthy(); expect(screen.queryByText("purchase-a")).toBeNull();
  fireEvent.click(screen.getByRole("tab", { name: "自动补货" }));
  expect(screen.getByRole("heading", { name: "补货授权" })).toBeTruthy(); expect(screen.getByRole("heading", { name: "补货执行记录" })).toBeTruthy();
  expect(screen.getByText("authorization-a")).toBeTruthy(); expect(screen.getByText("attempt-a")).toBeTruthy();
});

it("organizes refund cases with exact related legs and payments while retaining unknown fees", () => {
  show(<ResourceCollection operatorID="operator-one" resource="refunds" embedded record="case-a" page={page([
    { id: "case-a", status: "paying", values: { record_kind: "case", amount_money: "3" } },
    { id: "leg-a", status: "unknown", values: { record_kind: "leg", case_id: "case-a", amount_money: "1", settled_money: "0.000000000000000001", remaining_money: "0.999999999999999999" } },
    { id: "leg-b", values: { record_kind: "leg", case_id: "case-a", amount_money: "2", settled_money: "0.000000000000000002", remaining_money: "1.999999999999999998" } },
    { id: "payment-a", values: { record_kind: "actual_refund_payment", leg_id: "leg-a", actual_payment_money: "0.000000000000000001", fee_money: null } },
    { id: "unrelated-leg", values: { record_kind: "leg", case_id: "other-case" } },
  ], { columns: [{ key: "amount_money", label: "退款责任", kind: "money" }] })} />);
  const refund = screen.getByText("case-a").closest("section")!;
  expect(within(refund).getByLabelText("0.000000000000000003 USD")).toBeTruthy();
  expect(within(refund).getByLabelText("2.999999999999999997 USD")).toBeTruthy();
  expect(within(refund).getByText("payment-a")).toBeTruthy();
  expect(within(refund).getByText("leg-a")).toBeTruthy();
  expect(within(refund).queryByText("unrelated-leg")).toBeNull();
  expect(refund.querySelector("details")).toBeNull();
  expect(within(refund).queryByLabelText("0 USD")).toBeNull();
  expect(within(refund).getByText("下一步：打开详情，登记实际付款。提交后申请结束。")).toBeTruthy();
  expect(screen.getByText("本页其他关联记录")).toBeTruthy();
});

it("shows verified opening blockers with only authorized setup destinations", async () => {
  permissions = ["business-status.read", "plans.read"];
  vi.stubGlobal("fetch", vi.fn(async () => response(page([{ id: "operator-one", values: { registration: false, new_purchase: false, model_usage: false, readiness: [{ feature: "new_purchase", requirements: [{ code: "package", description: "缺少可售套餐", resource: "plans", ready: false }, { code: "verification_mail", description: "邮件尚未就绪", resource: "mail", ready: false }] }] } }]))));
  show(<OperatorOverview operatorID="operator-one" />);
  await screen.findByRole("heading", { name: "开业前，先完成这些准备" });
  expect(screen.getByRole("link", { name: "去完成" }).getAttribute("href")).toBe("/manage/operator-one/plans");
  expect(screen.queryByRole("link", { name: "邮件服务" })).toBeNull();
  expect(screen.getByText("邮件尚未就绪")).toBeTruthy();
});

it("prioritizes finance work from authorized order and refund sources", async () => {
  permissions = ["overview.read", "orders.read", "refunds.read", "payments.manage"];
  const calls: string[] = [];
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input); calls.push(url);
    return response(url.endsWith("/overview") ? page([
      { id: "pending_order_work", values: { metric: "pending_order_work", value: "1" } },
      { id: "pending_refund_work", values: { metric: "pending_refund_work", value: "1" } },
    ]) : page([]));
  }));
  show(<OperatorOverview operatorID="operator-one" />);
  await screen.findByRole("link", { name: /跟进订单收款与交付/ });
  expect(screen.getByRole("link", { name: /跟进未结退款事项/ }).getAttribute("href")).toBe("/manage/operator-one/refunds");
  expect(screen.getByRole("heading", { name: "今天需要核实的资金事项" })).toBeTruthy();
  expect(calls).toEqual(["/api/v1/operators/operator-one/overview"]);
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
  show(<ResourceScreen operatorID="operator-one" resource="orders" />);
  await screen.findByText("active-customer");
  const orderSelect = screen.getByRole("combobox", { name: "筛选状态" });
  expect(within(orderSelect).getByRole("option", { name: "部分付款" }).getAttribute("value")).toBe("partial");
  expect(within(orderSelect).getByRole("option", { name: "足额待交付" }).getAttribute("value")).toBe("paid");
  fireEvent.change(orderSelect, { target: { value: "partial" } });
  await waitFor(() => expect(calls.at(-1)).toContain("status=partial"));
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

it("describes which facts were checked and how to close earlier discrepancies", async () => {
  const description = "核对本经营方的余额、占用、借贷平衡和采购批次，以及订单、已关联收款和交付。已有差额在登记修复依据后结案。";
  const message = "本次检查范围内未发现差额。此前待办可登记修复依据后结案。";
  const fetch = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => init?.method === "POST" ? response({ id: "run-1", status: "completed", message }) : response(page([], { title: "reconciliation", description, operations: [{ name: "reconcile", label: "按领域事实运行对账", method: "POST", path: "/api/v1/operators/operator-one/reconciliation", fields: [] }] })));
  vi.stubGlobal("fetch", fetch);
  show(<ResourceScreen operatorID="operator-one" resource="reconciliation" />);
  expect(await screen.findByRole("heading", { name: "没有差额" })).toBeTruthy();
  expect(screen.getByText("此筛选范围内没有待办或已结案差额。")).toBeTruthy();
  expect(screen.getByText(description)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "按领域事实运行对账" }));
  const panel = await screen.findByRole("dialog");
  fireEvent.click(within(panel).getByRole("button", { name: "按领域事实运行对账" }));
  expect(await within(panel).findByRole("heading", { name: "对账已完成" })).toBeTruthy();
  expect(within(panel).getByText(message)).toBeTruthy();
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

it("shows a paid balance withdrawal as verified payment", () => {
  show(<ResourceCollection operatorID="operator-one" resource="balance-withdrawals" embedded page={page([{ id: "wd-1", status: "paid", values: { method_name: "支付宝", amount_money: "10" } }], { columns: [{ key: "method_name", label: "提现方式", kind: "text" }, { key: "amount_money", label: "总额", kind: "money" }] })} />);
  expect(screen.getByText("已核实付款")).toBeTruthy();
  expect(screen.queryByText("足额待交付")).toBeNull();
});

it("saves the balance withdrawal minimum on its own page", async () => {
  const posts: unknown[] = [];
  vi.stubGlobal("fetch", vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") { posts.push(JSON.parse(String(init.body))); return response({ id: "operator-one", status: "saved" }); }
    return response({});
  }));
  show(<ResourceCollection operatorID="operator-one" resource="balance-withdrawals" businessView="minimum" embedded page={page([], { title: "余额最低提现额度", description: "新申请按保存后的额度校验。", operations: [{ name: "minimum", label: "设置最低提现额度", method: "POST", path: "/api/v1/operators/operator-one/balance-withdrawals", confirmation: "", fields: [{ name: "minimum_money", label: "余额最低提现 USD", kind: "decimal", required: true, default_value: "8", help: "不能小于 1。" }] }] })} />);
  const input = screen.getByLabelText("余额最低提现 USD", { exact: false }) as HTMLInputElement;
  expect(input.value).toBe("8");
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(screen.queryByText("当前筛选下没有记录。")).toBeNull();
  fireEvent.change(input, { target: { value: "0.5" } });
  fireEvent.click(screen.getByRole("button", { name: "保存最低提现额度" }));
  expect(screen.getByRole("alert").textContent).toContain("不能小于 1");
  expect(posts).toEqual([]);
  fireEvent.change(input, { target: { value: "9" } });
  fireEvent.click(screen.getByRole("button", { name: "保存最低提现额度" }));
  await waitFor(() => expect(posts).toEqual([{ minimum_money: "9" }]));
});

it("shows OEM usage observations without exposing platform tooling or creating a manual task", async () => {
 permissions = ["overview.read"];
 vi.stubGlobal("fetch", vi.fn(async () => response(page([{ id: "metric", values: { metric: "pending_usage", value: "1" } }]))));
 show(<OperatorOverview operatorID="operator-one" />);
 await screen.findByText("用量待核实请求");
 expect(screen.getByText("1 个请求")).toBeTruthy();
 expect(screen.queryByRole("link", { name: /用量待核实请求/ })).toBeNull();
 expect(screen.queryByRole("link", { name: "排查未决模型请求" })).toBeNull();
});

it("restores supplier evidence filters and pages within the linked period", async () => {
  operatorKind = "platform";
  const filters = "view=supplier-costs&status=reported&basis=recorded&currency=USD&accepted_month=2026-09&from=2026-10-01T00%3A00%3A00Z&to=2026-10-05T00%3A00%3A00Z";
  window.history.replaceState(null, "", `/manage/operator-one/requests?${filters}`);
  const requests: URL[] = [];
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), window.location.origin);
    requests.push(url);
    const next = url.searchParams.has("cursor");
    return response(page([{ id: next ? "attempt-two" : "attempt-one", status: "reported", values: { reported_amount: "0", reported_currency: "USD" } }], { next_cursor: next ? undefined : "second" }));
  }));
  show(<ResourceScreen operatorID="operator-one" resource="requests" />);
  await screen.findByText("attempt-one");
  expect(screen.getByText("按金额记录时间查询")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "下一页" }));
  await screen.findByText("attempt-two");
  expect(requests[1].searchParams.get("accepted_month")).toBe("2026-09");
  expect(requests[1].searchParams.get("currency")).toBe("USD");
  expect(requests[1].searchParams.get("status")).toBe("reported");
  expect(requests[1].searchParams.get("to")).toBe("2026-10-05T00:00:00Z");
  fireEvent.click(screen.getByRole("button", { name: "上一页" }));
  await screen.findByText("attempt-one");
  expect(window.location.search).toContain("accepted_month=2026-09");
});

it("loads usage-based statement evidence only when its details are opened", async () => {
  operatorKind = "platform";
  window.history.replaceState(null, "", "/manage/operator-one/supplier-costs");
  const entry = { id: "statement-original", status: "recorded", values: { provider_name: "供应商甲", model_name: "供应商整体", amount: "0", currency: "EUR", starts_at: "2026-10-01T00:00:00Z", ends_at: "2026-11-01T00:00:00Z", created_at: "2026-11-02T00:00:00Z" } };
  const fetch = vi.fn(async (input: RequestInfo | URL) => response(page([String(input).includes("record=statement-original") ? { ...entry, values: { ...entry.values, reference_amount: "4", reference_currency: "USD", supplier_reported_costs: [{ amount: "0", currency: "CNY" }, { amount: "7", currency: "USD" }] } } : entry])));
  vi.stubGlobal("fetch", fetch);
  show(<ResourceScreen operatorID="operator-one" resource="supplier-costs" />);
  await screen.findByLabelText("0 EUR");
  expect(fetch).toHaveBeenCalledTimes(1);
  expect(screen.queryByLabelText("7 USD")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "查看详情" }));
  const statement = await screen.findByRole("dialog");
  expect(await within(statement).findByLabelText("7 USD")).toBeTruthy();
  expect(within(statement).getByLabelText("0 CNY")).toBeTruthy();
  expect(within(statement).getByLabelText("0 EUR")).toBeTruthy();
  expect(fetch).toHaveBeenCalledTimes(2);
});

it("translates built-in payment identities without translating authored business names",()=>{
 const method:Entity={id:"one",values:{name:"银行转账",method_label:"银行转账"},presentation:{title:"银行转账",labels:{}}};
 expect(recordTitle(method,"payment-methods","en")).toBe("Bank transfer");
 expect(recordTitle(method,"payment-methods","ja")).toBe("銀行振込");
 expect(recordTitle({id:"two",values:{name:"银行转账"}},"plans","en")).toBe("银行转账");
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
