import { expect, type Locator, type Page } from "@playwright/test";
import { randomUUID } from "node:crypto";

export const fixturePoolID = "00000000-0000-0000-0000-000000000001";

export async function openFixtureModelPool(page: Page, resource: "models" | "routes" = "models", search?: string, poolName = "Malaysia专属池") {
  const action = resource === "routes" ? "查看池内路由" : "查看池内模型";
  await page.getByRole("button", { name: `${poolName} ${action}`, exact: true }).click();
  const panel = page.getByRole("dialog", { name: poolName, exact: true });
  if (search) {
    await panel.getByRole("searchbox", { name: "搜索池内模型" }).fill(search);
    await panel.getByRole("button", { name: "搜索", exact: true }).click();
  }
  return panel;
}

export async function openModelPricing(page: Page, callName: string, poolOpen = false, poolName = "Malaysia专属池") {
  const pool = poolOpen ? page.getByRole("dialog", { name: poolName, exact: true }) : await openFixtureModelPool(page, "models", callName, poolName);
  await pool.getByRole("button", { name: `${callName} · 计费与价格`, exact: true }).click();
  const panel = page.getByRole("dialog", { name: callName, exact: true });
  await panel.getByRole("button", { name: "微调模型价格", exact: true }).click();
  return panel;
}

export async function openPoolAccess(page: Page, pool: Locator, mode: "listing" | "authorization") {
  const title = mode === "listing" ? "整池上架 / 下架" : "整池授权 / 撤销";
  await pool.getByText("池设置", { exact: true }).click();
  await pool.getByRole("button", { name: title, exact: true }).click();
  return page.getByRole("dialog", { name: title, exact: true });
}

export async function selectPoolBuyer(page: Page, panel: Locator, base: string, buyerID: string) {
  const response = await page.request.get(`${base}/pricing`, { params: { pool_id: fixturePoolID, summary_only: "true" } });
  expect(response.ok()).toBe(true);
  const data = await response.json();
  const buyer = data.pricing_pools[0].targets.find((target: { buyer_id?: string }) => target.buyer_id === buyerID);
  expect(buyer).toBeTruthy();
  await panel.getByRole("checkbox", { name: buyer.name, exact: true }).check();
}

export async function addPublicDraft(page: Page, base: string, modelID: string, poolName = "Malaysia专属池", expectedPoolID = fixturePoolID) {
  const pool = await openFixtureModelPool(page, "models", undefined, poolName);
  await pool.getByRole("button", { name: "批量添加公开模型", exact: true }).click();
  const batch = page.getByRole("dialog", { name: "批量添加公开模型", exact: true });
  await batch.getByRole("textbox", { name: "公开模型 ID" }).fill(modelID);
  const response = page.waitForResponse(item =>
    new URL(item.url()).pathname === base + "/public-model-batches" && item.request().method() === "POST"
  );
  await batch.getByRole("button", { name: "添加 (1)", exact: true }).click();
  const result = await response;
  expect(result.request().postDataJSON()).toMatchObject({ pool_id: expectedPoolID });
  const body = await result.json();
  expect(body).toMatchObject({ items: [{ call_name: modelID, status: "created" }] });
  await expect(batch.getByText("已添加", { exact: false })).toBeVisible();
  await batch.getByRole("button", { name: "返回池内模型", exact: true }).click();
  const search = pool.getByRole("searchbox", { name: "搜索池内模型" });
  await search.fill(modelID);
  await pool.getByRole("button", { name: "搜索", exact: true }).click();
  return String(body.items[0].id);
}

export async function bindFixtureModelRoute(page: Page, base: string, modelID: string, baseURL: string, operations: string[]) {
  const session = await (await page.request.get("/api/v1/auth/me")).json();
  const headers = () => ({ "X-CSRF-Token": session.csrf_token, "Idempotency-Key": randomUUID() });
  const supplier = await page.request.post(`${base}/supplier-model-batches`, { headers: headers(), data: {
    name: `计费验收 ${modelID}`, base_url: baseURL, api_key: "isolated-pricing-fixture-key",
    models: [{ model: "test-chat", adapter: "openai", operations }],
  } });
  expect(supplier.status(), await supplier.text()).toBe(200);
  const { items } = await supplier.json();
  const route = await page.request.post(`${base}/routes`, { headers: headers(), data: { configuration: {
    expected_version: 0,
    route: { public_model_id: modelID, strategy: "priority", bindings: [{ id: randomUUID(), supplier_model_id: items[0].id, enabled: true }] },
  } } });
  expect(route.status(), await route.text()).toBe(200);
}
