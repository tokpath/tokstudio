import { test, expect, type Page } from "@playwright/test";
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { ResourcePageSchema } from "../lib/contracts";

const ready = process.env.TOKENHUB_STOCK_ACCEPTANCE_FILE;
test.skip(!ready, "Requires the isolated real stock purchase application and PostgreSQL");

async function procurementBalance(page: Page, operator: string) {
  const response = await page.request.get(`/api/v1/operators/${operator}/coverage`);
  await expect(response).toBeOK();
  const { items } = ResourcePageSchema.parse(await response.json());
  const available = items.find(item => item.id === operator)?.values.procurement_available;
  expect(available).toMatch(/^\d+$/);
  return BigInt(String(available));
}

test("supplier records a cash payment without bank accounts, evidence or an external reference", async ({ page }, info) => {
  const fixture: { operator_id: string; supplier_id: string; owner_email: string; owner_password: string } = JSON.parse(readFileSync(ready!, "utf8"));
  const principal = "2100";
  const credits = 2102n;
  await page.goto("/login");
  await page.getByLabel("邮箱", { exact: true }).fill(fixture.owner_email);
  await page.getByRole("button", { name: "继续", exact: true }).click();
  await page.getByLabel("密码", { exact: true }).fill(fixture.owner_password);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await page.waitForURL(/\/manage\//);
  const balanceBeforePurchase = await procurementBalance(page, fixture.operator_id);
  await page.goto(`/manage/${fixture.operator_id}/procurement?section=quotes`);
  await expect(page.getByRole("link", { name: "采购与供货", exact: true })).toBeVisible();
  await page.getByRole("button", { name: "按金额采购", exact: true }).click();
  const purchase = page.getByRole("dialog").last();
  await purchase.locator('[data-command-field="amount_money"]').getByRole("textbox").fill(principal);
  await expect(purchase.getByText("购买 2100 ATG + 赠送 2 ATG = 合计 2102 ATG", { exact: true })).toBeVisible();
  await purchase.getByRole("checkbox").check();
  const created = page.waitForResponse(response => response.url().endsWith("/purchase") && response.request().method() === "POST");
  await purchase.getByRole("button", { name: "按金额采购", exact: true }).click();
  const response = await created;
  expect(response.status()).toBe(200);
  expect(response.request().postDataJSON()).toEqual({ amount_money: principal });
  const order = await response.json();
  expect(order.status).toBe("awaiting_payment");
  await purchase.getByRole("button", { name: "关闭办理面板", exact: true }).click();
  expect(await procurementBalance(page, fixture.operator_id)).toBe(balanceBeforePurchase);

  const supplier = `/manage/${fixture.supplier_id}`;
  const orderDetails = `${supplier}/orders?record=${order.id}`;
  await page.goto(supplier + "/orders");
  const orderLink = page.getByRole("link", { name: "查看并办理", exact: true }).and(page.locator(`a[href^="${orderDetails}"]`));
  const salesRow = page.getByRole("row").filter({ has: orderLink });
  await expect(salesRow).toHaveCount(1);
  await expect(salesRow.getByText("供货采购", { exact: true })).toBeVisible();
  await orderLink.click();
  const orderHeading = page.getByRole("heading", { name: "供货采购订单", exact: true });
  await expect(orderHeading).toBeVisible();
  const orderSummary = page.locator("section.th-card").filter({ has: orderHeading });
  await expect(orderSummary.getByLabel(`${principal} ATG`, { exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "登记本单线下收款", exact: true })).toBeVisible();
  await page.screenshot({ path: info.outputPath("wholesale-order-in-finance.png"), fullPage: true });

  await page.getByRole("button", { name: "登记本单线下收款", exact: true }).click();
  const contextual = page.getByRole("dialog").last();
  const optionalLabels = ["收款流水或收据号（可选）", "收款方资料（可选）", "付款方资料（可选）", "收款说明或凭证（可选）"];
  for (const label of optionalLabels) await expect(contextual.getByLabel(label, { exact: true })).toHaveJSProperty("required", false);
  await expect(contextual.getByLabel("真实收款币种", { exact: true })).toHaveValue("USD");
  await contextual.getByLabel("已核实收款总额（USD，含支付手续费）", { exact: true }).fill(principal);
  const paidAt = await page.evaluate(() => {
    const now = new Date();
    return new Date(now.getTime() - now.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
  });
  await contextual.getByLabel("真实付款时刻", { exact: true }).fill(paidAt);
  await page.screenshot({ path: info.outputPath("wholesale-receipt-verified-amount.png"), fullPage: true });
  const collected = page.waitForResponse(response => response.url().endsWith("/payments") && response.request().method() === "POST");
  await contextual.getByRole("button", { name: "登记本单线下收款", exact: true }).click();
  const collectedResponse = await collected;
  expect(collectedResponse.status()).toBe(200);
  const collectionRequest = collectedResponse.request();
  const body = collectionRequest.postDataJSON();
  expect(body).toEqual({ order_id: order.id, currency: "USD", settlement_amount: principal, paid_at: expect.any(String) });
  const receiptResult = await collectedResponse.json();
  expect(receiptResult).toMatchObject({ id: expect.any(String), status: "recorded" });
  await expect(contextual.getByRole("status")).toBeVisible();
  await contextual.getByRole("button", { name: "关闭办理面板", exact: true }).click();
  expect(await procurementBalance(page, fixture.operator_id)).toBe(balanceBeforePurchase + credits);

  const headers = await collectionRequest.allHeaders();
  const csrf = headers["x-csrf-token"];
  const replay = await page.request.post(collectionRequest.url(), {
    data: body,
    headers: { "X-CSRF-Token": csrf, "Idempotency-Key": headers["idempotency-key"] },
  });
  await expect(replay).toBeOK();
  expect(await replay.json()).toEqual(receiptResult);
  const delivery = await page.request.post(`/api/v1/operators/${fixture.supplier_id}/orders/${order.id}/fulfill_supply`, {
    data: {},
    headers: { "X-CSRF-Token": csrf, "Idempotency-Key": randomUUID() },
  });
  await expect(delivery).toBeOK();
  expect(await delivery.json()).toMatchObject({ id: order.id, status: "completed" });
  expect(await procurementBalance(page, fixture.operator_id)).toBe(balanceBeforePurchase + credits);

  await page.goto(orderDetails);
  await expect(page.getByText("采购额度已交付，下方可核对原收款。", { exact: true })).toBeVisible();
  const linkedReceipts = page.getByRole("tabpanel", { name: "关联收款" });
  await expect(linkedReceipts.getByRole("row")).toHaveCount(2);
  await expect(linkedReceipts.getByLabel(`${principal} USD`, { exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "登记本单线下收款", exact: true })).toHaveCount(0);
  await page.screenshot({ path: info.outputPath("wholesale-payment-and-delivery-complete.png"), fullPage: true });
});
