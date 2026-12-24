import { expect, test, type Page } from "@playwright/test";

const brand = { id: "brand-1", name: "山海模型", api_base_url: "https://api.shanhai.example/v1", theme: { primary_color: "#2444aa", accent_color: "#163377" } };
const operator = { id: "channel-1", name: "星河渠道", kind: "channel", brand_id: "brand-1", contact_email: "support@example.test", legal_name: "星河服务主体", theme: { primary_color: "#775522" } };
const brandOperator = { id: "oem-1", name: "山海直属", kind: "oem", brand_id: "brand-1", legal_name: "山海服务主体" };
const context = { brand, operator, brand_operator: brandOperator, theme: { primary_color: "#775522", accent_color: "#163377" }, availability: [], payment_methods: [] };
const customer = { kind: "customer", customer: { id: "customer-1", email: "customer@example.test", display_name: "林同学" }, brand, operator, csrf_token: "csrf_test" };
const credits = { customer_atg: { available: "12.000000000000000001", held: "0.01", ordinary_remaining: "12.010000000000000001",external_remaining:"0" }, commission_atg:{settled:"0", available:"3",held:"1",balance:"4" } };
const model = { id: "public-chat", name: "公开文本模型", capabilities: ["chat"], status: "published", prices: [{ component: "输入", amount_atg: "0.00000001", unit: "token" }] };
const key = { id: "key-1", name: "应用 Key", prefix: "th_lab_prefix", status: "active", model_ids: null, budget: { limit_atg: "5.000000000000000001", period: "month", timezone: "Asia/Shanghai", spent_atg: "0", held_atg: "0", overage_atg: "0", window_start: null, window_end: null }, rate_limit_rpm: null, concurrency_limit: null, version: 1, created_at: "2026-10-16T00:00:00Z" };
function resource(title: string) { return { title, description: "核实实际事实后办理，结果不明时继续查询。", items: [], columns: [{ key: "id", label: "事项", kind: "text" }], operations: [], row_operations: [] }; }
test("invitation and recovery links never forward their token through Referer", async ({ request }) => {
  for (const path of ["/staff-invitation", "/verify-email", "/reset-password"]) {
    const response = await request.get(`${path}?token=synthetic-proof`);
    expect(response.status()).toBe(200);
    expect(response.headers()["referrer-policy"]).toBe("no-referrer");
    expect(response.headers()["cache-control"]).toContain("no-store");
  }
});
async function api(page: Page, session: unknown = customer) {
  await page.route("**/api/v1/**", async route => {
    const url = new URL(route.request().url()), path = url.pathname;
    let data: unknown = { items: [] };
    if (path === "/api/v1/public/context") {
      const code = url.searchParams.get("invite_code");
      if (code === "BAD001") data = { ...context, operator: brandOperator, invitation: { code, status: "invalid", message: "邀请码不可用，请更正或显式移除。" } };
      else if (code) {
        const invitedOperator = code === "NEW002" ? { ...operator, id: "channel-2", name: "新经营方", legal_name: "新服务主体" } : operator;
        data = { ...context, operator: invitedOperator, invitation: { code, status: "valid", type: "user", operator: invitedOperator, inviter_display_name: "已脱敏邀请人" } };
      } else data = context;
    }
    else if (path === "/api/v1/auth/email/continue") data = { kind: "password" };
    else if (path === "/api/v1/auth/me") data = session;
    else if (path === "/api/v1/me/credits") data = credits;
    else if (["/api/v1/public/model-pools", "/api/v1/me/model-pools"].includes(path)) data = { items: [{ id: "00000000-0000-0000-0000-000000000001", name: "Test Pool", description: "Pool for standard API access." }] };
    else if (["/api/v1/public/models", "/api/v1/me/models"].includes(path)) data = { items: [model] };
    else if (path.endsWith("/workspace")) data = resource("办理事项");
    else if (path.includes("/operators/")) data = resource("票据办理");
    await route.fulfill({ json: data });
  });
}

test("Casdoor replaces local sign in across OEM, invitations and internal hosts", async ({ page }) => {
  await api(page, { kind: "anonymous" });
  let internal = false;
  await page.route("**/api/v1/public/context*", route => route.fulfill({ json: internal
    ? { internal, brand, casdoor: true, availability: [] }
    : { ...context, casdoor: true } }));
  for (const path of ["/login", "/register", "/forgot-password", "/reset-password", "/staff-invitation?token=fixture"]) {
    await page.goto(path);
    await expect(page.getByRole("button", { name: /Casdoor/ }).first()).toBeVisible();
    await expect(page.locator('input[type="password"]')).toHaveCount(0);
  }
  internal = true;
  await page.goto("/login");
  await expect(page.getByRole("button", { name: /Casdoor/ })).toHaveCount(1);
  await expect(page.locator('input[type="password"]')).toHaveCount(0);
  const start = page.waitForRequest("**/api/v1/auth/casdoor/start");
  await page.route("**/api/v1/auth/casdoor/start", route => route.fulfill({ json: { url: "https://identity.example.test/login" } }));
  await page.route("https://identity.example.test/**", route => route.fulfill({ body: "SSO" }));
  await page.getByRole("button", { name: /Casdoor/ }).click();
  expect((await start).postDataJSON().kind).toBe("staff");
  await expect(page).toHaveURL("https://identity.example.test/login");
});

test("Casdoor registration verifies the brand contact and resumes the customer task without a password", async ({ page }) => {
  await api(page, { kind: "anonymous" });
  await page.route("**/api/v1/public/context*", route => route.fulfill({ json: { ...context, casdoor: true } }));
  await page.route("**/api/v1/auth/casdoor/email", route => {
    expect(route.request().postDataJSON()).toEqual({ email: customer.customer.email });
    return route.fulfill({ json: {
      kind: "registration", operator, registration_id: "registration-1", verification_required: true,
      server_time: new Date().toISOString(), expires_at: new Date(Date.now() + 300000).toISOString(), message: "验证码已发送",
    } });
  });
  await page.route("**/api/v1/auth/casdoor/register", async route => {
    expect(route.request().postDataJSON()).toEqual({
      display_name: customer.customer.display_name, code: "CODE1234", registration_id: "registration-1",
      invite_code: "REF001", operator_id: operator.id,
    });
    await page.route("**/api/v1/auth/me", request => request.fulfill({ json: customer }));
    return route.fulfill({ json: customer });
  });
  await page.goto("/login?casdoor=register&invite_code=REF001&next=%2Fworkspace%2Fmodels");
  await page.getByLabel("邮箱", { exact: true }).fill(customer.customer.email);
  await page.getByRole("button", { name: "发送验证码" }).click();
  await expect(page.getByText(operator.name, { exact: false }).first()).toBeVisible();
  await page.getByLabel("显示名称").fill(customer.customer.display_name);
  await page.getByLabel("邮箱验证码").fill("code1234");
  await expect(page.locator('input[type="password"]')).toHaveCount(0);
  await page.getByRole("button", { name: "完成注册" }).click();
  await expect(page).toHaveURL(/\/workspace\/models$/);
});

test("Casdoor links the existing storefront customer only after explicit code confirmation", async ({ page }) => {
  await api(page, { kind: "anonymous" });
  await page.route("**/api/v1/public/context*", route => route.fulfill({
    json: { ...context, casdoor: true, casdoor_account_linking: true },
  }));
  await page.route("**/api/v1/auth/casdoor/email", route => {
    expect(route.request().postDataJSON()).toEqual({ email: customer.customer.email });
    return route.fulfill({ json: {
      kind: "link", verification_id: "proof-1", server_time: new Date().toISOString(),
      expires_at: new Date(Date.now() + 300000).toISOString(), message: "已发送验证码，请在5分钟内使用",
    } });
  });
  const calls: string[] = [];
  await page.route("**/api/v1/auth/casdoor/register", route => {
    calls.push("register");
    return route.abort();
  });
  await page.route("**/api/v1/auth/casdoor/link", async route => {
    calls.push("link");
    expect(route.request().postDataJSON()).toEqual({ verification_id: "proof-1", code: "LINK1234" });
    await page.route("**/api/v1/auth/me", request => request.fulfill({ json: customer }));
    return route.fulfill({ json: customer });
  });
  await page.goto("/login?casdoor=register&invite_code=REF001&next=%2Fworkspace%2Fmodels");
  await expect(page.getByText(/原账户邮箱/)).toBeVisible();
  await page.getByLabel("邮箱", { exact: true }).fill(customer.customer.email);
  await page.getByRole("button", { name: "发送验证码" }).click();
  await expect(page.getByRole("heading", { name: "绑定原账户" })).toBeVisible();
  await expect(page.getByLabel("显示名称")).toHaveCount(0);
  await expect(page.locator('input[type="password"]')).toHaveCount(0);
  await page.getByLabel("邮箱验证码").fill("link1234");
  expect(calls).toEqual([]);
  await page.getByRole("button", { name: "确认绑定并登录" }).click();
  await expect(page).toHaveURL(/\/workspace\/models$/);
  expect(calls).toEqual(["link"]);
});

test("Casdoor links the original staff account explicitly and resumes its permitted workspace", async ({ page }) => {
  await api(page, customer);
  const pending = { account: "owner@sso.test", link_id: "a".repeat(64) };
  const employee = { id: "initial-owner", email: "owner@legacy.local", display_name: "Owner" };
  const staff = { kind: "staff", staff: employee, csrf_token: "staff-csrf", workspaces: [
    { operator: { ...brandOperator, kind: "platform", id: "platform" }, permissions: ["*"] },
    { operator: brandOperator, permissions: ["*"] },
  ] };
  await page.route("**/api/v1/public/context*", route => route.fulfill({
    json: { ...context, casdoor: true, casdoor_staff_linking: true, casdoor_account_linking: true },
  }));
  let submitted = 0;
  await page.route("**/api/v1/auth/casdoor/staff-link", async route => {
    const req = route.request();
    if (req.method() === "GET") return route.fulfill({ json: pending });
    expect(req.headers()["idempotency-key"]).toBeTruthy();
    submitted++;
    expect(req.postDataJSON()).toEqual({
      email: employee.email, password: submitted === 1 ? "wrong" : "previous-password", link_id: pending.link_id,
    });
    if (submitted === 1) return route.fulfill({ status: 401,
      json: { error: { code: "invalid_credentials", message: "invalid credentials", retryable: false, request_id: "test" } },
    });
    await page.route("**/api/v1/auth/me", request => request.fulfill({ json: staff }));
    return route.fulfill({ json: staff });
  });
  await page.goto("/login?casdoor=link-staff&next=%2Fmanage%2Foem-1%2Fpricing");
  await expect(page.getByRole("heading", { name: "绑定原经营人员账号" })).toBeVisible();
  await expect(page.getByText(pending.account)).toBeVisible();
  expect(submitted).toBe(0);
  const password = page.getByLabel("原经营人员密码", { exact: true });
  await page.getByLabel("原经营人员邮箱").fill(employee.email);
  await password.fill("wrong");
  await page.getByRole("button", { name: "显示密码" }).click();
  await expect(password).toHaveAttribute("type", "text");
  await page.getByRole("button", { name: "隐藏密码" }).click();
  await page.getByRole("button", { name: "确认绑定并登录" }).click();
  await expect(page.getByRole("main").getByRole("alert")).toContainText("请核对原经营人员邮箱和密码");
  await password.fill("previous-password");
  await page.getByRole("button", { name: "确认绑定并登录" }).click();
  await expect(page).toHaveURL(/\/manage\/oem-1\/pricing$/);
  expect(submitted).toBe(2);
  expect(await page.evaluate(() => [localStorage,sessionStorage].map(s => JSON.stringify(s)).join(""))).not.toContain("previous-password");
});

test("Casdoor staff link never asks for an old password without a current, trusted sign-in", async ({ page }) => {
  await api(page, { kind: "anonymous" });
  let trusted = false, checks = 0;
  await page.route("**/api/v1/public/context*", route => route.fulfill({
    json: trusted ? { internal: true, brand, availability: [], casdoor: true, casdoor_staff_linking: true } : { ...context, casdoor: true },
  }));
  await page.route("**/api/v1/auth/casdoor/staff-link", route => {
    checks++;
    return route.fulfill({ status: 401,
      json: { error: { code: "session_expired", message: "会话已失效，请重新登录", retryable: false, request_id: "expired" } },
    });
  });
  await page.goto("/login?casdoor=link-staff");
  await expect(page.getByRole("button", { name: "经营人员使用 Casdoor 登录" })).toBeVisible();
  expect(checks).toBe(0);
  await expect(page.locator('input[type="password"]')).toHaveCount(0);
  trusted = true;
  await page.goto("/login?casdoor=link-staff");
  await expect(page.getByRole("main").getByRole("alert")).toContainText("会话已失效");
  await expect(page.locator('input[type="password"]')).toHaveCount(0);
  await page.getByRole("link", { name: "前往登录" }).click();
  await expect(page.getByRole("button", { name: "经营人员使用 Casdoor 登录" })).toBeVisible();
  expect(checks).toBe(1);
});

test("Casdoor emergency sign-in requires both server permission and the explicit URL", async ({ page }) => {
  await api(page, { kind: "anonymous" });
  let emergency = false;
  await page.route("**/api/v1/public/context*", route => route.fulfill({
    json: { internal: true, brand, casdoor: true, emergency_login: emergency, availability: [] },
  }));
  await page.goto("/login?emergency=1");
  await expect(page.getByRole("button", { name: /Casdoor/ })).toBeVisible();
  emergency = true;
  await page.goto("/login");
  await expect(page.getByRole("button", { name: /Casdoor/ })).toBeVisible();
  await expect(page.locator('input[type="password"]')).toHaveCount(0);
  await page.goto("/login?emergency=1");
  await expect(page.locator('input[type="password"]')).toBeVisible();
});

test("internal host accepts the platform context and signs in staff without retail discovery", async ({ page }) => {
  const platform = { id: "platform", name: "TokPath", api_base_url: "https://inner.example.test/v1", theme: { primary_color: "#2563eb" } };
  const employee = { id: "staff-1", email: "staff@example.test", display_name: "Staff" };
  const workspace = { operator: { id: "op-1", name: "Platform", kind: "platform", brand_id: platform.id }, permissions: ["*"] };
  const staff = { kind: "staff", staff: employee, workspaces: [workspace], active_operator_id: workspace.operator.id };
  let signedIn = false;
  const unexpected: string[] = [];
  await api(page, { kind: "anonymous" });
  await page.route("**/api/v1/**", async route => {
    const request = route.request(), url = new URL(request.url());
    if (url.pathname === "/api/v1/public/context" && !url.search) {
      return route.fulfill({ json: {
        internal: true, brand: platform, availability: [], google_sign_in: false,
      } });
    }
    if (url.pathname === "/api/v1/auth/login") {
      expect(request.postDataJSON()).toMatchObject({ email: employee.email, kind: "staff" });
      signedIn = true;
      return route.fulfill({ json: staff });
    }
    if (url.pathname === "/api/v1/auth/me" && signedIn) return route.fulfill({ json: staff });
    if (/^\/api\/v1\/(public\/|auth\/(email|registrations|google))/.test(url.pathname)) unexpected.push(url.pathname);
    return route.fallback();
  });
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "平台管理" })).toBeVisible();
  await expect(page.getByText("contract_mismatch", { exact: false })).toHaveCount(0);
  await expect(page.locator('a[href="/models"], a[href="/workspace/buy"]')).toHaveCount(0);
  await page.getByRole("main").getByRole("link", { name: "经营人员登录" }).click();
  await expect(page.getByRole("heading", { name: "经营人员登录" })).toBeVisible();
  await expect(page.locator('input[type="password"]')).toBeVisible();
  await page.goto("/register?invite_code=BAD001");
  await expect(page.getByRole("heading", { name: "经营人员登录" })).toBeVisible();
  await expect(page.getByText(/登录或注册|新邮箱会收到验证码|探索模型与价格|邀请码/)).toHaveCount(0);
  await page.getByLabel("邮箱", { exact: true }).fill(employee.email);
  await page.locator('input[type="password"]').fill("synthetic-test-only");
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page).toHaveURL(/\/manage\/op-1\//);
  expect(unexpected).toEqual([]);
});

test("shows every published pool on the homepage and opens the selected catalog without login", async ({ page }) => {
  await api(page, { kind: "anonymous" });
  const pools = Array.from({ length: 4 }, (_, index) => ({
    id: `00000000-0000-0000-0000-00000000000${index + 2}`,
    name: `公开模型池 ${index + 1}`,
    names: { zh: `公开模型池 ${index + 1}`, en: `Public pool ${index + 1}` },
    descriptions: { zh: `由经营方维护的简介 ${index + 1}`, en: `Provider description ${index + 1}` },
    multiplier: "1.2",
    description: `由经营方维护的简介 ${index + 1}`,
  }));
  const selected = pools[3];
  let published = pools;
  let poolReads = 0;
  const modelReads: Array<string | null> = [];
  await page.route("**/api/v1/public/model-pools", route => {
    poolReads++;
    return route.fulfill({ json: { items: published } });
  });
  await page.route(/\/api\/v1\/public\/models(?:\?|$)/, route => {
    const id = new URL(route.request().url()).searchParams.get("pool_id");
    modelReads.push(id);
    return route.fulfill({ json: { items: id === selected.id ? [model] : [] } });
  });

  await page.goto("/");
  await expect(page.getByText("实际经营方：星河渠道")).toBeVisible();
  await expect(page.getByRole("heading", { name: "选择模型，接入应用" })).toBeVisible();
  for (const pool of pools) {
    const tile = page.getByRole("button", { name: pool.name, exact: true });
    await expect(tile.getByText(pool.description, {exact:true})).toBeVisible();
    await expect(tile.getByLabel("价格倍率 1.2×")).toBeVisible();
  }
  expect(poolReads).toBe(1);
  await expect.poll(() => modelReads).toEqual([pools[0].id]);
  await page.getByRole("button", {name:selected.name,exact:true}).click();
  await expect.poll(() => new URL(page.url()).searchParams.get("pool_id")).toBe(selected.id);
  expect(new URL(page.url()).pathname).toBe("/");
  await expect(page.getByRole("heading", { name: model.name })).toBeVisible();
  await expect(page.getByLabel("0.00000001 ATG", { exact: true })).toContainText("0.00000001");
  await page.getByTestId("language-selector").selectOption("en");
  const localized = page.getByRole("button",{name:selected.names.en,exact:true});
  await expect(localized.getByText(selected.descriptions.en,{exact:true})).toBeVisible();
  expect(new URL(page.url()).searchParams.get("pool_id")).toBe(selected.id);
  await expect(page.getByRole("heading", { name: model.name })).toBeVisible();
  await page.getByTestId("language-selector").selectOption("zh");
  await expect(page.getByRole("button",{name:selected.name,exact:true})).toBeVisible();
  await page.reload();
  await expect(page.getByRole("heading", { name: model.name })).toBeVisible();
  expect(modelReads).toEqual([pools[0].id, selected.id, selected.id]);

  published = [];
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "暂未上架模型" })).toBeVisible();
  expect(modelReads).toEqual([pools[0].id, selected.id, selected.id]);
});

test("compares pool descriptions and creates a Key for the selected same-name model after login", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await api(page, { kind: "anonymous" });
  const first = { multiplier:"1.5", id: "00000000-0000-0000-0000-000000000001", name: "常用模型池", description: "按标准价格提供的日常模型。" };
  const second = { id: "00000000-0000-0000-0000-000000000002", name: "长文模型池", description: "用于长文档处理的独立模型。" };
  const created = { ...key, id: "00000000-0000-0000-0000-000000000003", pool_id: second.id, pool_name: second.name, model_ids: [model.id] };
  const requested: string[] = [];
  const attempts: { body: string | null; id: string }[] = [];
  let loggedIn = false;
  let savedBody: Record<string, unknown> | undefined;

  await page.route("**/api/v1/auth/me", route => route.fulfill({ json: loggedIn ? customer : { kind: "anonymous" } }));
  await page.route("**/api/v1/auth/login", route => { loggedIn = true; return route.fulfill({ json: customer }); });
  await page.route(/\/api\/v1\/(public|me)\/model-pools$/, route => route.fulfill({ json: { items: [first, second] } }));
  await page.route(/\/api\/v1\/(public|me)\/models(?:\?|$)/, route => {
    const params = new URL(route.request().url()).searchParams;
    const selected = params.get("pool_id") === second.id || params.get("key_id") === created.id;
    requested.push(params.toString());
    return route.fulfill({ json: { items: [{ ...model, name: selected ? "长文专用模型" : "标准模型", prices: selected ? [
      { component: "input", amount_atg: "0.000000000000000001", per: "1000000", unit: "token", context_tiers: [{ above_input_tokens: 100000, amount_atg: "2" }] },
      { component: "output", amount_atg: "3", per: "1000000", unit: "token" },
      { component: "cache", amount_atg: "0.1", per: "1000000", unit: "token" },
    ] : model.prices }] } });
  });
  await page.route("**/api/v1/me/keys", route => {
    if (route.request().method() === "POST") {
      attempts.push({ body: route.request().postData(), id: route.request().headers()["idempotency-key"] });
      if (attempts.length === 1) return route.abort("failed");
      savedBody = route.request().postDataJSON();
      return route.fulfill({ json: { key: created, secret: "th_scoped_fixture" } });
    }
    return route.fulfill({ json: { items: savedBody ? [created] : [] } });
  });

  await page.goto("/models");
  await expect(page.getByRole("button",{name:first.name}).getByText(first.description)).toBeVisible();
  await expect(page.getByRole("button",{name:second.name}).getByText(second.description)).toBeVisible();
  await expect.poll(() => requested).toEqual([`pool_id=${first.id}`]);
  await page.getByRole("button", { name: second.name }).click();
  await expect(page.getByRole("heading", { name: "长文专用模型" })).toBeVisible();
  await expect(page.getByText("ATG / 百万 Token", {exact:true}).first()).toBeVisible();
  await expect(page.getByRole("button", { name: "完整价格" })).toHaveCount(0);
  await expect(page.getByRole("columnheader", { name: "缓存读取" })).toBeVisible();
  await expect(page.getByText("> 100K", {exact:true})).toBeVisible();
  await expect(page.getByLabel("0.000000000000000001 ATG", { exact: true }).last()).toContainText("0.000000000000000001");
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(1);

  await page.getByRole("link", { name: "接入此模型" }).click();
  const login = page.getByRole("link", { name: "前往登录" });
  const continuation = `/workspace/models?model=${model.id}&pool_id=${second.id}`;
  await expect(login).toHaveAttribute("href", `/login?${new URLSearchParams({ next: continuation })}`, { timeout: 25_000 });
  await login.click();
  await expect(page).toHaveURL(/\/login\?next=/, { timeout: 25_000 });
  expect(new URL(page.url()).searchParams.get("next")).toBe(continuation);
  await page.getByLabel("邮箱", { exact: true }).fill(customer.customer.email);
  await page.getByRole("button", { name: "继续", exact: true }).click();
  await page.getByLabel("密码", { exact: true }).fill("fixture-password");
  await page.getByRole("button", { name: "登录", exact: true }).click();
  const openKey = page.getByRole("button", { name: "为此模型创建 Key" });
  await page.getByRole("button", { name: "了解API Key", exact: true }).click();
  const help = page.getByRole("dialog", { name: "API Key", exact: true });
  await expect(help.getByText("完整密钥可以随时从列表复制。你可以随时停用、重置或调整预算。")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(help).toHaveCount(0);
  await openKey.click();
  const editor = page.getByRole("dialog", { name: "创建新的 API Key" });
  await expect(editor.getByRole("heading", { name: "创建新的 API Key" })).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(editor).toHaveCount(0);
  await expect(openKey).toBeFocused();
  await openKey.click();
  await expect(editor.getByText(second.name, { exact: true })).toBeVisible();
  await expect(editor.getByText(model.id, { exact: true }).first()).toBeVisible();
  await expect(editor.getByLabel("ATG 预算上限")).toBeHidden();
  await editor.getByLabel("名称", { exact: true }).fill("处理长文的应用");
  await editor.getByRole("button", { name: "创建 Key", exact: true }).click();
  const retry = editor.getByRole("button", { name: "重试本次操作" });
  await expect(retry).toBeVisible();
  await expect(editor.getByRole("button", { name: "关闭办理面板" })).toBeEnabled();
  await expect(editor.getByLabel("名称", { exact: true })).toBeDisabled();
  await retry.click();
  await expect(editor.getByText("th_scoped_fixture", { exact: true })).toBeVisible();
  expect(attempts).toHaveLength(2);
  expect(attempts[0].id).toBeTruthy();
  expect(attempts[1]).toEqual(attempts[0]);
  expect(savedBody).toMatchObject({ pool_id: second.id, model_ids: [model.id] });
  await editor.getByRole("link", { name: "已保存密钥，查看接入指南" }).click();
  await expect(page.getByRole("button", { name: "为此模型创建 Key" })).toBeVisible();
  await expect.poll(() => requested.includes(`key_id=${created.id}`)).toBe(true);
  expect(requested.slice(1).every(query => query === `pool_id=${second.id}` || query === `key_id=${created.id}`)).toBe(true);
});

test("explicit dark mode keeps a branded white website readable", async ({ page }) => {
  await api(page, { kind: "anonymous" });
  await page.route("**/api/v1/public/context", route => route.fulfill({ json: { ...context, theme: { ...context.theme, background_color: "#ffffff", text_color: "#111827" } } }));
  await page.goto("/");
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  await page.getByLabel("显示主题").selectOption("light");
  const surface = page.locator(".product-theme");
  await expect(surface).toHaveCSS("background-color", "rgb(255, 255, 255)");
  await page.getByLabel("显示主题").selectOption("dark");
  await expect(surface).toHaveCSS("background-color", "rgb(16, 17, 19)");
  await expect(surface).toHaveCSS("color", "rgb(250, 250, 250)");
  await page.getByLabel("显示主题").selectOption("light");
  await expect(surface).toHaveCSS("color", "rgb(17, 24, 39)");
});

test("homepage email entry immediately sends a code and confirms the final affiliation", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await api(page, { kind: "anonymous" });
  const email = "new@example.test";
  await page.route("**/api/v1/auth/email/continue", route => {
    expect(route.request().postDataJSON()).toEqual({ email });
    expect(route.request().headers()["idempotency-key"]).toMatch(/^[0-9a-f-]{36}$/);
    return route.fulfill({ json: {
      kind: "registration", registration_id: "reg-1", verification_required: true, operator: brandOperator,
      message: "已发送验证码，请在5分钟内使用", expires_at: "2026-11-24T08:05:00Z", server_time: "2026-11-24T08:00:00Z",
    } });
  });
  await page.route("**/api/v1/auth/verify", route => {
    expect(route.request().postDataJSON()).toEqual({
      registration_id: "reg-1", code: "0A12B34C", display_name: "新客户", password: "Abcdefghi1",
      invite_code: "NEW002", operator_id: "channel-2",
    });
    return route.fulfill({ json: { id: "customer-1", status: "verified" } });
  });
  await page.goto("/");
  const entry = page.getByRole("link", { name: "登录或注册", exact: true });
  await expect(entry).toHaveCount(1);
  await expect(page.locator('a[href="/register"]')).toHaveCount(0);
  await entry.click();
  await expect(page.getByRole("heading", { name: "登录或注册" })).toBeVisible();
  await expect(page.getByLabel("密码", { exact: true })).toHaveCount(0);
  await page.getByLabel("邮箱", { exact: true }).fill(email);
  await page.getByRole("button", { name: "继续", exact: true }).click();
  await expect(page.getByText("已发送验证码，请在5分钟内使用")).toBeVisible();
  await page.getByLabel("邮箱验证码", { exact: true }).fill(" 0a12 b34c ");
  await page.getByLabel("显示名称").fill("新客户");
  await page.getByLabel("密码", { exact: true }).fill("Abcdefghi1");
  await page.getByLabel("邀请码（可选）").fill("BAD001");
  await expect(page.getByRole("alert").filter({ hasText: "邀请码不可用" })).toBeVisible();
  await expect(page.getByRole("button", { name: "完成注册", exact: true })).toBeDisabled();
  await page.getByLabel("邀请码（可选）").fill("NEW002");
  await expect(page.getByText("实际经营方：新经营方", { exact: false })).toBeVisible();
  await page.getByRole("button", { name: "完成注册", exact: true }).click();
  await page.getByRole("button", { name: "前往登录", exact: true }).click();
  await expect(page).toHaveURL("/login");
  await expect(page.getByLabel("邮箱", { exact: true })).toHaveValue(email);
  await expect(page.getByLabel("密码", { exact: true })).toHaveValue("");
});

test("registration uses the final explicit invitation and blocks invalid fallback", async ({ page }) => {
  await api(page); let submitted: Record<string, unknown> | undefined;
  await page.route("**/api/v1/auth/registrations", async route => { submitted = route.request().postDataJSON(); expect(route.request().headers()["idempotency-key"]).toMatch(/^[0-9a-f-]{36}$/); await route.fulfill({ json: { registration_id: "reg-1", verification_required: true, message: "已发送验证码，请在5分钟内使用", expires_at: "2026-11-24T08:05:00Z", server_time: "2026-11-24T08:00:00Z" } }); });
  await page.route("**/api/v1/auth/verify", async route => {
    expect(route.request().postDataJSON()).toEqual({ registration_id: "reg-1", code: "0A12B34C" });
    await route.fulfill({ json: { id: "customer-1", status: "verified" } });
  });
  await page.goto("/register?invite_code=BAD001");
  await expect(page.getByRole("alert").filter({ hasText: "邀请码不可用" })).toBeVisible();
  await expect(page.getByText("实际经营方：", { exact: false })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "确认归属并发送验证码" })).toBeDisabled();
  await page.getByRole("button", { name: "显式移除邀请码，改为品牌直属注册" }).click();
  await expect(page.getByText("实际经营方：山海直属", { exact: false })).toBeVisible();
  await expect(page.locator("form").getByText("经营方：山海直属", { exact: false })).toBeVisible();
  await page.getByLabel("显示名称").fill("新客户"); await page.getByLabel("邮箱", { exact: true }).fill("new@example.test");
  await page.getByLabel("邀请码（可选）").fill("NEW002");
  await expect(page.getByText("实际经营方：新经营方", { exact: false })).toBeVisible();
  await expect(page.locator("form").getByText("经营方：新经营方", { exact: false })).toBeVisible();
  await expect(page.getByText("实际经营方：星河渠道", { exact: false })).toHaveCount(0);
  const password = page.getByLabel("密码", { exact: true }), register = page.getByRole("button", { name: "确认归属并发送验证码" });
  await password.fill("1234567890");
  await register.click();
  await expect(page.getByRole("alert").filter({ hasText: "密码须为 10–30 位" })).toBeVisible();
  expect(submitted).toBeUndefined();
  await password.fill("Abcdefghi1");
  await expect(password).toHaveAttribute("type", "password");
  await page.getByRole("button", { name: "显示密码" }).click();
  await expect(password).toHaveAttribute("type", "text");
  await expect(password).toHaveValue("Abcdefghi1");
  await page.getByRole("button", { name: "隐藏密码" }).click();
  await expect(password).toHaveAttribute("type", "password");
  expect(submitted).toBeUndefined();
  await register.click();
  await expect(page.getByText("已发送验证码，请在5分钟内使用")).toBeVisible();
  expect(submitted).toMatchObject({ invite_code: "NEW002", password: "Abcdefghi1" });
  await page.reload();
  await page.getByLabel("邮箱验证码", { exact: true }).fill(" 0a12 b34c ");
  await page.getByRole("button", { name: "完成注册", exact: true }).click();
  await expect(page.getByRole("link", { name: "前往登录", exact: true })).toBeVisible();
});

test("customer amounts stay precise and a created key secret disappears when closed", async ({ page }) => {
  await api(page); let created = false;
  await page.route("**/api/v1/me/keys", async route => { if (route.request().method() === "POST") { const body = route.request().postDataJSON(); expect(body.budget.limit_atg).toBe("5.000000000000000001"); expect(body.pool_id).toBe("00000000-0000-0000-0000-000000000001"); created = true; await route.fulfill({ json: { key, secret: "th_secret_shown_once" } }); } else await route.fulfill({ json: { items: created ? [key] : [] } }); });
  await page.goto("/workspace");
  await expect(page.locator(".th-balance-card").getByLabel("12.000000000000000001 ATG", { exact: true })).toBeVisible();
  await page.goto("/workspace/keys");
  await page.getByRole("button", { name: "创建 Key", exact: true }).click();
  await expect(page.getByText("Pool for standard API access.", { exact: true })).toBeVisible();
  await page.getByLabel("名称", { exact: true }).fill("应用 Key");
  await page.getByText("预算与访问限制（可选）", { exact: true }).click();
  await page.getByLabel("ATG 预算上限", { exact: true }).fill("5.000000000000000001");
  await page.getByRole("button", { name: "创建 Key", exact: true }).last().click();
  await expect(page.getByText("th_secret_shown_once")).toBeVisible();
  await page.getByRole("button", { name: "关闭", exact: true }).click();
  await expect(page.getByText("th_secret_shown_once")).toHaveCount(0);
  await expect(page.getByText("th_lab_prefix…")).toBeVisible();
});

test("staff notification entry sits at the bottom of the sidebar", async ({ page }) => {
  await api(page, { kind: "staff", staff: { id: "staff-1", email: "owner@example.test", display_name: "负责人" }, workspaces: [{ operator: { ...operator, kind: "platform" }, permissions: ["invoices.read", "notifications.read", "business-status.read", "staff.read"] }], active_operator_id: operator.id, csrf_token: "csrf_test" });
  await page.goto(`/manage/${operator.id}/invoices`);
  await expect(page.getByRole("heading", { name: "票据办理" })).toBeVisible();
  await expect(page.getByRole("navigation", { name: "工作台", exact: true }).getByRole("link", { name: "通知管理" })).toHaveCount(0);
  const tools = page.getByRole("navigation", { name: "工作台工具", exact: true });
  const bell = tools.getByRole("link", { name: "通知管理", exact: true });
  await expect(bell).toBeVisible();
  await expect(bell).toHaveAttribute("href", `/manage/${operator.id}/notifications`);
  await expect(page.locator("header").getByRole("link", { name: "通知管理" })).toHaveCount(0);
  await bell.click();
  await expect(page).toHaveURL(new RegExp(`/manage/${operator.id}/notifications$`));
  await expect(page.getByRole("navigation", { name: "设置内导航", exact: true })).toHaveCount(0);
  const aside = page.locator("aside");
  const note = tools;
  const asideBox = await aside.boundingBox();
  const noteBox = await note.boundingBox();
  expect(asideBox && noteBox && asideBox.y + asideBox.height - (noteBox.y + noteBox.height) < 32).toBeTruthy();
});

test("staff sees only granted workspace resources; customer cannot open management", async ({ page }) => {
  await api(page, { kind: "staff", staff: { id: "staff-1", email: "finance@example.test", display_name: "财务" }, workspaces: [{ operator, permissions: ["invoices.read"] }], active_operator_id: operator.id }); await page.goto(`/manage/${operator.id}/invoices`); await expect(page.getByRole("heading", { name: "票据办理" })).toBeVisible(); await expect(page.getByRole("link", { name: "供应商与密钥" })).toHaveCount(0); await expect(page.getByRole("link", { name: "采购与供货" })).toHaveCount(0); await page.screenshot({ path: "test-results/management-contract.png", fullPage: true }); await api(page, customer); await page.goto(`/manage/${operator.id}/invoices`); await expect(page.getByText("当前登录身份无法访问此空间。", { exact: false })).toBeVisible();
});

test("mobile workspace exposes all customer flows without horizontal overflow", async ({ page }) => {
  await api(page); await page.setViewportSize({ width: 390, height: 844 }); await page.goto("/workspace");
  await page.getByRole("button", { name: "打开工作台导航", exact: true }).click();
  const nav = page.getByRole("navigation", { name: "移动工作台", exact: true });
  await expect(nav.locator(".th-nav-item")).toHaveText(["概览", "API Key", "模型服务", "资产", "推广", "个人设置"]);
  await expect(page.getByRole("navigation", { name: "移动工作台工具", exact: true }).getByRole("link", { name: "通知", exact: true })).toBeVisible();
  await nav.getByRole("link", { name: "API Key", exact: true }).click();
  await expect(page).toHaveURL(/\/workspace\/keys$/);
  await expect(nav).toBeHidden();
  await expect(page.locator(".th-task-tabs")).toHaveCount(0);
  for (const [group,items] of [
    ["模型服务",["模型广场","在线体验","使用记录"]],
    ["资产",["购买 ATG","购买记录","余额明细","开票与凭证"]],
    ["推广",["邀请与资格","我的推广活动","佣金明细","佣金提现"]]
  ] as const) {
    if(!await nav.isVisible())await page.getByRole("button",{name:"打开工作台导航",exact:true}).click();
    const trigger = nav.getByRole("button", { name: group, exact: true });
    await trigger.click();
    await expect(trigger).toHaveAttribute("aria-expanded", "true");
    await expect(page).toHaveURL(/\/workspace\/keys$/);
    await trigger.click();
    await expect(trigger).toHaveAttribute("aria-expanded", "false");
    await trigger.click();
    const tabs=page.getByRole("navigation",{name:group+"内导航",exact:true});
    await expect(tabs.getByRole("link")).toHaveText([...items]);
    expect(await page.evaluate(()=>document.documentElement.scrollWidth-window.innerWidth)).toBeLessThanOrEqual(1);
  }
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  await page.screenshot({ path: "test-results/customer-mobile.png", fullPage: true });
});

test("takeover reviews readable rights without cash settlement",async({page})=>{
 await api(page,{kind:"staff",staff:{id:"reviewer",email:"owner@example.test",display_name:"负责人"},workspaces:[{operator:{...operator,kind:"oem"},permissions:["*"]}],active_operator_id:operator.id});
 const snapshot={customers:{"customer-one":4},assets:[],stock_atg:"200",service_atg:"100",commission_atg:"5"};
 const item={id:"takeover-one",channel_id:"old-channel",channel_name:"星河渠道",brand_operator_id:operator.id,state:"awaiting_approval",requested_by:"reviewer",terms_summary:"",evidence:"",snapshot,snapshot_fingerprint:"snapshot-review-fingerprint",created_at:"2026-10-16T00:00:00Z"};
 const submitted:unknown[]=[];
 await page.route("**/api/v1/operators/channel-1/takeovers**",async route=>{
  if(route.request().method()==="GET")return route.fulfill({json:{items:[item],channels:[]}});
  if(route.request().url().endsWith("/refresh"))return route.fulfill({json:item});
  submitted.push(route.request().postDataJSON());item.state="completed";return route.fulfill({json:item});
 });
 await page.goto("/manage/channel-1/takeovers");
 await expect(page.getByRole("heading",{name:"星河渠道",exact:true})).toBeVisible();
 await expect(page.getByText("customer-one",{exact:false})).toHaveCount(0);
 await page.getByRole("button",{name:"确认接管",exact:true}).click();
 const panel=page.getByRole("dialog");await expect(panel.getByText("客户佣金余额",{exact:true})).toBeVisible();
 await expect(panel.getByRole("textbox")).toHaveCount(0);
 await panel.getByRole("checkbox").check();await panel.getByRole("button",{name:"确认提交"}).click();
 await expect(page.getByText("接管完成",{exact:true})).toBeVisible();
 expect(submitted).toEqual([{expected_snapshot:"snapshot-review-fingerprint"}]);
 await expect(page.getByRole("button",{name:"登记实际收付款"})).toHaveCount(0);
 await page.screenshot({path:"test-results/takeover-rights-preserved.png",fullPage:true});
});
