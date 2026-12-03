// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import type { ReactNode } from "react";
import { CustomerOrders, CustomerRequests } from "./customer-records";
import { ResourceScreen } from "./operator-resources";

const viewer = vi.hoisted(() => ({ customerID: "customer-one" }));
vi.mock("./context", () => ({ useProduct: () => ({ session: { kind: "customer", customer: { id: viewer.customerID }, brand: { id: "brand" }, operator: { id: "operator" } }, context: { payment_methods: [] } }) }));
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

const order = { id: "order-one", status: "pending", kind: "package", operator_name: "TokenHub 平台", plan_name: "测试套餐", amount_money: "80", paid_money: "0", created_at: "2026-10-29T12:00:00Z", cancel_allowed: true, payment_action: { kind: "offline", address: "TEST-ONLY", currency: "USD", amount: "80", instructions: "测试收款说明" } };
const usage = { id: "request-one", model_id: "public-model", key_name: "测试 Key", status: "executing", charged_atg: "0", held_atg: "0.01", created_at: "2026-10-29T12:00:00Z" };
const previewResult = { request_id: usage.id, status: "completed", charged_atg: "0.01", result_url: "/api/v1/me/requests/request-one/result", result_expires_at: "2099-10-29T12:00:00Z" };
const retainedUsage = { ...usage, ...previewResult, held_atg: "0" };
const response = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

function mount(children: ReactNode) {
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return { ...render(<QueryClientProvider client={cache}>{children}</QueryClientProvider>), cache };
}

afterEach(() => { cleanup(); vi.unstubAllGlobals(); vi.useRealTimers(); viewer.customerID = "customer-one"; window.history.replaceState(null, "", "/"); });

it("opens order details in a right-hand panel instead of a card above the list", async () => {
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL) => response(String(path).includes("/orders/order-one") ? order : { items: [order] })));
  mount(<CustomerOrders />);
  expect(screen.queryByRole("dialog")).toBeNull();
  fireEvent.click(await screen.findByRole("button", { name: "继续付款 / 查看详情" }));
  fireEvent.popState(window);
  const dialog = await screen.findByRole("dialog");
  expect(dialog.className).toContain("right-0");
  expect(dialog.className).not.toContain("left-1/2");
  expect(screen.getByRole("heading", { name: "订单与到账", hidden: true })).toBeTruthy();
  expect(await screen.findByText("测试收款说明")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "收起详情" }));
  fireEvent.popState(window);
  expect(screen.queryByRole("dialog")).toBeNull();
});

it("opens an in-flight usage record in a drawer and returns to the filtered page and row", async () => {
  window.history.replaceState(null, "", "/workspace/requests?keep=1");
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL) => {
    const url = String(path);
    return response(url.endsWith("/request-one") ? usage : { items: [usage], next_cursor: url.includes("cursor=") ? "" : "page-two" });
  }));
  mount(<CustomerRequests />);
  fireEvent.change(screen.getByLabelText("搜索明细"), { target: { value: "public-model" } });
  fireEvent.click(screen.getByRole("button", { name: "查询", exact: true }));
  fireEvent.click(await screen.findByRole("button", { name: "下一页" }));
  const trigger = await screen.findByRole("button", { name: "费用明细与结果" });
  fireEvent.click(trigger);
  fireEvent.popState(window);
  const dialog = await screen.findByRole("dialog", { name: "本次请求如何计费" });
  expect(dialog.className).toContain("th-customer-drawer");
  expect(document.activeElement).toBe(within(dialog).getByRole("heading", { name: "本次请求如何计费" }));
  expect(await within(dialog).findByText("价格快照与计量")).toBeTruthy();
  expect(within(dialog).queryByRole("button", { name: /取消原请求/ })).toBeNull();
  expect(window.location.search).toBe("?keep=1&record=request-one");
  fireEvent.keyDown(document, { key: "Escape" });
  fireEvent.popState(window);
  expect(screen.queryByRole("dialog")).toBeNull();
  await waitFor(() => expect(document.activeElement).toBe(trigger));
  expect(window.location.search).toBe("?keep=1");
  expect(screen.getByText("第 2 页")).toBeTruthy();
  expect((screen.getByLabelText("搜索明细") as HTMLInputElement).value).toBe("public-model");
});

it("shows which price was applied to unmatched or unpriced cache writes in the usage detail", async () => {
  window.history.replaceState(null, "", "/workspace/requests?record=request-one");
  const settled = { ...retainedUsage, components: [
    { component: "cache_write_fallback:input_text_tokens", label: "对话 · 输入文本 · 缓存写入（未匹配档位）", quantity: "2000", unit: "token",
      price_basis: "cache_write_unified", price_component: "cache_write_text", price_label: "对话 · 输入文本 · 缓存写入", price_description: "0.1 / 1000 token", amount_atg: "0.2" },
    { component: "cache_write_image_5m", label: "对话 · 输入图片 · 缓存写入（5 分钟）", quantity: "3000", unit: "token",
      price_basis: "cache_write_highest_tier", price_component: "cache_write_image_1h", price_label: "对话 · 输入图片 · 缓存写入（1 小时）", price_description: "0.5 / 1000 token", amount_atg: "1.5" },
    { component: "cache_write_fallback:input_audio_tokens", label: "对话 · 输入音频 · 缓存写入（未匹配档位）", quantity: "800", unit: "token",
      price_basis: "cache_write_input", price_component: "input_audio_tokens", price_label: "对话 · 输入音频 · 普通输入", price_description: "1 / 1000 token", amount_atg: "0.8" },
  ] };
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL) => response(String(path).includes("view=preview") ? previewResult
    : String(path).endsWith("/request-one") ? settled : { items: [settled] })));
  mount(<CustomerRequests />);
  const dialog = await screen.findByRole("dialog", { name: "本次请求如何计费" });
  const text = await within(dialog).findByRole("row", { name: /输入文本 · 缓存写入（未匹配档位）/ });
  expect(within(text).getByText("统一缓存写入价 · 对话 · 输入文本 · 缓存写入")).toBeTruthy();
  expect(within(text).getByText("0.1 / 1000 token")).toBeTruthy();
  const image = within(dialog).getByRole("row", { name: /输入图片 · 缓存写入（5 分钟）/ });
  expect(within(image).getByText("最高缓存写入档价 · 对话 · 输入图片 · 缓存写入（1 小时）")).toBeTruthy();
  expect(within(image).getByText("0.5 / 1000 token")).toBeTruthy();
  const audio = within(dialog).getByRole("row", { name: /输入音频 · 缓存写入（未匹配档位）/ });
  expect(within(audio).getByText("普通输入价 · 对话 · 输入音频 · 普通输入")).toBeTruthy();
});

it("opens a direct usage link and restores focus to the list when its record is off-page", async () => {
  window.history.replaceState(null, "", "/workspace/requests?record=older-request&keep=1");
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL) => response(String(path).endsWith("/older-request")
    ? { ...usage, id: "older-request", status: "cancelled", reason: "request_cancelled" }
    : { items: [usage] })));
  mount(<CustomerRequests />);
  const dialog = await screen.findByRole("dialog", { name: "本次请求如何计费" });
  expect(await within(dialog).findByText("本次请求已取消。")).toBeTruthy();
  fireEvent.click(within(dialog).getByRole("button", { name: "收起详情" }));
  fireEvent.popState(window);
  const heading = screen.getByRole("heading", { name: "用量与账单" });
  await waitFor(() => expect(document.activeElement).toBe(heading.closest("[tabindex='-1']")));
  expect(window.location.search).toBe("?keep=1");
});

it.each([
  "https://images.example.test/stored.png",
  `${previewResult.result_url}?view=image&index=0`,
])("reads image metadata with an authenticated GET and loads %s through the image element", async image => {
  let finish!: (result: Response) => void;
  const pending = new Promise<Response>(resolve => { finish = resolve; });
  const fetch = vi.fn(async (path: RequestInfo | URL, _init?: RequestInit) => {
    if (String(path) === `${previewResult.result_url}?view=preview`) return pending;
    if (String(path).endsWith("/request-one")) return response(retainedUsage);
    return response({ items: [retainedUsage] });
  });
  vi.stubGlobal("fetch", fetch);
  mount(<CustomerRequests />);
  fireEvent.click(await screen.findByRole("button", { name: "费用明细与结果" }));
  fireEvent.popState(window);
  const dialog = within(await screen.findByRole("dialog"));
  const get = await dialog.findByRole("button", { name: "取得暂存结果" });
  const download = dialog.getByRole("link", { name: "下载原始结果" });
  expect(download.getAttribute("href")).toBe(previewResult.result_url);
  expect(download.hasAttribute("download")).toBe(true);
  expect(fetch.mock.calls.some(([path]) => String(path).includes("/result"))).toBe(false);
  fireEvent.click(get);
  await dialog.findByText("正在读取暂存结果…");
  await act(() => { finish(response({ ...previewResult, media_kind: "image", images: [image] })); });
  expect((await dialog.findByRole("img", { name: "本次生成图像 1" })).getAttribute("src")).toBe(image);
  const reads = fetch.mock.calls.filter(([path]) => String(path).includes("/result"));
  expect(reads).toEqual([[`${previewResult.result_url}?view=preview`, expect.objectContaining({ method: "GET", credentials: "include", body: undefined })]]);
  expect((reads[0][1]?.headers as Headers).has("Idempotency-Key")).toBe(false);
  expect(fetch.mock.calls.every(([, init]) => init?.method === "GET")).toBe(true);
  expect(window.location.search).toBe("?record=request-one");
});

it("retries the same stored result and previews vector metadata", async () => {
  window.history.replaceState(null, "", "/workspace/requests?record=request-one");
  let reads = 0;
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL) => {
    if (String(path).endsWith("?view=preview")) return ++reads === 1
      ? response({ error: { code: "object_store_unavailable", message: "private storage details", request_id: "trace", retryable: true } }, 503)
      : response({ ...previewResult, vector_summary: { count: 2, dimensions: 1024 } });
    return response(String(path).endsWith("/request-one") ? retainedUsage : { items: [retainedUsage] });
  }));
  mount(<CustomerRequests />);
  const dialog = within(await screen.findByRole("dialog"));
  fireEvent.click(await dialog.findByRole("button", { name: "取得暂存结果" }));
  expect((await dialog.findByRole("alert")).textContent).toBe("暂时无法读取暂存结果，请重试。");
  expect(dialog.queryByText("private storage details")).toBeNull();
  fireEvent.click(dialog.getByRole("button", { name: "重试读取" }));
  await dialog.findByText("向量数量：2");
  expect(dialog.getByText("向量维度：1,024")).toBeTruthy();
  expect(reads).toBe(2);
});

it.each([
  { status: 410, images: [] },
  { status: 200, images: ["https://username:password@images.example.test/result.png", "//images.example.test/result.png", "javascript:alert(1)"] },
  { status: 200, images: [
    "/api/v1/me/requests/another-request/result?view=image&index=0",
    `${previewResult.result_url}?view=image&index=4`,
    `${previewResult.result_url}?view=image&index=0&view=preview`,
    `${previewResult.result_url}?view=preview`,
  ] },
])("explains a stored result with status $status and unusable images $images", async ({ status, images }) => {
  window.history.replaceState(null, "", "/workspace/requests?record=request-one");
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL) => {
    if (String(path).endsWith("?view=preview")) return status === 410
      ? response({ error: { code: "result_unavailable", message: "expired", request_id: "trace", retryable: false } }, status)
      : response({ ...previewResult, images });
    return response(String(path).endsWith("/request-one") ? retainedUsage : { items: [retainedUsage] });
  }));
  mount(<CustomerRequests />);
  const dialog = within(await screen.findByRole("dialog"));
  fireEvent.click(await dialog.findByRole("button", { name: "取得暂存结果" }));
  await dialog.findByText(status === 410 ? "暂存结果已过期或不再可用。" : "此结果没有可预览的内容。");
  expect(dialog.queryByRole("img")).toBeNull();
  expect(Boolean(dialog.queryByRole("link", { name: "下载原始结果" }))).toBe(status !== 410);
  expect(dialog.queryByRole("button", { name: "重试读取" })).toBeNull();
});

it.each(["image", "video"])("retains a delivered %s preview after the download expires", async kind => {
  vi.useFakeTimers();
  window.history.replaceState(null, "", "/workspace/requests?record=request-one");
  const expiry = new Date(Date.now() + 1_000).toISOString();
  const image = "https://images.example.test/stored.png";
  const fetch = vi.fn(async (path: RequestInfo | URL) => {
    if (String(path).endsWith("?view=preview")) return response({ ...previewResult, result_expires_at: expiry, media_kind: kind, ...(kind === "image" ? { images: [image] } : {}) });
    return response(String(path).endsWith("/request-one") ? { ...retainedUsage, result_expires_at: expiry } : { items: [retainedUsage] });
  });
  vi.stubGlobal("fetch", fetch);
  await act(async () => { mount(<CustomerRequests />); });
  await act(async () => { await vi.advanceTimersByTimeAsync(100); });
  const dialog = within(screen.getByRole("dialog"));
  fireEvent.click(dialog.getByRole("button", { name: "取得暂存结果" }));
  await act(async () => { await vi.advanceTimersByTimeAsync(100); });
  const getPreview = () => kind === "image" ? dialog.getByRole("img", { name: "本次生成图像 1" }) : dialog.getByLabelText("视频预览");
  const original = getPreview();
  await act(async () => { await vi.advanceTimersByTimeAsync(800); });
  expect(getPreview()).toBe(original);
  expect(dialog.getByText("暂存结果已过期。")).toBeTruthy();
  expect(dialog.queryByRole("link", { name: "下载原始结果" })).toBeNull();
  expect(fetch.mock.calls.filter(([path]) => String(path).endsWith("?view=preview"))).toHaveLength(1);
});

it("scopes an in-flight result preview to the customer who opened it", async () => {
  window.history.replaceState(null, "", "/workspace/requests?record=request-one");
  let finish!: (result: Response) => void;
  const pending = new Promise<Response>(resolve => { finish = resolve; });
  const fetch = vi.fn(async (path: RequestInfo | URL, _init?: RequestInit) => {
    if (String(path).endsWith("?view=preview")) return viewer.customerID === "customer-one" ? pending : response({ ...previewResult, text: "当前客户结果" });
    if (String(path).endsWith("/request-one")) return response({ ...retainedUsage, key_name: viewer.customerID });
    return response({ items: [retainedUsage] });
  });
  vi.stubGlobal("fetch", fetch);
  const { cache, rerender } = mount(<CustomerRequests />);
  const dialog = within(await screen.findByRole("dialog"));
  fireEvent.click(await dialog.findByRole("button", { name: "取得暂存结果" }));
  await dialog.findByText("正在读取暂存结果…");
  const oldRead = fetch.mock.calls.find(([path]) => String(path).endsWith("?view=preview"));
  viewer.customerID = "customer-two";
  rerender(<QueryClientProvider client={cache}><CustomerRequests /></QueryClientProvider>);
  await dialog.findByText("customer-two");
  expect(oldRead?.[1]?.signal?.aborted).toBe(true);
  await act(() => { finish(response({ ...previewResult, text: "上一位客户的结果" })); });
  expect(dialog.queryByText("上一位客户的结果")).toBeNull();
  fireEvent.click(dialog.getByRole("button", { name: "取得暂存结果" }));
  await dialog.findByText("当前客户结果");
});

it.each(["orders", "topups"])("updates the visible %s history as its payment deadline passes", async (section) => {
  vi.useFakeTimers();
  window.history.replaceState(null, "", `/workspace/${section}`);
  const expiring = { ...order, expires_at: new Date(Date.now() + 1_000).toISOString() };
  const topupPage = {
    title: "充值", description: "", columns: [], operations: [], row_operations: [],
    items: [{ id: expiring.id, status: expiring.status, values: { due_money: expiring.amount_money, external_allocated_money: "0", expires_at: expiring.expires_at } }],
  };
  const fetch = vi.fn(async () => response(section === "orders" ? { items: [expiring] } : topupPage));
  vi.stubGlobal("fetch", fetch);
  await act(async () => { mount(section === "orders" ? <CustomerOrders /> : <ResourceScreen resource="topups/workspace" customer />); });
  await act(async () => { await vi.advanceTimersByTimeAsync(100); });
  expect(screen.getByText("待处理", { selector: "span" })).toBeTruthy();
  expect(screen.queryByText("已过期", { selector: "span" })).toBeNull();

  await act(async () => { await vi.advanceTimersByTimeAsync(900); });
  expect(screen.getByText("已过期", { selector: "span" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: "继续付款 / 查看详情" })).toBeNull();
  expect(fetch).toHaveBeenCalledTimes(1);
});
