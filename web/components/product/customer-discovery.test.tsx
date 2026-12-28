// @vitest-environment jsdom
import { act,cleanup,fireEvent,render,screen,waitFor,within } from "@testing-library/react";
import { QueryClient,QueryClientProvider } from "@tanstack/react-query";
import { afterEach,expect,it,vi } from "vitest";
import { I18nProvider } from "@/components/i18n";
import { type Locale } from "@/lib/i18n";
import type { Model } from "@/lib/contracts";
import { activityShareURL } from "./customer-discovery";
import { ConnectionGuide,CustomerModels,ModelCatalog,PublicPoolModelCatalog } from "./customer-models";
import { Playground } from "./playground";

const scenario = vi.hoisted(() => ({ customer: true }));
vi.mock("./context", () => ({ useProduct: () => ({ context: { brand: { id: "brand", name: "Synthetic Brand", api_base_url: "https://brand.example.test/v1" }, operator: { id: "operator", name: "Original operator" } }, session: scenario.customer ? { kind: "customer", customer: { id: "customer" }, brand: { id: "brand", api_base_url: "https://brand.example.test/v1" }, operator: { id: "operator", name: "Original operator" } } : { kind: "anonymous" } }) }));
const models: Model[] = [
  { id: "selected/model", name: "Selected model", capabilities: ["chat"], status: "active", prices: [{ component: "input", amount_atg: "0.000000000000000001", unit: "token" }] },
  { id: "second-model", name: "Second model", capabilities: ["image"], status: "active", prices: [] },
  { id: "paused-model", name: "Paused model", capabilities: ["image"], status: "disabled", prices: [] },
];
const fixturePool = { id: "fixture-pool", name: "Production pool", description: "Customer-visible pool description" };
const response = (value: unknown) => new Response(JSON.stringify(value), { status: 200 });
function show(component: React.ReactNode, locale: Locale = "zh") { const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } }); return { ...render(<I18nProvider initialLocale={locale}><QueryClientProvider client={cache}>{component}</QueryClientProvider></I18nProvider>), cache }; }
afterEach(() => { cleanup(); vi.unstubAllGlobals(); scenario.customer = true; window.history.replaceState({}, "", "/"); });

it("preserves invitation host and code in campaign links and retains selection through auth", () => {
  const link = new URL(activityShareURL("https://channel.example.test/register?invite=original%2Bcode&source=kol","activity/b")!);
  expect(link.origin).toBe("https://channel.example.test");
  expect(link.pathname).toBe("/login");
  expect(link.searchParams.get("invite")).toBe("original+code");
  expect(link.searchParams.get("next")).toBe("/workspace/buy?campaign_id=activity%2Fb");
  expect(activityShareURL("javascript:alert(1)", "a")).toBeUndefined();
  expect(activityShareURL("https://brand.example.test/register", "a")).toBeUndefined();
});

it("combines capability and availability filters and links to the selected public model", () => {
  show(<ModelCatalog models={models} />);
  fireEvent.change(screen.getByLabelText("按模型能力筛选"), { target: { value: "image" } });
  fireEvent.change(screen.getByLabelText("按可用状态筛选"), { target: { value: "available" } });
  expect(screen.getByText("显示 1 / 3 个模型")).toBeTruthy();
  expect(screen.queryByRole("heading", { name: "Paused model" })).toBeNull();
  expect(screen.getByRole("link", { name: "接入此模型" }).getAttribute("href")).toBe("/workspace/models?model=second-model");
  fireEvent.click(screen.getByRole("button", { name: "清除筛选" }));
  expect(within(screen.getByRole("table")).getAllByRole("rowheader")).toHaveLength(3);
  expect(screen.getByRole("heading", { name: "Paused model" })).toBeTruthy();
});

it("distinguishes text and image cache reads on the public price card and planned price preview", () => {
  const oldLabel = "图片生成、图片编辑 · 缓存读取";
  const price = { label: oldLabel, amount_atg: "1", unit: "token", per: "1000000" };
  show(<ModelCatalog models={[{
    id: "image-model", name: "image-model", capabilities: ["image", "image_edit"], status: "active",
    prices: [
      { component: "input", amount_atg: "0.000000000000000001", unit: "token", per: "1000000", context_tiers: [{ above_input_tokens: 100_000, amount_atg: "2" }] },
      { ...price, component: "cache_text" }, { ...price, component: "cache_image" },
    ],
    upcoming_changes: [{ id: "revision", kind: "price", status: "scheduled", effective_at: "2030-01-01T00:00:00Z",
      prices: [{ component: "cache_image", amount_atg: "2", unit: "token", per: "1000000" }] }],
  }]} />);
  expect(screen.queryByRole("button", { name: "完整价格" })).toBeNull();
  const detail = within(screen.getByRole("table", { name: "模型目录与价格" }));
  expect(detail.getByRole("columnheader", { name: /ATG \/ 百万 Token/ })).toBeTruthy();
  expect(detail.getByLabelText("0.000000000000000001 ATG").textContent).toContain("0.000000000000000001");
  expect(detail.getByText("≤ 100K")).toBeTruthy();
  expect(detail.getByText("> 100K")).toBeTruthy();
  expect(detail.getByRole("columnheader", { name: /输入文本 · 缓存读取/ })).toBeTruthy();
  expect(detail.getByRole("columnheader", { name: /输入图片 · 缓存读取/ })).toBeTruthy();
  fireEvent.click(screen.getByText("计划变更 · 价格"));
  expect(within(document.querySelector("details")!).getByText(/^输入图片 · 缓存读取/)).toBeTruthy();
});

it("shows current rates inline and keeps the other pools available while switching", async () => {
  const experiment = { id: "experiment-pool", name: "Experiment pool", multiplier:"0.18", description: "Early access with separate prices", models:["selected/model","second-model"], capabilities:{"selected/model":["chat"],"second-model":["image_generation"]} };
  const fetch = vi.fn(async (path: string) => response({ items: path.endsWith("/model-pools") ? [{...fixturePool, multiplier:"1.5"}, experiment] : models }));
  vi.stubGlobal("fetch", fetch);
  show(<PublicPoolModelCatalog />);
  const pick = await screen.findByRole("button", { name: experiment.name });
  expect(within(pick).getByText(experiment.description)).toBeTruthy();
  expect(within(pick).getByLabelText("价格倍率 0.18×")).toBeTruthy();
  expect((await screen.findAllByRole("link", { name: "接入此模型" }))[0].getAttribute("href")).toContain("pool_id=fixture-pool");
  expect(fetch.mock.calls).toHaveLength(2);
  fireEvent.click(pick);
  await waitFor(()=>expect(screen.getAllByRole("link", { name: "接入此模型" })[0].getAttribute("href")).toBe(`/workspace/models?model=selected%2Fmodel&pool_id=${experiment.id}`));
  expect(new URLSearchParams(window.location.search).get("pool_id")).toBe(experiment.id);
  expect(window.location.pathname).toBe("/");
  expect(pick.getAttribute("aria-pressed")).toBe("true");
  expect(screen.getByText(fixturePool.description)).toBeTruthy();
  const capability = screen.getByLabelText("跨池筛选能力");
  expect(within(capability).getByRole<HTMLOptionElement>("option", { name: "图像生成" }).value).toBe("image");
  fireEvent.change(capability,{target:{value:"image"}});
  expect(screen.getByRole("heading",{name:"Second model"})).toBeTruthy();
  expect(screen.queryByRole("heading",{name:"Selected model"})).toBeNull();
});

it("does not silently switch to another pool on a stale deep link", async () => {
  window.history.replaceState({}, "", "/models?pool_id=gone");
  const fetch=vi.fn(async()=>response({items:[fixturePool]}));
  vi.stubGlobal("fetch", fetch);
  show(<PublicPoolModelCatalog />);
  expect(await screen.findByText("模型池暂不可用")).toBeTruthy();
  expect(screen.getByRole("button", {name: fixturePool.name}).getAttribute("aria-pressed")).toBe("false");
  expect(fetch.mock.calls).toHaveLength(1);
});

it("keeps separate denominators when the main billing meters differ", () => {
  show(<ModelCatalog models={[{ ...models[0], prices: [
    { component: "input", amount_atg: "1", unit: "token", per: "1000000" },
    { component: "output_image_images", label: "输出图片", amount_atg: "2", unit: "image", per: "1" },
  ] }]} />);
  expect(screen.getByRole("columnheader",{name:/ATG \/ 百万 Token/})).toBeTruthy();
  expect(screen.getByRole("columnheader",{name:/ATG \/ 张/})).toBeTruthy();
  expect(screen.queryByText("ATG / 1,000,000 token")).toBeNull();
});

it("retains a removed selected model rather than substituting another model", () => {
  const view = show(<ConnectionGuide models={models} initialModel="selected/model" />);
  expect(screen.getByRole("link", { name: "打开模型体验" }).getAttribute("href")).toBe("/workspace/playground?model=selected%2Fmodel");
  view.rerender(<QueryClientProvider client={view.cache}><ConnectionGuide models={models.slice(1)} initialModel="selected/model" /></QueryClientProvider>);
  expect(screen.getByText("所选模型已不在当前目录，请明确选择其他模型；系统不会自动替换。")).toBeTruthy();
  expect((screen.getByLabelText("公开模型") as HTMLSelectElement).value).toBe("selected/model");
  expect(screen.getByText(/curl /).textContent).toContain('"model": "selected/model"');
  expect((screen.getByRole("button", { name: "复制代码" }) as HTMLButtonElement).disabled).toBe(true);
});

it("keeps the model Key drawer and selection through an unknown result and exact retry", async () => {
  window.history.replaceState({}, "", "/workspace/models?model=selected%2Fmodel&other=keep");
  const calls: RequestInit[] = [];
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") { calls.push(init); if (calls.length === 1) throw new TypeError("lost connection"); return response({ key: { id: "key", name: "Synthetic app", prefix: "prefix", status: "active", model_ids: ["selected/model"], budget: { limit_atg: null, period: "month", timezone: "UTC", spent_atg: "0", held_atg: "0", overage_atg: "0", window_start: null, window_end: null }, rate_limit_rpm: null, concurrency_limit: null, version: 1, created_at: "2026-10-18T00:00:00Z" }, secret: "synthetic-secret-only" }); }
    if (String(path).endsWith("/model-pools")) return response({ items: [fixturePool] });
    return response({ items: String(path).includes("/me/models?") ? models : [] });
  }));
  const { cache } = show(<CustomerModels />);
  const trigger = await screen.findByRole("button", { name: "为此模型创建 Key" });
  const catalogActions = screen.getAllByRole<HTMLButtonElement>("button", { name: "接入此模型" });
  fireEvent.click(trigger);
  const editor = screen.getByRole("dialog", { name: "创建新的 API Key" });
  fireEvent.change(within(editor).getByLabelText("名称", { exact: true }), { target: { value: "Synthetic app" } });
  fireEvent.click(within(editor).getByRole("button", { name: "创建 Key", exact: true }));
  await screen.findByRole("button", { name: "重试本次操作" });
  expect(catalogActions.every(button => button.disabled)).toBe(true);
  expect(within(editor).getByRole<HTMLButtonElement>("button", { name: "关闭办理面板" }).disabled).toBe(false);

  expect(screen.getByRole("dialog", { name: "创建新的 API Key" })).toBe(editor);
  act(() => { cache.setQueriesData({ queryKey: ["customer-models", `/api/v1/me/models?pool_id=${fixturePool.id}`] }, { items: models.slice(1) }); });
  expect(screen.getByLabelText("名称", { exact: true }).matches(":disabled")).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "重试本次操作" }));
  await screen.findByText("synthetic-secret-only");
  expect(screen.getByRole("link", { name: "已保存密钥，查看接入指南" }).getAttribute("href")).toBe("/workspace/models?key_id=key&model=selected%2Fmodel");
  expect(calls).toHaveLength(2);
  expect(JSON.parse(String(calls[0].body))).toMatchObject({ pool_id: fixturePool.id, model_ids: ["selected/model"] });
  expect(calls[1].body).toBe(calls[0].body);
  expect((calls[1].headers as Headers).get("Idempotency-Key")).toBe((calls[0].headers as Headers).get("Idempotency-Key"));
  expect(new URL(window.location.href).searchParams.get("other")).toBe("keep");
});

it("keeps the linked model in the browser experience without sending a request", async () => {
  window.history.replaceState({}, "", "/workspace/playground?model=selected%2Fmodel&key_id=synthetic-key");
  const fetch = vi.fn(async (path: string) => path === "/api/v1/me/keys"
    ? response({ items: [{ id: "synthetic-key", name: "Synthetic app", prefix: "app", status: "active", model_ids: ["selected/model"] }] })
    : response({ items: models }));
  vi.stubGlobal("fetch", fetch);
  const { cache } = show(<Playground />);
  expect((await screen.findByLabelText("公开模型", { exact: true }) as HTMLSelectElement).value).toBe("selected/model");
  await screen.findByRole("option", { name: "文本对话" });
  fireEvent.change(screen.getByLabelText("能力", { exact: true }), { target: { value: "chat" } });
  act(() => { cache.setQueriesData({ queryKey: ["customer-models", "/api/v1/me/models?key_id=synthetic-key"] }, { items: models.slice(1) }); });
  expect((screen.getByLabelText("公开模型", { exact: true }) as HTMLSelectElement).value).toBe("selected/model");
  await waitFor(() => expect((screen.getByRole("button", { name: "确认计费并发送" }) as HTMLButtonElement).disabled).toBe(true));
  expect(fetch.mock.calls.map(([path]) => path).sort()).toEqual(["/api/v1/me/keys", "/api/v1/me/models?key_id=synthetic-key"]);
});


it("does not invent an output-limit parameter in generated integration code", () => {
  const entry: Model = models[0];
  show(<ConnectionGuide models={[entry]} initialModel={entry.id} />);
  expect(screen.getByText(/curl /).textContent).not.toContain("max_completion_tokens");
  expect(screen.getByText(/curl /).textContent).toContain('"model": "selected/model"');
});

it("finds native protocols from the public catalog and switches to their supported capabilities", async () => {
  const entry: Model = {
    ...models[0],
    capabilities: ["chat", "responses", "speech"],
    native_protocols: {
      chat: ["gemini", "future_protocol"],
      responses: ["anthropic", "gemini"],
      speech: ["elevenlabs"],
    },
  };
  const legacy = { ...models[0], id: "claude-named-legacy" };
  window.history.replaceState({}, "", "/workspace/models?model=selected%2Fmodel");
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL) => response({ items: String(path).endsWith("/model-pools") ? [fixturePool] : String(path).includes("/me/models?") ? [entry, legacy] : [] })));
  show(<CustomerModels />);

  const protocol = await screen.findByRole<HTMLSelectElement>("combobox", { name: "接口协议" });
  const capability = screen.getByRole<HTMLSelectElement>("combobox", { name: "调用能力" });
  expect(Array.from(protocol.options, option => option.value)).toEqual(["openai", "anthropic", "gemini", "elevenlabs"]);
  expect(protocol.value).toBe("openai");
  expect(capability.value).toBe("chat");
  expect(screen.getByText("https://brand.example.test/v1")).toBeTruthy();
  expect(screen.getByText(/curl /).textContent).toContain("/v1/chat/completions");

  fireEvent.change(protocol, { target: { value: "anthropic" } });
  expect(Array.from(capability.options, option => option.value)).toEqual(["responses"]);
  expect(screen.getByText(/curl /).textContent).toContain("https://brand.example.test/v1/messages");

  fireEvent.change(protocol, { target: { value: "gemini" } });
  expect(Array.from(capability.options, option => option.value)).toEqual(["chat", "responses"]);
  expect(screen.getByText("SDK Base URL")).toBeTruthy();
  expect(screen.getByText("https://brand.example.test")).toBeTruthy();
  expect(screen.getByText("Gemini SDK 的 API 版本设为 v1beta。")).toBeTruthy();
  expect(screen.getByText(/curl /).textContent).toContain("/v1beta/models/selected%2Fmodel:generateContent");

  fireEvent.change(protocol, { target: { value: "elevenlabs" } });
  expect(capability.value).toBe("speech");
  expect(screen.getByText(/curl /).textContent).toContain("/v1/text-to-speech/JBFqnCBsd6RMkjVDRZzb");
  fireEvent.click(screen.getByRole("button", { name: "Python" }));
  expect(screen.getByText(/from urllib.request import/).textContent).toContain('with open("audio.mp3", "wb")');

  fireEvent.change(screen.getByRole("combobox", { name: "公开模型" }), { target: { value: legacy.id } });
  expect(protocol.value).toBe("openai");
  expect(protocol.disabled).toBe(true);
  expect(Array.from(protocol.options, option => option.value)).toEqual(["openai"]);
  expect(screen.getByText(/from urllib.request import/).textContent).toContain('"model": "claude-named-legacy"');
});

it("shows standard and both Shanghai weekday rates without a click", () => {
  show(<ModelCatalog models={[{ ...models[0], prices: [
    {component:"input",amount_atg:"302",unit:"token",per:"1000000",workday_windows:[
      {start:"09:00",end:"12:00",amount_atg:"604"}, {start:"14:00",end:"18:00",amount_atg:"604"}
    ]},
  ] }]} />);
  expect(screen.getByText("09:00–12:00")).toBeTruthy();
  expect(screen.getByText("14:00–18:00")).toBeTruthy();
  expect(screen.getByText(/周一至周五按上海时间/)).toBeTruthy();
  expect(screen.getAllByText("604").length).toBe(2);
});
