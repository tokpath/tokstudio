import { expect, test, type Page } from "@playwright/test";

const base = "/api/v1/operators/platform";
const operator = { id: "platform", name: "TokenHub", kind: "platform", brand_id: "brand", theme: {} };
const brand = { id: "brand", name: "TokenHub", api_base_url: "https://api.example.test/v1", theme: {} };
const emptyPage = { title: "", description: "", items: [], columns: [], operations: [], row_operations: [] };
const first = { id: "00000000-0000-0000-0000-000000000001", name: "Malaysia专属池", description: "原有模型", model_count: 1, version: 1 };
const second = { id: "00000000-0000-0000-0000-000000000002", name: "实验模型池", description: "同名模型的独立线路", model_count: 1, version: 4 };
const model = { id: "second-internal-id", status: "not_listed", values: { call_name: "shared-chat", pool_id: second.id } };
const routeOperation = { name: "save", label: "配置路由", method: "POST", path: `${base}/routes`,
  fields: [{ name: "configuration", label: "配置 JSON", kind: "json" }] };

async function mockWorkspace(page: Page, handle: (url: URL, method: string, body: unknown) => unknown, permissions = ["*"]) {
  await page.route("**/api/v1/**", async route => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.pathname === "/api/v1/public/context") return route.fulfill({ json: { brand, operator, theme: {}, monetary: { currency: "USD", atg_per_unit: "1", status: "locked", version: 1 }, availability: [], payment_methods: [] } });
    if (url.pathname === "/api/v1/auth/me") return route.fulfill({ json: { kind: "staff", staff: { id: "owner", email: "owner@example.test", display_name: "平台主管" }, workspaces: [{ operator, permissions }], csrf_token: "synthetic-csrf" } });
    const result = await handle(url, request.method(), request.method() === "GET" ? null : request.postDataJSON());
    return route.fulfill({ json: result ?? emptyPage });
  });
}

test("scopes same-name drafts and in-place route choices to the selected pool", async ({ page }, info) => {
  const reads: URL[] = [];
  const writes: unknown[] = [];
  const routeWrites: unknown[] = [];
  let routed = false;
  let pools = [first, second];
  let finishBatch!: () => void;
  const pendingBatch = new Promise<void>(resolve => { finishBatch = resolve; });
  await mockWorkspace(page, async (url, method, body) => {
    if (method === "GET") reads.push(url);
    if (url.pathname === `${base}/model-pools`) {
      if (method === "POST") {
        writes.push(body);
        const input = body as { id: string; name: string; description: string };
        const saved = { ...second, ...input, version: second.version + 1 };
        pools = [first, saved];
        return saved;
      }
      return { items: pools };
    }
    if (url.pathname === `${base}/catalog`) return { ...emptyPage, items: [
      { ...model, values: { ...model.values, route_configured: routed } },
      { id: "open-model-id", values: { call_name: "open-without-route", pool_id: second.id, enabled: true, route_configured: false } },
    ], operations: [{ ...routeOperation, path: `${base}/catalog` }] };
    if (url.pathname === `${base}/public-model-batches`) {
      writes.push(body);
      await pendingBatch;
      return { items: [
        { id: model.id, call_name: "shared-chat", status: "existing" },
        { id: "new-model-id", call_name: "new-chat", status: "created" },
      ] };
    }
    if (url.pathname === `${base}/routes`) {
      if (method === "POST") { routed = true; routeWrites.push(body); return { id: model.id, status: "saved" }; }
      return { ...emptyPage, operations: [routeOperation] };
    }
    if (url.pathname === `${base}/references/supplier-models`) return { items: [{ value: "shared-supplier-id", label: "实验供应商线路" }] };
    if (url.pathname === `${base}/references/models`) return { items: [{ value: model.id, label: "shared-chat", defaults: { pool_id: second.id, routing_version: 0, route_strategy: "priority", route_bindings: [] } }] };
  });

  await page.goto("/manage/platform/catalog", { waitUntil: "domcontentloaded" });
  await expect(page.getByRole("heading", { name: "公开模型", exact: true, level: 1 })).toHaveCount(1);
  const openPool = page.getByRole("button", { name: `${second.name} 查看池内模型` });
  await openPool.click();
  const pool = page.getByRole("dialog", { name: second.name });
  await pool.getByRole("button", { name: "池设置" }).click();
  await pool.getByRole("button", { name: "编辑模型池" }).click();
  const edit = page.getByRole("dialog", { name: "编辑模型池" });
  const description = edit.getByRole("textbox", { name: "模型池简介（可选）" });
  await expect(description).toHaveValue(second.description);
  await description.fill("");
  await edit.getByRole("button", { name: "保存", exact: true }).click();
  await expect(pool).toBeVisible();
  await expect(pool.getByRole("button", { name: "模型池简介" })).toHaveCount(0);
  expect(writes[0]).toEqual({ id: second.id, name: second.name, description: "", expected_version: second.version });

  const row = pool.getByRole("row").filter({ hasText: "shared-chat" });
  await expect(row.getByText("shared-chat", { exact: true })).toHaveCount(1);
  await expect(row.getByText(model.id)).toHaveCount(0);
  await expect(row.getByRole("switch", { name: "开放模型" })).toHaveCount(0);
  const openWithoutRoute = pool.getByRole("row").filter({ hasText: "open-without-route" });
  await expect(openWithoutRoute.getByRole("button", { name: "配置路由" })).toBeVisible();
  await expect(openWithoutRoute.getByRole("switch", { name: "开放模型", checked: true })).toBeEnabled();
  await pool.screenshot({ path: info.outputPath("catalog-missing-route-desktop.png") });
  await row.getByRole("button", { name: "配置路由" }).click();
  const route = page.getByRole("dialog", { name: "配置路由" });
  await expect(route.getByRole("combobox", { name: /^公开模型（/ })).toHaveValue("shared-chat");
  expect(new URL(page.url()).pathname).toBe("/manage/platform/catalog");
  await route.screenshot({ path: info.outputPath("catalog-route-form-desktop.png") });
  expect(reads.some(url => url.pathname === `${base}/routes` && url.searchParams.get("pool_id") === second.id)).toBe(true);
  expect(reads.some(url => url.pathname === `${base}/references/models` && url.searchParams.get("model_id") === model.id)).toBe(true);
  await route.getByRole("button", { name: "返回池内模型" }).click();
  await expect(row.getByRole("button", { name: "配置路由" })).toBeFocused();
  await row.getByRole("button", { name: "配置路由" }).click();
  await route.getByRole("button", { name: "添加绑定", exact: true }).click();
  await route.locator('[data-config-path="route.bindings.0.supplier_model_id"]').getByRole("combobox").click();
  await page.getByRole("option", { name: "实验供应商线路", exact: true }).click();
  await route.getByRole("button", { name: "配置路由", exact: true }).click();
  await expect(route.getByText("操作已完成")).toBeVisible();
  expect(routeWrites).toEqual([{ configuration: { route: { public_model_id: model.id, strategy: "priority",
    bindings: [{ id: expect.any(String), supplier_model_id: "shared-supplier-id", enabled: true }],
  }, expected_version: 0 } }]);
  await route.getByRole("button", { name: "返回池内模型" }).click();
  await expect(row.getByRole("switch", { name: "开放模型" })).toBeVisible();

  const poolSearch = pool.getByRole("searchbox", { name: "搜索池内模型" });
  await poolSearch.fill("shared");
  await pool.getByRole("button", { name: "搜索", exact: true }).click();
  await expect.poll(() => reads.some(url => url.pathname === `${base}/catalog`
    && url.searchParams.get("pool_id") === second.id && url.searchParams.get("q") === "shared")).toBe(true);
  const addModels = pool.getByRole("button", { name: "批量添加公开模型", exact: true });
  const poolTitle = await pool.getAttribute("aria-labelledby");
  await addModels.click();
  const batch = page.getByRole("dialog", { name: "批量添加公开模型", exact: true });
  await expect(page.getByRole("dialog", { includeHidden: true })).toHaveCount(1);
  await expect(batch).toHaveAttribute("aria-labelledby", poolTitle!);
  const batchInput = batch.getByRole("textbox", { name: "公开模型 ID" });
  await expect(batchInput).toBeFocused();
  await batchInput.fill("shared-chat\nnew-chat");
  await batch.getByRole("button", { name: "添加 (2)", exact: true }).click();
  const returnToPool = batch.getByRole("button", { name: "返回池内模型", exact: true });
  try {
    await expect(returnToPool).toBeDisabled();
    await expect(batchInput).toBeDisabled();
    await expect(batch.getByRole("button", { name: "关闭办理面板" })).toBeDisabled();
    await page.keyboard.press("Escape");
    await expect(batch).toBeVisible();
  } finally {
    finishBatch();
  }
  await expect(batch.getByRole("listitem").filter({ hasText: "shared-chat" })).toContainText("已存在，已跳过");
  await expect(batch.getByRole("listitem").filter({ hasText: "new-chat" })).toContainText("已添加");
  await expect(batch.getByText(model.id)).toHaveCount(0);
  expect(writes[1]).toEqual({ pool_id: second.id, model_ids: ["shared-chat", "new-chat"] });
  await expect(returnToPool).toBeEnabled();
  await page.keyboard.press("Escape");
  await expect(batch).toHaveCount(0);
  await expect(pool).toBeVisible();
  await expect(page.getByRole("dialog")).toHaveCount(1);
  await expect(poolSearch).toHaveValue("shared");
  await expect(addModels).toBeFocused();
  await addModels.click();
  await batch.getByRole("button", { name: "返回池内模型", exact: true }).click();
  await expect(addModels).toBeFocused();
  await pool.getByRole("button", { name: "关闭办理面板" }).click();
  await expect(openPool).toBeFocused();

  await page.goto("/manage/platform/routes", { waitUntil: "domcontentloaded" });
  await expect(page.getByRole("heading", { name: "路由配置", exact: true, level: 1 })).toHaveCount(1);
  await expect(page.getByRole("button", { name: "配置路由" })).toHaveCount(0);
  await page.getByRole("button", { name: `${second.name} 查看池内路由` }).click();
  await pool.getByRole("button", { name: "配置路由" }).click();
  const modelChoice = route.getByRole("combobox", { name: /^公开模型（/ });
  await modelChoice.click();
  await page.getByRole("option", { name: "shared-chat", exact: true }).click();
  await expect(modelChoice).toHaveValue("shared-chat");
  const list = reads.find(url => url.pathname === `${base}/references/models` && url.searchParams.has("q"));
  expect(list?.searchParams.get("pool_id")).toBe(second.id);
});

test("shows scoped sale prices, restores the model list and locks a multiplier update", async ({ page }, info) => {
  const reads: URL[] = [], writes: unknown[] = [];
  let finishWrite!: () => void;
  const pendingWrite = new Promise<void>(resolve => { finishWrite = resolve; });
  const buyer = { buyer_id: "buyer", name: "分销经营方", multiplier: "0.8", authorization_enabled: true };
  let activated = false;
  const filler = Array.from({ length: 23 }, (_, index) => ({
    id: `model-${index}`, status: index === 1 ? "disabled" : "enabled", values: { call_name: `catalog-model-${index}`, pool_id: second.id },
  }));
  await mockWorkspace(page, async (url, method, body) => {
    if (url.pathname !== `${base}/pricing`) return;
    if (method === "POST") { writes.push(body); await pendingWrite; return { id: second.id, status: "saved" }; }
    reads.push(url);
    const wholesale = url.searchParams.get("buyer_id") === buyer.buyer_id;
    const retail = activated ? { name: "客户零售价", multiplier: "0.85" } : { name: "客户零售价", multiplier: "0.75", next_multiplier: "0.85",
      next_effective_at: "2030-01-01T00:00:00Z" };
    const targets = [retail, buyer, { buyer_id: "other", name: "另一经营方", multiplier: "1" }];
    const price = { rule: { mode: "manual", components: [{ key: "input", rate: "2", unit: "token", per: "1000000" }] } };
    const detail = { ...model, values: { ...model.values, inherited_prices: [
      { name: "客户零售价", multiplier: "0.75", available: true, price }, { ...buyer, available: true, price },
    ] } };
    const rows = [...filler, model].map((item, index) => {
      const promotion = wholesale && (item.id === model.id || index === 2);
      return { ...item, values: { ...item.values, price_summary: { status: promotion ? "promotion" : "inherited", components: [
        { component: "input", label: "输入", amount_atg: promotion ? "1" : activated ? "3" : "2", per: "1000000", unit: "token" },
        { component: "output", label: "输出", amount_atg: promotion ? "4" : "5", per: "1000000", unit: "token" },
      ] } } };
    });
    return { ...emptyPage, pricing_pools: [{ ...first, listed: true, targets: [{ name: "客户零售价", multiplier: "1" }] },
      { ...second, model_count: filler.length + 1, targets }],
      items: url.searchParams.has("summary_only") ? [] : url.searchParams.has("model_id") ? [detail] : rows,
    };
  });
  await page.goto("/manage/platform/pricing", { waitUntil: "domcontentloaded" });
  await expect(page.getByRole("heading", { name: "模型与定价", exact: true, level: 1 })).toHaveCount(1);
  await expect(page.getByText("零售 ×0.75", { exact: true })).toBeVisible();
  await expect(page.getByText("供货 ×0.8–1", { exact: true })).toBeVisible();
  await expect(page.getByText(buyer.name, { exact: true })).toHaveCount(0);
  await page.screenshot({ path: info.outputPath("pricing-pools-desktop.png") });
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(page.getByText("零售 ×0.75", { exact: true })).toBeVisible();
  await expect(page.getByText("供货 ×0.8–1", { exact: true })).toBeVisible();
  await page.screenshot({ path: info.outputPath("pricing-pools-phone.png") });
  await page.setViewportSize({ width: 1365, height: 960 });

  await page.getByRole("button", { name: `${second.name} 查看池内模型` }).click();
  const pool = page.getByRole("dialog", { name: second.name });
  const target = pool.getByRole("listitem").filter({ has: page.getByText("shared-chat", { exact: true }) });
  await expect(pool.getByText("默认跟随池价格", { exact: true })).toHaveCount(1);
  await expect(target.getByText("继承池价格", { exact: true })).toHaveClass(/sr-only/);
  const retailReads = () => reads.filter(url => url.searchParams.get("pool_id") === second.id && !url.searchParams.has("buyer_id")).length;
  const beforeActivation = retailReads();
  activated = true;
  await expect.poll(retailReads, { timeout: 10_000 }).toBeGreaterThan(beforeActivation);
  await expect(target.getByText("3", { exact: true })).toBeVisible();
  await expect(target.getByText("尚未上架", { exact: true })).toBeVisible();
  await expect(pool.getByRole("combobox", { name: "售价对象" })).toHaveValue("");
  await pool.getByRole("combobox", { name: "售价对象" }).selectOption(buyer.buyer_id);
  await expect(target.getByText("限时促销价", { exact: true })).toBeVisible();
  await expect(pool.getByText("默认跟随池价格", { exact: true })).toHaveCount(1);
  expect(reads.some(url => url.searchParams.get("pool_id") === second.id && url.searchParams.get("buyer_id") === buyer.buyer_id &&
    url.searchParams.get("price_summary") === "true")).toBe(true);
  expect(reads.every(url => !url.searchParams.has("model_id"))).toBe(true);
  await pool.screenshot({ path: info.outputPath("pool-price-list-desktop.png") });
  await page.setViewportSize({ width: 390, height: 844 });
  expect(await pool.evaluate(element => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
  await pool.screenshot({ path: info.outputPath("pool-price-list-phone.png") });
  await page.setViewportSize({ width: 1365, height: 960 });

  const open = target.getByRole("button", { name: "shared-chat · 计费与价格" });
  await open.scrollIntoViewIfNeeded();
  const scrollBeforeOpen = await pool.evaluate(element => element.scrollTop);
  expect(scrollBeforeOpen).toBeGreaterThan(0);
  await open.press("Enter");
  const detail = page.getByRole("dialog", { name: "shared-chat" });
  await expect(detail).toBeVisible();
  await expect(page.getByRole("dialog")).toHaveCount(1);
  await expect(detail.getByRole("combobox", { name: "定价对象" })).toHaveValue(buyer.buyer_id);
  await expect(detail.getByText("继承池价格 × 0.8", { exact: true })).toBeVisible();
  expect(reads.find(url => url.searchParams.has("model_id"))?.searchParams.get("model_id")).toBe(model.id);
  expect(await detail.evaluate(element => element.scrollTop)).toBe(0);
  await detail.getByRole("button", { name: "返回池内模型" }).click();
  await expect(open).toBeFocused();
  await expect(pool.getByRole("combobox", { name: "售价对象" })).toHaveValue(buyer.buyer_id);
  expect(await pool.evaluate(element => element.scrollTop)).toBe(scrollBeforeOpen);

  await pool.getByRole("button", { name: "池设置" }).click();
  await pool.getByRole("button", { name: "设置池倍率" }).click();
  const form = page.getByRole("dialog", { name: "设置池倍率" });
  await form.getByRole("checkbox", { name: buyer.name }).check();
  await form.getByRole("checkbox", { name: "分别调整倍率" }).check();
  await form.getByLabel("客户零售价 的倍率").fill("1.15");
  await form.getByLabel("分销经营方 的倍率").fill("0.8");
  await form.getByRole("button", { name: "保存池倍率" }).click();
  try {
    await expect(form.getByRole("button", { name: "返回池内模型" })).toBeDisabled();
    await expect(form.getByRole("button", { name: "关闭办理面板" })).toBeDisabled();
    await page.keyboard.press("Escape");
    await expect(form).toBeVisible();
  } finally {
    finishWrite();
  }
  await expect(form.getByText("操作已完成")).toBeVisible();
  await form.getByRole("button", { name: "返回池内模型" }).click();
  await expect(pool.getByRole("button", { name: "池设置" })).toBeFocused();
  expect(writes).toEqual([{ configuration: { action: "pool_pricing", pool_id: second.id, expected_version: 4,
    targets: [{ multiplier: "1.15" }, { buyer_id: buyer.buyer_id, multiplier: "0.8" }] } }]);
});

test("truncates pool introductions in aligned rows and shows the full text on a phone", async ({ page }, info) => {
  const description = `Studio multimodal catalogs ${"with independent public model routes ".repeat(14)}\n${"long-unbroken-model-group-".repeat(8)}`;
  const longPool = { ...second, name: "多模态模型测试池", description };
  await mockWorkspace(page, url => {
    if (url.pathname === `${base}/model-pools`) return { items: [first, longPool] };
    if (url.pathname === `${base}/catalog`) return { ...emptyPage, items: [model] };
  }, ["catalog.read"]);
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/manage/platform/catalog", { waitUntil: "domcontentloaded" });
  await expect(page.getByRole("button", { name: "创建模型池" })).toHaveCount(0);
  const sidebar = page.locator("aside.th-sidebar");
  const collapsedNav = page.getByRole("button", { name: "打开工作台导航" });
  const closedHeight = (await sidebar.boundingBox())!.height;
  expect(closedHeight).toBeLessThan(88);
  await collapsedNav.click();
  await expect(page.getByRole("navigation", { name: "移动工作台", exact: true })).toBeVisible();
  expect((await sidebar.boundingBox())!.height).toBeGreaterThan(closedHeight + 44);
  await page.getByRole("button", { name: "收起工作台导航" }).click();
  expect((await sidebar.boundingBox())!.height).toBe(closedHeight);
  const row = page.locator("section.th-card").filter({ has: page.getByRole("heading", { name: longPool.name, exact: true }) });
  const clipped = row.locator("p");
  await expect(clipped).toBeVisible();
  expect(await clipped.evaluate(element => element.scrollHeight - element.clientHeight)).toBeGreaterThan(40);
  expect(await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(1);
  await page.screenshot({ path: info.outputPath("catalog-pools-phone.png") });

  await row.getByRole("button", { name: `${longPool.name} 查看池内模型` }).click();
  const pool = page.getByRole("dialog", { name: longPool.name });
  await expect(pool.getByRole("button", { name: "批量添加公开模型" })).toHaveCount(0);
  await expect(pool.getByRole("button", { name: "配置路由" })).toHaveCount(0);
  await pool.getByRole("button", { name: "模型池简介" }).click();
  const full = pool.getByText(description, { exact: true });
  await expect(full).toBeVisible();
  expect(await full.evaluate(element => element.getAttribute("hidden"))).toBeNull();
  expect(await pool.evaluate(element => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
  await pool.screenshot({ path: info.outputPath("catalog-pool-phone.png") });
});
