import { expect, test } from "@playwright/test";
import operations from "../../backend/openapi/operator-operations.json";

const operator = { id: "platform-test", name: "平台", legal_name: "测试平台", kind: "platform", brand_id: "brand-test" };
const brand = { id: operator.brand_id, name: "测试平台", api_base_url: "https://api.example.test/v1", theme: {} };
const api = `/api/v1/operators/${operator.id}`;
const providersPath = `${api}/providers`;
const pricingPath = `${api}/references/pricing-models`;
const credential = { value: "provider-key", label: "按量供应商密钥", defaults: { provider_id: "provider-test" } };
const miniPrice = {
  value: "openai|gpt-5-mini|chat",
  label: "gpt-5-mini · openai · chat",
  defaults: { cost_provider: "openai", cost_model: "gpt-5-mini", model: "gpt-5-mini" },
};
const price = {
  value: "openai|gpt-5|chat",
  label: "gpt-5 · openai · chat",
  defaults: { cost_provider: "openai", cost_model: "gpt-5", model: "gpt-5" },
};

function isPricingQuery(url: string, query: string) {
  const { pathname, searchParams } = new URL(url);
  return pathname === pricingPath && searchParams.get("q") === query;
}

test("Bifrost search preserves input while typing and refocusing until a reference is chosen", async ({ page }) => {
  const prefix = price.defaults.model;
  let releasePrefix = () => {};
  const prefixResponse = new Promise<void>(resolve => { releasePrefix = resolve; });
  const providers = {
    title: "模型供应商", description: "", columns: [], operations: [],
    items: [{ id: "supplier-model-test", version: 1, values: { record_kind: "supplier_model", model: "existing-text-model", credential_id: credential.value, provider: "openai", enabled: true, capabilities: [{ operation: "chat" }] }, allowed_actions: ["model"] }],
    row_operations: operations.filter(item => item.resource === "providers" && item.name === "model")
      .map(item => ({ ...item, label: "编辑供应商模型", path: providersPath })),
  };
  const responses: Record<string, unknown> = {
    "/api/v1/public/context": { operator, brand, theme: {}, availability: [], payment_methods: [] },
    "/api/v1/auth/me": { kind: "staff", staff: { id: "test-owner", email: "owner@example.test", display_name: "平台负责人" }, workspaces: [{ operator, permissions: ["*"] }], active_operator_id: operator.id, csrf_token: "test_csrf" },
    [`${api}/notifications/unread-count`]: { count: 0 },
    [providersPath]: providers,
    [`${api}/references/credentials`]: { items: [credential] },
  };
  await page.route("**/api/v1/**", async route => {
    const request = route.request();
    const { pathname, searchParams } = new URL(request.url());
    if (pathname === pricingPath) {
      const query = searchParams.get("q") || "";
      if (query === prefix) await prefixResponse;
      const items = [miniPrice, price].filter(item => item.label.includes(query) || item.value === query);
      await route.fulfill({ json: { items } });
    } else if (pathname === providersPath && request.method() === "POST") {
      await route.fulfill({ json: { id: "supplier-model-test", status: "saved" } });
    } else {
      await route.fulfill({ json: responses[pathname] ?? { items: [] } });
    }
  });

  await page.goto(`/manage/${operator.id}/providers`);
  await page.getByRole("button", { name: "编辑供应商模型", exact: true }).click();
  const dialog = page.getByRole("dialog");
  const search = dialog.getByRole("combobox", { name: /Bifrost 参考计价模型/ });
  const modelName = dialog.getByRole("textbox", { name: /供应商模型名称/ });
  const priceOption = page.getByRole("option", { name: price.label, exact: true });
  const miniPriceOption = page.getByRole("option", { name: miniPrice.label, exact: true });
  await dialog.getByRole("combobox", { name: /供应商连接/ }).click();
  await page.getByRole("option", { name: credential.label, exact: true }).click();
  await modelName.fill("");

  await search.click();
  try {
    const requestedPrefix = page.waitForRequest(request => isPricingQuery(request.url(), prefix));
    await page.keyboard.insertText(prefix);
    await requestedPrefix;
    await expect(search).toBeFocused();
    const foundMiniPrice = page.waitForResponse(response => isPricingQuery(response.url(), miniPrice.defaults.model));
    await page.keyboard.type("-mini");
    await foundMiniPrice;
    await expect(miniPriceOption).toBeVisible();
  } finally {
    releasePrefix();
  }
  await expect(search).toHaveValue(miniPrice.defaults.model);
  await expect(priceOption).toBeHidden();

  await search.press("Tab");
  await expect(search).not.toBeFocused();
  await modelName.click();
  await expect(search).toHaveValue(miniPrice.defaults.model);
  await search.click();
  await expect(search).toHaveValue(miniPrice.defaults.model);
  await search.press("ControlOrMeta+A");
  await page.keyboard.insertText(price.value);
  await expect(priceOption).toBeVisible();
  await expect(search).toHaveValue(price.value);
  await expect(modelName).toHaveValue("");

  await priceOption.click();
  await expect(modelName).toHaveValue(price.defaults.model);
  await modelName.click();
  await search.click();
  await expect(search).toHaveValue(price.label);
  await expect(priceOption).toHaveAttribute("aria-selected", "true");

  await search.press("ControlOrMeta+A");
  await page.keyboard.insertText("x");
  await search.press("Backspace");
  await expect(search).toHaveValue("");
  await expect(priceOption).toHaveAttribute("aria-selected", "false");
  await expect(modelName).toHaveValue(price.defaults.model);
  await priceOption.click();

  await dialog.getByRole("checkbox", { name: "对话", exact: true }).check();
  const saved = page.waitForResponse(response => new URL(response.url()).pathname === providersPath && response.request().method() === "POST");
  await dialog.getByRole("button", { name: "编辑供应商模型", exact: true }).click();
  expect((await saved).request().postDataJSON()).toMatchObject({ configuration: { supplier_model: {
    credential_id: credential.value,
    pricing_reference: price.value,
    cost_provider: price.defaults.cost_provider,
    cost_model: price.defaults.cost_model,
  } } });
  await expect(dialog.getByRole("status")).toBeVisible();
});
