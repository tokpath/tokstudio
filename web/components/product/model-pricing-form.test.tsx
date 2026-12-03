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
    const items = String(input).includes("/references/buyers") ? [{ value: "child", label: "直营采购方" }] : [];
    return Response.json({ items });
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
  fireEvent.click(screen.getByText("计费模板", { exact: true }));
  const capabilities = within(screen.getByRole("group", { name: "适用能力" }));
  expect(capabilities.getByRole<HTMLInputElement>("checkbox", { name: "对话" }).checked).toBe(true);
  expect(capabilities.getByRole<HTMLInputElement>("checkbox", { name: "Responses" }).checked).toBe(true);
  expect(capabilities.getByRole<HTMLInputElement>("checkbox", { name: "图片生成" }).checked).toBe(false);
  fireEvent.click(within(at("billing.input")).getByRole("radio", { name: "按模态组合" }));
  fireEvent.click(screen.getByRole("checkbox", { name: "输入计量 · 图片" }));
  const imageMeter = screen.getByRole("combobox", { name: "输入计量 · 图片 · 计量方式" });
  fireEvent.change(imageMeter, { target: { value: "tokens" } });
  expect(screen.getByRole("group", { name: "对话、Responses · 输入文本 · 缓存读取" })).toBeTruthy();
  expect(screen.getByRole("group", { name: "对话、Responses · 输入图片 · 缓存读取" })).toBeTruthy();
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
  const { posts, at, input, rates, save } = show(row, { allowFollow: true, allowDownstream: true });
  expect(rates()[0].value).toBe("0");
  fireEvent.click(screen.getByText("计费模板", { exact: true }));
  expect(screen.queryByRole("group", { name: "适用能力" })).toBeNull();
  expect(screen.getAllByRole<HTMLInputElement>("radio", { name: "统一 Token" }).every(control => control.disabled)).toBe(true);
  fireEvent.change(at("price.scope.kind").querySelector("select")!, { target: { value: "supply" } });
  const buyer = within(at("price.scope.buyer_id")).getByRole<HTMLInputElement>("combobox");
  await waitFor(() => expect(buyer.disabled).toBe(false));
  fireEvent.focus(buyer);
  fireEvent.click(await screen.findByRole("option", { name: "直营采购方" }));
  await waitFor(() => expect(rates()[0].value).toBe("0.8"));
  fireEvent.change(rates()[0], { target: { value: "0.9" } });
  fireEvent.change(input("effective_at"), { target: { value: "2030-02-03T04:05" } });
  save();
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toMatchObject({ configuration: { price: { scope: supply, rule: { components: [{ rate: "0.9" }, { rate: "0.8" }, { rate: "0.8" }, { rate: "0.8" }] } }, effective_at: expect.any(String) } });
  expect(posts[0]).not.toHaveProperty("configuration.operations");
  expect(posts[0]).not.toHaveProperty("configuration.billing");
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
  const baseRate = within(screen.getByRole("group", { name: "图片生成 · 输出图片", exact: true })).getByRole("textbox", { name: "ATG 单价" });
  fireEvent.change(baseRate, { target: { value: "0.2" } });
  fireEvent.change(screen.getByRole("textbox", { name: "该分辨率的 ATG 单价 1" }), { target: { value: "0" } });
  expect(input("effective_at").required).toBe(false);
  save();
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toMatchObject({ configuration: { price: { rule: { components: [
    { key: "output_image_images", rate: "0.2" }, { key: "output_image_images:1024x1024", rate: "0" },
  ] } } } });
});
