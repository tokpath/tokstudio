import { expect, type Page } from "@playwright/test";

export async function addPublicDraft(page: Page, base: string, modelID: string) {
  await page.getByRole("button", { name: "批量添加公开模型", exact: true }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("textbox", { name: "公开模型 ID" }).fill(modelID);
  const response = page.waitForResponse(item =>
    new URL(item.url()).pathname === base + "/public-model-batches" && item.request().method() === "POST"
  );
  await dialog.getByRole("button", { name: "添加 (1)", exact: true }).click();
  expect(await (await response).json()).toMatchObject({items:[{id:modelID,status:"created"}]});
  await dialog.getByRole("button", { name: "关闭", exact: true }).first().click();
}
