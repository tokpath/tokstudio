import { expect, test } from "@playwright/test";

test("aligns base and context rates and keeps all tiers editable on a phone", async ({ page }, info) => {
  const path = "/api/v1/operators/platform/pricing";
  const operator = { id: "platform", name: "TokenHub", kind: "platform", brand_id: "brand", theme: {} };
  const brand = { id: "brand", name: "TokenHub", api_base_url: "https://api.example.test/v1", theme: {} };
  const billing = {
    input: [{ modality: "text", template: "tokens", cache_write: ["all"] }, { modality: "image", template: "tokens" }],
    output: [{ modality: "all", template: "tokens" }],
  };
  await page.route("**/api/v1/**", async route => {
    const url = new URL(route.request().url());
    let data: unknown = { title: "", description: "", items: [], columns: [], operations: [], row_operations: [] };
    if (url.pathname === "/api/v1/public/context") {
      data = { brand, operator, theme: {}, monetary: { currency: "USD", atg_per_unit: "100", status: "locked", version: 1 }, availability: [], payment_methods: [] };
    } else if (url.pathname === "/api/v1/auth/me") {
      data = { kind: "staff", staff: { id: "owner", email: "owner@example.test", display_name: "负责人" }, workspaces: [{ operator, permissions: ["*"] }], csrf_token: "synthetic-csrf" };
    } else if (url.pathname === path) {
      data = { title: "模型与定价", description: "", items: url.searchParams.has("summary_only") ? [] : [{ id: "multimodal", status: "available", values: { name: "Multimodal", can_edit_billing: true, billing: { chat: billing, responses: billing } } }],
        pricing_pools: [{ id: "pool-fixture", name: "Studio pool", model_count: 1, version: 0, targets: [] }],
        columns: [], operations: [{ name: "model_pricing", label: "计费与价格", method: "POST", path, fields: [] }], row_operations: [] };
    } else if (url.pathname.endsWith("/references/buyers")) {
      data = { items: [{ value: "child", label: "直属渠道" }] };
    }
    await route.fulfill({ json: data });
  });
  await page.goto("/manage/platform/pricing");
  await page.getByRole("button", { name: "Studio pool 查看池内模型", exact: true }).click();
  await page.getByRole("button", { name: "Multimodal · 计费与价格", exact: true }).click();
  const panel = page.getByRole("dialog", { name: "Multimodal" });
  await panel.getByRole("button", { name: "微调模型价格", exact: true }).click();
  const field = (name: string) => panel.locator(`[data-config-path="${name}"] input`);
  const add = panel.getByRole("button", { name: "添加上下文档位" });
  const base = field("price.rule.components.0.rate");
  await expect(base).toBeVisible();
  expect((await base.boundingBox())!.width).toBeLessThan(160);
  for (const [index, threshold] of ["200000", "500000"].entries()) {
    await add.click();
    await field(`price.rule.context_tiers.${index}.above_input_tokens`).fill(threshold);
  }
  const firstTier = field("price.rule.context_tiers.0.rates.input_text_tokens");
  const lastTier = field("price.rule.context_tiers.1.rates.input_text_tokens");
  await base.fill("2.5");
  await firstTier.fill("4.75");
  const [a, b, c] = await Promise.all([base.boundingBox(), firstTier.boundingBox(), lastTier.boundingBox()]);
  expect(a!.width).toBeLessThan(160);
  expect(Math.max(a!.y, b!.y, c!.y) - Math.min(a!.y, b!.y, c!.y)).toBeLessThan(2);
  expect(c!.x).toBeGreaterThan(b!.x);
  expect(b!.x).toBeGreaterThan(a!.x);
  await panel.screenshot({ path: info.outputPath("pricing-desktop.png") });

  await page.setViewportSize({ width: 390, height: 844 });
  await lastTier.click();
  await lastTier.fill("0");
  await base.click();
  await expect(base).toBeFocused();
  await expect(base).toHaveValue("2.5");
  await expect(firstTier).toHaveValue("4.75");
  await expect(lastTier).toHaveValue("0");
  await panel.screenshot({ path: info.outputPath("pricing-phone.png") });
  expect(await panel.evaluate(element => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
  expect(await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(1);
});
