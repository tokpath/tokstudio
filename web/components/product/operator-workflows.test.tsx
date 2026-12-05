// @vitest-environment jsdom
import { render, fireEvent, screen, waitFor, cleanup, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import { OperatorOverview, OperatorSubjectPanel, OperatorWorkflowScreen } from "./operator-workflows";
import { ResourceCollection, ResourceScreen } from "./operator-resources";
import { FinancialReportScreen } from "./financial-report";
import { FinanceReceiptsScreen } from "./finance-workspaces";
import { MonetaryProvider } from "./monetary";
import { DataExportsScreen } from "./data-exports";
import { TakeoversScreen } from "./takeovers";
import type { Entity, ResourcePage, Session } from "@/lib/contracts";

let currentSession: Session;
vi.mock("./context", () => ({ useProduct: () => ({ session: currentSession }) }));
afterEach(() => { cleanup(); vi.unstubAllGlobals(); window.history.replaceState({}, "", "/"); });
function staff(permissions: string[], kind: "platform" | "oem" | "channel" = "oem") { currentSession = { kind: "staff", staff: { id: "staff-1", email: "staff@example.test", display_name: "负责人" }, workspaces: [{ operator: { id: "operator-one", name: "山海服务", kind, brand_id: "brand-one" }, permissions }] }; }
function page(items: Entity[] = [], extra: Partial<ResourcePage> = {}): ResourcePage { return { search_supported: true, status_supported: true, title: "业务记录", description: "精确归属的原业务记录", items: items.map(item => ({...item,presentation:item.presentation || {title:item.id,labels:{}}})), columns: [{ key: "id", label: "编号", kind: "text" }], operations: [], row_operations: [], ...extra }; }
function show(content: React.ReactNode) { const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } }); return render(<QueryClientProvider client={cache}>{content}</QueryClientProvider>); }
function response(data: unknown) { return new Response(JSON.stringify(data), { status: 200, headers: { "content-type": "application/json" } }); }

it("shows a late receipt's original order and the existing refund entry", () => {
  staff(["payments.read", "payments.manage", "refunds.read"]);
  const originalOrderID = "9192aa1e-0b6f-4975-9435-6f58e8eaad17";
  const late = { id: "receipt-one", status: "late_payment_review", values: { original_order_id: originalOrderID, fee_status: "pending" }, allowed_actions: [] };
  show(<ResourceCollection embedded operatorID="operator-one" resource="payments" page={page([late], {
    columns: [{ key: "original_order_id", label: "原订单", kind: "text" }],
    row_operations: [{ name: "allocate", label: "关联原订单", method: "POST", path: "/api/v1/operators/operator-one/payments/{id}/allocate", fields: [] }],
  })} />);
  expect(screen.getByText(originalOrderID)).toBeTruthy();
  expect(screen.getByText("超期收款待处理")).toBeTruthy();
  expect(screen.getByRole("link", { name: "退款与冲正" }).getAttribute("href")).toBe("/manage/operator-one/refunds");
  expect(screen.queryByRole("button", { name: "关联原订单" })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "查看详情" }));
  expect(within(screen.getByRole("dialog")).getByText(/原订单已关闭或收款超出/)).toBeTruthy();
});

it("confirms an explicit zero in the original currency from the receipt detail", async () => {
  staff(["payments.read", "payments.manage"]);
  const feeAction = "确认收款方承担的费用";
  const feeLabel = "收款方承担的银行／支付通道费（收款原币）";
  const receipt: Entity = { id: "receipt-one", status: "allocated", values: { provider: "manual", currency: "USD", original_amount: "102", gross_money: "714", payment_fee_money: "14", fee_status: "pending", received_amount: "102", received_currency: "USD" }, allowed_actions: ["confirm_receipt_fee"] };
  let confirmed = false;
  let submission: unknown;
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") {
      expect(String(input)).toBe("/api/v1/operators/operator-one/payments/receipt-one/confirm_receipt_fee");
      submission = JSON.parse(String(init.body));
      confirmed = true;
      return response({ id: receipt.id, status: "confirmed" });
    }
    const row = confirmed ? { ...receipt, allowed_actions: [], values: { ...receipt.values, original_fee_amount: "0", receipt_fee_evidence: "Bank statement A-12", receipt_fee_verified_by: "staff-1", receipt_fee_verified_at: "2026-12-05T08:00:00Z" }, presentation: { title: receipt.id, labels: { receipt_fee_verified_by: "经办人王文" } } } : receipt;
    return response(page([row], {
      columns: [{ key: "payment_fee_money", label: "向付款方收取的手续费", kind: "money" }, { key: "original_fee_amount", label: feeLabel, kind: "money" }, { key: "received_amount", label: "已登记到账金额", kind: "text" }],
      row_operations: [{ name: "confirm_receipt_fee", label: feeAction, path: "/api/v1/operators/operator-one/payments/{id}/confirm_receipt_fee", method: "POST", permission: "payments.manage", detail_only: true, fields: [{ name: "original_fee_amount", label: feeLabel, kind: "decimal", required: true }, { name: "evidence", label: "核实依据", kind: "textarea", required: true }] }],
    }));
  });
  vi.stubGlobal("fetch", fetch);
  show(<MonetaryProvider value={{ currency: "CNY", atg_per_unit: "1", status: "locked", version: 1 }}><FinanceReceiptsScreen operatorID="operator-one" /></MonetaryProvider>);
  const list = await screen.findByRole("table");
  expect(within(list).getByText("已关联订单")).toBeTruthy();
  expect(within(list).getByRole("columnheader", { name: "已登记到账金额" })).toBeTruthy();
  expect(within(list).queryByText("金额未知")).toBeNull();
  expect(within(list).queryByRole("button", { name: feeAction })).toBeNull();
  fireEvent.click(within(list).getByRole("button", { name: "查看详情" }));
  const before = within(screen.getByRole("dialog")).getByRole("region", { name: "手续费" });
  expect(within(before).getByText("金额未知")).toBeTruthy();
  expect(within(before).getByText(/到账金额暂按收款总额登记/)).toBeTruthy();
  expect(within(before).getByLabelText("14 CNY")).toBeTruthy();
  expect(within(before).queryByLabelText("0 USD")).toBeNull();
  fireEvent.click(within(before).getByRole("button", { name: feeAction }));
  const form = within(screen.getByRole("dialog"));
  const amount = form.getByLabelText(feeLabel) as HTMLInputElement;
  expect(amount.value).toBe("");
  expect(form.getByText(/本笔收款原币为 USD/)).toBeTruthy();
  fireEvent.change(amount, { target: { value: "0" } });
  fireEvent.click(form.getByRole("button", { name: feeAction, exact: true }));
  expect(form.getByRole("alert").textContent).toContain("核实依据");
  expect(submission).toBeUndefined();
  fireEvent.change(form.getByLabelText("核实依据"), { target: { value: "Bank statement A-12" } });
  fireEvent.click(form.getByRole("button", { name: feeAction, exact: true }));
  await form.findByText("确认收款方承担的费用已受理");
  expect(submission).toEqual({ original_fee_amount: "0", evidence: "Bank statement A-12" });
  fireEvent.click(form.getByRole("button", { name: "关闭办理面板" }));
  const after = within(await screen.findByRole("dialog")).getByRole("region", { name: "手续费" });
  expect(await within(after).findByLabelText("0 USD")).toBeTruthy();
  expect(within(after).getByText("已核实")).toBeTruthy();
  expect(within(after).getByText("Bank statement A-12")).toBeTruthy();
  expect(within(after).getByText("经办人王文")).toBeTruthy();
  expect(within(after).queryByText(/到账金额暂按收款总额登记/)).toBeNull();
  expect(within(after).queryByLabelText("0 CNY")).toBeNull();
  expect(within(after).queryByRole("button", { name: feeAction })).toBeNull();
  expect(within(list).queryByRole("columnheader", { name: feeLabel })).toBeNull();
});

it("uses a receipt's verified order ID directly when linking it", async () => {
  staff(["payments.read", "payments.manage"]);
  const originalOrderID = "9192aa1e-0b6f-4975-9435-6f58e8eaad17";
  const receipt: Entity = { id: "receipt-one", status: "unallocated", values: { verified_order_id: originalOrderID, original_order_id: originalOrderID }, allowed_actions: ["allocate"] };
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    expect(String(input)).toBe("/api/v1/operators/operator-one/payments/receipt-one/allocate");
    expect(init?.method).toBe("POST");
    expect(JSON.parse(String(init?.body))).toEqual({ order_id: originalOrderID });
    return response({ id: receipt.id, status: "allocated" });
  });
  vi.stubGlobal("fetch", fetch);
  show(<ResourceCollection embedded operatorID="operator-one" resource="payments" page={page([receipt], {
    row_operations: [{ name: "allocate", label: "关联原订单", method: "POST", path: "/api/v1/operators/operator-one/payments/{id}/allocate", permission: "payments.manage", fields: [{ name: "order_id", label: "原订单", kind: "text", lookup_url: "/api/v1/operators/operator-one/references/orders?purpose=collection", required: true }] }],
  })} />);
  fireEvent.click(screen.getByRole("button", { name: "关联原订单" }));
  const dialog = within(screen.getByRole("dialog"));
  const order = dialog.getByLabelText("原订单") as HTMLInputElement;
  expect(order.value).toBe(originalOrderID);
  expect(order.disabled).toBe(true);
  expect(fetch).not.toHaveBeenCalled();
  fireEvent.click(dialog.getByRole("button", { name: "关联原订单" }));
  await dialog.findByText("关联原订单已受理");
  expect(fetch).toHaveBeenCalledTimes(1);
});

it("exports through one content/date form and retries uncertain submission without changing the request", async () => {
  staff(["reports.export"]);
  const attempts: {body:unknown; key:string|null}[]=[];
  const fetch=vi.fn(async (_input,init)=>{
    if(init?.method==="POST") {
      attempts.push({body:JSON.parse(String(init.body)),key:new Headers(init.headers).get("Idempotency-Key")});
      if(attempts.length===1) throw new TypeError("connection reset");
      return response({id:"export-one",status:"queued"});
    }
    return response(page([{id:"expired-export",status:"expired",values:{kind:"orders",from_at:"2026-10-01T00:00:00Z",to_at:"2026-10-02T00:00:00Z",created_at:"2026-10-02T00:00:00Z",expires_at:"2026-10-03T00:00:00Z",row_count:0}}]));
  });
  vi.stubGlobal("fetch",fetch);
  show(<DataExportsScreen operatorID="operator-one"/>);
  await screen.findAllByText("已过期");
  expect(screen.queryByRole("option",{name:"经营报表"})).toBeNull();
  expect(screen.queryByText(/限定主体/)).toBeNull();
  fireEvent.click(screen.getByRole("button",{name:"生成 CSV",exact:true}));
  await screen.findByText("提交结果待确认，请重试原操作，避免重复生成。");
  expect((screen.getByLabelText("导出内容") as HTMLSelectElement).disabled).toBe(true);
  fireEvent.click(screen.getByRole("button",{name:"重试读取"}));
  await screen.findByText("导出已提交，生成后可在下方下载。");
  expect(attempts).toHaveLength(2);expect(attempts[1]).toEqual(attempts[0]);
  expect(Object.keys(attempts[0].body as object).sort()).toEqual(["from","kind","to"]);
  expect(screen.queryByRole("link",{name:"下载 CSV"})).toBeNull();
});

it("does not fetch a business resource outside the current explicit scope", () => {
  staff(["customers.read"]);
  const fetch = vi.fn(); vi.stubGlobal("fetch", fetch);
  show(<OperatorWorkflowScreen operatorID="operator-one" resource="payments" />);
  expect(screen.getByText("没有查看权限")).toBeTruthy();
  expect(fetch).not.toHaveBeenCalled();
});

it("preserves row allowed_actions and operation permissions in the new business collection", () => {
  staff(["orders.read"]);
  show(<ResourceCollection operatorID="operator-one" resource="orders" embedded page={page([{ id: "order-one", status: "pending", values: {}, allowed_actions: [] }], { operations: [{ name: "new", label: "越权新增", method: "POST", path: "/api/v1/operators/operator-one/orders", fields: [], permission: "sales.manage" }], row_operations: [{ name: "fulfill", label: "重试交付", method: "POST", path: "/api/v1/operators/operator-one/orders/{id}/fulfill", fields: [] }] })} />);
  expect(screen.queryByRole("button", { name: "越权新增" })).toBeNull();
  expect(screen.queryByRole("button", { name: "重试交付" })).toBeNull();
  expect(screen.getByRole("button", { name: /查看并办理/ })).toBeTruthy();
});

it("opens exact customer context and pages one section while retaining its business tabs", async () => {
  staff(["customers.read", "orders.read", "ledger.read"]);
  const customer: Entity = { id: "customer-a", status: "active", values: { name: "林同学", email: "lin@example.test" } };
  const first = { subject: customer, sections: [{ resource: "orders", title: "订单", page: page([{ id: "order-one", values: {} }], { next_cursor: "next-order" }) }, { resource: "assets", title: "四类资产", page: page([{ id: "wallet-a", values: {} }]) }] };
  const fetch = vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input);
    expect(url).toContain("/customer-context/customer-a");
    return response(url.includes("cursor=") ? { subject: customer, sections: [{ resource: "orders", title: "订单", page: page([{ id: "order-two", values: {} }]) }] } : first);
  });
  vi.stubGlobal("fetch", fetch);
  show(<OperatorSubjectPanel operatorID="operator-one" resource="customers" row={customer} close={() => {}} />);
  await screen.findByText("order-one");
  expect(fetch).toHaveBeenCalledTimes(1);
  fireEvent.click(screen.getByRole("tab", { name: "四类资产" }));
  expect(screen.getByText("wallet-a")).toBeTruthy();
  expect(fetch).toHaveBeenCalledTimes(1);
  fireEvent.click(screen.getByRole("tab", { name: "订单" }));
  fireEvent.click(screen.getByRole("button", { name: "下一页关联记录" }));
  await screen.findByText("order-two");
  expect(screen.getByRole("tab", { name: "四类资产" })).toBeTruthy();
  expect(String(fetch.mock.calls[1]?.[0])).toContain("section=orders&cursor=next-order");
  fireEvent.click(screen.getByRole("button", { name: "上一页关联记录" }));
  expect(screen.getByText("order-one")).toBeTruthy();
});

it("uses the selected order as the locked allocation context and submits the original receipt path", async () => {
  staff(["orders.read", "payments.read", "payments.manage"]);
  const order: Entity = { id: "order-a", status: "partially_paid", values: { kind: "package", due_money: "10", external_allocated_money: "2" } };
  const context = { subject: order, sections: [{ resource: "payments", title: "关联收款", page: page([{ id: "receipt-a", status: "unallocated", values: { gross_money: "8" }, allowed_actions: ["allocate"] }], { row_operations: [{ name: "allocate", label: "分配至原订单", method: "POST", path: "/api/v1/operators/operator-one/payments/{id}/allocate", permission: "payments.manage", fields: [{ name: "order_id", label: "原订单", kind: "text", required: true }, { name: "amount_money", label: "分配金额 结算币种", kind: "decimal", required: true }] }] }) }] };
  let submitted: unknown;
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") { expect(String(input)).toContain("/payments/receipt-a/allocate"); submitted = JSON.parse(String(init.body)); return response({ id: "receipt-a", status: "allocated" }); }
    expect(String(input)).toContain("/order-context/order-a"); return response(context);
  });
  vi.stubGlobal("fetch", fetch);
  show(<OperatorSubjectPanel operatorID="operator-one" resource="orders" row={order} close={() => {}} />);
  fireEvent.click(await screen.findByRole("button", { name: "分配至原订单" }));
  const allocation = screen.getAllByRole("dialog").at(-1)!;
  fireEvent.change(within(allocation).getByLabelText("分配金额 结算币种", { exact: false }), { target: { value: "8.000000000000000001" } });
  fireEvent.click(within(allocation).getByRole("button", { name: "分配至原订单", exact: true }));
  await waitFor(() => expect(submitted).toEqual({ order_id: "order-a", amount_money: "8.000000000000000001" }));
});

it.each([
  { kind: "package", fee: { fee_status: "confirmed", fee_money: "2.25" }, amountLabel: "2.25 CNY" },
  { kind: "supply", fee: { fee_status: "pending", channel_fee_amount: "1.15", channel_fee_currency: "MYR" }, amountLabel: "1.15 MYR" },
])("shows the verified channel cost in the linked $kind receipt detail", async ({ kind, fee, amountLabel }) => {
  staff(["orders.read", "payments.read"]);
  const order: Entity = { id: "order-a", status: "completed", values: { kind, due_money: "10" } };
  const receipt: Entity = { id: "receipt-a", status: "allocated", values: { provider: "stripe", currency: "USD", payment_fee_money: "0", ...fee } };
  vi.stubGlobal("fetch", vi.fn(async () => response({ subject: order, sections: [{ resource: "payments", title: "关联收款", page: page([receipt]) }] })));
  show(<MonetaryProvider value={{ currency: "CNY", atg_per_unit: "1", status: "locked", version: 1 }}><OperatorSubjectPanel operatorID="operator-one" resource="orders" row={order} close={() => {}} /></MonetaryProvider>);
  const table = await screen.findByRole("table");
  expect(within(table).getByText("已关联订单")).toBeTruthy();
  expect(within(table).queryByText("已核实")).toBeNull();
  fireEvent.click(within(table).getByRole("button", { name: "查看详情" }));
  const fees = await screen.findByRole("region", { name: "手续费" });
  expect(within(fees).getByLabelText(amountLabel)).toBeTruthy();
  expect(within(fees).getByText("已核实")).toBeTruthy();
  expect(within(fees).queryByText("金额未知")).toBeNull();
  expect(within(fees).queryByRole("button", { name: "确认收款方承担的费用" })).toBeNull();
});

it("turns known ledger metrics into Chinese operator tasks without fetching ungranted source pages", async () => {
  staff(["overview.read"]);
  const fetch = vi.fn(async (input: RequestInfo | URL) => {
    expect(String(input)).toBe("/api/v1/operators/operator-one/overview");
    return response(page([{ id: "procurement_available_atg", values: { metric: "procurement_available_atg", value: "8.000000000000000001" } }, { id: "pending_receipt_facts", values: { metric: "pending_receipt_facts", value: "2" } }]));
  });
  vi.stubGlobal("fetch", fetch);
  show(<OperatorOverview operatorID="operator-one" />);
  await screen.findByText("处理实际款入账");
  expect(screen.getByText("可用采购余额")).toBeTruthy();
  expect(screen.getByLabelText("8.000000000000000001 ATG")).toBeTruthy();
  expect(screen.queryByText("pending_receipt_facts")).toBeNull();
  expect(fetch).toHaveBeenCalledTimes(1);
});

it("explains platform upstream responsibility without presenting zero procurement or oversell capacity", async () => {
  staff(["overview.read", "alerts.read", "providers.read", "routes.read"], "platform");
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => response(String(input).endsWith("/alerts")
    ? page([{ id: "irrelevant-platform-procurement-risk", status: "critical", values: { metric: "procurement_available_atg", value: "0" } }])
    : page(["sales_space_atg", "procurement_available_atg", "oversell_used_atg"].map(metric => ({ id: metric, values: { metric, value: "0" } })).concat([{ id: "pending_receipt_facts", values: { metric: "pending_receipt_facts", value: "2" } }])))));
  show(<OperatorOverview operatorID="operator-one" />);
  await screen.findByText("处理实际款入账");
  expect(screen.getByText("平台直接维护供应商与上游路由")).toBeTruthy();
  expect(screen.getByText("平台没有上级采购账户。", { exact: false })).toBeTruthy();
  expect(screen.getByRole("link", { name: "配置路由" }).getAttribute("href")).toBe("/manage/operator-one/routes");
  for (const label of ["剩余销售承载空间", "可用采购余额", "已使用超卖空间"]) expect(screen.queryByText(label, { exact: true })).toBeNull();
  expect(screen.queryByLabelText("0 ATG", { exact: true })).toBeNull();
  expect(screen.queryByRole("link", { name: "采购补货", exact: false })).toBeNull();
});

it("shows unverified non-platform capacity as unknown rather than manufacturing zero balances", async () => {
  staff(["overview.read"], "channel");
  vi.stubGlobal("fetch", vi.fn(async () => response(page([
    { id: "sales_space_atg", values: { metric: "sales_space_atg", value: null } },
    { id: "oversell_used_atg", values: { metric: "oversell_used_atg", value: "unavailable" } },
  ]))));
  show(<OperatorOverview operatorID="operator-one" />);
  await screen.findAllByText("尚未核实", { exact: true });
  expect(screen.getAllByText("尚未核实", { exact: true })).toHaveLength(3);
  expect(screen.getByText("部分待办指标尚未核实，请到相应业务页继续查询。")).toBeTruthy();
  expect(screen.queryByLabelText("0 ATG", { exact: true })).toBeNull();
  expect(screen.queryByText("null")).toBeNull();
  expect(screen.queryByText("unavailable")).toBeNull();
  expect(screen.queryByText("平台直接维护供应商与上游路由")).toBeNull();
});

it("forwards an exact record deep link to the authoritative resource query", async () => {
  staff(["refunds.read"]);
  const fetch = vi.fn(async (input: RequestInfo | URL) => { expect(String(input)).toBe("/api/v1/operators/operator-one/refunds?record=case-a"); return response(page([{ id: "case-a", values: {} }, { id: "leg-a", values: { case_id: "case-a" } }])); });
  vi.stubGlobal("fetch", fetch);
  show(<ResourceScreen operatorID="operator-one" resource="refunds" record="case-a" />);
  await screen.findByText("leg-a");
  expect(screen.getByText("正在办理关联事项", { exact: false })).toBeTruthy();
  expect(screen.getByRole("link", { name: "返回全部记录" }).getAttribute("href")).toBe("/manage/operator-one/refunds");
});

it("shows server-authorized retail request context for OEM customer support", async () => {
  staff(["customers.read"]);
  const customer: Entity = { id: "customer-a", values: { name: "林同学" } };
  vi.stubGlobal("fetch", vi.fn(async () => response({ subject: customer, sections: [{ resource: "requests", title: "客户调用记录", page: page([{ id: "retail-request-a", values: { charged_atg: "1.2" } }]) }] })));
  show(<OperatorSubjectPanel operatorID="operator-one" resource="customers" row={customer} close={() => {}} />);
  await screen.findByText("retail-request-a");
  expect(screen.queryByText("没有查看权限")).toBeNull();
});

it("keeps an uncertain financial operation panel open for the original retry", async () => {
  staff(["payments.read"]);
  vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("connection reset"); }));
  show(<ResourceCollection embedded operatorID="operator-one" resource="payments" page={page([], { operations: [{ name: "receipt", label: "登记实际收款", method: "POST", path: "/api/v1/operators/operator-one/payments", fields: [{ name: "gross_money", label: "实收 结算币种", kind: "decimal", required: true }] }] })} />);
  fireEvent.click(screen.getByRole("button", { name: "登记实际收款" }));
  fireEvent.change(screen.getByLabelText("实收 结算币种", { exact: false }), { target: { value: "3" } });
  fireEvent.click(screen.getByRole("button", { name: "登记实际收款", exact: true }));
  await screen.findByRole("button", { name: "重试本次操作" });
  await waitFor(() => expect((screen.getByRole("button", { name: "关闭办理面板" }) as HTMLButtonElement).disabled).toBe(true));
  fireEvent.keyDown(document, { key: "Escape" });
  expect(screen.getByRole("dialog")).toBeTruthy();
  expect((screen.getByLabelText("实收 结算币种", { exact: false }) as HTMLInputElement).disabled).toBe(true);
});

it("offers the original order delivery action inside its context with allowed_actions intact", async () => {
  staff(["orders.read", "sales.manage"]);
  const order: Entity = { id: "order-a", status: "paid_pending_delivery", allowed_actions: ["fulfill"], values: { due_money: "10", paid_atg: "20" } };
  let submitted: string | undefined;
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") { submitted = String(input); return response({ id: "order-a", status: "fulfilled" }); }
    return response({ subject: order, sections: [], subject_operations: [{ name: "fulfill", label: "核实资金并重试交付", method: "POST", path: "/api/v1/operators/operator-one/orders/{id}/fulfill", permission: "sales.manage", fields: [] }] });
  }));
  show(<OperatorSubjectPanel operatorID="operator-one" resource="orders" row={order} close={() => {}} />);
  fireEvent.click(await screen.findByRole("button", { name: "核实资金并重试交付" }));
  const dialog = screen.getAllByRole("dialog").at(-1)!;
  fireEvent.click(within(dialog).getByRole("button", { name: "核实资金并重试交付", exact: true }));
  await waitFor(() => expect(submitted).toBe("/api/v1/operators/operator-one/orders/order-a/fulfill"));
});

it("locks every customer and order ancestor until an uncertain allocation is retried with its original identity", async () => {
  staff(["customers.read", "orders.read", "payments.read", "payments.manage"]);
  const customer: Entity = { id: "customer-a", values: { name: "林同学" } };
  const order: Entity = { id: "order-a", status: "pending_payment", values: { due_money: "3" } };
  const submissions: { body: unknown; key: string | null }[] = [];
  const close = vi.fn();
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") {
      submissions.push({ body: JSON.parse(String(init.body)), key: new Headers(init.headers).get("Idempotency-Key") });
      if (submissions.length === 1) throw new TypeError("connection reset after send");
      return response({ id: "receipt-a", status: "allocated" });
    }
    return response(String(input).includes("customer-context")
      ? { subject: customer, sections: [{ resource: "orders", title: "客户订单", page: page([order]) }, { resource: "assets", title: "客户资产", page: page() }] }
      : { subject: order, sections: [{ resource: "payments", title: "关联收款", page: page([], { next_cursor: "receipt-next", operations: [{ name: "allocate", label: "分配原收款", method: "POST", path: "/api/v1/operators/operator-one/order-context/order-a/allocate", permission: "payments.manage", fields: [{ name: "amount_money", label: "分配 结算币种", kind: "decimal", required: true }] }] }) }, { resource: "assets", title: "交付权益", page: page() }] });
  }));
  show(<OperatorSubjectPanel operatorID="operator-one" resource="customers" row={customer} close={close} />);
  fireEvent.click(await screen.findByRole("button", { name: "查看并办理" }));
  fireEvent.click(await screen.findByRole("button", { name: "分配原收款" }));
  fireEvent.change(screen.getByLabelText("分配 结算币种", { exact: false }), { target: { value: "3.000000000000000001" } });
  fireEvent.click(screen.getByRole("button", { name: "分配原收款", exact: true }));
  await screen.findByRole("button", { name: "重试本次操作" });
  await waitFor(() => {
    const closes = screen.getAllByRole("button", { name: "关闭办理面板", hidden: true });
    expect(closes).toHaveLength(3);
    expect(closes.every(button => (button as HTMLButtonElement).disabled)).toBe(true);
    expect(screen.getAllByRole("tab", { hidden: true }).every(tab => (tab as HTMLButtonElement).disabled)).toBe(true);
    expect((screen.getByRole("button", { name: "下一页关联记录", hidden: true }) as HTMLButtonElement).disabled).toBe(true);
  });
  fireEvent.keyDown(document, { key: "Escape" });
  expect(screen.getAllByRole("dialog", { hidden: true })).toHaveLength(3);
  expect(close).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: "重试本次操作" }));
  await screen.findByRole("button", { name: "本次操作已完成，关闭后查看最新记录" });
  await waitFor(() => expect(screen.getAllByRole("button", { name: "关闭办理面板", hidden: true }).every(button => !(button as HTMLButtonElement).disabled)).toBe(true));
  expect(submissions).toHaveLength(2);
  expect(submissions[0]).toEqual(submissions[1]);
  expect(submissions[0].body).toEqual({ amount_money: "3.000000000000000001" });
  expect(submissions[0].key).toMatch(/^[0-9a-f-]{36}$/);
});

it("does not offer delivery to finance even when an order carries the operation definition", async () => {
  staff(["orders.read", "payments.manage"]);
  const order: Entity = { id: "order-a", allowed_actions: ["fulfill"], values: {} };
  vi.stubGlobal("fetch", vi.fn(async () => response({ subject: order, sections: [], subject_operations: [{ name: "fulfill", label: "重试销售交付", method: "POST", path: "/api/v1/operators/operator-one/orders/{id}/fulfill", permission: "sales.manage", fields: [] }] })));
  show(<OperatorSubjectPanel operatorID="operator-one" resource="orders" row={order} close={() => {}} />);
  await screen.findByText("原始订单");
  expect(screen.queryByRole("button", { name: "重试销售交付" })).toBeNull();
});

it("revises an existing plan with its saved values and optimistic version", async () => {
  staff(["plans.read", "sales.manage"]);
  let submitted: unknown;
  vi.stubGlobal("fetch", vi.fn(async (_input, init) => { submitted = JSON.parse(String(init?.body)); return response({ id: "plan-a", status: "published" }); }));
  show(<ResourceCollection embedded operatorID="operator-one" resource="plans" page={page([{ id: "plan-a", version: 7, values: { package_id: "plan-a", name: "月度套餐", paid_atg: "21.000000000000000001", gift_atg:"0", price_money:"20", period:"month", new_purchase_enabled:true,renewal_enabled:true } }], { operations: [{ name: "publish", label: "发布套餐版本", method: "POST", path: "/api/v1/operators/operator-one/plans", permission: "sales.manage", fields: [{ name: "package_id", label: "现有套餐", kind: "text" }, { name: "name", label: "套餐名称", kind: "text", required: true }, { name: "paid_atg", label: "购买 ATG", kind: "decimal", required: true }, { name: "expected_version", label: "当前版本", kind: "hidden", default_value: 0 }] }] })} />);
  fireEvent.click(screen.getByRole("button", { name: "编辑套餐" }));
  const dialog = screen.getByRole("dialog");
  expect((within(dialog).getByLabelText("套餐名称", { exact: false }) as HTMLInputElement).value).toBe("月度套餐");
  expect((within(dialog).getByLabelText("购买 ATG", { exact: false, selector: "input" }) as HTMLInputElement).value).toBe("21.000000000000000001");
  fireEvent.click(within(dialog).getByRole("button", { name: "编辑套餐", exact: true }));
  await waitFor(() => expect(submitted).toEqual({ package_id: "plan-a", name: "月度套餐", paid_atg: "21.000000000000000001", expected_version: 7 }));
});

it("edits the existing theme in place with its saved fields and version", async () => {
  staff(["branding.read", "branding.manage"]);
  let submitted: unknown;
  vi.stubGlobal("fetch", vi.fn(async (input, init) => { expect(String(input)).toBe("/api/v1/operators/operator-one/branding"); submitted = JSON.parse(String(init?.body)); return response({ id: "operator-one", status: "updated" }); }));
  show(<ResourceCollection embedded operatorID="operator-one" resource="branding" page={page([{ id: "operator-one", version: 11, values: { target_operator_id: "operator-one", primary_color: "#123456" } }], { row_operations: [{ name: "theme", label: "编辑网站外观", method: "POST", path: "/api/v1/operators/operator-one/branding", permission: "branding.manage", fields: [{ name: "values.primary_color", label: "主色", kind: "text" }, { name: "expected_version", label: "当前版本", kind: "hidden", default_value: 0 }] }] })} />);
  fireEvent.click(screen.getByRole("button", { name: "编辑网站外观" }));
  expect((screen.getByLabelText("主色", { exact: true }) as HTMLInputElement).value).toBe("#123456");
  fireEvent.input(screen.getByLabelText("主色", { exact: true }), { target: { value: "#654321" } });
  expect(screen.queryByLabelText("客户支持网址（可选）")).toBeNull();
  expect((screen.getByLabelText("主色", { exact: true }) as HTMLInputElement).value).toBe("#654321");
  fireEvent.click(screen.getByRole("button", { name: "保存外观", exact: true }));
  await waitFor(() => expect(submitted).toEqual({ values: { primary_color: "#654321",background_color:null,text_color:null,logo_url:null }, expected_version: 11 }));
});

it("edits a directly managed channel coverage policy with that row's actual version", async () => {
  staff(["coverage.read", "cooperation.manage"]);
  let submitted: unknown;
  vi.stubGlobal("fetch", vi.fn(async (input, init) => { expect(String(input)).toBe("/api/v1/operators/operator-one/coverage?target_operator_id=channel-one"); submitted = JSON.parse(String(init?.body)); return response({ id: "channel-one", status: "updated", version: 8 }); }));
  show(<ResourceCollection embedded operatorID="operator-one" resource="coverage" layout="cards" page={page([
    { id: "operator-one", version: 0, allowed_actions: [], values: { name: "平台汇总", has_upstream: false } },
    { id: "channel-one", version: 7, allowed_actions: ["oversell"], values: { name: "直属渠道", oversell: "9.000000000000000001", warning_buffer: "2.5" } },
  ], { row_operations: [{ name: "oversell", label: "设置授权超卖与缓冲", method: "POST", path: "/api/v1/operators/operator-one/coverage?target_operator_id={id}", permission: "cooperation.manage", fields: [{ name: "allowance", label: "销售超卖额度 ATG", kind: "decimal", required: true }, { name: "warning", label: "预警缓冲 ATG", kind: "decimal", required: true }, { name: "expected_version", label: "配置版本", kind: "hidden", default_value: 0 }] }] })} />);
  expect(screen.getAllByRole("button", { name: "设置授权超卖与缓冲" })).toHaveLength(1);
  fireEvent.click(screen.getByRole("button", { name: "设置授权超卖与缓冲" }));
  expect((screen.getByLabelText("销售超卖额度 ATG", { exact: false, selector: "input" }) as HTMLInputElement).value).toBe("9.000000000000000001");
  expect((screen.getByLabelText("预警缓冲 ATG", { exact: false, selector: "input" }) as HTMLInputElement).value).toBe("2.5");
  fireEvent.change(screen.getByLabelText("销售超卖额度 ATG", { exact: false, selector: "input" }), { target: { value: "12.000000000000000001" } });
  fireEvent.click(screen.getByRole("button", { name: "设置授权超卖与缓冲", exact: true }));
  await waitFor(() => expect(submitted).toEqual({ allowance: "12.000000000000000001", warning: "2.5", expected_version: 7 }));
});

it("preserves cost evidence and validates the selected calendar date range", async () => {
  staff(["reports.view", "requests.read", "supplier-costs.read"], "platform");
  const report = {
    operator_id: "operator-one", from: "2026-10-01T00:00:00Z", to: "2026-10-18T00:00:00Z", captured_at: "2026-10-18T00:00:00Z", status: "pending_verification", settlement_currency: "CNY", original_currency_totals: [{currency:"EUR",income:"12",expense:"3",receipt_fees:"0.5",net_receipts:"11.5",pending_receipt_fees:1,supplier_reported_cost:"0",supplier_reference_cost:"0",supplier_actual_cost:"5",supplier_reference_count:1,supplier_reported_count:0,supplier_actual_count:1}],
    supplier_cost_months: [
      { month: "2026-10-01T00:00:00Z", accepted_month: "2026-09-01T00:00:00Z", totals: [{currency:"EUR",supplier_reported_cost:"0",supplier_reference_cost:"0",supplier_actual_cost:"0",supplier_reference_count:1,supplier_reported_count:0,supplier_actual_count:0}] },
      { month: "2026-10-01T00:00:00Z", totals: [{currency:"EUR",supplier_reported_cost:"0",supplier_reference_cost:"0",supplier_actual_cost:"5",supplier_reference_count:0,supplier_reported_count:0,supplier_actual_count:1}] },
    ],
    supplier_evidence_periods: [{ month: "2026-10-01T00:00:00Z", supplier: "supplier-one", supplier_name: "测试供应商", missing_evidence: 2, reference_only: 1, reported: 0, awaiting_evidence: 0, missing_days: 2 }],
    sales:{completed_sales:2,sales_money:"20",wallet_top_ups:1,wallet_top_up_money:"5",pending_deliveries:0},procurement:{purchase_orders:1,purchases_money:"4",wholesale_orders:1,wholesale_sales_money:"30"},usage:{completed_requests:4,charged_atg:"8",net_charged_atg:"7",correction_atg:"1",shortfall_atg:"0"},
    revenue: { paid_invocation_money: "1", expired_unused_paid_money: "2", wholesale_consumed_money: "3", withdrawal_fees_retained_money: "4", total_money: "10" },
    costs: { fulfillment_money: "5", retail_gift_subset_money: "1", commission_money: "2", payment_fees_money: "3", exception_loss_money: "3.000000000000000001", total_money: "13.000000000000000001", pending_fees: 1, pending_supplier_costs: 2 },
    cash: { recorded_in_money: "20", recorded_out_money: "7", procurement_payments_money: "4", commission_payouts_money: "3", takeover_in_money: "0", takeover_out_money: "0", provider_receivable_money: "1" },
    liabilities: { wholesale_prepayment_money:"0", customer_wallet_money: "2", outstanding_grant_paid_money: "5", outstanding_grant_atg: "8", commission_money: "3", unfulfilled_order_funds_money: "4", supplier_payable_money: "1" },
    payments: { pending_receipt_facts: 3, awaiting_settlement: 2, original_money: [{ currency: "CNY", amount: "99.000000000000000001", facts: 1 }] },
    refunds: { pending_fees: 1, pending_executions: 2, outstanding_money: "9", mismatch_count: 1 }, takeover_flows: [], takeover_balances: [], notes: ["历史责任按原始经营范围保留。"],
  };
  const fetch = vi.fn(async () => response(report)); vi.stubGlobal("fetch", fetch);
  show(<FinancialReportScreen operatorID="operator-one" />);
  await screen.findByLabelText("99.000000000000000001 CNY");
  expect(screen.queryByText("经营结果")).toBeNull();
  expect(screen.getByLabelText("12 EUR")).toBeTruthy();
  expect(screen.getByLabelText("5 EUR")).toBeTruthy();
  expect(screen.getByLabelText("13.000000000000000001 CNY")).toBeTruthy();
  expect(screen.getByText("无金额证据")).toBeTruthy();
  expect(screen.getByText("结算币种业务成本")).toBeTruthy();
  const recordedZero = new URL(screen.getByLabelText("0 EUR").closest("a")!.href);
  expect(recordedZero.searchParams.get("accepted_month")).toBe("2026-09");
  expect(recordedZero.searchParams.get("basis")).toBe("recorded");
  const group = new URL((screen.getByRole("link", { name: "缺少金额证据 2 次尝试" }) as HTMLAnchorElement).href);
  expect(group.searchParams.get("supplier")).toBe("supplier-one");
  expect(group.searchParams.get("status")).toBe("missing_evidence");
  expect(group.searchParams.get("from")).toBe("2026-10-01T00:00:00.000Z");
  expect(screen.getByRole("link", { name: "集中核对账单" }).getAttribute("href")).toContain("basis=service");
  expect(screen.queryByRole("link", { name: "处理退款未决" })).toBeNull();
  fireEvent.change(screen.getByLabelText("开始日期"), {target:{value:"2026-01-01"}});
  fireEvent.change(screen.getByLabelText("结束日期"), {target:{value:"2026-01-31"}});
  fireEvent.click(screen.getByRole("button",{name:"查询",exact:true}));
  await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(2));
  await waitFor(()=>expect((screen.getByRole("button",{name:"查询",exact:true}) as HTMLButtonElement).disabled).toBe(false));
  fireEvent.click(screen.getByRole("button",{name:"查询",exact:true}));
  await waitFor(()=>expect(fetch).toHaveBeenCalledTimes(3));
  await waitFor(()=>expect((screen.getByRole("button",{name:"查询",exact:true}) as HTMLButtonElement).disabled).toBe(false));
  fireEvent.change(screen.getByLabelText("开始日期"), { target: { value: "2026-10-20" } });
  fireEvent.change(screen.getByLabelText("结束日期"), { target: { value: "2026-10-19" } });
  fireEvent.click(screen.getByRole("button", { name: "查询" }));
  expect(screen.getByRole("alert").textContent).toContain("有效日期范围");
  expect(fetch).toHaveBeenCalledTimes(3);
});

const takeover = {
 id:"takeover-one",channel_id:"channel-one",channel_name:"示例渠道",brand_operator_id:"operator-one",state:"completed",terms_summary:"",evidence:"双方已核实",requested_by:"staff-1",snapshot:null,snapshot_fingerprint:"snapshot-one",cash_money:"4",created_at:"2026-10-16T00:00:00Z",
};

it("shows takeover facts without offering ungranted financial or preparation actions", async () => {
  staff(["takeovers.read"]);
  vi.stubGlobal("fetch", vi.fn(async () => response({ items: [takeover], channels: [] })));
  show(<TakeoversScreen operatorID="operator-one" />);
  await screen.findByRole("heading", { name: "示例渠道" });
  expect(screen.queryByRole("button", { name: "登记实际收付款" })).toBeNull();
  expect(screen.queryByRole("button", { name: "接管渠道" })).toBeNull();
});

it("retries uncertain takeover preparation with the same channel and key",async()=>{
 staff(["takeovers.read","cooperation.manage"]);
 const submissions:{body:unknown;key:string|null}[]=[];
 vi.stubGlobal("fetch",vi.fn(async(_input,init)=>{
  if(init?.method==="POST"){submissions.push({body:JSON.parse(String(init.body)),key:new Headers(init.headers).get("Idempotency-Key")});if(submissions.length===1)throw new TypeError("connection reset");return response({...takeover,state:"cancelled"})}
  return response({items:[],channels:[{id:"channel-one",name:"示例渠道",legal_name:"渠道",lifecycle:"active"}]})
 }));
 show(<TakeoversScreen operatorID="operator-one"/>);
 fireEvent.click(await screen.findByRole("button",{name:"接管渠道"}));
 fireEvent.change(screen.getByLabelText("直属渠道"),{target:{value:"channel-one"}});
 fireEvent.change(screen.getByLabelText("补充说明（可选）"),{target:{value:"商定接管客户"}});
 fireEvent.click(screen.getByRole("checkbox"));fireEvent.click(screen.getByRole("button",{name:"开始准备"}));
 await screen.findByRole("button",{name:"重试原操作"});
 expect((screen.getByRole("button",{name:"关闭办理面板"}) as HTMLButtonElement).disabled).toBe(true);
 fireEvent.click(screen.getByRole("button",{name:"重试原操作"}));
 await waitFor(()=>expect(screen.queryByRole("dialog")).toBeNull());
 expect(submissions).toHaveLength(2);expect(submissions[0]).toEqual(submissions[1]);
 expect(submissions[0].body).toEqual({channel_id:"channel-one",evidence:"商定接管客户"});
});

it("shows a direct completed takeover and its late exit notice as one channel matter",async()=>{
 staff(["*"],"channel");
 const item={id:"takeover",channel_id:"operator-one",channel_name:"原渠道",brand_operator_id:"brand-owner",state:"completed",requested_by:"owner",evidence:"",snapshot:null,snapshot_fingerprint:"snapshot",cash_money:"0",created_at:"2026-11-08T00:00:00Z",completed_at:"2026-11-08T01:00:00Z"};
 vi.stubGlobal("fetch",vi.fn(async()=>response({items:[item],channels:[],can_notify:false,notices:[{id:"notice",operator_id:"operator-one",operator_name:"原渠道",kind:"channel",note:"旧页面留下的通知",created_at:"2026-11-08T02:00:00Z"}]})));
 show(<TakeoversScreen operatorID="operator-one"/>);
 await screen.findByRole("heading",{name:"停业与接管"});
 expect(screen.getAllByRole("heading",{name:"原渠道"})).toHaveLength(1);
 expect(screen.getByText("旧页面留下的通知")).toBeTruthy();
 expect(screen.queryByRole("button",{name:"通知品牌办理退出"})).toBeNull();
 expect(screen.queryByRole("button",{name:"接管渠道"})).toBeNull();
});

it("hides stale business actions in a taken-over workspace while retaining historical invoice actions",()=>{
 staff(["*"],"channel");
 if(currentSession.kind!=="staff")throw new Error("staff fixture");
 currentSession.workspaces[0].transition={state:"completed",brand_name:"品牌",takeover_id:"takeover"};
 const create={name:"create",label:"新增套餐",method:"POST" as const,path:"/api/v1/operators/operator-one/plans",fields:[]};
 const invoice={name:"register",label:"登记实际开票结果",method:"POST" as const,path:"/api/v1/operators/operator-one/invoices/{id}/register",fields:[]};
 show(<><ResourceCollection operatorID="operator-one" resource="plans" page={page([],{operations:[create]})}/><ResourceCollection operatorID="operator-one" resource="invoices" page={page([{id:"invoice",values:{}}],{row_operations:[invoice]})}/></>);
 expect(screen.queryByRole("button",{name:"新增套餐"})).toBeNull();
 expect(screen.getByRole("button",{name:"登记实际开票结果"})).toBeTruthy();
});


it("opens OEM SMTP with safe form defaults instead of inherited redacted row values", async () => {
 staff(["branding.manage", "mail.read"]);
 show(<ResourceCollection operatorID="operator-one" resource="mail" embedded page={page([{id:"operator-one",values:{mode:"platform",enabled:false,port:0,security:""}}],{operations:[{name:"configure",label:"保存邮件服务配置",method:"POST",path:"/api/v1/operators/operator-one/mail",permission:"branding.manage",fields:[
 {name:"mode",label:"邮件发送方式",kind:"select",default_value:"platform",options:[{value:"platform",label:"使用平台默认服务"},{value:"custom",label:"使用本品牌的 SMTP"}]},
 {name:"port",label:"端口",kind:"integer",default_value:587,visible_when:{field:"mode",values:["custom"]}},
 {name:"security",label:"传输方式",kind:"select",default_value:"starttls",options:[{value:"starttls",label:"STARTTLS"},{value:"tls",label:"TLS"}],visible_when:{field:"mode",values:["custom"]}},
 {name:"from",label:"已授权发信地址",kind:"email",visible_when:{field:"mode",values:["custom"]}}
 ]}]})}/>);
 fireEvent.click(screen.getByRole("button",{name:"保存邮件服务配置",exact:true}));
 fireEvent.change(screen.getByLabelText("邮件发送方式",{exact:true}),{target:{value:"custom"}});
 expect((screen.getByLabelText("端口",{exact:true}) as HTMLInputElement).value).toBe("587");
 expect((screen.getByLabelText("传输方式",{exact:true}) as HTMLSelectElement).value).toBe("starttls");
 expect(screen.getByLabelText("已授权发信地址",{exact:true})).toBeTruthy();
 expect(screen.queryByRole("heading",{name:"时间与有效期",exact:true})).toBeNull();
});
