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
    if (url.pathname === "/api/v1/public/context") return route.fulfill({ json: { brand, operator, theme: {}, availability: [], payment_methods: [] } });
    if (url.pathname === "/api/v1/auth/me") return route.fulfill({ json: { kind: "staff", staff: { id: "owner", email: "owner@example.test", display_name: "平台主管" }, workspaces: [{ operator, permissions }], csrf_token: "synthetic-csrf" } });
    const result = await handle(url, request.method(), request.method() === "GET" ? null : request.postDataJSON());
    return route.fulfill({ json: result ?? emptyPage });
  });
}

test("copies a pool from its settings and opens the destination without the source filters", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const copied = { ...second, id: "00000000-0000-0000-0000-000000000003", name: "新渠道模型池", description: "独立维护的简介", version: 1 };
  const catalogReads: URL[] = [];
  const copyAttempts: { key?: string; body: unknown }[] = [];
  await mockWorkspace(page, url => {
    if (url.pathname === `${base}/model-pools`) return { items: [second] };
    if (url.pathname !== `${base}/catalog`) return;
    catalogReads.push(url);
    const destination = url.searchParams.get("pool_id") === copied.id;
    return { ...emptyPage, items: [destination ? { ...model, id: "copied-model", values: { ...model.values, pool_id: copied.id } } : model] };
  });
  await page.route(`**${base}/model-pools/${second.id}/copy`, async route => {
    const request = route.request();
    expect(request.method()).toBe("POST");
    copyAttempts.push({ key: request.headers()["idempotency-key"], body: request.postDataJSON() });
    if (copyAttempts.length === 1) return route.abort("failed");
    return route.fulfill({ json: copied });
  });

  await page.goto("/manage/platform/catalog", { waitUntil: "domcontentloaded" });
  const search = page.getByRole("searchbox", { name: "搜索分组、模型池或模型" });
  await search.fill("shared-chat");
  await search.press("Enter");
  await page.getByRole("button", { name: `${second.name} 查看池内模型` }).click();
  const source = page.getByRole("dialog", { name: second.name });
  await expect(source.getByRole("searchbox", { name: "搜索池内模型" })).toHaveValue("shared-chat");
  async function openCopy() {
    await source.getByRole("button", { name: "池设置" }).click();
    await source.getByRole("button", { name: "复制模型池" }).click();
  }
  await openCopy();
  const form = page.getByRole("dialog", { name: "复制模型池" });
  const name = form.getByRole("textbox", { name: "模型池名称" });
  const description = form.getByRole("textbox", { name: "模型池简介（可选）" });
  await expect(name).toBeFocused();
  await expect(name).toHaveValue(`${second.name} 副本`);
  await expect(description).toHaveValue(second.description);
  await expect(form.getByText(/新池初始未上架，定价和授权单独管理/)).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(source).toBeVisible();
  await expect(source.getByRole("button", { name: "池设置" })).toBeFocused();
  expect(copyAttempts).toHaveLength(0);

  await openCopy();
  await name.fill(copied.name);
  await description.fill(copied.description);
  await form.getByRole("button", { name: "保存", exact: true }).click();
  const retry = form.getByRole("button", { name: "重试本次操作" });
  await expect(retry).toBeVisible();
  await expect(name).toBeDisabled();
  await expect(form.getByRole("button", { name: "关闭办理面板" })).toBeEnabled();
  await retry.click();

  const destination = page.getByRole("dialog", { name: copied.name });
  await expect(destination.getByText("shared-chat", { exact: true })).toBeVisible();
  await expect(destination.getByRole("searchbox", { name: "搜索池内模型" })).toHaveValue("");
  await destination.getByRole("button", { name: "模型池简介" }).click();
  await expect(destination.getByText(copied.description, { exact: true })).toBeVisible();
  expect(copyAttempts).toHaveLength(2);
  expect(copyAttempts[0].key).toMatch(/^[a-f\d-]{36}$/i);
  expect(copyAttempts[0].body).toEqual({ name: copied.name, description: copied.description });
  expect(copyAttempts[1]).toEqual(copyAttempts[0]);
  expect(catalogReads.some(url => url.searchParams.get("pool_id") === copied.id && !url.searchParams.has("q"))).toBe(true);
});

test("archives a model in its pool and restores the same record with availability off", async ({ page }) => {
  const commands: { action: string; body: unknown }[] = [];
  let archived = false, enabled = true, archiveVersion = 0;
  const row = () => ({ ...model, status: archived ? "archived" : "configured", version: 8,
    allowed_actions: [archived ? "restore" : "archive"],
    values: { ...model.values, enabled, archive_version: archiveVersion, route_configured: true },
  });
  const catalog = { ...emptyPage, operations: [{ ...routeOperation, path: `${base}/catalog`, label: "编辑模型" }] };
  await mockWorkspace(page, (url, method, body) => {
    if (url.pathname === `${base}/model-pools`) return { items: [second] };
    if (url.pathname === `${base}/catalog`) return { ...catalog, items: archived ? [] : [row()] };
    if (url.pathname === `${base}/model-pools/${second.id}/models`) {
      expect(url.searchParams.get("archived")).toBe("true");
      expect(url.searchParams.get("q")).toBe("shared-chat");
      return { ...catalog, items: archived ? [row()] : [] };
    }
    if (url.pathname === `${base}/public-model-batches`) {
      expect(body).toEqual({ pool_id: second.id, model_ids: ["shared-chat"] });
      return { items: [{ id: model.id, call_name: "shared-chat", status: "archived" }] };
    }
    const action = url.pathname.split("/").at(-1);
    if (method === "POST" && action && ["archive", "restore"].includes(action)) {
      expect(url.pathname).toBe(`${base}/catalog/${model.id}/${action}`);
      commands.push({ action, body });
      archived = action === "archive";
      enabled = false;
      archiveVersion++;
      return { id: model.id, status: archived ? "archived" : "restored" };
    }
    if (method === "POST" && action === "availability") throw new Error("The model must stay closed after recovery");
  });

  await page.goto("/manage/platform/catalog");
  await page.getByRole("button", { name: `${second.name} 查看池内模型`, exact: true }).click();
  const pool = page.getByRole("dialog", { name: second.name, exact: true });
  const modelRow = pool.getByRole("row").filter({ hasText: "shared-chat" });
  await expect(modelRow.getByRole("switch", { name: "开放模型" })).toHaveAttribute("aria-checked", "true");
  await modelRow.getByRole("button", { name: "归档模型", exact: true }).click();
  const archive = page.getByRole("dialog", { name: "归档模型", exact: true });
  await expect(archive.getByText(/模型 ID 仍保留在此池/)).toBeVisible();
  await archive.getByRole("button", { name: "返回池内模型" }).click();
  expect(commands).toHaveLength(0);
  await modelRow.getByRole("button", { name: "归档模型", exact: true }).click();
  await archive.getByRole("button", { name: "确认归档" }).click();
  await expect(pool.getByText("模型已归档", { exact: true })).toBeVisible();
  await expect(modelRow).toHaveCount(0);

  await pool.getByRole("button", { name: "批量添加公开模型" }).click();
  const batch = page.getByRole("dialog", { name: "批量添加公开模型" });
  await batch.getByRole("textbox", { name: "公开模型 ID" }).fill("shared-chat");
  await batch.getByRole("button", { name: "添加 (1)", exact: true }).click();
  await batch.getByRole("button", { name: "已归档，可在已归档中恢复" }).click();
  await expect(pool.getByRole("button", { name: "已归档", exact: true })).toHaveAttribute("aria-pressed", "true");
  await expect(pool.getByRole("searchbox")).toHaveValue("shared-chat");
  await expect(modelRow).toBeVisible();
  await expect(modelRow.getByRole("switch")).toHaveCount(0);
  await modelRow.getByRole("button", { name: "恢复模型" }).click();
  const restore = page.getByRole("dialog", { name: "恢复模型", exact: true });
  await expect(restore.getByText(/恢复后模型保持停用/)).toBeVisible();
  await restore.getByRole("button", { name: "确认恢复" }).click();
  await expect(pool.getByText("模型已恢复，仍未开放", { exact: true })).toBeVisible();
  await expect(modelRow).toHaveCount(0);
  await pool.getByRole("button", { name: "池内模型", exact: true }).click();
  await expect(modelRow.getByRole("switch", { name: "开放模型" })).toHaveAttribute("aria-checked", "false");
  expect(commands).toEqual([{ action: "archive", body: { expected_version: 0 } }, { action: "restore", body: { expected_version: 1 } }]);
});

test("shows routed capabilities read-only, restricts the manual list and can return to route mode", async ({ page }) => {
  const routeCapabilities = [{ operation: "chat" }, { operation: "responses" }];
  type Mode = "route" | "manual";
  type Draft = { model: { id: string; capability_mode: Mode; capabilities?: typeof routeCapabilities }; expected_version: number; effective_at?: string };
  const writes: Draft[] = [];
  let version = 8, mode: Mode = "route", capabilities = routeCapabilities;
  await mockWorkspace(page, (url, method, body) => {
    if (url.pathname === `${base}/model-pools`) return { items: [second] };
    if (url.pathname !== `${base}/catalog`) return;
    if (method === "POST") {
      const { configuration } = body as { configuration: Draft };
      writes.push(configuration);
      mode = configuration.model.capability_mode;
      capabilities = configuration.model.capabilities ?? routeCapabilities;
      version++;
      return { id: model.id, status: "announced" };
    }
    return { ...emptyPage, operations: [{ ...routeOperation, path: `${base}/catalog`, label: "编辑模型" }],
      items: [{ ...model, version, values: { ...model.values, enabled: true, route_configured: true, capability_mode: mode,
        capabilities, route_capabilities: routeCapabilities, capability_effective_at_required: true,
      } }],
    };
  });

  await page.goto("/manage/platform/catalog");
  await page.getByRole("button", { name: `${second.name} 查看池内模型`, exact: true }).click();
  const edit = page.getByRole("button", { name: "编辑模型", exact: true });
  await edit.click();
  const editor = page.getByRole("dialog", { name: "编辑模型", exact: true });
  const scope = editor.getByRole("group", { name: "对客户开放的能力" });
  await expect(scope.getByText("跟随已启用的线路", { exact: true })).toBeVisible();
  await expect(scope.getByText("对话", { exact: true })).toBeVisible();
  await expect(scope.getByText("Responses", { exact: true })).toBeVisible();
  await expect(scope.getByRole("checkbox")).toHaveCount(0);
  await scope.getByRole("button", { name: "手动调整能力" }).click();
  await expect(scope.getByRole("checkbox")).toHaveCount(2);
  await scope.getByRole("checkbox", { name: "Responses", exact: true }).uncheck();
  const save = editor.getByRole("button", { name: "保存", exact: true });
  await expect(save).toBeDisabled();
  await editor.getByLabel("生效时间").fill("2030-06-01T10:00");
  await save.click();
  await expect(editor.getByText("变更已安排生效", { exact: true })).toBeVisible();
  expect(writes[0]).toMatchObject({ model: { id: model.id, capability_mode: "manual", capabilities: [{ operation: "chat" }] }, expected_version: 8, effective_at: expect.any(String) });
  await editor.getByRole("button", { name: "返回池内模型" }).click();

  await edit.click();
  await expect(scope.getByText("手动选择", { exact: true })).toBeVisible();
  await expect(scope.getByText("Responses", { exact: true })).toHaveCount(0);
  await scope.getByRole("button", { name: "回到随路由" }).click();
  await expect(scope.getByText("Responses", { exact: true })).toBeVisible();
  await editor.getByLabel("生效时间").fill("2030-06-01T10:15");
  await save.click();
  await expect(editor.getByText("变更已安排生效", { exact: true })).toBeVisible();
  expect(writes[1]).toMatchObject({ model: { id: model.id, capability_mode: "route" }, expected_version: 9, effective_at: expect.any(String) });
  expect(writes[1].model).not.toHaveProperty("capabilities");
});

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
  await edit.getByLabel("分组名称（可选）").fill("亚太");
  await edit.getByLabel("转发方式").selectOption("direct");
  await edit.getByRole("button", { name: "保存", exact: true }).click();
  await expect(pool).toBeVisible();
  await expect(pool.getByRole("button", { name: "模型池简介" })).toHaveCount(0);
  expect(writes[0]).toEqual({ id: second.id, name: second.name, description: "", group_name:"亚太", forwarding:"direct", expected_version: second.version });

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

test("shows the shared service price, restores the model list and locks a multiplier update", async ({ page }, info) => {
  const reads: URL[] = [], writes: unknown[] = [];
  let finishWrite!: () => void;
  const pendingWrite = new Promise<void>(resolve => { finishWrite = resolve; });
  const buyer = { buyer_id: "buyer", name: "分销经营方", multiplier: "0.8", authorization_enabled: true };
  const pendingAt = new Date(Date.now()+4000).toISOString();
  let activated = false;
  const filler = Array.from({ length: 23 }, (_, index) => ({
    id: `model-${index}`, status: index === 1 ? "disabled" : "enabled", values: { call_name: `catalog-model-${index}`, pool_id: second.id },
  }));
  await mockWorkspace(page, async (url, method, body) => {
    if (url.pathname !== `${base}/pricing`) return;
    if (method === "POST") { writes.push(body); await pendingWrite; return { id: second.id, status: "saved" }; }
    reads.push(url);

    const retail = activated ? { name: "统一服务价", multiplier: "0.85" } : { name: "统一服务价", multiplier: "0.75", next_multiplier: "0.85",
      next_effective_at: pendingAt };
    const targets = [retail, buyer, { buyer_id: "other", name: "另一经营方", multiplier: "1" }];
    const price = { rule: { mode: "manual", components: [{ key: "input", rate: "2", unit: "token", per: "1000000" }] } };
    const detail = { ...model, values: { ...model.values, inherited_prices: [
      { name: "统一服务价", multiplier: retail.multiplier, available: true, price },
    ] } };
    const rows = [...filler, model].map((item, index) => {
      const promotion = index === 2;
      return { ...item, values: { ...item.values, price_summary: { status: promotion ? "promotion" : "inherited", components: [
        { component: "input", label: "输入", amount_atg: promotion ? "1" : activated ? "3" : "2", per: "1000000", unit: "token" },
        { component: "output", label: "输出", amount_atg: promotion ? "4" : "5", per: "1000000", unit: "token" },
      ] } } };
    });
    return { ...emptyPage, pricing_pools: [{ ...first, listed: true, targets: [{ name: "统一服务价", multiplier: "1" }] },
      { ...second, model_count: filler.length + 1, targets }],
      items: url.searchParams.has("summary_only") ? [] : url.searchParams.has("model_id") ? [detail] : rows,
    };
  });
  await page.goto("/manage/platform/pricing", { waitUntil: "domcontentloaded" });
  await expect(page.getByRole("heading", { name: "模型与定价", exact: true, level: 1 })).toHaveCount(1);
  await expect(page.getByRole("button", { name: second.name, exact:true }).getByLabel("价格倍率 0.75×")).toBeVisible();
  await expect(page.getByText(/供货 ×/)).toHaveCount(0);
  await expect(page.getByText(buyer.name, { exact: true })).toHaveCount(0);
  await page.screenshot({ path: info.outputPath("pricing-pools-desktop.png") });
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(page.getByRole("button", { name: second.name, exact:true }).getByLabel("价格倍率 0.75×")).toBeVisible();
  await expect(page.getByText(/供货 ×/)).toHaveCount(0);
  await page.screenshot({ path: info.outputPath("pricing-pools-phone.png") });
  await page.setViewportSize({ width: 1365, height: 960 });

  await page.getByRole("button", { name: second.name }).click();
  const pool = page.getByRole("region", { name: second.name });
  const target = pool.getByRole("row").filter({ has: page.getByText("shared-chat", { exact: true }) });
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(target.getByText("继承池价格", { exact: true })).toBeVisible();
  const retailReads = () => reads.filter(url => url.searchParams.get("pool_id") === second.id && !url.searchParams.has("buyer_id")).length;
  const beforeActivation = retailReads();
  activated = true;
  await expect.poll(retailReads, { timeout: 10_000 }).toBeGreaterThan(beforeActivation);
  await expect(target.getByText("3", { exact: true })).toBeVisible();
  await expect(target.getByText("本方未上架", { exact: true })).toBeVisible();
  await expect(pool.getByRole("combobox", { name: "售价对象" })).toHaveCount(0);
  await expect(pool.getByText("限时促销价", { exact: true })).toHaveCount(1);
  expect(reads.every(url => !url.searchParams.has("buyer_id"))).toBe(true);
  expect(reads.some(url => url.searchParams.get("pool_id") === second.id && url.searchParams.get("price_summary") === "true")).toBe(true);
  expect(reads.every(url => !url.searchParams.has("model_id"))).toBe(true);
  await pool.screenshot({ path: info.outputPath("pool-price-list-desktop.png") });
  await page.setViewportSize({ width: 390, height: 844 });
  expect(await pool.evaluate(element => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
  await pool.screenshot({ path: info.outputPath("pool-price-list-phone.png") });
  await page.setViewportSize({ width: 1365, height: 960 });

  const open = target.getByRole("button", { name: "shared-chat · 计费与价格" });
  await open.scrollIntoViewIfNeeded();
  const scrollBeforeOpen = await page.evaluate(() => window.scrollY);
  expect(scrollBeforeOpen).toBeGreaterThan(0);
  await open.press("Enter");
  const detail = page.getByRole("dialog", { name: "shared-chat" });
  await expect(detail).toBeVisible();
  await expect(page.getByRole("dialog")).toHaveCount(1);
  await expect(detail.getByRole("combobox", { name: "定价对象" })).toHaveCount(0);
  await expect(detail.getByText("继承池价格 × 0.85", { exact: true })).toBeVisible();
  expect(reads.find(url => url.searchParams.has("model_id"))?.searchParams.get("model_id")).toBe(model.id);
  expect(await detail.evaluate(element => element.scrollTop)).toBe(0);
  await detail.getByRole("button", { name: "返回池内模型" }).click();
  await expect(open).toBeFocused();
  await expect(pool.getByRole("combobox", { name: "售价对象" })).toHaveCount(0);
  expect(await page.evaluate(() => window.scrollY)).toBe(scrollBeforeOpen);

  await pool.getByRole("button", { name: "设置池倍率" }).click();
  const form = page.getByRole("dialog", { name: "设置池倍率" });
  await expect(form.getByRole("checkbox", { name: buyer.name })).toHaveCount(0);
  await form.getByLabel("基准价倍率").fill("1.15");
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
  await expect(pool.getByRole("button", { name: "设置池倍率" })).toBeFocused();
  expect(writes).toEqual([{ configuration: { action: "pool_pricing", pool_id: second.id, expected_version: 4,
    targets: [{ multiplier: "1.15" }] } }]);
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
  const row = page.getByRole("region",{name:longPool.name,exact:true});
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

test("restores a pool and its price filter after a reload and closes to the original search",async({page})=>{
  const lookups:URL[]=[];
  await mockWorkspace(page,(url,method)=>{
    if(url.pathname!==base+"/pricing"||method!=="GET")return;
    lookups.push(url);
    return {...emptyPage,pricing_pools:[{...second,targets:[{name:"统一服务价",multiplier:"0.75"}]}],
      items:url.searchParams.has("summary_only")?[]:[model]};
  });
  await page.goto("/manage/platform/pricing?q=shared");
  const region=page.getByRole("region",{name:second.name});
  await expect(region.getByRole("searchbox")).toHaveValue("shared");
  await page.getByRole("button",{name:second.name,exact:true}).click();
  const filter=region.getByRole("button",{name:/缺价/});
  await filter.click();
  await expect.poll(()=>new URL(page.url()).searchParams.get("price_status")).toBe("missing");
  await expect(region.getByText("shared-chat",{exact:true})).toBeVisible();
  lookups.length=0;
  await page.reload();
  await expect(filter).toHaveAttribute("aria-pressed","true");
  await expect(region.getByText("shared-chat",{exact:true})).toBeVisible();
  expect(lookups.some(url=>url.searchParams.get("pool_id")===second.id&&url.searchParams.get("price_status")==="missing"&&url.searchParams.get("q")==="shared")).toBe(true);
  await page.goBack();
  await expect(filter).toHaveAttribute("aria-pressed","false");
  await expect(region.getByRole("searchbox")).toHaveValue("shared");
  await page.goForward();
  await expect(filter).toHaveAttribute("aria-pressed","true");
  await expect(page.getByRole("dialog")).toHaveCount(0);
});

test("removes a live price editor on permission downgrade and rejects the old deep link",async({page})=>{
  const permissions=["*"];
  const requests:string[]=[];
  await mockWorkspace(page,url=>{
    if(url.pathname!==base+"/pricing")return;
    requests.push(url.pathname);
    return {...emptyPage,pricing_pools:[{...first,listed:true,targets:[{name:"统一服务价",multiplier:"0.75"}]}]};
  },permissions);
  await page.goto("/manage/platform/pricing");
  await page.getByRole("button",{name:"设置池倍率"}).click();
  await expect(page.getByRole("dialog")).toContainText("设置池倍率");
  const deep=page.url();
  permissions.splice(0,1,"overview.read");
  await page.evaluate(()=>window.dispatchEvent(new StorageEvent("storage",{key:"tokstudio:session-change"})));
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(page.getByText("没有查看权限")).toBeVisible();
  const n=requests.length;
  await page.goto(deep);
  await expect(page.getByText("没有查看权限")).toBeVisible();
  await expect(page.getByRole("button",{name:"设置池倍率"})).toHaveCount(0);
  expect(requests).toHaveLength(n);
});

test("tablet shows what the pool count means and searches only for authorized pricing actions", async ({page}) => {
  const permissions = ["pricing.read", "sales.manage"];
  await mockWorkspace(page, url => {
    if (url.pathname !== base + "/pricing") return;
    return {...emptyPage, pricing_pools:[{...first,model_count:6,open_count:4,targets:[{name:"统一服务价",multiplier:"0.75"}]}]};
  }, permissions);
  await page.setViewportSize({width:1024,height:768});
  await page.goto("/manage/platform/pricing");
  const pool=page.getByRole("region",{name:first.name,exact:true});
  const tile=page.getByRole("button",{name:first.name,exact:true});
  const openLabel=tile.getByText("已开放 4",{exact:true});
  await expect(openLabel).toBeVisible();
  expect((await openLabel.boundingBox())?.width).toBeGreaterThan(8);
  await expect(tile).toContainText("6 个模型");
  await expect(pool.getByRole("button",{name:"设置池倍率"})).toBeVisible();
  const search = page.getByRole("button",{name:"搜索页面和操作",exact:true});
  const dialog = page.getByRole("dialog",{name:"搜索页面和操作"});
  await search.click();
  await dialog.getByRole("textbox").fill("倍率");
  const link = dialog.getByRole("link");
  await expect(link).toHaveCount(1);
  await expect(link).toContainText("整池倍率");
  await expect(link).toHaveAttribute("href","/manage/platform/pricing");
  await page.keyboard.press("Escape");
  permissions.pop();
  await page.reload();
  await expect(pool).toBeVisible();
  await expect(pool.getByRole("button",{name:"设置池倍率"})).toHaveCount(0);
  await expect(pool.getByRole("button",{name:"查看池倍率"})).toBeVisible();
  await search.click();
  await dialog.getByRole("textbox").fill("倍率");
  await expect(dialog.getByRole("status")).toHaveText("没有匹配的页面");
  await dialog.getByRole("textbox").fill("定价");
  await expect(link).toHaveCount(1);
});

test("includes groups from later pages without loading unselected price books", async ({ page }) => {
  const summaries: string[] = [], books: string[] = [];
  const gemini = { ...first, id: "gemini", name: "Gemini Image", group_name: "Gemini" };
  const grok = { ...second, id: "grok", name: "Grok Direct", group_name: "Grok",
    targets: [{ name: "统一服务价", multiplier: "0.18" }, { name: "Retail", buyer_id: "shop", authorization_enabled: true }] };
  await mockWorkspace(page, url => {
    if (url.pathname !== base + "/pricing") return;
    if (url.searchParams.has("summary_only")) {
      const after = url.searchParams.get("pool_cursor") || "";
      summaries.push(after);
      return { ...emptyPage, next_pool_cursor: after ? "" : second.id, pricing_pools: after ? [gemini,grok] :
        [{ ...first, group_name: "Claude" }, { ...second, group_name: "OpenAI" }] };
    }
    const id = url.searchParams.get("pool_id") || "";
    books.push(id);
    return { ...emptyPage, items:[{ ...model, values: { pool_id: id, call_name: id+"-model" } }] };
  });
  await page.goto("/manage/platform/pricing");
  const groups = page.getByRole("group", { name: "分组", exact:true });
  await expect(groups.getByRole("button")).toHaveCount(4);
  await expect(page.getByRole("heading",{name:first.id+"-model"})).toBeVisible();
  expect(summaries).toEqual(["", second.id]);
  expect(books).toEqual([first.id]);
  await groups.getByRole("button",{name:/Gemini/}).click();
  await expect(page.getByRole("heading",{name:"gemini-model"})).toBeVisible();
  await groups.getByRole("button",{name:/Grok/}).click();
  await expect(page.getByRole("button",{ name:grok.name }).getByLabel("价格倍率 0.18×")).toBeVisible();
  const table = page.getByRole("region",{name:grok.name});
  await expect(table.getByRole("heading",{name:"grok-model"})).toBeVisible();
  await expect(table.getByText(/授权下级.*Retail/)).toBeVisible();
  expect(books).toEqual([first.id,gemini.id,grok.id]);
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await page.goto("/manage/platform/pricing?pool=gone&pool_action=multipliers");
  await expect(page.getByText("模型池暂不可用")).toBeVisible();
  await expect(page.getByRole("dialog")).toHaveCount(0);
});
