// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import { I18nProvider } from "@/components/i18n";
import { locales, translate, type Locale } from "@/lib/i18n";
import type { Model, Plan } from "@/lib/contracts";
import { activityShareURL, concessionPreview, percentage, qualificationProgress } from "./customer-discovery";
import { ConnectionGuide, CustomerModels, ModelCatalog, PublicPoolModelCatalog } from "./customer-models";
import { ActivityForm, CustomerActivities } from "./customer-activities";
import { CustomerReferrals } from "./customer-referrals";
import { PlansPage, purchaseURL } from "./public";
import { Playground } from "./playground";

const scenario = vi.hoisted(() => ({ customer: true }));
vi.mock("./context", () => ({ useProduct: () => ({ context: { brand: { id: "brand", name: "Synthetic Brand", api_base_url: "https://brand.example.test/v1" }, operator: { id: "operator", name: "Original operator" } }, session: scenario.customer ? { kind: "customer", customer: { id: "customer" }, brand: { id: "brand", api_base_url: "https://brand.example.test/v1" }, operator: { id: "operator", name: "Original operator" } } : { kind: "anonymous" } }) }));
const models: Model[] = [
  { id: "selected/model", name: "Selected model", capabilities: ["chat"], status: "active", prices: [{ component: "input", amount_atg: "0.000000000000000001", unit: "token" }] },
  { id: "second-model", name: "Second model", capabilities: ["image"], status: "active", prices: [] },
  { id: "paused-model", name: "Paused model", capabilities: ["image"], status: "disabled", prices: [] },
];
const fixturePool = { id: "fixture-pool", name: "Production pool", description: "Customer-visible pool description" };
const plan: Plan = { id: "plan-one", name: "Synthetic plan", price_money: "10", purchase_atg: "100", gift_atg: "20", validity: "month", auto_renew_available: false, status: "active", version: 1 };
const referral = { invite_code: "ORIG01", invite_url: "https://brand.example.test/register?invite=ORIG01", direct_count: 3, indirect_count: 1, qualified: true, function_status: "active", confirmed_money: "10", pending_money: "2", threshold_money: "10", direct_rate: "0.3", indirect_rate: "0.1" };
const page = { title: "", description: "", items: [], columns: [], operations: [], row_operations: [] };
const response = (value: unknown) => new Response(JSON.stringify(value), { status: 200 });
function show(component: React.ReactNode, locale: Locale = "zh") { const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } }); return { ...render(<I18nProvider initialLocale={locale}><QueryClientProvider client={cache}>{component}</QueryClientProvider></I18nProvider>), cache }; }
afterEach(() => { cleanup(); vi.unstubAllGlobals(); scenario.customer = true; window.history.replaceState({}, "", "/"); });

it("previews concession and remaining commission with exact decimals and backend ATG truncation", () => {
  expect(concessionPreview("100", "20", "10", "0.3")).toEqual({ base: "120", gift: "12", total: "132", remainingPoints: "20", rate: "0.1" });
  expect(concessionPreview("9007199254740993", "0.000000000000000001", "10", "0.3")?.gift).toBe("900719925474099.3");
  expect(concessionPreview("0.000000000000000001", "0", "33.3333333333333333", "0.5")).toEqual({ base: "0.000000000000000001", gift: "0", total: "0.000000000000000001", remainingPoints: "16.6666666666666667", rate: "0.333333333333333333" });
  for (const points of ["0", "31", "1e1", "10.00000000000000001", "01", ""]) expect(concessionPreview("100", "20", points, "0.3")).toBeUndefined();
  expect(percentage("0.123456789012345678")).toBe("12.3456789012345678");
  expect(percentage("12.3456789012345678", true)).toBe("0.123456789012345678");
  expect(qualificationProgress("1", "1.000000000000000001").remaining).toBe("0.000000000000000001");
});

it("preserves invitation host and code in campaign links and retains selection through auth", () => {
  const link = new URL(activityShareURL("https://channel.example.test/register?invite=original%2Bcode&source=kol", "plan/a", "activity/b")!);
  expect(link.origin).toBe("https://channel.example.test");
  expect(link.pathname).toBe("/plans");
  expect(Object.fromEntries(link.searchParams)).toEqual({ invite: "original+code", source: "kol", plan: "plan/a", kol_activity: "activity/b" });
  expect(activityShareURL("javascript:alert(1)", "p", "a")).toBeUndefined();
  expect(activityShareURL("https://brand.example.test/register", "p", "a")).toBeUndefined();
  const guest = new URL(purchaseURL("plan/a", false, { plan: "plan/a", activity: "activity/b", invite: "original+code" }), "https://channel.example.test");
  expect(guest.pathname).toBe("/register");
  expect(guest.searchParams.get("invite")).toBe("original+code");
  expect(guest.searchParams.get("next")).toBe("/workspace/plans?plan=plan%2Fa&kol_activity=activity%2Fb");
  expect(purchaseURL("other", true, { plan: "plan/a", activity: "activity/b" })).toBe("/workspace/plans?plan=other");
});

it("combines capability and availability filters and links to the selected public model", () => {
  show(<ModelCatalog models={models} />);
  fireEvent.change(screen.getByLabelText("按模型能力筛选"), { target: { value: "image" } });
  fireEvent.change(screen.getByLabelText("按可用状态筛选"), { target: { value: "available" } });
  expect(screen.getByText("显示 1 / 3 个模型")).toBeTruthy();
  expect(screen.queryByRole("heading", { name: "Paused model" })).toBeNull();
  expect(screen.getByRole("link", { name: "接入此模型" }).getAttribute("href")).toBe("/workspace/models?model=second-model");
  fireEvent.click(screen.getByRole("button", { name: "清除筛选" }));
  expect(screen.getAllByRole("listitem")).toHaveLength(3);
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
  const full = screen.getByRole("button", { name: "完整价格" });
  expect(full.getAttribute("aria-expanded")).toBe("false");
  expect(screen.getByText("(基础单价)")).toBeTruthy();
  expect(within(full.parentElement!).getByText("/ 1,000,000 token")).toBeTruthy();
  expect(screen.queryByText(/^图片生成、图片编辑 · 输入文本 · 缓存读取/)).toBeNull();
  fireEvent.click(full);
  const detail = within(document.getElementById(full.getAttribute("aria-controls")!)!);
  expect(detail.getByLabelText("0.000000000000000001 ATG").textContent).toContain("0.000000000000000001");
  expect(detail.getByText("超过 100,000 输入 Token")).toBeTruthy();
  expect(screen.getByText(/^图片生成、图片编辑 · 输入文本 · 缓存读取/)).toBeTruthy();
  expect(screen.getByText(/^图片生成、图片编辑 · 输入图片 · 缓存读取/)).toBeTruthy();
  fireEvent.click(screen.getByText("计划变更 · 价格"));
  expect(screen.getByText(/^输入图片 · 缓存读取/)).toBeTruthy();
});

it("lets customers compare public pool descriptions before loading a scoped catalog", async () => {
  const experiment = { id: "experiment-pool", name: "Experiment pool", description: "Early access with separate prices" };
  const fetch = vi.fn(async (path: string) => response({ items: path.endsWith("/model-pools") ? [fixturePool, experiment] : models }));
  vi.stubGlobal("fetch", fetch);
  show(<PublicPoolModelCatalog />);
  const pick = await screen.findByRole("button", { name: experiment.name });
  expect(screen.getByText(fixturePool.description)).toBeTruthy();
  expect(screen.getByText(experiment.description)).toBeTruthy();
  expect(fetch.mock.calls.map(([path]) => path)).toEqual(["/api/v1/public/model-pools"]);
  fireEvent.click(pick);
  const link = (await screen.findAllByRole("link", { name: "接入此模型" }))[0];
  expect(link.getAttribute("href")).toBe(`/workspace/models?model=selected%2Fmodel&pool_id=${experiment.id}`);
  expect(new URLSearchParams(window.location.search).get("pool_id")).toBe(experiment.id);
  expect(screen.queryByText(fixturePool.description)).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "切换模型池" }));
  expect(screen.getByText(fixturePool.description)).toBeTruthy();
});

it("keeps separate denominators when the main billing meters differ", () => {
  show(<ModelCatalog models={[{ ...models[0], prices: [
    { component: "input", amount_atg: "1", unit: "token", per: "1000000" },
    { component: "output_image_images", label: "输出图片", amount_atg: "2", unit: "image", per: "1" },
  ] }]} />);
  expect(screen.getByText("/ 1,000,000 token")).toBeTruthy();
  expect(screen.getByText("/ 1 图像")).toBeTruthy();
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
  expect(within(editor).getByRole<HTMLButtonElement>("button", { name: "关闭办理面板" }).disabled).toBe(true);
  fireEvent.keyDown(document, { key: "Escape" });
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

it("updates the campaign preview and retries original terms after an unknown publication", async () => {
  const calls: RequestInit[] = [], published = vi.fn();
  vi.stubGlobal("fetch", vi.fn(async (_path: RequestInfo | URL, init?: RequestInit) => { calls.push(init!); if (calls.length === 1) throw new TypeError("lost connection"); return response({ id: "original-campaign", status: "published" }); }));
  show(<ActivityForm item={null} plans={[plan]} maximum="0.3" close={vi.fn()} published={published} drawerReturnFocus={() => null} />);
  expect(screen.queryByLabelText("活动赠送预算 ATG", { exact: true })).toBeNull();
  fireEvent.change(screen.getByLabelText("本人让利百分点", { exact: true }), { target: { value: "10" } });
  const preview = screen.getByLabelText("活动效果预览");
  expect(preview.textContent).toContain("120 ATG");
  expect(preview.textContent).toContain("+12 ATG");
  expect(preview.textContent).toContain("20%");
  fireEvent.click(screen.getByLabelText("我确认活动让利、期限和使用上限，发布后仅对有效直属受邀客户生效。"));
  fireEvent.click(screen.getByRole("button", { name: "确认发布活动" }));
  await screen.findByRole("button", { name: "重试原活动发布" });
  expect(screen.getByLabelText("本人让利百分点", { exact: true }).matches(":disabled")).toBe(true);
  expect((screen.getByRole("button", { name: "取消编辑" }) as HTMLButtonElement).disabled).toBe(true);
  fireEvent.keyDown(document, { key: "Escape" });
  expect(screen.getByRole("dialog", { name: "创建推广活动" }).className).toContain("right-0");
  fireEvent.click(screen.getByRole("button", { name: "重试原活动发布" }));
  await waitFor(() => expect(published).toHaveBeenCalledWith("original-campaign", "plan-one"));
  expect(JSON.parse(String(calls[0].body)).configuration).toMatchObject({ concession_rate: "0.1", package_id: "plan-one" });
  expect(calls[1].body).toBe(calls[0].body);
  expect((calls[1].headers as Headers).get("Idempotency-Key")).toBe((calls[0].headers as Headers).get("Idempotency-Key"));
});

it("provides a share link after publication without changing the original invitation", async () => {
  vi.stubGlobal("fetch", vi.fn(async (path: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") return response({ id: "new-campaign", status: "published", version: 1 });
    if (String(path).endsWith("/referrals")) return response(referral);
    if (String(path).endsWith("/catalog")) return response({ items: [plan] });
    return response(page);
  }));
  show(<CustomerActivities />);
  fireEvent.click(await screen.findByRole("button", { name: "创建推广活动" }));
  expect(screen.getByRole("dialog", { name: "创建推广活动" }).className).toContain("right-0");
  fireEvent.change(screen.getByLabelText("本人让利百分点", { exact: true }), { target: { value: "10" } });
  fireEvent.click(screen.getByLabelText("我确认活动让利、期限和使用上限，发布后仅对有效直属受邀客户生效。"));
  fireEvent.click(screen.getByRole("button", { name: "确认发布活动" }));
  await screen.findByText("活动已发布，可以分享给直属受邀客户。");
  expect(screen.getByText("https://brand.example.test/plans?invite=ORIG01&plan=plan-one&kol_activity=new-campaign")).toBeTruthy();
  expect(screen.getByRole("button", { name: "复制活动链接" })).toBeTruthy();
});

it("shows precise ordinary-user qualification progress without fetching the KOL wallet", async () => {
  const fetch = vi.fn(async () => response({ ...referral, qualified: false, confirmed_money: "9.999999999999999999", pending_money: "100" }));
  vi.stubGlobal("fetch", fetch);
  show(<CustomerReferrals />);
  await screen.findByRole("progressbar", { name: "KOL 资格进度" });
  expect(screen.getByLabelText("0.000000000000000001 USD")).toBeTruthy();
  expect(screen.queryByRole("heading", { name: "佣金钱包" })).toBeNull();
  expect(screen.queryByRole("link", { name: "佣金明细" })).toBeNull();
  expect(fetch).toHaveBeenCalledTimes(1);
});

it("loads the invited operator's plans and carries the campaign into registration and login", async () => {
  scenario.customer = false;
  window.history.replaceState({}, "", "/plans?plan=plan-one&kol_activity=campaign-one&invite=ORIG01");
  const fetch = vi.fn(async (path: RequestInfo | URL) => String(path).includes("/context") ? response({ brand: { id: "brand", name: "Synthetic Brand", api_base_url: "https://brand.example.test/v1", theme: {} }, operator: { id: "invited-operator", name: "Invited operator", kind: "channel", brand_id: "brand" }, theme: {}, availability: [], payment_methods: [], invitation: { code: "ORIG01", status: "valid" } }) : response({ items: [plan] }));
  vi.stubGlobal("fetch", fetch);
  show(<PlansPage />);
  const link = await screen.findByRole("link", { name: "继续，核实活动资格" });
  expect(fetch.mock.calls.some(([path]) => String(path) === "/api/v1/public/plans?invite_code=ORIG01")).toBe(true);
  expect(link.getAttribute("href")).toBe("/register?next=%2Fworkspace%2Fplans%3Fplan%3Dplan-one%26kol_activity%3Dcampaign-one&invite=ORIG01");
  expect(screen.getByRole("link", { name: "已有账号，登录核实活动" }).getAttribute("href")).toBe("/login?next=%2Fworkspace%2Fplans%3Fplan%3Dplan-one%26kol_activity%3Dcampaign-one");
  await screen.findAllByText("Invited operator");
});

it("keeps disabled plans out of the public catalog and explains a stale purchase link", async () => {
  scenario.customer = false;
  window.history.replaceState({}, "", "/plans?plan=outdated-plan");
  vi.stubGlobal("fetch", vi.fn(async () => response({ items: [plan, { ...plan, id: "outdated-plan", name: "旧额度套餐", status: "disabled" }] })));
  show(<PlansPage />);
  await screen.findByRole("heading", { name: plan.name });
  expect(screen.queryByRole("heading", { name: "旧额度套餐" })).toBeNull();
  expect(screen.getAllByRole("link", { name: "选择套餐，核对成交条款" })).toHaveLength(1);
  expect(screen.getByText("链接中的套餐当前不可购买，请选择目录中的可用套餐。")).toBeTruthy();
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


it.each(locales)("localizes the live campaign preview in %s while preserving authored names and precise terms", locale => {
  show(<ActivityForm item={null} plans={[plan]} maximum="0.3" close={vi.fn()} />, locale);
  const points = screen.getByLabelText(translate(locale, "本人让利百分点"), { exact: true });
  fireEvent.change(points, { target: { value: "10.0000000000000001" } });
  const preview = screen.getByLabelText(translate(locale, "活动效果预览"));
  expect(preview.textContent).toContain("Synthetic plan");
  expect(within(preview).getByText(translate(locale, "本人剩余直接佣金比例"))).toBeTruthy();
  expect((points as HTMLInputElement).value).toBe("10.0000000000000001");
  expect(preview.textContent).toContain(locale === "ru" ? "19,9999999999999999%" : "19.9999999999999999%");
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
