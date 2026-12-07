import { expect, test, type Page } from "@playwright/test";

const brand = { id: "brand-customer", name: "山海模型", api_base_url: "https://api.shanhai.example/v1", theme: {} };
const operator = { id: "customer-operator", name: "山海经营方", kind: "oem", brand_id: brand.id };
const amount = "10.000000000000000001";
const plan = { id: "plan-one", name: "通用套餐", price_money: amount, purchase_atg: "20", gift_atg: "2", validity: "month", auto_renew_available: true, status: "active", version: 1 };
const quote = { id: "quote-one", plan_id: plan.id, plan_name: plan.name, operator_name: operator.name, amount_money: amount, purchase_atg: "20", plan_gift_atg: "2", operator_gift_atg: "0", kol_gift_atg: "0", total_atg: "22", validity: "month", terms_version: "terms-one", expires_at: "2099-10-18T00:00:00Z", warnings: [] };
const order = { id: "order-one", status: "fulfilled", kind: "package", operator_name: operator.name, amount_money: amount, paid_money: amount, plan_name: plan.name, created_at: "2026-10-18T00:00:00Z", delivered_at: "2026-10-18T00:01:00Z" };
const speechCharge = "0.000000000000000001";
const speechModel = { id: "public-speech", name: "公开语音模型", capabilities: ["speech"], status: "active", prices: [{ component: "characters", amount_atg: speechCharge, unit: "character" }] };
const experienceKey = {
  id: "8f26b046-e31f-4b13-b9b9-6ec8d6db0963",
  name: "语音应用",
  prefix: "th_lab_speech",
  status: "active",
  model_ids: [speechModel.id],
  budget: { limit_atg: "5", period: "lifetime", timezone: "UTC", spent_atg: "0", held_atg: "0", overage_atg: "0", window_start: null, window_end: null },
  rate_limit_rpm: null,
  concurrency_limit: null,
  version: 1,
  created_at: "2026-10-18T00:00:00Z",
};
const speechInput = "你好，欢迎使用模型。";

async function customerAPI(page: Page) {
  await page.route("**/api/v1/**", async route => {
    const path = new URL(route.request().url()).pathname;
    let data: unknown = { items: [] };
    if (path === "/api/v1/public/context") data = { brand, operator, theme: {}, availability: [], payment_methods: [{ id: "bank", name: "银行转账", kind: "offline", status: "ready" }] };
    else if (path === "/api/v1/auth/me") data = { kind: "customer", customer: { id: "customer-one", display_name: "林同学", email: "lin@example.test" }, brand, operator, csrf_token: "csrf_customer_test" };
    else if (path === "/api/v1/me/credits") data = { customer_atg: { available: "20", held: "0", purchased_remaining: "20", gift_remaining: "0" }, money_balance: { available: amount, held: "0" }, commission_money: { available: "100", held: "0", frozen: "50", recovery_due: "0" }, qualification: { confirmed_money: "0", pending_money: "0", threshold_money: "100", qualified_at: null, function_status: "normal" } };
    else if (path === "/api/v1/me/model-pools") data = { items: [{ id: "00000000-0000-0000-0000-000000000001", name: "语音池" }] };
    else if (path === "/api/v1/me/plans/catalog") data = { items: [plan, { ...plan, id: "plan-two", name: "另一个套餐" }] };
    else if (path === "/api/v1/public/plans") data = { items: [plan] };
    else if (path === "/api/v1/me/orders/quotes") data = quote;
    else if (path === "/api/v1/me/orders/order-one") data = order;
    await route.fulfill({ json: data });
  });
}

async function speechExperienceAPI(page: Page, keys = [experienceKey]) {
  await customerAPI(page);
  await page.route(url => url.pathname === "/api/v1/me/models", route => {
    const keyID = new URL(route.request().url()).searchParams.get("key_id");
    return route.fulfill({ json: { items: keyID === experienceKey.id ? [speechModel] : [] } });
  });
  await page.route("**/api/v1/me/keys", route => route.fulfill({ json: { items: keys } }));
}

async function fillSpeechInput(page: Page) {
  await page.getByRole("combobox", { name: "公开模型", exact: true }).selectOption(speechModel.id);
  await page.getByRole("combobox", { name: "能力", exact: true }).selectOption("speech");
  await page.getByLabel("合成语音文本").fill(speechInput);
}

test("custom amount validates currency units and uses the confirmed quote", async ({ page }) => {
  await customerAPI(page);
  const custom = { id: "custom", name: "任意金额", arbitrary_amount: true, gift_atg: "0", validity: "unlimited", auto_renew_available: false, status: "active", version: 1 };
  await page.route("**/api/v1/public/context", route => route.fulfill({ json: {
    brand, operator, theme: {}, availability: [],
    monetary: { currency: "USD", atg_per_unit: "2.5", status: "locked", version: 1 },
    payment_methods: [{ id: "bank", name: "银行转账", kind: "offline", status: "ready" }],
  } }));
  await page.route("**/api/v1/me/plans/catalog", route => route.fulfill({ json: { items: [custom, plan] } }));
  await page.route("**/api/v1/me/orders/quotes", async route => {
    expect(route.request().postDataJSON()).toEqual({ plan_id: "custom", amount_money: "3.25" });
    await route.fulfill({ json: {
      ...quote, id: "quote-custom", plan_id: custom.id, plan_name: custom.name, validity: custom.validity,
      arbitrary_amount: true, amount_money: "3.25", purchase_atg: "8.125", total_atg: "8.125", plan_gift_atg: "0",
    } });
  });
  await page.route("**/api/v1/me/orders", async route => {
    expect(route.request().postDataJSON()).toEqual({
      quote_id: "quote-custom", terms_version: quote.terms_version,
      funding: { money_balance: "3.25", commission_money: "0" }, auto_renew: false, allow_commission: false,
    });
    await route.fulfill({ json: { ...order, amount_money: "3.25", paid_money: "3.25", plan_name: custom.name } });
  });
  await page.goto("/workspace/plans?plan=custom");
  await expect(page.getByRole("heading", { name: "任意金额", exact: true })).toBeVisible();
  const field = page.getByLabel(/^购买金额/);
  const review = page.getByRole("button", { name: "继续，核对成交条款" });
  await expect(review).toBeDisabled();
  await field.fill("3.251");
  await expect(review).toBeDisabled();
  await field.fill("3.25");
  await expect(page.getByLabel("8.125 ATG", { exact: true })).toBeVisible();
  await expect(page.getByRole("combobox", { name: "经营方套餐活动" })).toHaveCount(0);
  await review.click();
  await expect(page.getByLabel("授权到期自动续费")).toHaveCount(0);
  await page.getByLabel("我确认本次价格", { exact: false }).check();
  await page.getByRole("button", { name: "确认购买并核实到账" }).click();
  await expect(page.getByText("服务额度已到账，可以开始使用。")).toBeVisible();
});

for (const navigationMode of ["native", "fallback"] as const) test(`unknown checkout locks the plan, logout and browser Back, then recovers the original order (${navigationMode})`, async ({ page }) => {
  await customerAPI(page);
  await page.addInitScript(mode => {
    if (mode === "fallback") Object.defineProperty(window, "navigation", { value: undefined, configurable: true });
    const navigation = (window as Window & { navigation?: EventTarget }).navigation;
    const recordBack = () => { const root = document.documentElement; root.dataset.customerBackAttempts = String(Number(root.dataset.customerBackAttempts || "0") + 1); };
    if (navigation) navigation.addEventListener("navigate", raw => { if ((raw as Event & { navigationType?: string }).navigationType === "traverse") recordBack(); });
    else window.addEventListener("popstate", recordBack, true);
  }, navigationMode);
  let logoutAttempts = 0;
  await page.route("**/api/v1/auth/logout", async route => { logoutAttempts++; await route.fulfill({ json: { id: "session-one", status: "logged_out" } }); });
  const attempts: { key: string; body: string | null }[] = [];
  await page.route("**/api/v1/me/orders", async route => {
    if (route.request().method() === "GET") return route.fulfill({ json: { items: [order] } });
    attempts.push({ key: route.request().headers()["idempotency-key"], body: route.request().postData() });
    if (attempts.length === 1) return route.abort("connectionreset");
    return route.fulfill({ json: order });
  });
  await page.goto("/plans");
  const choosePlan = page.getByRole("link", { name: "选择套餐，核对成交条款" });
  await expect(choosePlan).toHaveAttribute("href", "/workspace/plans?plan=plan-one");
  await choosePlan.click();
  await expect(page).toHaveURL(/\/workspace\/plans\?plan=plan-one$/);
  await page.getByRole("button", { name: "继续，核对成交条款" }).click();
  await expect(page.getByLabel("本次使用 结算币种 支付余额")).toHaveValue(amount);
  await expect(page.getByLabel("使用可用佣金补足", { exact: false })).not.toBeChecked();
  await expect(page.getByLabel("授权到期自动续费")).not.toBeChecked();
  await page.getByLabel("我确认本次价格", { exact: false }).check();
  await page.getByRole("button", { name: "确认购买并核实到账" }).click();
  await expect(page.getByRole("button", { name: "重试原订单操作" })).toBeVisible();
  await expect(page.getByRole("button", { name: "选择此套餐" })).toBeDisabled();
  await expect(page.getByRole("button", { name: "返回调整活动或重新报价" })).toBeDisabled();
  await page.getByRole("button", { name: "退出", exact: true }).click();
  await expect(page.getByText("本次操作正在处理或结果待核实，请先完成原操作核实，再离开此页。")).toBeVisible();
  await expect(page).toHaveURL(/\/workspace\/plans\?plan=plan-one$/);
  expect(logoutAttempts).toBe(0);
  await page.getByRole("navigation", { name: "工作台", exact: true }).getByRole("link", { name: "API Key", exact: true }).click();
  await expect(page).toHaveURL(/\/workspace\/plans\?plan=plan-one$/);
  await page.evaluate(() => window.history.back());
  await expect(page.locator("html")).toHaveAttribute("data-customer-back-attempts", "1");
  await expect(page).toHaveURL(/\/workspace\/plans\?plan=plan-one$/);
  await expect(page.getByRole("button", { name: "重试原订单操作" })).toBeVisible();
  await page.getByRole("button", { name: "重试原订单操作" }).click();
  await expect(page.getByText("服务额度已到账，可以开始使用。")).toBeVisible();
  expect(attempts).toHaveLength(2);
  expect(attempts[1]).toEqual(attempts[0]);
  expect(logoutAttempts).toBe(0);
  expect(JSON.parse(attempts[0].body || "{}")).toEqual({ quote_id: "quote-one", terms_version: "terms-one", funding: { money_balance: amount, commission_money: "0" }, auto_renew: false, allow_commission: false });
  await page.getByRole("link", { name: "创建或管理 Key" }).click();
  await expect(page).toHaveURL(/\/workspace\/keys$/);
});

test("overview puts API Key management before model integration and usage", async ({ page }) => {
  await customerAPI(page);
  await page.goto("/workspace", { waitUntil: "domcontentloaded" });
  const actions = page.getByRole("main").getByRole("link", { name: /^(创建 API Key|选择模型并接入|查看用量账单)/ });
  await expect(actions).toHaveText([/^创建 API Key/, /^选择模型并接入/, /^查看用量账单/]);
});

test("playground without an active Key directs the customer to Key management", async ({ page }) => {
  await speechExperienceAPI(page, [{ ...experienceKey, status: "disabled" }]);
  await page.goto("/workspace/playground", { waitUntil: "domcontentloaded" });
  await expect(page.getByText("没有可用的 API Key。请创建或启用一个 Key 后再体验。")).toBeVisible();
  await expect(page.getByRole("combobox", { name: "API Key", exact: true })).toBeDisabled();
  await expect(page.getByRole("button", { name: "确认计费并发送" })).toBeDisabled();
  await page.getByRole("link", { name: "管理 API Key", exact: true }).click();
  await expect(page).toHaveURL(/\/workspace\/keys$/);
});

test("speech experience sends the explicit Key and spoken text and links to the same usage record", async ({ page }) => {
  const excludedKey = { ...experienceKey, id: "6aa52782-dc45-4c68-88b6-7f00bb53f127", name: "仅允许文本", model_ids: ["public-chat"] };
  await speechExperienceAPI(page, [excludedKey, experienceKey]);
  const requests: { key: string; body: unknown }[] = [];
  const result = { request_id: "speech-request", status: "completed", charged_atg: speechCharge, media_kind: "audio", result_url: "/api/v1/me/requests/speech-request/result", result_expires_at: "2099-10-18T01:00:00Z" };
  await page.route("**/api/v1/me/playground", async route => {
    requests.push({ key: route.request().headers()["idempotency-key"], body: route.request().postDataJSON() });
    await route.fulfill({ json: result });
  });
  await page.route("**/api/v1/me/requests/speech-request", route => route.fulfill({ json: {
    ...result, id: result.request_id, model_id: speechModel.id, key_name: experienceKey.name, source: "playground", held_atg: "0", created_at: "2026-10-18T00:00:00Z",
  } }));
  await page.goto("/workspace/playground", { waitUntil: "domcontentloaded" });
  const key = page.getByRole("combobox", { name: "API Key", exact: true });
  const send = page.getByRole("button", { name: "确认计费并发送" });
  await expect(key).toHaveValue("");
  await key.selectOption(excludedKey.id);
  await expect(page.getByText("这个 Key 暂无可用模型。请核对模型范围或选择其他 Key。")).toBeVisible();
  await expect(send).toBeDisabled();
  await key.selectOption(experienceKey.id);
  await fillSpeechInput(page);
  await send.click();
  await expect(page.getByText("本次实际扣费")).toBeVisible();
  await expect(page.getByLabel(`${speechCharge} ATG`, { exact: true }).first()).toBeVisible();
  await expect(page.getByText(`使用 Key · ${experienceKey.name}`)).toBeVisible();
  await expect(page.getByRole("link", { name: "核对费用与任务状态" })).toHaveAttribute("href", "/workspace/requests?record=speech-request");
  expect(requests).toHaveLength(1);
  expect(requests[0].body).toEqual({ key_id: experienceKey.id, model: speechModel.id, capability: "speech", input: speechInput });
  expect(requests[0].key).toMatch(/^[0-9a-f-]{36}$/);
});

test("playground permits navigation during submission and checks the original request without another POST", async ({ page }) => {
  await speechExperienceAPI(page);
  const submits: string[] = [];
  const lookups: { method: string; key: string | null; idempotency: string | null }[] = [];
  let releasePost = () => {};
  const delayedPost = new Promise<void>(resolve => { releasePost = () => resolve(); });
  let admitted = false;
  const result = { request_id: "pending-speech", status: "executing", charged_atg: "0" };
  const usage = {
    id: result.request_id, model_id: speechModel.id, key_name: experienceKey.name, source: "playground",
    status: result.status, charged_atg: "0", held_atg: speechCharge, created_at: "2026-10-18T00:00:00Z",
  };
  await page.route("**/api/v1/me/playground", async route => {
    submits.push(route.request().headers()["idempotency-key"]);
    await delayedPost;
    await route.abort("connectionreset");
  });
  await page.route(url => url.pathname === "/api/v1/me/playground/request", route => {
    const { searchParams } = new URL(route.request().url());
    lookups.push({ method: route.request().method(), key: searchParams.get("key_id"), idempotency: searchParams.get("idempotency_key") });
    return admitted ? route.fulfill({ json: result }) : route.fulfill({
      status: 404, json: { error: { code: "not_found", message: "原请求尚未找到", request_id: "lookup-trace", retryable: false } },
    });
  });
  await page.route("**/api/v1/me/requests/pending-speech", route => route.fulfill({ json: usage }));
  await page.route(url => url.pathname === "/api/v1/me/requests", route => {
    const { searchParams } = new URL(route.request().url());
    if (searchParams.get("cursor") === "page-two") {
      const prior = Array.from({ length: 12 }, (_, index) => ({ ...usage, id: `completed-${index}`, status: "completed", held_atg: "0" }));
      return route.fulfill({ json: { items: [...prior, usage] } });
    }
    return route.fulfill({ json: { items: [usage], next_cursor: searchParams.has("q") ? "page-two" : "" } });
  });
  try {
    await page.goto("/workspace/playground", { waitUntil: "domcontentloaded" });
    await page.getByRole("combobox", { name: "API Key", exact: true }).selectOption(experienceKey.id);
    await fillSpeechInput(page);
    await page.getByRole("button", { name: "确认计费并发送" }).click();
    await expect.poll(() => submits.length).toBe(1);
    await page.getByRole("navigation", { name: "工作台", exact: true }).getByRole("link", { name: "API Key", exact: true }).click();
    await expect(page).toHaveURL(/\/workspace\/keys$/);
    releasePost();
    await page.goBack({ waitUntil: "domcontentloaded" });
    await expect(page).toHaveURL(url => url.pathname === "/workspace/playground" &&
      url.searchParams.get("key_id") === experienceKey.id && url.searchParams.get("model") === speechModel.id);
    await expect(page.getByText("暂未查到原请求，受理结果仍待核实。请稍后再查。")).toBeVisible();
    const check = page.getByRole("button", { name: "核实原请求", exact: true });
    await expect(check).toBeEnabled();
    admitted = true;
    await check.click();
    await expect(page.getByText("目前已扣费（仍在处理中）")).toBeVisible();
    await page.getByRole("link", { name: "核对费用与任务状态" }).click();
    await expect(page).toHaveURL(/\/workspace\/requests\?record=pending-speech$/);
    const drawer = page.getByRole("dialog", { name: "本次请求如何计费" });
    await expect(drawer).toBeVisible();
    await expect(drawer.getByRole("heading", { name: "本次请求如何计费" })).toBeFocused();
    await expect(drawer.getByRole("button", { name: /取消原请求/ })).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(drawer).toHaveCount(0);
    await expect(page).toHaveURL(/\/workspace\/requests$/);

    const search = page.getByRole("searchbox", { name: "搜索明细" });
    await search.fill(speechModel.id);
    await page.getByRole("button", { name: "查询", exact: true }).click();
    await page.getByRole("button", { name: "下一页" }).click();
    await expect(page.getByText("第 2 页")).toBeVisible();
    const detail = page.getByRole("button", { name: "费用明细与结果" }).last();
    await detail.scrollIntoViewIfNeeded();
    const scroll = await page.evaluate(() => window.scrollY);
    expect(scroll).toBeGreaterThan(0);
    await detail.click();
    await expect(page).toHaveURL(/\/workspace\/requests\?record=pending-speech$/);
    await expect(drawer.getByRole("heading", { name: "本次请求如何计费" })).toBeFocused();
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(scroll);
    await drawer.getByRole("button", { name: "收起详情" }).click();
    await expect(detail).toBeFocused();
    await expect(search).toHaveValue(speechModel.id);
    await expect(page.getByText("第 2 页")).toBeVisible();
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(scroll);
    expect(submits).toHaveLength(1);
    expect(lookups).toEqual([
      { method: "GET", key: experienceKey.id, idempotency: submits[0] },
      { method: "GET", key: experienceKey.id, idempotency: submits[0] },
    ]);
  } finally {
    releasePost();
  }
});

for (const permission of ["granted", "denied"] as const) {
  test(permission === "granted" ? "copies an API key after an asynchronous reveal using the browser clipboard" : "offers manual API key copying after the browser denies clipboard access", async ({ page, context }) => {
    await speechExperienceAPI(page);
    const revealPath = `/api/v1/me/keys/${experienceKey.id}/secret`;
    const secret = "th_browser_clipboard_fixture";
    let reveals = 0;
    let release!: () => void;
    const waitForServer = new Promise<void>(resolve => { release = resolve; });
    await page.route(url => url.pathname === revealPath, async route => {
      expect(route.request().method()).toBe("GET");
      reveals++;
      await waitForServer;
      await route.fulfill({ json: { secret } });
    });
    await page.goto("/workspace/keys");
    const origin = new URL(page.url()).origin;
    // Chromium denies permissions omitted from this origin override.
    await context.grantPermissions(permission === "granted" ? ["clipboard-read", "clipboard-write"] : [], { origin });
    await expect.poll(() => page.evaluate(async () =>
      (await navigator.permissions.query({ name: "clipboard-write" as PermissionName })).state)).toBe(permission);

    const copy = page.getByRole("button", { name: "复制密钥", exact: true });
    const manual = page.getByRole("textbox", { name: "复制密钥", exact: true });
    try {
      const revealed = page.waitForRequest(request => new URL(request.url()).pathname === revealPath);
      await copy.click();
      await revealed;
      await expect(copy).toBeDisabled();
      release();
      if (permission === "granted") {
        await expect(copy.locator("svg.lucide-check")).toBeVisible();
        expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(secret);
        await expect(manual).toHaveCount(0);
      } else {
        await expect(manual).toHaveValue(secret);
        await expect(copy.locator("svg.lucide-check")).toHaveCount(0);
        await manual.focus();
        expect(await manual.evaluate((input: HTMLInputElement) => [input.selectionStart, input.selectionEnd])).toEqual([0, secret.length]);
        await page.getByRole("button", { name: "关闭", exact: true }).click();
        await expect(manual).toHaveCount(0);
      }
      expect(reveals).toBe(1);
    } finally {
      release();
    }
  });
}
