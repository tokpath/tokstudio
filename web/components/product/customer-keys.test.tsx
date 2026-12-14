// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import type { APIKey } from "@/lib/contracts";
import { CustomerKeys, keyAvailable } from "./customer-keys";

const apiKey: APIKey = { id: "key-one", name: "现有应用", prefix: "th_prefix", status: "active", model_ids: null, budget: { limit_atg: "5.000000000000000001", period: "month", timezone: "Asia/Shanghai", spent_atg: "1.000000000000000001", held_atg: "0.000000000000000001", overage_atg: "0", window_start: null, window_end: null }, rate_limit_rpm: null, concurrency_limit: null, version: 3, created_at: "2026-10-18T00:00:00Z" };
const selectedPool = { id: "selected-pool", name: "运营提供的模型池", description: "原样显示的池简介" };
const response = (value: unknown) => new Response(JSON.stringify(value), { status: 200 });
function show() {
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={cache}><CustomerKeys /></QueryClientProvider>);
}
afterEach(() => { cleanup(); vi.unstubAllGlobals(); window.history.replaceState(null,"","/"); });

it("caps each active key by unheld wallet and window budget without rounding up",()=>{
  expect(keyAvailable(apiKey,"100")).toBe("3.999999999999999999");
  expect(keyAvailable(apiKey,"1.25")).toBe("1.25");
  expect(keyAvailable({...apiKey,status:"disabled"},"100")).toBe("0");
  expect(keyAvailable({...apiKey,budget:{...apiKey.budget,spent_atg:"9"}},"100")).toBe("0");
  expect(keyAvailable({...apiKey,budget:{...apiKey.budget,limit_atg:null}},"100")).toBe("100");
  expect(keyAvailable(apiKey)).toBeUndefined();
});

it("copies a stored key from the list at any time", async () => {
  const writeText = vi.fn().mockResolvedValue(undefined);
  Object.assign(navigator, { clipboard: { writeText } });
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL) => response(String(path).endsWith("/secret") ? { secret: "th_live_secret" } : { items: [apiKey] })));
  show();
  fireEvent.click(await screen.findByRole("button", { name: "复制密钥" }));
  await waitFor(() => expect(writeText).toHaveBeenCalledWith("th_live_secret"));
  expect(screen.queryByText("th_live_secret")).toBeNull();
});

it("creates a precise budget with an explicitly empty model scope and hides the one-time secret on close", async () => {
  const calls: RequestInit[] = [];
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") { calls.push(init); return response({ key: apiKey, secret: "synthetic_one_time_secret" }); }
    return response({ items: String(path).endsWith("/model-pools") ? [selectedPool] : String(path).includes("/models?") ? [] : [apiKey] });
  }));
  show();
  fireEvent.click(screen.getByRole("button", { name: "创建 Key", exact: true }));
  fireEvent.change(screen.getByLabelText("名称", { exact: true }), { target: { value: "新应用" } });
  const restrictions = screen.getByText("预算与访问限制（可选）");
  expect(restrictions.closest("details")?.open).toBe(false);
  fireEvent.click(restrictions);
  fireEvent.change(screen.getByLabelText("ATG 预算上限"), { target: { value: "0.000000000000000000000001" } });
  fireEvent.change(screen.getByLabelText("预算窗口"), { target: { value: "quarter" } });
  fireEvent.click(screen.getByLabelText("不额外限定模型"));
  await screen.findByText(selectedPool.description);
  fireEvent.click(screen.getByRole("button", { name: "创建 Key", exact: true }));
  await screen.findByText("synthetic_one_time_secret");
  expect(JSON.parse(String(calls[0].body))).toEqual({ name: "新应用", pool_id: selectedPool.id, model_ids: [], budget: { limit_atg: "0.000000000000000000000001", period: "quarter" }, rate_limit_rpm: null, concurrency_limit: null });
  expect((screen.getByRole("button", { name: "编辑配置" }) as HTMLButtonElement).disabled).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "关闭", exact: true }));
  expect(screen.queryByText("synthetic_one_time_secret")).toBeNull();
  expect(screen.getByText("th_prefix…")).toBeTruthy();
});

it("rejects invalid counters before creating a Key", async () => {
  const fetch = vi.fn(async (path: RequestInfo | URL) => response({ items: String(path).endsWith("/model-pools") ? [selectedPool] : [] }));
  vi.stubGlobal("fetch", fetch);
  show();
  fireEvent.click(screen.getByRole("button", { name: "创建 Key", exact: true }));
  fireEvent.change(screen.getByLabelText("名称", { exact: true }), { target: { value: "新应用" } });
  fireEvent.click(screen.getByText("预算与访问限制（可选）"));
  fireEvent.change(screen.getByLabelText("每分钟请求上限"), { target: { value: "9007199254740993" } });
  await screen.findByText(selectedPool.description);
  fireEvent.click(screen.getByRole("button", { name: "创建 Key", exact: true }));
  expect(screen.getByRole("alert").textContent).toContain("正整数");
  expect(fetch.mock.calls.some(call => (call as unknown as [unknown, RequestInit])[1]?.method === "POST")).toBe(false);
});

it("requires an explicit pool choice when several are offered", async () => {
  const other = { id: "other-pool", name: "另一个模型池", description: "对比时可见的另一段说明" };
  vi.stubGlobal("fetch", vi.fn(async (path: string) => response({ items: path.endsWith("/model-pools") ? [selectedPool, other] : [] })));
  show();
  fireEvent.click(screen.getByRole("button", { name: "创建 Key", exact: true }));
  const editor = screen.getByRole("dialog", { name: "创建新的 API Key" });
  await within(editor).findByText(selectedPool.description);
  expect(within(editor).getByText(other.description)).toBeTruthy();
  const save = within(editor).getByRole<HTMLButtonElement>("button", { name: "创建 Key", exact: true });
  expect(save.disabled).toBe(true);
  fireEvent.click(within(editor).getByRole("button", { name: other.name }));
  expect(save.disabled).toBe(false);
  expect(within(editor).queryByText(selectedPool.description)).toBeNull();
  expect(within(editor).getByText(other.description)).toBeTruthy();
});

it("retains unknown Key creation while allowing close and blocking competing edits and retries the exact request", async () => {
  const calls: RequestInit[] = [];
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") { calls.push(init); if (calls.length === 1) throw new TypeError("connection lost"); return response({ key: apiKey, secret: "synthetic_recovered_secret" }); }
    return response({ items: String(path).endsWith("/model-pools") ? [selectedPool] : String(path).includes("/models?") ? [] : [apiKey] });
  }));
  show();
  await screen.findByText("现有应用");
  fireEvent.click(screen.getByRole("button", { name: "创建 Key", exact: true }));
  fireEvent.change(screen.getByLabelText("名称", { exact: true }), { target: { value: "新应用" } });
  await screen.findByText(selectedPool.description);
  fireEvent.click(screen.getByRole("button", { name: "创建 Key", exact: true }));
  await screen.findByRole("button", { name: "重试本次操作" });
  expect(screen.getByLabelText("名称", { exact: true }).matches(":disabled")).toBe(true);
  expect((screen.getByRole("button", { name: "关闭办理面板" }) as HTMLButtonElement).disabled).toBe(false);
  expect((screen.getByRole("button", { name: "编辑配置", hidden: true }) as HTMLButtonElement).disabled).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "重试本次操作" }));
  await screen.findByText("synthetic_recovered_secret");
  expect(calls).toHaveLength(2);
  expect(calls[1].body).toBe(calls[0].body);
  expect((calls[1].headers as Headers).get("Idempotency-Key")).toBe((calls[0].headers as Headers).get("Idempotency-Key"));
});

it("does not replace an unresolved reset with a second destructive action", async () => {
  const calls: RequestInit[] = [];
  vi.stubGlobal("fetch", vi.fn(async (_path: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") { calls.push(init); if (calls.length === 1) throw new TypeError("connection lost"); return response({ key: apiKey, secret: "synthetic_reset_secret" }); }
    return response({ items: [apiKey] });
  }));
  show();
  fireEvent.click(await screen.findByRole("button", { name: "重置密钥" }));
  fireEvent.click(screen.getByRole("button", { name: "确认", exact: true }));
  await screen.findByRole("button", { name: "重试原操作" });
  expect((screen.getByRole("button", { name: "停用", exact: true }) as HTMLButtonElement).disabled).toBe(true);
  expect((screen.getByRole("button", { name: "删除", exact: true }) as HTMLButtonElement).disabled).toBe(true);
  expect((screen.getByRole("button", { name: "关闭", exact: true }) as HTMLButtonElement).disabled).toBe(false);
  fireEvent.click(screen.getByRole("button", { name: "重试原操作" }));
  await screen.findByText("synthetic_reset_secret");
  await waitFor(() => expect(calls).toHaveLength(2));
  expect(calls[1].body).toBe(calls[0].body);
  expect(JSON.parse(String(calls[0].body))).toEqual({ version: 3 });
});

it("keeps submitted Key changes immutable through an exact retry and uses the returned version", async () => {
  const versions: number[] = [], keys: (string | null)[] = [];
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "PATCH") {
      const body = JSON.parse(String(init.body));
      versions.push(body.version);
      keys.push(new Headers(init.headers).get("Idempotency-Key"));
      if (versions.length === 1) throw new TypeError("lost response after save");
      return response({ ...apiKey, name: body.name, version: body.version + 1 });
    }
    return response({ items: String(path).endsWith("/model-pools") ? [selectedPool] : String(path).includes("/models?") ? [] : [apiKey] });
  }));
  show();
  const trigger = await screen.findByRole("button", { name: "编辑配置" });
  fireEvent.click(trigger);
  const drawer = screen.getByRole("dialog", { name: "编辑 Key 配置" });
  expect(drawer.className).toContain("right-0");
  fireEvent.change(screen.getByLabelText("名称", { exact: true }), { target: { value: "第一次调整" } });
  fireEvent.click(screen.getByRole("button", { name: "保存配置", exact: true }));
  const retry = await screen.findByRole("button", { name: "重试本次操作" });

  expect(screen.getByRole("dialog", { name: "编辑 Key 配置" })).toBe(drawer);
  expect((screen.getByRole("button", { name: "关闭办理面板" }) as HTMLButtonElement).disabled).toBe(false);
  fireEvent.click(retry);
  await screen.findByText("配置已保存，Key 历史和预算记录继续保留。");
  expect(keys[0]).toBeTruthy();
  expect(keys[1]).toBe(keys[0]);
  await waitFor(() => expect((screen.getByRole("button", { name: "保存配置", exact: true }) as HTMLButtonElement).disabled).toBe(false));
  fireEvent.change(screen.getByLabelText("名称", { exact: true }), { target: { value: "第二次调整" } });
  fireEvent.click(screen.getByRole("button", { name: "保存配置", exact: true }));
  await waitFor(() => expect(versions).toEqual([3, 3, 4]));
  await waitFor(() => expect((screen.getByRole("button", { name: "关闭办理面板" }) as HTMLButtonElement).disabled).toBe(false));
  fireEvent.click(screen.getByRole("button", { name: "关闭办理面板" }));
  await waitFor(() => expect(document.activeElement).toBe(trigger));
});

it("locates a completed Key creation and allows copying the existing secret after a lost response", async () => {
  let attempts = 0;
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") {
      attempts++;
      if (attempts === 1) throw new TypeError("response lost after creation");
      return new Response(JSON.stringify({ error: { code: "secret_already_displayed", message: "本次 Key 操作已完成。你可以复制当前密钥。", request_id: "key-create-replay", retryable: false, key_id: apiKey.id } }), { status: 409 });
    }
    if (String(path).endsWith(`/${apiKey.id}/secret`)) return response({ secret: "th_recovered_fixture" });
    return response({ items: String(path).endsWith("/model-pools") ? [selectedPool] : !String(path).includes("/models?") && attempts > 0 ? [apiKey] : [] });
  }));
  show();
  fireEvent.click(screen.getByRole("button", { name: "创建 Key", exact: true }));
  fireEvent.change(screen.getByLabelText("名称", { exact: true }), { target: { value: "新应用" } });
  await screen.findByText(selectedPool.description);
  fireEvent.click(screen.getByRole("button", { name: "创建 Key", exact: true }));
  fireEvent.click(await screen.findByRole("button", { name: "重试本次操作" }));
  await screen.findByText("本次 Key 操作已完成。你可以复制当前密钥。");
  const panel = screen.getByRole("dialog");
  fireEvent.click(within(panel).getByRole("button", { name: "复制密钥" }));
  await waitFor(() => expect(vi.mocked(fetch).mock.calls.some(([path]) => String(path).endsWith(`/${apiKey.id}/secret`))).toBe(true));
  await screen.findByText("th_prefix…");
  expect(screen.queryByLabelText("名称", { exact: true })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "返回 Key 列表" }));
  expect((screen.getByRole("button", { name: "重置密钥" }) as HTMLButtonElement).disabled).toBe(false);
  expect(attempts).toBe(2);
});

it("begins a clipboard write during the click while the key is still in flight", async () => {
  let deliver!: (value: Response) => void;
  const pending = new Promise<Response>(resolve => { deliver = resolve; });
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL) =>
    String(path).endsWith("/secret") ? pending : response({ items: [apiKey] })));
  vi.stubGlobal("ClipboardItem", class {
    constructor(public data: Record<string, Promise<Blob>>) {}
  });
  const write = vi.fn(async (items: Array<{ data: Record<string, Promise<Blob>> }>) => {
    await items[0].data["text/plain"];
  });
  Object.assign(navigator, { clipboard: { write } });
  show();
  fireEvent.click(await screen.findByRole("button", { name: "复制密钥" }));
  expect(write).toHaveBeenCalledTimes(1);
  deliver(response({ secret: "th_delayed_fixture" }));
  await waitFor(() => expect(screen.getByRole("button", { name: "复制密钥" }).hasAttribute("disabled")).toBe(false));
  expect(screen.queryByDisplayValue("th_delayed_fixture")).toBeNull();
});

it("offers selectable text when the browser denies copying, and removes it on close", async () => {
  Object.assign(navigator, { clipboard: { writeText: vi.fn().mockRejectedValue(new Error("NotAllowedError")) } });
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL) =>
    response(String(path).endsWith("/secret") ? { secret: "th_manual_fixture" } : { items: [apiKey] })));
  show();
  fireEvent.click(await screen.findByRole("button", { name: "复制密钥" }));
  await screen.findByDisplayValue("th_manual_fixture");
  expect(screen.getByRole("alert").textContent).toContain("手动复制");
  fireEvent.click(screen.getByRole("button", { name: "关闭" }));
  expect(screen.queryByDisplayValue("th_manual_fixture")).toBeNull();
});
