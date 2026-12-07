import { expect, test, type Page } from "@playwright/test";

const operator = { id: "platform-test", name: "平台", legal_name: "测试平台", kind: "platform", brand_id: "brand-test" };
const base = `/api/v1/operators/${operator.id}`;
const offer = {
  id: "shared-chat", name: "同名目录模型", input_modalities: ["text"], output_modalities: ["text"],
  limits: { context: 100000, input: 80000, output: 8000 }, operations: ["chat"],
  pricing: { currency: "USD", base: { input: "2", output: "8" } },
};
const directory = {
  companies: [{ id: "openai", name: "OpenAI", model_count: 1 }, { id: "anthropic", name: "Anthropic", model_count: 2 }],
  items: [
    { ...offer, provider: "openai", provider_name: "OpenAI", adapter: "openai" },
    { ...offer, provider: "anthropic", provider_name: "Anthropic", adapter: "anthropic" },
    {
      ...offer, provider: "anthropic", provider_name: "Anthropic", adapter: "anthropic",
      id: "claude-fable-5", name: "Claude Fable 5", operations: ["chat", "responses"], streaming_operations: ["chat", "responses"],
    },
  ],
  source: "models.dev",
  source_url: "https://models.dev/api.json",
};
const legacy = { id: "aileader-legacy", name: "Aileader 旧连接", base_url: "", adapter: "", version: 0, credential_version: 1, enabled: true, legacy: true };

async function mockWorkspace(page: Page, legacyConnection = false) {
  const batches: Record<string, unknown>[] = [];
  const requests: { path: string; method: string }[] = [];
  const vendorRequests: string[] = [];
  let connections = legacyConnection ? [legacy] : [];
  const brand = { id: operator.brand_id, name: "测试平台", api_base_url: "https://api.example.test/v1", theme: {} };
  await page.route("https://aileader.example.test/**", async route => {
    vendorRequests.push(route.request().url());
    await route.abort();
  });
  await page.route("**/api/v1/**", async route => {
    const request = route.request();
    const { pathname: path } = new URL(request.url());
    requests.push({ path, method: request.method() });
    if (path === base + "/supplier-model-batches" && request.method() === "POST") {
      const body = request.postDataJSON();
      batches.push(body);
      const id = body.connection_id || "aileader-new";
      connections = [{ ...legacy, id, name: body.name, base_url: body.base_url, adapter: body.adapter, version: 1 }];
      await route.fulfill({ json: {
        connection_id: id,
        items: body.models.map((row: { model: string; adapter: string }, i: number) => ({
          model: row.model, adapter: row.adapter, id: `supplier-${i}`, status: "created",
        })),
      } });
      return;
    }
    const responses: Record<string, unknown> = {
      "/api/v1/public/context": { operator, brand, theme: {}, availability: [], payment_methods: [] },
      "/api/v1/auth/me": {
        kind: "staff", staff: { id: "test-owner", email: "owner@example.test", display_name: "平台负责人" },
        workspaces: [{ operator, permissions: ["*"] }], active_operator_id: operator.id, csrf_token: "test_csrf",
      },
      [base + "/notifications/unread-count"]: { count: 0 },
      [base + "/providers"]: { title: "模型供应商", description: "", items: [], columns: [], operations: [], row_operations: [] },
      [base + "/supplier-connections"]: { items: connections },
      [base + "/supplier-model-directory"]: directory,
    };
    await route.fulfill({ json: responses[path] ?? { items: [] } });
  });
  await page.goto(`/manage/${operator.id}/providers`, { waitUntil: "domcontentloaded" });
  await page.getByRole("button", { name: "接入供应商模型", exact: true }).click();
  return { batches, requests, vendorRequests };
}

test("Aileader saves a mixed model selection from the local directory in one request", async ({ page }) => {
  const { batches, requests, vendorRequests } = await mockWorkspace(page);
  await page.getByLabel("连接名称", { exact: true }).fill("Aileader");
  await page.getByLabel("API Base URL", { exact: true }).fill("https://aileader.example.test/v1");
  await page.getByLabel("API 密钥", { exact: true }).fill("aileader-synthetic-test-key");

  const companies = page.getByRole("group", { name: "公司", exact: true });
  await companies.getByRole("checkbox", { name: /^OpenAI/ }).check();
  await companies.getByRole("checkbox", { name: /^Anthropic/ }).check();
  const search = page.getByRole("searchbox", { name: "搜索公司或模型" });
  await search.fill("shared-chat");
  await expect(page.getByRole("link", { name: "models.dev", exact: true })).toHaveAttribute("href", directory.source_url);
  await expect(page.getByText("输入 2 · 输出 8 · USD / 百万 Token").first()).toBeVisible();
  await page.getByRole("checkbox", { name: "全选 OpenAI 当前模型" }).check();
  await page.getByRole("checkbox", { name: "Anthropic · 同名目录模型", exact: true }).check();
  const openAI = page.getByRole("group", { name: "OpenAI · 同名目录模型" });
  await openAI.getByLabel("上游模型 ID").fill("aileader/gpt-chat");
  const streaming = openAI.getByRole("checkbox", { name: "对话支持流式输出" });
  await expect(streaming).not.toBeChecked();
  await streaming.check();
  const anthropic = page.getByRole("group", { name: "Anthropic · 同名目录模型" });
  await anthropic.getByLabel("接口协议").selectOption("openrouter");
  await anthropic.getByRole("checkbox", { name: "Responses" }).check();

  await page.getByRole("button", { name: "手动添加模型" }).click();
  const manual = page.getByRole("group", { name: "手动模型", exact: true });
  await manual.getByLabel("上游模型 ID").fill("aileader/custom-voice");
  await manual.getByLabel("接口协议").selectOption("elevenlabs");
  await manual.getByRole("checkbox", { name: "语音生成" }).check();
  await page.getByRole("button", { name: "保存供应商模型" }).click();
  await expect(page.getByText("供应商模型已保存", { exact: true })).toBeVisible();
  expect(batches).toEqual([{
    name: "Aileader",
    base_url: "https://aileader.example.test/v1",
    api_key: "aileader-synthetic-test-key",
    adapter: "openai",
    models: [
      { model: "aileader/gpt-chat", reference_provider: "openai", reference_model: "shared-chat", adapter: "openai", operations: ["chat"], streaming_operations: ["chat"] },
      { model: "shared-chat", reference_provider: "anthropic", reference_model: "shared-chat", adapter: "openrouter", operations: ["chat", "responses"] },
      { model: "aileader/custom-voice", adapter: "elevenlabs", operations: ["speech"] },
    ],
  }]);
  expect(requests.filter(request => request.path.startsWith(base + "/") && request.method !== "GET"))
    .toEqual([{ path: base + "/supplier-model-batches", method: "POST" }]);
  expect(requests.some(request => /\/supplier-connections\/[^/]+\/(models|discover|verify)$/.test(request.path))).toBe(false);
  expect(vendorRequests).toEqual([]);
  await expect(page.getByLabel("API 密钥", { exact: true })).toHaveValue("");
});

test("Claude Fable 5 defaults to streaming Chat and Responses and keeps edits", async ({ page }) => {
  const { batches } = await mockWorkspace(page);
  await page.getByLabel("连接名称", { exact: true }).fill("Aileader");
  await page.getByLabel("API Base URL", { exact: true }).fill("https://aileader.example.test/v1");
  await page.getByLabel("API 密钥", { exact: true }).fill("aileader-synthetic-test-key");
  await page.getByRole("searchbox", { name: "搜索公司或模型" }).fill("claude-fable-5");
  await page.getByRole("checkbox", { name: "Anthropic · Claude Fable 5", exact: true }).check();

  const row = page.getByRole("group", { name: "Anthropic · Claude Fable 5" });
  await expect(row.getByLabel("接口协议")).toHaveValue("anthropic");
  await expect(row.getByRole("checkbox", { name: "对话", exact: true })).toBeChecked();
  await expect(row.getByRole("checkbox", { name: "Responses", exact: true })).toBeChecked();
  const chatStreaming = row.getByRole("checkbox", { name: "对话支持流式输出" });
  const responsesStreaming = row.getByRole("checkbox", { name: "Responses支持流式输出" });
  await expect(chatStreaming).toBeChecked();
  await expect(responsesStreaming).toBeChecked();

  await chatStreaming.uncheck();
  await row.getByLabel("接口协议").selectOption("openrouter");
  await row.getByLabel("上游模型 ID").fill("anthropic/claude-fable-5");
  await expect(chatStreaming).not.toBeChecked();
  await expect(responsesStreaming).toBeChecked();
  await page.getByRole("button", { name: "保存供应商模型" }).click();
  await expect(page.getByText("供应商模型已保存", { exact: true })).toBeVisible();
  expect(batches).toEqual([{
    name: "Aileader", base_url: "https://aileader.example.test/v1", api_key: "aileader-synthetic-test-key", adapter: "openrouter",
    models: [{
      model: "anthropic/claude-fable-5", reference_provider: "anthropic", reference_model: "claude-fable-5",
      adapter: "openrouter", operations: ["chat", "responses"], streaming_operations: ["responses"],
    }],
  }]);
});

test("a legacy Aileader connection can receive its endpoint in the same model batch", async ({ page }) => {
  const { batches } = await mockWorkspace(page, true);
  await page.getByLabel("已保存的连接").selectOption(legacy.id);
  await expect(page.getByLabel("连接名称")).toHaveValue(legacy.name);
  await page.getByLabel("API Base URL", { exact: true }).fill("https://aileader.example.test/v1");
  await page.getByRole("button", { name: "手动添加模型" }).click();
  const manual = page.getByRole("group", { name: "手动模型", exact: true });
  await manual.getByLabel("上游模型 ID").fill("aileader/chat");
  await manual.getByLabel("接口协议").selectOption("openai");
  await manual.getByRole("checkbox", { name: "对话", exact: true }).check();
  await page.getByRole("button", { name: "保存供应商模型" }).click();
  await expect(page.getByText("供应商模型已保存", { exact: true })).toBeVisible();
  expect(batches).toEqual([{
    name: legacy.name, connection_id: legacy.id, expected_version: 0, base_url: "https://aileader.example.test/v1",
    adapter: "openai", models: [{ model: "aileader/chat", adapter: "openai", operations: ["chat"] }],
  }]);
});
