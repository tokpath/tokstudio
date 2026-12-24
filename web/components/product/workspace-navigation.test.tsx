// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import type { ReactNode } from "react";
import { WorkspaceShell } from "./workspace-shell";
import { ResourceScreen } from "./operator-resources";
import { customerModelPools } from "./resource-page-query";
import { useNavigationBlock } from "@/lib/navigation-guard";
import type { Session } from "@/lib/contracts";

const state = vi.hoisted(() => ({ path: "/workspace", session: undefined as Session | undefined, push: vi.fn(), prefetch: vi.fn() }));
vi.mock("next/navigation", () => ({ usePathname: () => state.path, useSearchParams: () => new URLSearchParams(window.location.search), useRouter: () => ({ push: state.push, prefetch: state.prefetch }) }));
vi.mock("./context", () => ({ useProduct: () => ({ session: state.session, reload: vi.fn() }) }));
const customer: Session = { kind: "customer", customer: { id: "customer", email: "customer@example.test", display_name: "客户" }, brand: { id: "brand", name: "品牌", api_base_url: "https://brand.test/v1", theme: {} }, operator: { id: "operator", name: "经营方", kind: "platform", brand_id: "brand" } };
const staff = (permissions: string[], kind: "platform" | "oem" | "channel" = "platform"): Extract<Session, { kind: "staff" }> => ({ kind: "staff", staff: { id: "staff", email: "staff@example.test", display_name: "负责人" }, workspaces: ["one", "two"].map(id => ({ operator: { id, name: `经营方 ${id}`, kind, brand_id: "brand" }, permissions })) });
function Pending() { const blocked = useNavigationBlock(true); return blocked ? <p role="alert">业务操作尚待核实</p> : <p>正在核实</p>; }
const clients: QueryClient[] = [];
function mount(operatorID?: string, pending = false) {
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 60_000 } } });
  clients.push(cache);
  const tree = (id: string | undefined, children: ReactNode) => <QueryClientProvider client={cache}><WorkspaceShell operatorID={id}>{children}</WorkspaceShell></QueryClientProvider>;
  const view = render(tree(operatorID, pending ? <Pending /> : <p>当前业务内容</p>));
  return { cache, show: (id: string, children: ReactNode) => view.rerender(tree(id, children)) };
}
function operatorPath(resource: string, operatorID = "one") {
  const path = `/manage/${operatorID}/${resource}`;
  window.history.replaceState(null, "", path);
  state.path = window.location.pathname;
}
function listResponse(label: string) {
  return new Response(JSON.stringify({ title: "营销记录", description: "", items: [{ id: label, values: { name: label } }], columns: [{ key: "name", label: "名称", kind: "text" }], operations: [], row_operations: [] }));
}
afterEach(() => { cleanup(); clients.splice(0).forEach(cache => cache.clear()); vi.unstubAllGlobals(); state.push.mockReset(); state.prefetch.mockReset(); state.session = undefined; state.path = "/workspace"; window.history.replaceState(null, "", "/"); });

it("nests the current task links in the expanded sidebar and keeps account and alerts directly accessible", () => {
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 500 })));
  state.session = customer; state.path = "/workspace/buy"; mount();
  const business = screen.getByRole("navigation", { name: "工作台", exact: true });
  const tools = screen.getByRole("navigation", { name: "工作台工具", exact: true });
  expect(within(business).queryByRole("link", { name: "账号设置" })).toBeNull();
  expect(within(business).queryByRole("link", { name: "通知" })).toBeNull();
  expect(within(business).getByRole("link", { name: "个人设置" }).getAttribute("href")).toBe("/workspace/account");
  expect(within(tools).getByRole("link", { name: "通知" }).getAttribute("href")).toBe("/workspace/notifications");
  expect(within(tools).getByRole("link", { name: "通知" }).textContent).toBe("通知");
  const expanded = screen.getByRole("navigation", { name: "资产内导航" });
  expect(business.contains(expanded)).toBe(true);
  expect(within(expanded).getAllByRole("link")).toHaveLength(4);
  expect(screen.queryByRole("navigation", { name: "模型服务内导航" })).toBeNull();
});

it.each(["customer", "platform", "oem", "channel"] as const)("toggles %s groups without leaving the current form", kind => {
  const personal = kind === "customer";
  state.session = personal ? customer : staff(["*"],kind);
  state.path = personal ? "/workspace/orders" : "/manage/one/staff";
  mount(personal ? undefined : "one", true);
  const sidebar = within(screen.getByRole("navigation", { name: "工作台", exact:true }));
  const group = sidebar.getByRole("button", { name: personal ? "资产" : "组织与设置" });
  const other = sidebar.getByRole("button", { name: personal ? "模型服务" : "库存与收款", exact:true });
  expect(group.getAttribute("aria-expanded")).toBe("true");
  fireEvent.click(group);
  expect(group.getAttribute("aria-expanded")).toBe("false");
  expect(group.dataset.active).toBe("true");
  expect(sidebar.queryByRole("navigation")).toBeNull();
  fireEvent.click(group);
  fireEvent.click(other);
  expect(group.getAttribute("aria-expanded")).toBe("false");
  expect(other.getAttribute("aria-expanded")).toBe("true");
  fireEvent.click(other);
  expect(sidebar.queryByRole("navigation")).toBeNull();
  expect(screen.queryByRole("alert")).toBeNull();
  expect(state.push).not.toHaveBeenCalled();
  expect(state.prefetch).not.toHaveBeenCalled();
});

it("shows the unread count on the customer notification bell", async () => {
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => new Response(JSON.stringify(String(input).endsWith("/unread-count") ? { count: 12 } : {}), { status: String(input).endsWith("/unread-count") ? 200 : 500 })));
  state.session = customer; state.path = "/workspace/buy"; mount();
  const tools = screen.getByRole("navigation", { name: "工作台工具", exact: true });
  const link = await within(tools).findByRole("link", { name: "通知，12 条未读" });
  expect(link.textContent).toContain("12");
});

it("warms the authenticated pool list used by the customer model directory", async () => {
  state.session = customer;
  state.path = "/workspace/buy";
  window.history.replaceState(null, "", state.path);
  const pools = { items: [{ id: "pool-one", name: "客户模型池" }] };
  const fetch = vi.fn(async (input: RequestInfo | URL) => String(input).endsWith("/model-pools") ? Response.json(pools) : new Response("{}", { status: 500 }));
  vi.stubGlobal("fetch", fetch);
  const { cache } = mount();
  const navigation = screen.getByRole("navigation", { name: "工作台", exact: true });
  const group = within(navigation).getByRole("button", { name: "模型服务" });
  fireEvent.click(group);
  expect(state.push).not.toHaveBeenCalled();
  expect(state.prefetch).not.toHaveBeenCalled();
  const directory = within(navigation).getByRole("link", { name: "模型广场" });
  fireEvent.mouseEnter(directory);
  fireEvent.focus(directory);
  await waitFor(() => expect(cache.getQueryData(customerModelPools(customer).queryKey)).toEqual(pools));
  expect(fetch.mock.calls.map(([input]) => String(input)).filter(path => path.includes("model"))).toEqual(["/api/v1/me/model-pools"]);
});

it("keeps operator notifications at the bottom of the sidebar, outside the settings group", () => {
  state.session = staff(["payments.read", "orders.read", "notifications.read", "providers.read"], "oem"); state.path = "/manage/one/payments"; mount("one");
  const business = screen.getByRole("navigation", { name: "工作台", exact: true });
  const finance = screen.getByRole("navigation", { name: "库存与收款内导航" });
  expect(within(finance).getAllByRole("link").map(x=>x.textContent)).toEqual(["订单与收款","异常收款","登记供货","销售设置"]);
  expect(within(finance).getByRole("link", { name: "异常收款" }).getAttribute("aria-current")).toBe("page");
  expect(business.contains(finance)).toBe(true);
  expect(within(business).queryByRole("link", { name: "通知管理" })).toBeNull();
  const tools = screen.getByRole("navigation", { name: "工作台工具", exact: true });
  expect(within(tools).getByRole("link", { name: "通知管理" }).getAttribute("href")).toBe("/manage/one/notifications");
});

it("presents notifications separately without unused settings tabs", () => {
  state.session = staff(["business-status.read", "staff.read", "notifications.read"]); state.path = "/manage/one/notifications"; mount("one");
  const business = screen.getByRole("navigation", { name: "工作台", exact: true });
  const settings=within(business).getByRole("button",{name:"组织与设置"});
  expect(settings.getAttribute("aria-current")).toBeNull();
  expect(settings.dataset.active).toBe("false");
  expect(within(screen.getByRole("navigation",{name:"工作台工具"})).getByRole("link",{name:"通知管理"}).getAttribute("aria-current")).toBe("page");
  expect(screen.queryByRole("navigation",{name:"组织与设置内导航"})).toBeNull();
});

it("keeps the selected task visible and gives every tab an address", () => {
  state.session = staff(["operators.read", "takeovers.read"]); state.path = "/manage/one/operators"; mount("one");
  const business = screen.getByRole("navigation", { name: "工作台", exact: true });
  const group = within(business).getByRole("button", { name: "组织与设置" });
  const items = screen.getByRole("navigation", { name: "组织与设置内导航" });
  expect(within(items).getAllByRole("link").map(link => link.textContent)).toEqual(["下属经营方", "停业与接管"]);
  expect(group.getAttribute("aria-current")).toBe("location");
  expect(group.dataset.active).toBe("false");
  expect(within(items).getByRole("link",{name:"下属经营方"}).getAttribute("aria-current")).toBe("page");
  expect(within(items).getByRole("link",{name:"停业与接管"}).getAttribute("href")).toBe("/manage/one/takeovers");
});

it("keeps platform-only resources and unauthorized notification tools out of a channel workspace", () => {
  state.session = staff(["payments.read", "providers.read"], "channel"); state.path = "/manage/one/payments"; mount("one");
  const business = screen.getByRole("navigation", { name: "工作台", exact: true });
  expect(within(business).queryByRole("link", { name: "平台技术" })).toBeNull();
  expect(screen.queryByRole("navigation", { name: "工作台工具", exact: true })).toBeNull();
  expect(screen.queryByRole("link", { name: "通知管理" })).toBeNull();
});

it("retains the navigation guard for sidebar links and workspace switching", async () => {
  state.session = staff(["payments.read", "orders.read"],"oem"); state.path = "/manage/one/payments"; mount("one", true);
  const navigation = screen.getByRole("navigation", { name: "库存与收款内导航", exact: true });
  expect(fireEvent.click(within(navigation).getByRole("link", { name: "订单与收款" }))).toBe(false);
  await screen.findByRole("alert");
  fireEvent.change(screen.getByLabelText("经营空间", { exact: true }), { target: { value: "two" } });
  expect(state.push).not.toHaveBeenCalled();
});

it("carries an anonymous model selection into the login link", async () => {
  state.session = { kind: "anonymous" }; state.path = "/workspace/models";
  window.history.replaceState(null, "", "/workspace/models?model=public-model&other=discard"); mount();
  await waitFor(() => expect(new URL(screen.getByRole("link", { name: "前往登录" }).getAttribute("href")!, "https://brand.test").searchParams.get("next")).toBe("/workspace/models?model=public-model"));
});

it("prepares only audited data and only authorized routes for payout staff", async () => {
  const fetch=vi.fn();
  vi.stubGlobal("fetch",fetch);
  state.session = staff(["withdrawals.read","pricing.read"],"oem");
  operatorPath("pricing");
  mount("one");
  const sidebar = within(screen.getByRole("navigation", { name: "工作台", exact: true }));
  fireEvent.focus(sidebar.getByRole("link", { name: "佣金提现" }));
  expect(fetch).not.toHaveBeenCalled();
  expect(sidebar.queryByRole("link",{name:"邀请与分佣"})).toBeNull();
  expect(state.prefetch.mock.calls).toEqual([["/manage/one/withdrawals"]]);
  fireEvent.change(screen.getByLabelText("经营空间", { exact: true }), { target: { value: "two" } });
  expect(state.push).toHaveBeenCalledWith("/manage/two/pricing");
});
it("warms the staff page once and reuses its data on navigation", async () => {
  const fetch=vi.fn(async()=>listResponse("可见人员"));
  vi.stubGlobal("fetch",fetch);
  state.session=staff(["branding.read","staff.read"]);
  operatorPath("branding");
  const view=mount("one");
  const sidebar=within(screen.getByRole("navigation",{name:"组织与设置内导航",exact:true}));
  const target=sidebar.getByRole("link",{name:"人员与权限"});
  fireEvent.focus(target);
  await waitFor(()=>expect(view.cache.isFetching({ queryKey:["resource"] })).toBe(0));
  fireEvent.mouseEnter(target);
  operatorPath("staff");
  view.show("one", <ResourceScreen operatorID="one" resource="staff"/>);
  await screen.findAllByText("可见人员");
  expect(fetch).toHaveBeenCalledTimes(1);
});

it("isolates warmed data by account, operator and effective permissions", async () => {
  let label = "甲的人员记录";
  const fetch = vi.fn(async () => listResponse(label));
  vi.stubGlobal("fetch", fetch);
  const first = staff(["branding.read", "staff.read"]);
  state.session = first;
  operatorPath("branding");
  const view = mount("one");
  const sidebar = within(screen.getByRole("navigation", { name: "组织与设置内导航", exact: true }));
  fireEvent.mouseEnter(sidebar.getByRole("link", { name: "人员与权限" }));
  await waitFor(() => expect(view.cache.isFetching({ queryKey: ["resource"] })).toBe(0));

  const showRules = (id = "one") => {
    operatorPath("staff", id);
    view.show(id, <ResourceScreen operatorID={id} resource="staff" />);
  };
  label = "乙的人员记录";
  state.session = { ...first, staff: { ...first.staff, id: "another" } };
  showRules();
  expect(screen.queryByText("甲的人员记录")).toBeNull();
  await screen.findAllByText(label);
  expect(fetch).toHaveBeenCalledTimes(2);

  label = "乙调整权限后的人员记录";
  state.session = { ...state.session, workspaces: first.workspaces.map(workspace => ({ ...workspace, permissions: ["staff.read"] })) };
  showRules();
  await screen.findAllByText(label);
  expect(fetch).toHaveBeenCalledTimes(3);

  label = "另一经营空间的人员记录";
  showRules("two");
  await screen.findAllByText(label);
  expect(fetch).toHaveBeenCalledTimes(4);
});
