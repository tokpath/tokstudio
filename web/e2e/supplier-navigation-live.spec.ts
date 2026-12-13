import { openFixtureModelPool } from "./public-model-draft";
import { expect, test, type Page } from "@playwright/test";
import { readFileSync } from "node:fs";
import { randomUUID } from "node:crypto";

const fixturePath = process.env.TOKENHUB_FRONTEND_ACCEPTANCE_FILE;
test.skip(!fixturePath, "Requires isolated application and PostgreSQL fixtures");

async function operatorFixture(page: Page) {
  const fixture = JSON.parse(readFileSync(fixturePath!, "utf8"));
  const operatorID = String(fixture.operator_id);
  const base = `/api/v1/operators/${operatorID}`;
  await page.goto("/login");
  await page.getByLabel("邮箱", { exact: true }).fill(fixture.owner_email);
  await page.getByRole("button", { name: "继续", exact: true }).click();
  await page.getByLabel("密码", { exact: true }).fill(fixture.owner_password);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page).toHaveURL(/\/manage\//, { timeout: 30_000 });
  const me = await (await page.request.get("/api/v1/auth/me")).json();
  async function post<T>(path: string, data: unknown): Promise<T> {
    const response = await page.request.post(`${base}/${path}`, {
      data, headers: { "X-CSRF-Token": me.csrf_token, "Idempotency-Key": randomUUID() },
    });
    const out = await response.json();
    expect(response.status(), JSON.stringify(out)).toBe(200);
    return out;
  }
  async function credential(name: string) {
    return post<{ id: string }>("providers", { name, secret: "synthetic-credential", enabled: true, expected_version: 0 });
  }
  async function supplierModel(key: string, model: string, provider = "openai") {
    const id = randomUUID();
    await post("providers", {
      supplier_model: { id, model, provider, credential_id: key, capabilities: [{ operation: "chat" }], enabled: true },
      expected_version: 0,
    });
    return { id, model };
  }
  return { operatorID, base, post, credential, supplierModel };
}

test("sorts the supplier-model table across pages and keeps the filter after editing", async ({ page }) => {
  test.setTimeout(180_000);
  const f = await operatorFixture(page);
  const prefix = `supplier-sort-${randomUUID().slice(0, 8)}`;
  const credentials = [
    await f.credential(`${prefix} Alpha`),
    await f.credential(`${prefix} Delta`),
    await f.credential(`${prefix} Zebra`),
  ];
  const adapters = ["gemini", "anthropic", "openai"];
  for (let i = 52; i >= 0; i--) {
    const index = i % credentials.length;
    await f.supplierModel(credentials[index].id, `${prefix}-${String(i).padStart(2, "0")}`, adapters[index]);
  }

  await page.goto(`/manage/${f.operatorID}/providers`);
  const modelRegion = page.getByRole("region", { name: "供应商模型", exact: true });
  const keyRegion = page.getByRole("region", { name: "供应商密钥", exact: true });
  const rows = modelRegion.locator("tbody tr");
  const search = page.getByRole("textbox", { name: "搜索记录", exact: true });
  const header = (name: string) => modelRegion.getByRole("columnheader", { name, exact: true });
  const byName = header("名称与事项");
  const bySupplier = header("供应商");
  const sort = async (name: string, direction: "ascending" | "descending") => {
    await header(name).getByRole("button", { name, exact: true }).click();
    await expect(header(name)).toHaveAttribute("aria-sort", direction);
  };

  await search.fill(prefix);
  await page.getByRole("button", { name: "查询", exact: true }).click();
  await expect(rows).toHaveCount(50);
  await expect(byName).toHaveAttribute("aria-sort", "ascending");
  await expect(rows.first().locator("td").first()).toContainText(`${prefix}-00`);
  await expect(keyRegion.getByRole("button", { name: "名称与事项", exact: true })).toHaveCount(0);

  await sort("供应商", "ascending");
  await expect(rows.first()).toContainText(`${prefix} Alpha`);
  await sort("供应商", "descending");
  await expect(rows.first()).toContainText(`${prefix} Zebra`);
  await modelRegion.getByRole("button", { name: "下一页", exact: true }).click();
  await expect(rows).toHaveCount(3);
  await expect(bySupplier).toHaveAttribute("aria-sort", "descending");
  await expect(rows.first()).toContainText(`${prefix} Alpha`);
  const address = page.url();
  expect(new URL(address).searchParams.get("q")).toBe(prefix);
  expect(new URL(address).searchParams.get("direction")).toBe("desc");
  expect(new URL(address).searchParams.get("cursor")).toBeTruthy();
  const visible = await rows.locator("td:first-child").allTextContents();
  await rows.first().getByRole("button", { name: "编辑供应商模型", exact: true }).click();
  const editor = page.getByRole("dialog", { name: "编辑供应商模型", exact: true });
  await expect(editor).toBeVisible();
  await editor.getByRole("button", { name: "关闭办理面板", exact: true }).click();
  await expect(page).toHaveURL(address);
  await expect(rows.locator("td:first-child")).toHaveText(visible);
  await page.reload();
  await expect(bySupplier).toHaveAttribute("aria-sort", "descending");
  await expect(rows.locator("td:first-child")).toHaveText(visible);
  await expect(search).toHaveValue(prefix);
  await modelRegion.getByRole("button", { name: "上一页", exact: true }).click();
  await expect(rows).toHaveCount(50);

  await sort("协议", "ascending");
  await expect(new URL(page.url()).searchParams.get("sort")).toBe("provider");
  await sort("供应商模型", "ascending");
  await expect(rows.first().locator("td").first()).toContainText(`${prefix}-00`);
  await sort("供应商模型", "descending");
  await expect(rows.first().locator("td").first()).toContainText(`${prefix}-52`);
  await search.fill(`${prefix}-17`);
  await page.getByRole("button", { name: "查询", exact: true }).click();
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toContainText(`${prefix}-17`);
  await expect(header("供应商模型")).toHaveAttribute("aria-sort", "descending");
  expect(new URL(page.url()).searchParams.has("cursor")).toBe(false);
});

test("keeps an existing route's supplier search through focus changes and delayed results", async ({ page }) => {
  test.setTimeout(120_000);
  const f = await operatorFixture(page);
  const prefix = `supplier-pick-${randomUUID().slice(0, 8)}`;
  const key = await f.credential("Supplier lookup fixture");
  const current = await f.supplierModel(key.id, `${prefix}-current`);
  const short = await f.supplierModel(key.id, `${prefix}-search`);
  const long = await f.supplierModel(key.id, `${short.model}-mini`);
  const publicModel = `${prefix}-public`;
  const binding = randomUUID();
  await f.post("catalog", { model: { id: publicModel, capabilities: [{ operation: "chat" }] }, expected_version: 0 });
  await f.post("routes", { route: { public_model_id: publicModel, strategy: "lowest_latency", bindings: [{ id: binding, supplier_model_id: current.id, enabled: true }] }, expected_version: 0 });

  await page.goto(`/manage/${f.operatorID}/routes`);
  await openFixtureModelPool(page, "routes", publicModel);
  await page.getByRole("row").filter({ hasText: publicModel }).getByRole("button", { name: "编辑路由", exact: true }).click();
  const editor = page.getByRole("dialog", { name: "编辑路由", exact: true });
  const input = editor.locator('[data-config-path="route.bindings.0.supplier_model_id"] [role="combobox"]');
  await expect(input).toHaveValue(new RegExp(current.model));
  await input.fill(short.id);
  await expect(page.locator(`[role=option][value="${short.id}"]`)).toBeVisible();
  await expect(input).toHaveValue(short.id);
  await expect(input).toBeFocused();

  await input.press("Tab");
  await expect(input).not.toBeFocused();
  await expect(input).toHaveValue(short.id);
  await input.click();
  await expect(input).toBeFocused();
  await expect(input).toHaveValue(short.id);

  let releaseOld!: () => void;
  let finishOld!: () => void;
  const waitOld = new Promise<void>(resolve => { releaseOld = resolve; });
  const sentOld = new Promise<void>(resolve => { finishOld = resolve; });
  const late = (url: URL) => url.pathname === `${f.base}/references/supplier-models` && url.searchParams.get("q") === short.model;
  await page.route(late, async route => {
    const response = await route.fetch();
    finishOld();
    await waitOld;
    // The app may cancel this obsolete request as soon as the query changes.
    await route.fulfill({ response }).catch(() => {});
  });
  try {
    await input.fill(short.model);
    await sentOld;
    await expect(input).toBeFocused();
    await input.press("End");
    await page.keyboard.type("-mini");
    await expect(page.locator(`[role=option][value="${long.id}"]`)).toBeVisible();
    releaseOld();
    await expect(input).toHaveValue(long.model);
    await expect(input).toBeFocused();
    await expect(page.locator(`[role=option][value="${short.id}"]`)).toHaveCount(0);
  } finally {
    releaseOld();
    await page.unroute(late);
  }
  await input.press("ArrowDown");
  await input.press("Enter");
  await expect(input).toHaveValue(new RegExp(long.model));
  const saved = page.waitForResponse(response => new URL(response.url()).pathname === `${f.base}/routes` && response.request().method() === "POST");
  await editor.locator('button[type="submit"]:visible').click();
  const response = await saved;
  expect(response.ok()).toBe(true);
  expect(response.request().postDataJSON()).toMatchObject({ configuration: {
    expected_version: 1,
    route: { public_model_id: publicModel, strategy: "lowest_latency", bindings: [{ id: binding, supplier_model_id: long.id, enabled: true }] },
  } });
});
