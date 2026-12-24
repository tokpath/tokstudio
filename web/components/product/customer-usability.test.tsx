// @vitest-environment jsdom
import { cleanup,fireEvent,render,screen,waitFor } from "@testing-library/react";
import { QueryClient,QueryClientProvider } from "@tanstack/react-query";
import { afterEach,expect,it,vi } from "vitest";
import type { ReactNode } from "react";
import { CustomerOverview } from "./customer-overview";
import { CustomerKeys,KeyEditor } from "./customer-keys";
import { CustomerRequests } from "./customer-records";
import { apiExample,ConnectionGuide } from "./customer-models";
import customerUX from "@/locales/customer-ux.json";

const product = vi.hoisted(() => ({ baseURL: "https://brand.example.test/v1" }));
vi.mock("./context", () => ({ useProduct: () => ({ context: { brand: { api_base_url: product.baseURL }, payment_methods: [{ id: "bank", name: "银行转账", status: "ready" }] } }) }));
const credits = { customer_atg:{available:"100",held:"2",ordinary_remaining: "102",external_remaining:"0"}, commission_atg:{settled:"0",available:"2",held:"0",balance:"2"} };
const fixturePool = { id: "fixture-pool", name: "Test library" };
const apiKey = { id: "key-one", name: "生产应用", prefix: "th_production", status: "active", model_ids: null, budget: { limit_atg: "20", period: "month", timezone: "Asia/Shanghai", spent_atg: "1", held_atg: "0", overage_atg: "0", window_start: null, window_end: null }, rate_limit_rpm: null, concurrency_limit: null, version: 1, created_at: "2026-10-18T00:00:00Z" };
const call = { id: "request-one", model_id: "public-model", key_name: "生产应用", status: "completed", charged_atg: "0.01", held_atg: "0", created_at: "2026-10-18T00:00:00Z" };
const response = (data: unknown) => new Response(JSON.stringify(data), { status: 200 });
function mount(children: ReactNode) { const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } }); return render(<QueryClientProvider client={cache}>{children}</QueryClientProvider>); }
vi.mock("next/navigation", async () => {
  const { useSyncExternalStore } = await import("react");
  const subscribe = (notify: () => void) => {
    window.addEventListener("popstate", notify);
    return () => window.removeEventListener("popstate", notify);
  };
  return {
    usePathname: () => window.location.pathname,
    useRouter: () => ({ replace: vi.fn() }),
    useSearchParams: () => new URLSearchParams(useSyncExternalStore(subscribe, () => window.location.search)),
  };
});

function overviewFetch(items: unknown[]) { return vi.fn(async (path: RequestInfo | URL) => { const url = String(path); return response(url.endsWith("/credits") ? credits : { items: url.includes("/requests?") ? items : url.endsWith("/keys") ? [apiKey] : [] }); }); }
afterEach(() => { cleanup(); vi.unstubAllGlobals(); product.baseURL = "https://brand.example.test/v1"; window.history.replaceState(null, "", "/"); });

it("shows pending domain setup on overview without offering a fabricated API address", async () => {
  product.baseURL = "";
  vi.stubGlobal("fetch", overviewFetch([]));
  mount(<CustomerOverview />);
  await screen.findByText("接入你的第一个应用");
  expect(screen.getByText("品牌 API 入口尚未配置，请联系经营方完成域名接入。")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "复制 Base URL", exact: true })).toBeNull();
});

it("withholds example code until the brand has a usable API endpoint", () => {
  product.baseURL = "";
  mount(<ConnectionGuide models={[{ id: "public-model", name: "公开模型", capabilities: ["chat"], status: "active", prices: [] }]} initialModel="public-model" />);
  expect(screen.getByText("品牌 API 入口尚未配置，请联系经营方完成域名接入。")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "复制 Base URL", exact: true })).toBeNull();
  expect(screen.queryByRole("button", { name: "复制代码", exact: true })).toBeNull();
  expect(screen.queryByRole("group", { name: "代码语言" })).toBeNull();
  expect(apiExample("", "public-model", "chat", "curl")).toBe("");
  expect(document.body.textContent).not.toContain("<BASE_URL>");
});

it("keeps the generated Key available while explaining a pending brand API endpoint", async () => {
  product.baseURL = "";
  vi.stubGlobal("fetch", vi.fn(async (_path: RequestInfo | URL, init?: RequestInit) => init?.method === "POST" ? response({ key: apiKey, secret: "synthetic_pending_endpoint_secret" }) : response({ items: String(_path).endsWith("/model-pools") ? [fixturePool] : [] })));
  mount(<KeyEditor close={vi.fn()} />);
  fireEvent.change(screen.getByLabelText("名称", { exact: true }), { target: { value: "待接入应用" } });
  await screen.findByText(fixturePool.name);
  fireEvent.click(screen.getByRole("button", { name: "创建 Key", exact: true }));
  await screen.findByText("synthetic_pending_endpoint_secret");
  expect(screen.getByText("品牌 API 入口尚未配置，请联系经营方完成域名接入。")).toBeTruthy();
  expect(screen.getByRole("button", { name: "复制密钥", exact: true })).toBeTruthy();
  expect(screen.queryByRole("button", { name: "复制 Base URL", exact: true })).toBeNull();
});

it("shows the first-call guide only after confirming that the account has no calls", async () => {
  vi.stubGlobal("fetch", overviewFetch([]));
  mount(<CustomerOverview />);
  expect(screen.queryByText("接入你的第一个应用")).toBeNull();
  await screen.findByText("接入你的第一个应用");
  expect(screen.getByText("https://brand.example.test/v1")).toBeTruthy();
  expect(screen.getByText("已有可用 ATG，可以继续创建或使用 Key。")).toBeTruthy();
});

it("prioritizes recent calls for returning customers without repeating the first-app guide", async () => {
  vi.stubGlobal("fetch", overviewFetch([call])); mount(<CustomerOverview />);
  await screen.findByText("public-model");
  expect(screen.queryByText("接入你的第一个应用")).toBeNull();
  expect(screen.getByRole("heading", { name: "最近调用" })).toBeTruthy();
  expect(screen.getByRole("link", { name: /public-model/ }).getAttribute("href")).toContain("record=request-one");
});

it("does not present a failed usage lookup as a new customer", async () => {
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL) => { if (String(path).includes("/requests?")) throw new TypeError("network lost"); return response(String(path).endsWith("/credits") ? credits : { items: [] }); }));
  mount(<CustomerOverview />); await screen.findByRole("alert");
  expect(screen.queryByText("接入你的第一个应用")).toBeNull();
});

it("creates a model-scoped Key in place, displays its Base URL and locks the secret until close", async () => {
  const posts: RequestInit[] = [], lock = vi.fn();
  vi.stubGlobal("fetch", vi.fn(async (_path: RequestInfo | URL, init?: RequestInit) => { if (init?.method === "POST") { posts.push(init); return response({ key: apiKey, secret: "synthetic_inline_secret" }); } return response({ items: String(_path).endsWith("/model-pools") ? [fixturePool] : [{ id: "public-model", name: "公开模型", capabilities: ["chat"], status: "active", prices: [] }] }); }));
  const { unmount } = mount(<KeyEditor initialModelIDs={["public-model"]} close={vi.fn()} onLockChange={lock} />);
  expect((screen.getByLabelText("不额外限定模型") as HTMLInputElement).checked).toBe(false);
  fireEvent.change(screen.getByLabelText("名称", { exact: true }), { target: { value: "模型接入应用" } });
  await screen.findByText(fixturePool.name);
  fireEvent.click(screen.getByRole("button", { name: "创建 Key", exact: true }));
  await screen.findByText("synthetic_inline_secret");
  expect(JSON.parse(String(posts[0].body)).model_ids).toEqual(["public-model"]);
  expect(screen.getByText("https://brand.example.test/v1")).toBeTruthy();
  expect(screen.getByRole("button", { name: "复制 Base URL", exact: true })).toBeTruthy();
  await waitFor(() => expect(lock).toHaveBeenLastCalledWith(true));
  unmount(); expect(lock).toHaveBeenLastCalledWith(false);
});

it("offers only a refresh action for an unknown Key status", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => response({ items: [{ ...apiKey, status: "unknown" }] })));
  mount(<CustomerKeys />); await screen.findByText("生产应用");
  expect(screen.queryByRole("button", { name: "编辑配置" })).toBeNull();
  expect(screen.queryByRole("button", { name: "重置密钥" })).toBeNull();
  expect(screen.queryByRole("button", { name: "删除" })).toBeNull();
  expect(screen.getByRole("button", { name: "状态待核实，刷新记录" })).toBeTruthy();
});

it("locks new and other Key mutations while a reset result is unknown", async () => {
  vi.stubGlobal("fetch", vi.fn(async (_path: RequestInfo | URL, init?: RequestInit) => { if (init?.method === "POST") throw new TypeError("connection lost"); return response({ items: [apiKey, { ...apiKey, id: "key-two", name: "第二个应用" }] }); }));
  mount(<CustomerKeys />);
  fireEvent.click((await screen.findAllByRole("button", { name: "重置密钥" }))[0]); fireEvent.click(screen.getByRole("button", { name: "确认", exact: true }));
  await screen.findByRole("button", { name: "重试原操作" });
  expect((screen.getByRole("button", { name: "创建 Key", exact: true }) as HTMLButtonElement).disabled).toBe(true);
  expect(screen.getAllByRole("button", { name: "编辑配置" }).every(button => (button as HTMLButtonElement).disabled)).toBe(true);
  expect((screen.getAllByRole("button", { name: "重置密钥" })[1] as HTMLButtonElement).disabled).toBe(true);
});

it("queries all request records by status and resets the cursor when the search changes", async () => {
  const fetch = vi.fn(async (path: RequestInfo | URL) => response({ items: [call], next_cursor: String(path).includes("cursor=") || String(path).includes("q=") ? "" : "page-two" }));
  vi.stubGlobal("fetch", fetch); mount(<CustomerRequests />);
  fireEvent.click(await screen.findByRole("button", { name: "下一页" }));
  fireEvent.popState(window);
  const queries=()=>fetch.mock.calls.filter(([p])=>String(p).includes("/requests?")).map(([p])=>new URL(String(p),window.location.origin).searchParams);
  await waitFor(()=>expect(queries().at(-1)?.get("cursor")).toBe("page-two"));
  fireEvent.change(screen.getByLabelText("调用状态"), {target:{value:"pending"}});
  fireEvent.click(screen.getByRole("button",{name:"查询",exact:true}));
  fireEvent.popState(window);
  await waitFor(()=>expect(queries().at(-1)?.get("status")).toBe("pending"));
  expect(queries().at(-1)?.has("cursor")).toBe(false);
  expect(queries().filter(q=>q.has("status"))).toHaveLength(1);
  expect(screen.queryByRole("button",{name:"上一页"})).toBeNull();
  fireEvent.click(screen.getByRole("button",{name:"重置筛选",exact:true}));
  fireEvent.popState(window);
  expect((screen.getByLabelText("调用状态") as HTMLSelectElement).value).toBe("");
});

it("provides complete UX translations with matching named placeholders", () => {
  const fields = (value: string) => [...value.matchAll(/\{([A-Za-z_][A-Za-z0-9_]*)\}/g)].map(match => match[1]).sort();
  for (const [source, message] of Object.entries(customerUX)) for (const locale of ["en", "ja", "ru", "hi", "ms", "th"] as const) {
    expect(message[locale].trim()).not.toBe(""); expect(fields(message[locale])).toEqual(fields(source));
  }
});
