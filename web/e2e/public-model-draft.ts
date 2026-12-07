import { expect, type Page } from "@playwright/test";

export const fixturePoolID = "00000000-0000-0000-0000-000000000001";

export async function openFixtureModelPool(page: Page, resource: "models" | "routes" = "models", search?: string) {
  const pool = page.locator("section.th-card").filter({ has: page.getByRole("heading", { name: "Malaysia专属池", exact: true }) });
  await pool.getByRole("button", { name: resource === "routes" ? "查看池内路由" : "查看池内模型", exact: true }).click();
  const panel = page.getByRole("dialog", { name: "Malaysia专属池", exact: true });
  if (search) {
    await panel.getByRole("searchbox", { name: "搜索池内模型" }).fill(search);
    await panel.getByRole("button", { name: "搜索", exact: true }).click();
  }
  return panel;
}

export async function openModelPricing(page: Page, callName: string, poolOpen = false) {
  const pool = poolOpen ? page.getByRole("dialog", { name: "Malaysia专属池", exact: true }) : await openFixtureModelPool(page, "models", callName);
  await pool.getByRole("listitem").filter({ hasText: callName }).getByRole("button", { name: "计费与价格", exact: true }).click();
  const panel = page.getByRole("dialog", { name: callName, exact: true });
  await panel.getByRole("button", { name: "微调模型价格", exact: true }).click();
  return panel;
}

export async function addPublicDraft(page: Page, base: string, modelID: string) {
  const pool = await openFixtureModelPool(page);
  await pool.getByRole("button", { name: "批量添加公开模型", exact: true }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("textbox", { name: "公开模型 ID" }).fill(modelID);
  const response = page.waitForResponse(item =>
    new URL(item.url()).pathname === base + "/public-model-batches" && item.request().method() === "POST"
  );
  await dialog.getByRole("button", { name: "添加 (1)", exact: true }).click();
  const result = await response;
  expect(result.request().postDataJSON()).toMatchObject({ pool_id: fixturePoolID });
  const body = await result.json();
  expect(body).toMatchObject({ items: [{ call_name: modelID, status: "created" }] });
  await dialog.getByRole("button", { name: "关闭", exact: true }).first().click();
  const search = pool.getByRole("searchbox", { name: "搜索池内模型" });
  await search.fill(modelID);
  await pool.getByRole("button", { name: "搜索", exact: true }).click();
  return String(body.items[0].id);
}
