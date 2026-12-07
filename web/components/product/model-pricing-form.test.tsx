// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import type { Entity, JSONValue, Operation } from "@/lib/contracts";
import { ModelPricingForm } from "./model-pricing-form";
import { billingComponents, modelBillingProfiles } from "./model-pricing-config";

const operation: Operation = { name: "model_pricing", label: "计费与价格", method: "POST", path: "/api/v1/operators/op/pricing", fields: [] };
const text = { input: [{ modality: "all", template: "tokens" }], output: [{ modality: "all", template: "tokens" }] };
const image = { input: [], output: [{ modality: "image", template: "images" }] };
const model: Entity = { id: "model", version: 7, values: { can_edit_billing: true, billing: { chat: text, responses: text, image_generation: image }, model_version: 7 } };
const retail = { kind: "retail", seller_id: "op" };
const supply = { kind: "supply", seller_id: "op", buyer_id: "child" };
const secondSupply = { ...supply, buyer_id: "another-child" };
const prices = (rate: string) => billingComponents(modelBillingProfiles(model)).map(item => ({ ...item, rate }));
const book = (scope: Record<string, JSONValue>, rate: string, layer = "regular") => ({
  status: "active", price: { model_id: model.id, scope, layer, rule: { mode: "manual", components: prices(rate) } },
});

function show(row = model, props = { allowFollow: false, allowDownstream: true }) {
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const posts: unknown[] = [];
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") {
      posts.push(JSON.parse(String(init.body)));
      return Response.json({ id: "saved", status: "saved" });
    }
    const url = new URL(String(input), "http://tokstudio.test");
    const buyers = [
      { value: "child", label: "直营采购方" }, { value: "another-child", label: "直属渠道" },
      { value: "other-child", label: "另一下级" }, { value: "new-child", label: "新增下级" },
    ];
    if (!url.pathname.endsWith("/references/buyers")) return Response.json({ items: [] });
    const query = url.searchParams.get("q");
    if (query) return Response.json({ items: buyers.filter(buyer => buyer.label.includes(query)) });
    return Response.json(url.searchParams.get("cursor") ? { items: buyers.slice(3) } : { items: buyers.slice(0, 3), next_cursor: "other-child" });
  }));
  const view = render(<QueryClientProvider client={cache}><ModelPricingForm row={row} operatorID="op" operation={operation} {...props} onBlockedChange={() => {}} /></QueryClientProvider>);
  const at = (path: string) => view.container.querySelector<HTMLElement>(`[data-config-path="${path}"]`)!;
  const input = (path: string) => at(path).querySelector<HTMLInputElement>("input")!;
  const rates = () => [...view.container.querySelectorAll<HTMLInputElement>('[data-config-path^="price.rule.components."][data-config-path$=".rate"] input')];
  return { posts, at, input, rates, save: () => fireEvent.click(screen.getByRole("button", { name: "保存计费与价格" })) };
}

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("applies one template to selected capabilities and publishes one model-wide price book", async () => {
  const { posts, at, rates, save } = show();
  expect(screen.queryByRole("option", { name: "跟随上级供货价" })).toBeNull();
  expect(screen.queryByRole("option", { name: "供应商成本价（结算币种）" })).toBeNull();
  fireEvent.click(screen.getByText("计费模板", { exact: true }));
  const capabilities = within(screen.getByRole("group", { name: "适用能力" }));
  expect(capabilities.getByRole<HTMLInputElement>("checkbox", { name: "对话" }).checked).toBe(true);
  expect(capabilities.getByRole<HTMLInputElement>("checkbox", { name: "Responses" }).checked).toBe(true);
  expect(capabilities.getByRole<HTMLInputElement>("checkbox", { name: "图片生成" }).checked).toBe(false);
  fireEvent.click(within(at("billing.input")).getByRole("radio", { name: "按模态组合" }));
  fireEvent.click(screen.getByRole("checkbox", { name: "输入计量 · 图片" }));
  const imageMeter = screen.getByRole("combobox", { name: "输入计量 · 图片 · 计量方式" });
  fireEvent.change(imageMeter, { target: { value: "tokens" } });
  expect(screen.getByRole("textbox", { name: "ATG 单价（对话、Responses · 输入文本 · 缓存读取）" })).toBeTruthy();
  expect(screen.getByRole("textbox", { name: "ATG 单价（对话、Responses · 输入图片 · 缓存读取）" })).toBeTruthy();
  fireEvent.change(imageMeter, { target: { value: "megapixels" } });
  expect(rates()).toHaveLength(5);
  rates().forEach(rate => fireEvent.change(rate, { target: { value: "0.5" } }));
  save();
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toMatchObject({ configuration: {
    action: "model_pricing", model_id: model.id, expected_version: 7, operations: ["chat", "responses"],
    billing: { input: [{ modality: "text", template: "tokens" }, { modality: "image", template: "megapixels" }], output: text.output },
    price: { rule: { components: [
      { key: "input_text_tokens", unit: "token", rate: "0.5" }, { key: "cache_text", unit: "token" },
      { key: "input_image_megapixels", unit: "megapixel", per: "1" }, { key: "output", unit: "token" },
      { key: "output_image_images", unit: "image", per: "1" },
    ] } },
  } });
  expect(posts[0]).not.toHaveProperty("configuration.effective_at");
});

it("sends only the changed operation when updating a template on its own", async () => {
  const { posts, at, save } = show();
  fireEvent.click(screen.getByText("计费模板", { exact: true }));
  const capabilities = within(screen.getByRole("group", { name: "适用能力" }));
  fireEvent.click(capabilities.getByRole("checkbox", { name: "Responses" }));
  fireEvent.click(within(at("billing.input")).getByRole("radio", { name: "按模态组合" }));
  save();
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toMatchObject({ configuration: {
    operations: ["chat"], billing: { input: [{ modality: "text", template: "tokens" }], output: text.output },
  } });
  expect(posts[0]).not.toHaveProperty("configuration.price");
});

it("keeps an operator template read-only and switches to the selected supply book before a price-only save", async () => {
  const row = { ...model, values: { ...model.values, can_edit_billing: false, price_books: [book(retail, "0"), book(supply, "0.8")] } };
  const { posts, input, rates, save } = show(row, { allowFollow: true, allowDownstream: true });
  expect(rates()[0].value).toBe("0");
  fireEvent.click(screen.getByText("计费模板", { exact: true }));
  expect(screen.queryByRole("group", { name: "适用能力" })).toBeNull();
  expect(screen.getAllByRole<HTMLInputElement>("radio", { name: "统一 Token" }).every(control => control.disabled)).toBe(true);
  fireEvent.click(screen.getByRole("checkbox", { name: "客户零售价" }));
  fireEvent.click(await screen.findByRole("checkbox", { name: "直营采购方" }));
  await waitFor(() => expect(rates()[0].value).toBe("0.8"));
  fireEvent.change(rates()[0], { target: { value: "0.9" } });
  fireEvent.change(input("effective_at"), { target: { value: "2030-02-03T04:05" } });
  save();
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toMatchObject({ configuration: { price: { scope: supply, rule: { components: [{ rate: "0.9" }, { rate: "0.8" }, { rate: "0.8" }, { rate: "0.8" }] } }, effective_at: expect.any(String) } });
  expect(posts[0]).not.toHaveProperty("configuration.operations");
  expect(posts[0]).not.toHaveProperty("configuration.billing");
});

it("offers the channel a retail target and an upstream follow price", () => {
  show(model, { allowFollow: true, allowDownstream: false });
  expect(screen.getByRole("checkbox", { name: "客户零售价" })).toBeTruthy();
  expect(screen.queryByText("对下级供货价", { exact: true })).toBeNull();
  expect(screen.getByRole("option", { name: "跟随上级供货价" })).toBeTruthy();
});

it("reopens cache write prices and preserves zero and exact rates when clearing an override", async () => {
  const profile = { ...text, input: [{ ...text.input[0], cache_write: ["all", "5m", "1h"] }] };
  const row = { ...model, values: { ...model.values, billing: { chat: profile } } };
  const precise = "1.123456789012345678901234";
  const savedRates: Record<string, string> = { input: "3.6", cache: "0.2", cache_write: "0.9", cache_write_5m: "0", output: precise };
  const components = billingComponents(modelBillingProfiles(row)).flatMap(meter => {
    const rate = savedRates[String(meter.key)];
    return rate === undefined ? [] : [{ ...meter, rate }];
  });
  const { posts, input, save } = show({ ...row, values: { ...row.values, price_books: [{ status: "active", price: {
    model_id: row.id, scope: retail, layer: "regular", rule: { mode: "manual", components },
  } }] } });
  const rate = (label: string) => screen.getByRole<HTMLInputElement>("textbox", { name: `ATG 单价（对话 · ${label}）`, exact: true });
  expect(rate("缓存写入").value).toBe("0.9");
  expect(rate("缓存写入（5 分钟）").value).toBe("0");
  expect(rate("缓存写入（1 小时）").value).toBe("");
  fireEvent.change(rate("缓存写入"), { target: { value: "" } });
  fireEvent.change(input("effective_at"), { target: { value: "2030-01-02T03:04" } });
  const ordinary = rate("输入（全部按 Token）");
  fireEvent.change(ordinary, { target: { value: "" } });
  save();
  expect(screen.getByRole("alert").textContent).toContain("ATG 单价");
  expect(ordinary.getAttribute("aria-invalid")).toBe("true");
  expect(posts).toEqual([]);
  fireEvent.change(ordinary, { target: { value: "3.6" } });
  save();
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toMatchObject({ configuration: { price: { rule: { components: [
    { key: "input", rate: "3.6" }, { key: "cache", rate: "0.2" }, { key: "cache_write_5m", rate: "0" }, { key: "output", rate: precise },
  ] } } } });
});

it("validates full price precision and omits unknown component fields", async () => {
  const { posts, rates, save } = show({ ...model, values: { ...model.values, pricing_components: [
    { key: "input", unit: "token", per: "1000000", tiers: [] },
  ] } });
  expect(screen.queryByRole("button", { name: "添加分辨率" })).toBeNull();
  const [rate] = rates();
  fireEvent.change(rate, { target: { value: "0.1234567890123456789012345" } });
  save();
  expect(screen.getByRole("alert").textContent).toContain("最多 24 位小数");
  expect(document.activeElement).toBe(rate);
  expect(posts).toEqual([]);

  const precise = "0.000000000000000000000001";
  fireEvent.change(rate, { target: { value: precise } });
  save();
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toHaveProperty("configuration.price.rule.components", [{ key: "input", unit: "token", per: "1000000", rate: precise }]);
});

it("saves a promotional follow price with its exact multiplier and scheduled window", async () => {
  const { posts, input, save } = show(model, { allowFollow: true, allowDownstream: true });
  fireEvent.change(screen.getByRole("combobox", { name: "价格类别" }), { target: { value: "promotion" } });
  fireEvent.change(screen.getByRole("combobox", { name: "计价方式" }), { target: { value: "follow" } });
  expect(screen.queryByRole("table", { name: "ATG 单价" })).toBeNull();
  const multiplier = "1.234567890123456789";
  const start = "2030-02-03T04:05";
  const end = "2030-02-03T08:09";
  fireEvent.change(input("price.rule.multiplier"), { target: { value: multiplier } });
  fireEvent.change(input("effective_at"), { target: { value: start } });
  fireEvent.change(input("price.ends_at"), { target: { value: end } });
  save();
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toMatchObject({ configuration: {
    effective_at: new Date(start).toISOString(),
    price: { scope: retail, layer: "promotion", ends_at: new Date(end).toISOString(), rule: { mode: "follow", multiplier } },
  } });
  expect(posts[0]).not.toHaveProperty("configuration.price.rule.components");
});

it("reopens context tiers, rejects duplicate thresholds, and publishes sparse rates in threshold order", async () => {
  const saved = book(retail, "1");
  const row = { ...model, values: { ...model.values, price_books: [{ ...saved, price: { ...saved.price, rule: {
    ...saved.price.rule, context_tiers: [{ above_input_tokens: 200_000, rates: { input: "2", output: "4" } }],
  } } }] } };
  const { posts, at, input, save } = show(row);
  const tier = (index: number, field: string) => input(`price.rule.context_tiers.${index}.${field}`);
  expect(tier(0, "above_input_tokens").value).toBe("200000");
  expect(tier(0, "rates.output").value).toBe("4");
  expect(at("price.rule.context_tiers.0.rates.output_image_images")).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: "添加上下文档位" }));
  expect(document.activeElement).toBe(tier(1, "above_input_tokens"));
  fireEvent.change(tier(1, "above_input_tokens"), { target: { value: "200000" } });
  fireEvent.change(tier(1, "rates.output"), { target: { value: "0" } });
  fireEvent.change(input("effective_at"), { target: { value: "2030-02-03T04:05" } });
  save();
  expect(screen.getByRole("alert").textContent).toBe("输入 Token 门槛不能重复。");
  expect(tier(1, "above_input_tokens").getAttribute("aria-invalid")).toBe("true");
  expect(document.activeElement).toBe(tier(1, "above_input_tokens"));
  expect(posts).toHaveLength(0);

  fireEvent.change(tier(1, "above_input_tokens"), { target: { value: "100000" } });
  fireEvent.change(tier(0, "rates.input"), { target: { value: "" } });
  save();
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toMatchObject({ configuration: { price: { rule: { context_tiers: [
    { above_input_tokens: 100_000, rates: { output: "0" } },
    { above_input_tokens: 200_000, rates: { output: "4" } },
  ] } } } });
  expect(posts[0]).not.toHaveProperty("configuration.price.rule.context_tiers.1.rates.input");
});

it("fills official tier rates using the entered base and preserves existing overrides", async () => {
  const saved = book(retail, "1");
  const row = { ...model, values: { ...model.values, price_books: [{ ...saved, price: { ...saved.price, rule: {
    ...saved.price.rule, context_tiers: [{ above_input_tokens: 100_000, rates: { input: "9" } }],
  } } }], reference_context_prices: {
    base: { input: "2.5", output: "3", cache: "0" },
    tiers: [
      { above_input_tokens: 100_000, rates: { input: "5", output: "4", cache: "1" } },
      { above_input_tokens: 200_000, rates: { input: "7.5", output: "0", cache: "0" } },
    ],
  } } };
  const { posts, input, save } = show(row);
  fireEvent.click(screen.getByRole("button", { name: "填入官方参考档位" }));
  expect(input("price.rule.context_tiers.0.rates.cache").value).toBe("");
  fireEvent.change(input("effective_at"), { target: { value: "2030-02-03T04:05" } });
  save();
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toMatchObject({ configuration: { price: { rule: { context_tiers: [
    { above_input_tokens: 100_000, rates: { input: "9", output: "1.333333333333333333333333" } },
    { above_input_tokens: 200_000, rates: { input: "3", output: "0" } },
  ] } } } });
  expect(posts[0]).not.toHaveProperty("configuration.price.rule.context_tiers.0.rates.cache");
});

it("clears different existing prices and saves exactly the selected targets with one common rule", async () => {
  const row = { ...model, values: { ...model.values, price_books: [book(retail, "0"), book(supply, "0.8")] } };
  const { posts, input, rates, save } = show(row);
  const targets = within(screen.getByRole("group", { name: "本次定价范围" }));
  fireEvent.click(await targets.findByRole("checkbox", { name: "直营采购方" }));
  fireEvent.click(targets.getByRole("checkbox", { name: "直属渠道" }));
  expect(targets.getByRole<HTMLInputElement>("checkbox", { name: "客户零售价" }).checked).toBe(true);
  expect(targets.getByRole<HTMLInputElement>("checkbox", { name: "另一下级" }).checked).toBe(false);
  expect(screen.getByText(/所选对象的价目不同/)).toBeTruthy();
  expect(rates().map(rate => rate.value)).toEqual(["", "", "", ""]);
  rates().forEach(rate => fireEvent.change(rate, { target: { value: "0.123456789012345678" } }));
  expect(input("effective_at").required).toBe(true);
  save();
  expect((await screen.findByRole("alert")).textContent).toContain("请选择生效时间。");
  expect(posts).toHaveLength(0);
  fireEvent.change(input("effective_at"), { target: { value: "2030-02-03T04:05" } });
  save();
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).not.toHaveProperty("configuration.price");
  expect(posts[0]).toMatchObject({ configuration: {
    effective_at: expect.any(String), prices: [retail, supply, secondSupply].map(scope => ({
      scope, layer: "regular", rule: { mode: "manual", components: prices("0.123456789012345678") },
    })),
  } });
});

it("selects only loaded search results and retains buyers chosen before the search", async () => {
  const { posts, rates, save } = show();
  fireEvent.click(await screen.findByRole("checkbox", { name: "直营采购方" }));
  expect(screen.queryByRole("checkbox", { name: "新增下级" })).toBeNull();
  fireEvent.change(screen.getByRole("searchbox", { name: "搜索直属下级" }), { target: { value: "下级" } });
  await screen.findByRole("checkbox", { name: "新增下级" });
  fireEvent.click(screen.getByRole("button", { name: "全选当前结果" }));
  expect(screen.getByRole<HTMLInputElement>("checkbox", { name: "直营采购方" }).checked).toBe(true);
  expect(screen.queryByRole("checkbox", { name: "直属渠道" })).toBeNull();
  rates().forEach(rate => fireEvent.change(rate, { target: { value: "1.2" } }));
  save();
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toMatchObject({ configuration: { prices: [
    { scope: retail }, { scope: supply }, { scope: { ...supply, buyer_id: "other-child" } }, { scope: { ...supply, buyer_id: "new-child" } },
  ] } });
});

it("reopens a pending combined plan with its own capability selection, price and publication time", async () => {
  const current = book(retail, "1");
  const planned = book(retail, "2");
  const effective_at = "2030-05-06T07:08:00Z";
  const row = { ...model, values: { ...model.values, price_books: [current, {
    ...planned, status: "scheduled", change_kind: "model_pricing", operations: ["responses"], price: { ...planned.price, effective_at },
  }] } };
  const { posts, input, rates, save } = show(row);
  expect(rates()[0].value).toBe("2");
  expect(input("effective_at").value).not.toBe("");
  fireEvent.change(rates()[0], { target: { value: "2.25" } });
  save();
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toMatchObject({ configuration: {
    operations: ["responses"], billing: text, effective_at: "2030-05-06T07:08:00.000Z",
    price: { rule: { components: [{ rate: "2.25" }, { rate: "2" }, { rate: "2" }, { rate: "2" }] } },
  } });
});

it("restores all targets and billing operations when rescheduling a pending batch", async () => {
  const effective_at = "2030-05-06T07:08:00Z";
  const pending = [retail, supply].map(scope => ({
    ...book(scope, "2"), status: "scheduled", change_kind: "model_pricing", change_id: "one-plan", operations: ["responses"],
    price: { ...book(scope, "2").price, effective_at },
  }));
  const row = { ...model, values: { ...model.values, price_books: [...pending, book(retail, "1"), book(supply, "1")] } };
  const { posts, input, rates, save } = show(row);
  const child = await screen.findByRole<HTMLInputElement>("checkbox", { name: "直营采购方" });
  expect(child.checked).toBe(true);
  expect(rates()[0].value).toBe("2");
  fireEvent.click(child);
  expect(screen.getByText(/须保持原来的定价对象/)).toBeTruthy();
  expect(screen.getByRole<HTMLButtonElement>("button", { name: "保存计费与价格" }).disabled).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "选中原计划对象" }));
  expect(child.checked).toBe(true);
  fireEvent.change(input("effective_at"), { target: { value: "2030-06-07T08:09" } });
  save();
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toMatchObject({ configuration: {
    operations: ["responses"], billing: text, effective_at: expect.any(String),
    prices: [retail, supply].map(scope => ({ scope, rule: { components: prices("2") } })),
  } });
});

it("allows prices for existing resolutions without giving an operator control over their dimensions", async () => {
  const row: Entity = { ...model, values: { ...model.values, can_edit_billing: false, billing: { image_generation: { input: [], output: [{
    modality: "image", template: "images", variants: [
      { id: "1024x1024", name: "1024x1024", size: "1024x1024" }, { id: "square-hd", name: "高清图片", size: "2048x2048" },
    ],
  }] } } } };
  const { posts, input, save } = show(row);
  const size = screen.getByRole<HTMLInputElement>("textbox", { name: "分辨率 1" });
  expect(size.value).toBe("1024x1024");
  expect(size.readOnly).toBe(true);
  expect(screen.queryByRole("button", { name: "添加分辨率" })).toBeNull();
  const baseRate = screen.getByRole("textbox", { name: "ATG 单价（图片生成 · 输出图片）", exact: true });
  fireEvent.change(baseRate, { target: { value: "0.2" } });
  fireEvent.change(screen.getByRole("textbox", { name: "该分辨率的 ATG 单价 1" }), { target: { value: "0" } });
  expect(input("effective_at").required).toBe(false);
  save();
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toMatchObject({ configuration: { price: { rule: { components: [
    { key: "output_image_images", rate: "0.2" }, { key: "output_image_images:1024x1024", rate: "0" },
  ] } } } });
});

it("adds a resolution rate for the image meter and preserves the audio rate", async () => {
  const row = { ...model, values: { ...model.values, billing: {
    image_generation: image, transcription: { input: [{ modality: "audio", template: "seconds" }], output: [] },
  } } };
  const { posts, rates, save } = show(row);
  const [imageRate, audioRate] = rates();
  fireEvent.change(imageRate, { target: { value: "3" } });
  fireEvent.change(audioRate, { target: { value: "1" } });
  const add = screen.getAllByRole("button", { name: "添加分辨率" });
  expect(add).toHaveLength(1);
  fireEvent.click(add[0]);
  fireEvent.change(screen.getByLabelText("分辨率 1"), { target: { value: "1024x1024" } });
  fireEvent.change(screen.getByLabelText("该分辨率的 ATG 单价 1"), { target: { value: "8" } });
  save();
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toHaveProperty("configuration.price.rule.components", [
    { key: "output_image_images", label: "图片生成 · 输出图片", unit: "image", per: "1", rate: "3" },
    { key: "output_image_images:1024x1024", label: "图片生成 · 输出图片 · 1024x1024", unit: "image", per: "1", rate: "8" },
    { key: "input_audio_seconds", label: "语音转写 · 输入音频", unit: "second", per: "1", rate: "1" },
  ]);
});
