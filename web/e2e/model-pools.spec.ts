import { expect, test, type Page } from "@playwright/test";

const base = "/api/v1/operators/platform";
const operator = { id: "platform", name: "TokenHub", kind: "platform", brand_id: "brand", theme: {} };
const brand = { id: "brand", name: "TokenHub", api_base_url: "https://api.example.test/v1", theme: {} };
const emptyPage = { title: "", description: "", items: [], columns: [], operations: [], row_operations: [] };
const first = { id: "00000000-0000-0000-0000-000000000001", name: "Malaysia专属池", description: "原有模型", model_count: 1, version: 1 };
const second = { id: "00000000-0000-0000-0000-000000000002", name: "实验模型池", description: "同名模型的独立线路", model_count: 1, version: 4 };
const model = { id: "second-internal-id", status: "not_listed", values: { call_name: "shared-chat", pool_id: second.id } };

async function mockWorkspace(page: Page, handle: (url: URL, method: string, body: unknown) => unknown) {
  await page.route("**/api/v1/**", async route => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.pathname === "/api/v1/public/context") return route.fulfill({ json: { brand, operator, theme: {}, monetary: { currency: "USD", atg_per_unit: "1", status: "locked", version: 1 }, availability: [], payment_methods: [] } });
    if (url.pathname === "/api/v1/auth/me") return route.fulfill({ json: { kind: "staff", staff: { id: "owner", email: "owner@example.test", display_name: "平台主管" }, workspaces: [{ operator, permissions: ["*"] }], csrf_token: "synthetic-csrf" } });
    return route.fulfill({ json: handle(url, request.method(), request.method() === "GET" ? null : request.postDataJSON()) ?? emptyPage });
  });
}

test("scopes same-name drafts and route choices to the selected model pool", async ({ page }) => {
  const reads: URL[] = [];
  const writes: unknown[] = [];
  let pools = [first, second];
  await mockWorkspace(page, (url, method, body) => {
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
    if (url.pathname === `${base}/catalog`) return { ...emptyPage, items: [model] };
    if (url.pathname === `${base}/public-model-batches`) {
      writes.push(body);
      return { items: [{ id: model.id, call_name: "shared-chat", status: "existing" }] };
    }
    if (url.pathname === `${base}/routes`) return { ...emptyPage, operations: [{ name: "save", label: "配置路由", method: "POST", path: `${base}/routes`, fields: [{ name: "configuration", label: "配置 JSON", kind: "json" }] }] };
    if (url.pathname === `${base}/references/models`) return { items: [{ value: model.id, label: "shared-chat", defaults: { pool_id: second.id, routing_version: 0, route_strategy: "priority", route_bindings: [] } }] };
  });
  const poolCard = (name: string) => page.locator("section.th-card").filter({ has: page.getByRole("heading", { name, exact: true }) });
  await page.goto("/manage/platform/catalog");
  await poolCard(second.name).getByRole("button", { name: "编辑模型池" }).click();
  const edit = page.getByRole("dialog", { name: "编辑模型池" });
  const description = edit.getByRole("textbox", { name: "模型池简介（可选）" });
  await expect(description).toHaveValue(second.description);
  await description.fill("");
  await edit.getByRole("button", { name: "保存", exact: true }).click();
  await expect(edit).toHaveCount(0);
  expect(writes[0]).toEqual({ id: second.id, name: second.name, description: "", expected_version: second.version });
  await poolCard(second.name).getByRole("button", { name: "查看池内模型" }).click();
  const pool = page.getByRole("dialog", { name: second.name });
  await pool.getByRole("button", { name: "批量添加公开模型" }).click();
  const batch = page.getByRole("dialog", { name: "批量添加公开模型" });
  await batch.getByRole("textbox", { name: "公开模型 ID" }).fill("shared-chat");
  await batch.getByRole("button", { name: "添加 (1)", exact: true }).click();
  await expect(batch.getByText("shared-chat", { exact: true })).toBeVisible();
  await expect(batch.getByText(model.id)).toHaveCount(0);
  expect(writes[1]).toEqual({ pool_id: second.id, model_ids: ["shared-chat"] });
  expect(reads.find(url => url.pathname === `${base}/catalog`)?.searchParams.get("pool_id")).toBe(second.id);

  await page.goto("/manage/platform/routes");
  await expect(page.getByRole("button", { name: "配置路由" })).toHaveCount(0);
  await poolCard(second.name).getByRole("button", { name: "查看池内路由" }).click();
  await pool.getByRole("button", { name: "配置路由" }).click();
  const route = page.getByRole("dialog", { name: "配置路由" });
  const modelChoice = route.getByRole("combobox", { name: /^公开模型（/ });
  await modelChoice.click();
  await page.getByRole("option", { name: "shared-chat", exact: true }).click();
  await expect(modelChoice).toHaveValue("shared-chat");
  const list = reads.find(url => url.pathname === `${base}/references/models` && url.searchParams.has("q"));
  expect(list?.searchParams.get("pool_id")).toBe(second.id);
  expect(reads.some(url => url.pathname === `${base}/references/models` && url.searchParams.get("model_id") === model.id)).toBe(true);
});

test("opens prices on demand and saves separate multipliers for selected targets", async ({ page }) => {
  const reads: URL[] = [], writes: unknown[] = [];
  const targets = [{ name: "客户零售价", multiplier: "1" }, ...[1, 2, 3].map(index => ({ buyer_id: `existing-${index}`, name: `已配置下级 ${index}`, multiplier: "1" }))];
  await mockWorkspace(page, (url, method, body) => {
    if (url.pathname === `${base}/references/buyers`) return { items: [{ value: "buyer", label: "分销经营方" }] };
    if (url.pathname !== `${base}/pricing`) return;
    if (method === "POST") { writes.push(body); return { id: second.id, status: "saved" }; }
    reads.push(url);
    const detail = { ...model, values: { ...model.values, inherited_prices: [{ name: "客户零售价", multiplier: "1", available: true,
      price: { rule: { mode: "manual", components: [{ key: "input", rate: "2", unit: "token", per: "1000000" }] } } }] } };
    return { ...emptyPage, pricing_pools: [{ ...second, targets }], items: url.searchParams.has("summary_only") ? [] : [url.searchParams.has("model_id") ? detail : model] };
  });
  await page.goto("/manage/platform/pricing");
  await expect(page.getByText("+2", { exact: true })).toBeVisible();
  await expect(page.getByText(/已配置下级 3/)).toHaveCount(0);
  await page.getByRole("button", { name: "查看池内模型" }).click();
  const pool = page.getByRole("dialog", { name: second.name });
  await expect(pool.getByText(/已配置下级 3/)).toBeVisible();
  await expect(pool.getByText("shared-chat", { exact: true })).toBeVisible();
  expect(reads.every(url => !url.searchParams.has("model_id"))).toBe(true);
  await pool.getByRole("button", { name: "计费与价格" }).click();
  const detail = page.getByRole("dialog", { name: "shared-chat" });
  await expect(detail.getByText(/继承池价格/)).toBeVisible();
  expect(reads.find(url => url.searchParams.has("model_id"))?.searchParams.get("model_id")).toBe(model.id);
  await detail.getByRole("button", { name: "关闭办理面板" }).click();
  await pool.getByRole("button", { name: "设置池倍率" }).click();
  await pool.getByRole("checkbox", { name: "分销经营方" }).check();
  await pool.getByLabel("客户零售价 的倍率").fill("1.15");
  await pool.getByLabel("分销经营方 的倍率").fill("0.8");
  await pool.getByRole("button", { name: "保存池倍率" }).click();
  await expect(pool.getByText("操作已完成")).toBeVisible();
  expect(writes).toEqual([{ configuration: { action: "pool_pricing", pool_id: second.id, expected_version: 4,
    targets: [{ multiplier: "1.15" }, { buyer_id: "buyer", multiplier: "0.8" }] } }]);
});
