// @vitest-environment jsdom
import { useState } from "react";
import { render, screen, within, fireEvent, cleanup, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import { BillingTemplateEditor } from "./billing-template-editor";
import { ModelCatalog } from "./customer-models";
import { CustomerPlans } from "./customer-plans";
import { OperationForm } from "./operation-form";
import { ConfigurationEditor } from "./operation-config-editor";
import { configurationSchema, configDefaults } from "./operation-config";
import { priceDraft } from "./pricing-cards";
import { cacheWriteFallbackHelp } from "@/lib/model-billing";
import { ModelSchema, type Entity, type JSONValue, type Model } from "@/lib/contracts";

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("does not ask a channel to authorize children or the platform to choose an upstream price", () => {
  const op={name:"listing",label:"上架与下架",method:"POST" as const,path:"/api/v1/operators/channel/pricing",fields:[]};
  const schema=configurationSchema(op,"channel")!;
  const cache=new QueryClient({defaultOptions:{queries:{retry:false}}});
  vi.stubGlobal("fetch",vi.fn(async()=>new Response(JSON.stringify({items:[]}),{status:200})));
  const view=render(<QueryClientProvider client={cache}><ConfigurationEditor schema={schema} value={JSON.stringify(configDefaults(schema))} disabled={false} change={()=>{}} operatorID="channel" allowDownstream={false} /></QueryClientProvider>);
  expect(screen.queryByLabelText("办理事项",{exact:false})).toBeNull();
  expect(screen.queryByText("被授权的直属下级",{exact:false})).toBeNull();
  const price=configurationSchema({...op,name:"price"},"platform")!;
  view.rerender(<QueryClientProvider client={cache}><ConfigurationEditor schema={price} value={JSON.stringify(configDefaults(price))} disabled={false} change={()=>{}} operatorID="platform" allowFollow={false} /></QueryClientProvider>);
  expect(screen.queryByRole("option",{name:"跟随上级供货价"})).toBeNull();
  view.rerender(<QueryClientProvider client={cache}><ConfigurationEditor schema={price} value={JSON.stringify(configDefaults(price))} disabled={false} change={()=>{}} operatorID="channel" allowDownstream={false} /></QueryClientProvider>);
  expect(screen.queryByRole("option",{name:"对下级供货价"})).toBeNull();
});

it("lets operators combine input media without keeping an overlapping aggregate charge", () => {
  function Form() {
    const [value, setValue] = useState<JSONValue>({input:[{modality:"all",template:"tokens"}],output:[{modality:"all",template:"tokens"}]});
    return <><BillingTemplateEditor value={value as Record<string,JSONValue>} disabled={false} change={setValue} variants={() => null} /><output data-testid="value">{JSON.stringify(value)}</output></>;
  }
  render(<Form />);
  const input = screen.getByText("输入计量",{exact:true}).closest("fieldset")!;
  fireEvent.click(within(input).getByRole("radio",{name:"按模态组合"}));
  fireEvent.click(screen.getByRole("checkbox",{name:"输入计量 · 图片"}));
  fireEvent.change(screen.getByRole("combobox",{name:"输入计量 · 图片 · 计量方式"}),{target:{value:"megapixels"}});
  expect(JSON.parse(screen.getByTestId("value").textContent!)).toMatchObject({input:[{modality:"text",template:"tokens"},{modality:"image",template:"megapixels"}]});
  expect(screen.getByRole("combobox",{name:"输入计量 · 图片 · 计量方式"}).textContent).not.toContain("按字符");
  fireEvent.click(within(input).getByRole("radio",{name:"统一 Token"}));
  expect(JSON.parse(screen.getByTestId("value").textContent!).input).toEqual([{modality:"all",template:"tokens"}]);
  expect(screen.queryByRole("checkbox",{name:"输入计量 · 图片"})).toBeNull();
});

it("preserves the saved unified cache write selection and submits additional lifetimes alongside it", async () => {
  const operation = { name: "template", label: "设置计费模板", method: "POST" as const, path: "/api/v1/operators/platform/pricing",
    fields: [{ name: "configuration", label: "计费模板", kind: "json" as const, required: true }] };
  const row = { id: "chat-model", version: 2, values: {
    billing_effective_at_required: false,
    configuration: { action: "billing", model_id: "chat-model", operation: "chat", billing: {
      input: [{ modality: "all", template: "tokens", cache_write: ["all"] }], output: [{ modality: "all", template: "tokens" }],
    }, expected_version: 2 },
  } };
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const posts: unknown[] = [];
  vi.stubGlobal("fetch", vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method !== "POST") return Response.json({ items: [] });
    posts.push(JSON.parse(String(init.body)));
    return Response.json({ id: row.id, status: "saved" });
  }));
  render(<QueryClientProvider client={cache}><OperationForm operation={operation} row={row} operatorID="platform" /></QueryClientProvider>);
  const cacheWrite = within(screen.getByRole("group", { name: "缓存写入" }));
  const submit = screen.getByRole("button", { name: "设置计费模板", exact: true });
  expect(cacheWrite.getByRole<HTMLInputElement>("checkbox", { name: "统一单价" }).checked).toBe(true);
  expect(cacheWrite.getAllByRole<HTMLInputElement>("checkbox").filter(input => input.checked)).toHaveLength(1);
  fireEvent.click(cacheWrite.getByRole("checkbox", { name: "12 小时" }));
  fireEvent.click(cacheWrite.getByRole("checkbox", { name: "30 分钟" }));
  fireEvent.click(submit);
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toMatchObject({ configuration: { billing: {
    input: [{ modality: "all", template: "tokens", cache_write: ["all", "30m", "12h"] }], output: [{ modality: "all", template: "tokens" }],
  } } });
});

it("keeps cache write settings per input token modality and clears them when disabled", () => {
  function Form() {
    const [value, setValue] = useState<JSONValue>({
      input: [{ modality: "text", template: "tokens", cache_write: ["5m"] }, { modality: "image", template: "tokens" }],
      output: [{ modality: "text", template: "tokens" }],
    });
    return <><BillingTemplateEditor value={value as Record<string, JSONValue>} disabled={false} change={setValue} variants={() => null} /><output data-testid="value">{JSON.stringify(value)}</output></>;
  }
  render(<Form />);
  const text = within(screen.getByRole("group", { name: "文本 · 缓存写入" }));
  const image = within(screen.getByRole("group", { name: "图片 · 缓存写入" }));
  expect(text.getByRole<HTMLInputElement>("checkbox", { name: "5 分钟" }).checked).toBe(true);
  expect(text.getByRole<HTMLInputElement>("checkbox", { name: "统一单价" }).checked).toBe(false);
  expect(image.getAllByRole<HTMLInputElement>("checkbox").every(input => !input.checked)).toBe(true);
  const output = screen.getByText("输出计量", { exact: true }).closest("fieldset")!;
  expect(within(output).queryByRole("group", { name: /缓存写入/ })).toBeNull();
  fireEvent.click(image.getByRole("checkbox", { name: "统一单价" }));
  expect(JSON.parse(screen.getByTestId("value").textContent!).input).toEqual([
    { modality: "text", template: "tokens", cache_write: ["5m"] }, { modality: "image", template: "tokens", cache_write: ["all"] },
  ]);
  fireEvent.click(text.getByRole("checkbox", { name: "5 分钟" }));
  fireEvent.change(screen.getByRole("combobox", { name: "输入计量 · 图片 · 计量方式" }), { target: { value: "images" } });
  expect(screen.queryByRole("group", { name: "图片 · 缓存写入" })).toBeNull();
  expect(JSON.parse(screen.getByTestId("value").textContent!).input).toEqual([
    { modality: "text", template: "tokens" }, { modality: "image", template: "images" },
  ]);
});

it("edits saved write prices and keeps a zero rate when other write prices are cleared", async () => {
  const operation = { name: "price", label: "发布价格版本", method: "POST" as const, path: "/api/v1/operators/platform/pricing",
    fields: [{ name: "configuration", label: "模型价目", kind: "json" as const, required: true }] };
  const components = [
    { key: "input", label: "对话 · 普通输入", unit: "token", per: "1000" },
    { key: "cache_read", label: "对话 · 缓存读取", unit: "token", per: "1000" },
    { key: "cache_write", label: "对话 · 缓存写入", unit: "token", per: "1000" },
    { key: "cache_write_5m", label: "对话 · 缓存写入（5 分钟）", unit: "token", per: "1000" },
    { key: "cache_write_1h", label: "对话 · 缓存写入（1 小时）", unit: "token", per: "1000" },
  ];
  const row: Entity = { id: "chat-model", values: { pricing_components: components, priced_scopes: { "retail:platform:": true } } };
  const saved = { model_id: row.id, scope: { kind: "retail", seller_id: "platform" }, layer: "regular", rule: { mode: "manual", components: [
    { ...components[0], rate: "3.6" }, { ...components[1], rate: "0.2" }, { ...components[2], rate: "0.9" }, { ...components[3], rate: "0" },
  ] } };
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const posts: unknown[] = [];
  vi.stubGlobal("fetch", vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method !== "POST") return Response.json({ items: [] });
    posts.push(JSON.parse(String(init.body)));
    return Response.json({ id: row.id, status: "saved" });
  }));
  render(<QueryClientProvider client={cache}><OperationForm operation={operation} row={row} operatorID="platform" initialValues={{ configuration: priceDraft(row, saved) }} /></QueryClientProvider>);
  const rate = (name: string) => within(screen.getByRole("group", { name })).getByRole<HTMLInputElement>("textbox", { name: "ATG 单价" });
  expect(rate("对话 · 缓存写入").value).toBe("0.9");
  expect(rate("对话 · 缓存写入（5 分钟）").value).toBe("0");
  expect(rate("对话 · 缓存写入（1 小时）").value).toBe("");
  fireEvent.change(rate("对话 · 缓存写入"), { target: { value: "" } });
  fireEvent.change(screen.getByLabelText("生效时间"), { target: { value: "2030-01-02T03:04" } });
  const ordinary = rate("对话 · 普通输入");
  const submit = screen.getByRole("button", { name: "发布价格版本", exact: true });
  fireEvent.change(ordinary, { target: { value: "" } });
  fireEvent.click(submit);
  expect(screen.getByRole("alert").textContent).toContain("ATG 单价");
  expect(posts).toEqual([]);
  fireEvent.change(ordinary, { target: { value: "3.6" } });
  fireEvent.click(submit);
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toMatchObject({ configuration: { price: { rule: { components: [
    { key: "input", rate: "3.6" }, { key: "cache_read", rate: "0.2" }, { key: "cache_write_5m", rate: "0" },
  ] } } } });
});

it("explains cache write fallback rates only on models with a published cache write price", () => {
  const normal: Model = { id: "normal", name: "normal", capabilities: ["chat"], status: "active",
    prices: [{ component: "input", amount_atg: "1", per: "1000", unit: "token" }] };
  const cached: Model = { ...normal, id: "with-cache", prices: [...normal.prices, { component: "cache_write_5m", amount_atg: "0", per: "1000", unit: "token" }] };
  render(<ModelCatalog models={[normal, cached]} />);
  expect(screen.getAllByText(cacheWriteFallbackHelp)).toHaveLength(1);
});

it("shows base, long-context, and scheduled rates from the public catalog contract", () => {
  const price = { component: "input", amount_atg: "1", per: "1000000", unit: "token" };
  const model = ModelSchema.parse({
    id: "tiered", name: "tiered", capabilities: ["chat"], status: "available",
    prices: [{ ...price, context_tiers: [{ above_input_tokens: 100_000, amount_atg: "0" }] }],
    upcoming_changes: [{ id: "change", kind: "price", status: "scheduled", effective_at: "2030-01-01T00:00:00Z",
      prices: [{ ...price, context_tiers: [{ above_input_tokens: 200_000, amount_atg: "3" }] }],
    }],
  });
  render(<ModelCatalog models={[model]} />);
  const currentTier = screen.getByText("超过 100,000 输入 Token").parentElement!;
  expect(within(currentTier.parentElement!).getByText("基础单价")).toBeTruthy();
  expect(within(currentTier).getByLabelText("0 ATG")).toBeTruthy();
  fireEvent.click(screen.getByText("计划变更 · 价格"));
  expect(within(screen.getByText("超过 200,000 输入 Token").parentElement!).getByLabelText("3 ATG")).toBeTruthy();
});

it("shows no renewal form for lifetime credits and binds changed-term consent to the displayed quote", async () => {
  const quote={quote_id:"current-quote",plan_id:"package",name:"月套餐",price_money:"20",purchase_atg:"100",gift_atg:"20",validity:"month",terms_summary:"本次续费服务约定"};
  const base={name:"月套餐",status:"active",purchase_remaining_atg:"5",gift_remaining_atg:"1",effective_at:"2026-10-01T00:00:00Z",expires_at:"2030-11-01T00:00:00Z",auto_renew:false,auto_renew_available:true,allow_commission:false,requires_confirmation:true,renewal_quote:quote,version:1};
  const sent:unknown[]=[];
  vi.stubGlobal("fetch",vi.fn(async(input:RequestInfo|URL, init?:RequestInit) => {
    if(init?.method==="PATCH") {sent.push(JSON.parse(String(init.body)));return new Response(JSON.stringify({id:"renewal",status:"updated"}),{status:200});}
    return new Response(JSON.stringify(String(input).endsWith("/catalog") ? {items:[]} : {items:[{...base,id:"lifetime-order",name:"不限期套餐",expires_at:null,auto_renew_available:false,requires_confirmation:false,renewal_unavailable_reason:"不限期套餐无需续费，可随时另购套餐增加额度。"},{...base,id:"monthly-order"}]}),{status:200});
  }));
  const cache=new QueryClient({defaultOptions:{queries:{retry:false}}});
  render(<QueryClientProvider client={cache}><CustomerPlans /></QueryClientProvider>);
  await screen.findByText("不限期套餐无需续费，可随时另购套餐增加额度。");
  expect(screen.getAllByRole("button",{name:"保存续费设置"})).toHaveLength(1);
  expect(screen.queryByText("lifetime-order")).toBeNull();
  expect(screen.getByText("本次续费服务约定")).toBeTruthy();
  fireEvent.click(screen.getByRole("checkbox",{name:"到期自动续费"}));
  expect((screen.getByRole("button",{name:"保存续费设置"}) as HTMLButtonElement).disabled).toBe(true);
  fireEvent.click(screen.getByRole("checkbox",{name:"确认以上新条款"}));
  fireEvent.click(screen.getByRole("button",{name:"保存续费设置"}));
  await waitFor(()=>expect(sent).toHaveLength(1));
  expect(sent[0]).toMatchObject({auto_renew:true,confirmed_changed_terms:true,quote_id:"current-quote",allow_commission:false});
});
