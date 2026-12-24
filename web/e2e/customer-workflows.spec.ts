import { expect, test, type Page } from "@playwright/test";

const brand = { id: "brand-customer", name: "山海模型", api_base_url: "https://api.shanhai.example/v1", theme: {} };
const operator = { id: "customer-operator", name: "山海经营方", kind: "oem", brand_id: brand.id };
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
    if (path === "/api/v1/public/context") data = { brand, operator, theme: {}, availability: [], payment_methods: [] };
    else if (path === "/api/v1/auth/me") data = { kind: "customer", customer: { id: "customer-one", display_name: "林同学", email: "lin@example.test" }, brand, operator, csrf_token: "csrf_customer_test" };
    else if (path === "/api/v1/me/credits") data = { customer_atg: { available: "20", held: "0", ordinary_remaining: "20",external_remaining:"0"},commission_atg:{settled:"0",balance:"0",available:"0",held:"0"} };
    else if (path === "/api/v1/me/model-pools") data = { items: [{ id: "00000000-0000-0000-0000-000000000001", name: "语音池" }] };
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

test("overview puts API Key management before model integration and usage", async ({ page }) => {
  await customerAPI(page);
  await page.goto("/workspace", { waitUntil: "domcontentloaded" });
  const guide = page.getByRole("navigation", { name: "快速接入", exact:true });
  await expect(guide.getByRole("link")).toHaveText(["创建 API Key","选择模型并接入","在线体验"]);
  await expect(page.getByRole("link",{name:/今日失败/})).toHaveAttribute("href", /status=failed/);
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
    return route.fulfill({ json: { items: [usage], next_cursor: searchParams.get("model")===speechModel.id ? "page-two" : "" } });
  });
  try {
    await page.goto("/workspace/playground", { waitUntil: "domcontentloaded" });
    await page.getByRole("combobox", { name: "API Key", exact: true }).selectOption(experienceKey.id);
    await fillSpeechInput(page);
    await page.getByRole("button", { name: "确认计费并发送" }).click();
    await expect.poll(() => submits.length).toBe(1);
    const sidebar = page.getByRole("navigation", { name: "工作台", exact: true });
    const keys = sidebar.getByRole("link", { name: "API Key", exact: true });
    await expect(page.getByRole("navigation", { name: "模型服务内导航", exact: true }).getByRole("link", { name: "API Key", exact: true })).toHaveCount(0);
    await keys.click();
    await expect(page).toHaveURL(/\/workspace\/keys$/);
    await expect(keys).toHaveAttribute("aria-current", "page");
    await expect(sidebar.getByRole("button", { name: "模型服务" })).not.toHaveAttribute("aria-current");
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

    const search = page.getByRole("textbox", { name: "模型", exact:true });
    await search.fill(speechModel.id);
    await page.getByRole("button", { name: "查询", exact: true }).click();
    await page.getByRole("button", { name: "下一页" }).click();
    await expect(page.getByText("第 2 页")).toBeVisible();
    const detail = page.getByRole("button", { name: "费用明细与结果" }).last();
    await detail.scrollIntoViewIfNeeded();
    const scroll = await page.evaluate(() => window.scrollY);
    expect(scroll).toBeGreaterThan(0);
    await detail.click();
    await expect(page).toHaveURL(url => url.pathname==="/workspace/requests" && url.searchParams.get("record")==="pending-speech" &&
      url.searchParams.get("model")===speechModel.id && url.searchParams.get("cursor")==="page-two");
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
