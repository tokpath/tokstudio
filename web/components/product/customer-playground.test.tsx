// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import { allowNavigation } from "@/lib/navigation-guard";
import { Playground } from "./playground";
import { apiExample } from "./customer-models";

const identity = vi.hoisted(() => ({ brandID: "brand", customerID: "customer" }));
vi.mock("./context", () => ({ useProduct: () => ({ session: { kind: "customer", brand: { id: identity.brandID }, customer: { id: identity.customerID }, operator: { id: "operator" } } }) }));

const response = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const failure = (code: string, message: string, status: number) => response({ error: { code, message, request_id: "req_http", retryable: false } }, status);
const model = (operation: string) => ({ id: "public-model", name: "公开体验模型", capabilities: [operation], status: "active", prices: [] });
const primaryKey = { id: "api-default", name: "Customer application", prefix: "app_k", status: "active", model_ids: null };
const detail = { id: "request-one", model_id: "public-model", key_name: primaryKey.name, status: "completed", charged_atg: "0.01", held_atg: "0", created_at: "2026-10-18T00:00:00Z" };
const retained = { result_url: "/api/v1/me/requests/request-one/result", result_expires_at: "2099-01-01T00:00:00Z" };
function show() {
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return { ...render(<QueryClientProvider client={cache}><Playground /></QueryClientProvider>), cache };
}
function mockAPI(capability: string, handlers: {
  keys?: (url: URL) => Response;
  models?: (url: URL) => Response;
  post?: (init: RequestInit) => Response | Promise<Response>;
  lookup?: (url: URL) => Response;
  detail?: () => Response;
  preview?: () => Response;
} = {}) {
  const fetch = vi.fn(async (path: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(path), "https://example.test");
    if (url.pathname === "/api/v1/me/models") {
      expect(url.searchParams.get("key_id")).toBeTruthy();
      return handlers.models?.(url) || response({ items: [model(capability)] });
    }
    if (url.pathname === "/api/v1/me/keys") return handlers.keys?.(url) || response({ items: [primaryKey] });
    if (url.pathname === "/api/v1/me/playground/request") return handlers.lookup?.(url) || failure("not_found", "记录不存在", 404);
    if (url.pathname === "/api/v1/me/playground" && init?.method === "POST") {
      return handlers.post?.(init) || response({ request_id: detail.id, status: "completed", charged_atg: "0.01", text: "生成完成" });
    }
    if (url.pathname === retained.result_url) return handlers.preview?.() || failure("result_unavailable", "结果不可用", 410);
    if (url.pathname.startsWith("/api/v1/me/requests/")) return handlers.detail?.() || response({ ...detail, id: url.pathname.split("/").at(-1) });
    throw new Error(`Unexpected endpoint: ${url.pathname}`);
  });
  vi.stubGlobal("fetch", fetch);
  const posts = () => fetch.mock.calls.filter(([, init]) => init?.method === "POST").map(([, init]) => init!);
  const lookups = () => fetch.mock.calls.filter(([url]) => String(url).startsWith("/api/v1/me/playground/request?"));
  const resultReads = () => fetch.mock.calls.filter(([url]) => String(url).startsWith(retained.result_url));
  return { fetch, posts, lookups, resultReads };
}
const send = () => screen.getByRole<HTMLButtonElement>("button", { name: "确认计费并发送" });
const apiKey = () => screen.getByLabelText<HTMLSelectElement>("API Key", { exact: true });
async function selectModel(operation: string) {
  await screen.findByRole("option", { name: "public-model" });
  fireEvent.change(screen.getByLabelText("公开模型", { exact: true }), { target: { value: "public-model" } });
  fireEvent.change(screen.getByLabelText("能力", { exact: true }), { target: { value: operation } });
}
async function selectKey(keyID = primaryKey.id) {
  await waitFor(() => expect(apiKey().matches(":disabled")).toBe(false));
  fireEvent.change(apiKey(), { target: { value: keyID } });
}
async function setUpChat(prompt = "原内容") {
  await selectKey();
  await selectModel("chat");
  fireEvent.change(screen.getByLabelText("本次输入"), { target: { value: prompt } });
}
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  identity.brandID = "brand";
  identity.customerID = "customer";
  sessionStorage.clear();
  window.history.replaceState({}, "", "/");
});

it("offers only Keys bound to the model pool opened from the directory", async () => {
  const matching = { ...primaryKey, id: "matching-key", name: "Matching pool Key", pool_id: "selected-pool" };
  window.history.replaceState({}, "", "/workspace/playground?model=public-model&pool_id=selected-pool");
  const { posts } = mockAPI("chat", {
    keys: () => response({ items: [primaryKey, matching] }),
    models: url => {
      expect(url.searchParams.get("key_id")).toBe(matching.id);
      return response({ items: [model("chat")] });
    },
  });
  show();
  await screen.findByRole("option", { name: /Matching pool Key/ });
  expect(screen.queryByRole("option", { name: /Customer application/ })).toBeNull();
  await selectKey(matching.id);
  await waitFor(() => expect(screen.getByLabelText<HTMLSelectElement>("公开模型", { exact: true }).value).toBe("public-model"));
  expect(posts()).toHaveLength(0);
});

it("only sends speech after an explicit compatible Key selection", async () => {
  const { posts, fetch, resultReads } = mockAPI("speech", {
    post: () => response({ request_id: detail.id, status: "completed", charged_atg: "0.000000000000000001", media_kind: "audio", ...retained }),
    detail: () => response({ ...detail, ...retained, charged_atg: "0.000000000000000001" }),
  });
  show();
  await screen.findByRole("option", { name: /Customer application/ });
  expect(apiKey().value).toBe("");
  expect(send().disabled).toBe(true);
  fireEvent.click(send());
  expect(posts()).toHaveLength(0);
  await selectKey();
  await selectModel("speech");
  fireEvent.change(screen.getByLabelText("合成语音文本"), { target: { value: "你好" } });
  expect(screen.queryByText("模型参数")).toBeNull();
  fireEvent.click(send());
  await screen.findByText("本次体验结果");
  expect(JSON.parse(String(posts()[0].body))).toEqual({ key_id: primaryKey.id, model: "public-model", capability: "speech", input: "你好" });
  expect(fetch.mock.calls.some(([url]) => String(url).endsWith("/secret"))).toBe(false);
  expect(screen.getByRole("link", { name: "核对费用与任务状态" }).getAttribute("href")).toBe("/workspace/requests?record=request-one");
  const download = screen.getByRole("link", { name: "下载原始结果" });
  expect(download.getAttribute("href")).toBe(retained.result_url);
  expect(download.hasAttribute("download")).toBe(true);
  const player = screen.getByLabelText<HTMLAudioElement>("音频预览");
  expect(player.getAttribute("src")).toBe(retained.result_url);
  expect(player.controls).toBe(true);
  expect(player.autoplay).toBe(false);
  expect(player.preload).toBe("none");
  expect(resultReads()).toHaveLength(0);
});

it("renders a signed image URL immediately without fetching its result again", async () => {
  const image = "https://images.example.test/preview.png?token=a%2Fb&signature=x%2By";
  const { posts, lookups, resultReads } = mockAPI("image", {
    post: () => response({ request_id: detail.id, status: detail.status, charged_atg: detail.charged_atg, images: [image], ...retained }),
    detail: () => response({ ...detail, ...retained }),
  });
  show();
  await selectKey();
  await selectModel("image");
  fireEvent.change(screen.getByLabelText("本次输入"), { target: { value: "生成日出图" } });
  fireEvent.click(send());
  const preview = await screen.findByRole("img", { name: "本次生成图像 1" });
  expect(preview.getAttribute("src")).toBe(image);
  expect(preview.getAttribute("referrerpolicy")).toBe("no-referrer");
  expect(screen.getByRole("link", { name: "下载原始结果" }).getAttribute("href")).toBe(retained.result_url);
  fireEvent.error(preview);
  expect(screen.getByText("图像预览加载失败。")).toBeTruthy();
  expect(posts()).toHaveLength(1);
  expect(lookups()).toHaveLength(0);
  expect(resultReads()).toHaveLength(0);
});

it("keeps a raster data image in its image tag and excludes unsafe provider URLs", async () => {
  const image = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a/lkAAAAASUVORK5CYII=";
  const images = ["data:image/svg+xml;base64,PHN2Zz4=", "https://@images.example.test/image.png", image, "http://images.example.test/image.png"];
  mockAPI("image", { post: () => response({ request_id: detail.id, status: detail.status, charged_atg: detail.charged_atg, images, ...retained }) });
  show();
  await selectKey();
  await selectModel("image");
  fireEvent.change(screen.getByLabelText("本次输入"), { target: { value: "生成图" } });
  fireEvent.click(send());
  const preview = await screen.findByRole("img", { name: "本次生成图像 1" });
  expect(preview.getAttribute("src")).toBe(image);
  expect(screen.getAllByRole("img")).toHaveLength(1);
  for (const source of images) expect(screen.queryByText(source, { exact: false })).toBeNull();
});

it("reads only the selected Key's models and lists active Keys across pages", async () => {
  const { posts, fetch } = mockAPI("chat", {
    keys: url => url.searchParams.has("cursor") ? response({ items: [
      { ...primaryKey, id: "matching", name: "Allowed on next page", pool_id: "second-pool" },
    ] }) : response({ items: [
      { ...primaryKey, id: "disabled", name: "Disabled key", status: "disabled" },
      { ...primaryKey, id: "empty", name: "No models", pool_id: "first-pool" },
    ], next_cursor: "second+page" }),
    models: url => response({ items: url.searchParams.get("key_id") === "matching" ? [model("chat")] : [] }),
  });
  show();
  await screen.findByRole("option", { name: /Allowed on next page/ });
  expect(screen.queryByRole("option", { name: /Disabled key/ })).toBeNull();
  expect(fetch.mock.calls.some(([url]) => String(url).includes("/me/models"))).toBe(false);
  await selectKey("empty");
  await screen.findByText("当前没有可体验模型");
  await selectKey("matching");
  await selectModel("chat");
  expect(fetch.mock.calls.map(([url]) => String(url))).toContain("/api/v1/me/models?key_id=matching");
  expect(send().disabled).toBe(false);
  expect(posts()).toHaveLength(0);
});

it("links to Key management when no Key is active", async () => {
  const { posts } = mockAPI("chat", { keys: () => response({ items: [{ ...primaryKey, status: "disabled" }] }) });
  show();
  await screen.findByText("没有可用的 API Key。请创建或启用一个 Key 后再体验。");
  expect(apiKey().disabled).toBe(true);
  expect(send().disabled).toBe(true);
  expect(screen.getByRole("link", { name: "管理 API Key" }).getAttribute("href")).toBe("/workspace/keys");
  expect(posts()).toHaveLength(0);
});

it("retries a failed Key listing without confusing it with an empty list", async () => {
  let loaded = false;
  mockAPI("chat", { keys: () => loaded ? response({ items: [primaryKey] }) : failure("internal_error", "Synthetic listing error", 503) });
  show();
  await screen.findByText("无法读取 API Key，请重试或前往 Key 管理。");
  expect(screen.queryByText("没有可用的 API Key。请创建或启用一个 Key 后再体验。")).toBeNull();
  expect(send().disabled).toBe(true);
  loaded = true;
  fireEvent.click(screen.getByRole("button", { name: "重试读取" }));
  await selectKey();
  await selectModel("chat");
  expect(send().disabled).toBe(false);
});

it("sends transcription as multipart with the selected Key and original file", async () => {
  const { posts } = mockAPI("transcription", {
    post: () => response({ request_id: "transcription-one", status: "completed", charged_atg: "0.0001", text: "转写完成" }),
  });
  show();
  await selectKey();
  await selectModel("transcription");
  const file = new File(["synthetic audio"], "voice.wav", { type: "audio/wav" });
  fireEvent.change(screen.getByLabelText("音频文件"), { target: { files: [file] } });
  fireEvent.submit(screen.getByLabelText("音频文件").closest("form")!);
  await screen.findByText("转写完成");
  const body = posts()[0].body as FormData;
  expect(body.get("key_id")).toBe(primaryKey.id);
  expect(body.get("model")).toBe("public-model");
  expect(body.get("capability")).toBe("transcription");
  expect(body.get("parameters")).toBeNull();
  expect(body.get("file")).toBe(file);
  expect((posts()[0].headers as Headers).get("Content-Type")).toBeNull();
});

it("allows the customer to edit or navigate after definitive budget rejection", async () => {
  const { posts, lookups } = mockAPI("chat", { post: () => failure("request_limit", "API Key 预算已用尽", 429) });
  show();
  await setUpChat();
  fireEvent.click(send());
  await screen.findByText("API Key 预算已用尽");
  expect(screen.getByText(/HTTP 追踪编号 req_http/)).toBeTruthy();
  expect(screen.queryByRole("link", { name: "核对费用与任务状态" })).toBeNull();
  expect(screen.getByLabelText<HTMLTextAreaElement>("本次输入").value).toBe("原内容");
  expect(allowNavigation()).toBe(true);
  expect(posts()).toHaveLength(1);
  expect(lookups()).toHaveLength(0);
  expect(sessionStorage.length).toBe(0);
});

it("checks an uncertain submission with GET and keeps a missing record inconclusive", async () => {
  let found = false;
  const { posts, lookups } = mockAPI("chat", {
    post: () => { throw new TypeError("connection lost"); },
    lookup: () => found ? response({ request_id: "original-request", status: "completed", charged_atg: "0.01", text: "原任务结果" }) : failure("not_found", "记录不存在", 404),
  });
  show();
  await setUpChat();
  fireEvent.click(send());
  await screen.findByText("暂未查到原请求，受理结果仍待核实。请稍后再查。");
  expect(screen.queryByLabelText("本次输入")).toBeNull();
  expect(allowNavigation()).toBe(true);
  expect(lookups()).toHaveLength(1);
  expect(sessionStorage.length).toBe(1);
  const actionKey = (posts()[0].headers as Headers).get("Idempotency-Key");
  expect(JSON.parse(sessionStorage.getItem(sessionStorage.key(0)!)!)).toEqual({ keyID: primaryKey.id, actionKey, modelID: "public-model" });
  found = true;
  fireEvent.click(screen.getByRole("button", { name: "核实原请求" }));
  await screen.findByText("原任务结果");
  expect(posts()).toHaveLength(1);
  expect(lookups()).toHaveLength(2);
  for (const [url, init] of lookups()) {
    const params = new URL(String(url), "https://example.test").searchParams;
    expect(params.get("idempotency_key")).toBe(actionKey);
    expect(params.get("key_id")).toBe(primaryKey.id);
    expect(init?.method).toBe("GET");
    expect(init?.body).toBeUndefined();
  }
});

it("recovers a submission on remount only within its customer and brand", async () => {
  let finish!: (response: Response) => void;
  const post = new Promise<Response>(resolve => { finish = resolve; });
  const { posts, lookups } = mockAPI("chat", {
    post: () => post,
    lookup: () => response({ request_id: "accepted-request", status: "completed", charged_atg: "0.01", text: "恢复的结果" }),
  });
  const first = show();
  await setUpChat("Do not persist this prompt");
  fireEvent.click(send());
  await screen.findByText("受理与执行中…");
  expect(allowNavigation()).toBe(true);
  first.unmount();
  identity.customerID = "other-customer";
  const otherCustomer = show();
  await screen.findByLabelText("公开模型", { exact: true });
  expect(lookups()).toHaveLength(0);
  otherCustomer.unmount();
  identity.customerID = "customer";
  identity.brandID = "other-brand";
  const otherBrand = show();
  await screen.findByLabelText("公开模型", { exact: true });
  expect(lookups()).toHaveLength(0);
  otherBrand.unmount();
  identity.brandID = "brand";
  show();
  await screen.findByText("恢复的结果");
  expect(lookups()).toHaveLength(1);
  expect(posts()).toHaveLength(1);
  expect(JSON.stringify(sessionStorage)).not.toContain("Do not persist this prompt");
  await act(() => { finish(response({ request_id: "accepted-request", status: "accepted", charged_atg: "0" }, 202)); });
});

it("shows a pending request ID, then reads the same final charge and output", async () => {
  let settled = false;
  const { posts, lookups } = mockAPI("chat", {
    post: () => response({ request_id: detail.id, status: "accepted", charged_atg: "0" }, 202),
    detail: () => response(settled ? { ...detail, net_charged_atg: "0.001" } : { ...detail, status: "executing", charged_atg: "0", held_atg: "1" }),
    lookup: () => response({ request_id: detail.id, status: "completed", charged_atg: "0.01", text: "原模型文本" }),
  });
  const { cache } = show();
  await setUpChat();
  fireEvent.click(send());
  await screen.findByText("执行中");
  expect(screen.getByRole("link", { name: "核对费用与任务状态" }).getAttribute("href")).toBe("/workspace/requests?record=request-one");
  expect(screen.getByLabelText("1 ATG")).toBeTruthy();
  expect(allowNavigation()).toBe(true);
  settled = true;
  await act(async () => { await cache.invalidateQueries({ queryKey: ["request-detail", detail.id] }); });
  await screen.findByText("原模型文本");
  expect(screen.getByLabelText("0.001 ATG")).toBeTruthy();
  expect(posts()).toHaveLength(1);
  expect(lookups()).toHaveLength(1);
});

it("reads a finished image task by its original request ID when the retained result appears", async () => {
  let settled = false;
  const source = "https://images.example.test/completed.png";
  const { posts, lookups, resultReads } = mockAPI("image", {
    post: () => response({ request_id: detail.id, status: "accepted", charged_atg: "0" }, 202),
    detail: () => response(settled ? { ...detail, ...retained } : { ...detail, status: "executing", charged_atg: "0", held_atg: "1" }),
    preview: () => response({ request_id: detail.id, status: detail.status, charged_atg: detail.charged_atg, images: [source], ...retained }),
  });
  const { cache } = show();
  await selectKey();
  await selectModel("image");
  fireEvent.change(screen.getByLabelText("本次输入"), { target: { value: "生成图" } });
  fireEvent.click(send());
  await screen.findByText("执行中");
  settled = true;
  await act(async () => { await cache.invalidateQueries({ queryKey: ["request-detail", detail.id] }); });
  expect((await screen.findByRole("img", { name: "本次生成图像 1" })).getAttribute("src")).toBe(source);
  expect(posts()).toHaveLength(1);
  expect(lookups()).toHaveLength(0);
  expect(resultReads()).toEqual([[`${retained.result_url}?view=preview`, expect.objectContaining({ method: "GET", body: undefined })]]);
});

it("renders only customer-safe reasons and private result paths", async () => {
  const sensitive = "private upstream diagnostics";
  mockAPI("chat", {
    post: () => response({ request_id: detail.id, status: "failed", charged_atg: "0", reason: sensitive, result_url: "https://upstream.example.test/private" }),
    detail: () => response({ ...detail, status: "free", charged_atg: "0", reason: "usage_unverified_before_deadline" }),
  });
  show();
  await setUpChat();
  fireEvent.click(send());
  await screen.findByText("在核实期限内未确认用量。本次未扣费，预占已释放。");
  expect(screen.queryByText(sensitive)).toBeNull();
  expect(screen.queryByRole("link", { name: "下载原始结果" })).toBeNull();
});

it("builds capability-specific API examples instead of sending every model to chat", () => {
  const expected = { chat: "/chat/completions", responses: "/responses", embedding: "/embeddings", image: "/images/generations", image_generation: "/images/generations", speech: "/audio/speech", transcription: "/audio/transcriptions", video: "/videos", video_generation: "/videos" };
  for (const [operation, endpoint] of Object.entries(expected)) {
    expect(apiExample("https://api.example.test/v1/", "public-model", operation, "curl")).toContain(`https://api.example.test/v1${endpoint}`);
    expect(apiExample("https://api.example.test/v1", "public-model", operation, "python")).toContain("Idempotency-Key");
  }
});

it.each(["image", "video"])("sends the %s prompt without a vendor parameter form", async capability => {
  const { posts } = mockAPI(capability);
  show();
  await selectKey();
  await selectModel(capability);
  fireEvent.change(screen.getByLabelText("本次输入"), { target: { value: "海边的日出" } });
  expect(screen.queryByText("模型参数")).toBeNull();
  fireEvent.click(send());
  await screen.findByText("生成完成");
  expect(JSON.parse(String(posts()[0].body))).toEqual({ key_id: primaryKey.id, model: "public-model", capability, input: "海边的日出" });
});

it.each(["chat","responses"])("keeps empty required arrays and previews %s calls without executing any tools",async capability=>{
  const {posts,resultReads}=mockAPI(capability,{post:()=>response({
    request_id:detail.id,status:detail.status,charged_atg:detail.charged_atg,...retained,
    tool_calls:[{id:"call-one",name:"get_current_time",arguments:'{"id":9223372036854775807}'}]
  })});
  show();
  await selectKey();
  await selectModel(capability);
  fireEvent.change(screen.getByLabelText("本次输入"),{target:{value:"询问当前时间"}});
  fireEvent.click(screen.getByLabelText("附带工具声明"));
  const editor=screen.getByLabelText("工具声明 JSON");
  fireEvent.change(editor,{target:{value:"[{"}});
  expect(send().disabled).toBe(true);
  fireEvent.click(screen.getByRole("button",{name:"恢复示例"}));
  fireEvent.click(send());
  await screen.findByText("get_current_time");
  expect(screen.getByText('{"id":9223372036854775807}')).toBeTruthy();
  expect(posts()).toHaveLength(1);
  const tool=JSON.parse(String(posts()[0].body)).parameters.tools[0];
  expect((capability==="chat"?tool.function:tool).parameters.required).toEqual([]);
  expect(screen.getByRole("link",{name:"下载原始结果"}).getAttribute("href")).toBe(retained.result_url);
  expect(resultReads()).toHaveLength(0);
});
