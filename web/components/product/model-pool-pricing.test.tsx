// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { ModelPoolFlagForm, ModelPoolPricingForm, PoolModelPriceSummary, PoolModelPricingDetail, PoolPriceInheritanceNote } from "./model-pool-pricing";

const pool = { id: "pool", name: "Public pool", version: 4, model_count: 12, targets: [
  { name: "客户零售价", multiplier: "1" },
  { buyer_id: "buyer-a", name: "Buyer A", multiplier: "2", authorization_enabled: true, authorization_version: 2 },
  { buyer_id: "buyer-b", name: "Buyer B", multiplier: "1", authorization_enabled: true, authorization_version: 5 },
] };

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

function captureConfiguration(status: string) {
  const posts: unknown[] = [];
  vi.stubGlobal("fetch", vi.fn(async (_path: string, init?: RequestInit) => {
    if (init?.method === "POST") posts.push(JSON.parse(String(init.body)));
    return Response.json({ id: pool.id, status });
  }));
  return posts;
}

it("uses one exact pool multiplier for the selected targets and changes only the individually overridden value", async () => {
  const posts = captureConfiguration("published");
  render(<QueryClientProvider client={new QueryClient()}>
    <ModelPoolPricingForm operatorID="platform" pool={{ ...pool, has_current_inherited_price: true }} allowDownstream officialBasis onBlockedChange={() => {}} />
  </QueryClientProvider>);
  expect(screen.getByText("以官方参考价为基准")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "全选当前结果" }));
  expect(screen.getByRole<HTMLInputElement>("textbox", { name: "共用倍率" }).value).toBe("");
  const common = "1.125000000000000000000001";
  fireEvent.change(screen.getByRole("textbox", { name: "共用倍率" }), { target: { value: common } });
  fireEvent.click(screen.getByRole("checkbox", { name: "分别调整倍率" }));
  fireEvent.change(screen.getByRole("textbox", { name: "Buyer B 的倍率" }), { target: { value: "2.5" } });
  const save = screen.getByRole<HTMLButtonElement>("button", { name: "保存池倍率" });
  expect(save.disabled).toBe(true);
  const effective = "2030-06-04T06:30";
  fireEvent.change(screen.getByLabelText("生效时间", { exact: false }), { target: { value: effective } });
  fireEvent.click(save);
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toEqual({ configuration: { action: "pool_pricing", pool_id: pool.id, expected_version: 4, effective_at: new Date(effective).toISOString(),
    targets: [{ multiplier: common }, { buyer_id: "buyer-a", multiplier: common }, { buyer_id: "buyer-b", multiplier: "2.5" }] } });
});

it("shows buyer authorization state and submits one scheduled revocation with both displayed versions", async () => {
  const posts = captureConfiguration("announced");
  render(<QueryClientProvider client={new QueryClient()}>
    <ModelPoolFlagForm operatorID="platform" pool={pool} mode="authorization" onBlockedChange={() => {}} />
  </QueryClientProvider>);
  const search = screen.getByRole("searchbox", { name: "搜索直属下级" });
  fireEvent.change(search, { target: { value: "buyer-a" } });
  expect(screen.queryByRole("checkbox", { name: "Buyer B" })).toBeNull();
  expect(screen.getByText("已授权")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "全选当前结果" }));
  expect(screen.getByRole<HTMLInputElement>("checkbox", { name: "Buyer A" }).checked).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "清除选择" }));
  expect(screen.getByRole<HTMLInputElement>("checkbox", { name: "Buyer A" }).checked).toBe(false);
  fireEvent.click(screen.getByRole("checkbox", { name: "Buyer A" }));
  fireEvent.change(search, { target: { value: "Buyer B" } });
  fireEvent.click(screen.getByRole("checkbox", { name: "Buyer B" }));
  const revoke = screen.getByRole<HTMLButtonElement>("button", { name: "撤销选中授权" });
  expect(revoke.disabled).toBe(true);
  const effective = "2030-06-04T06:30";
  fireEvent.change(screen.getByLabelText("生效时间", { exact: false }), { target: { value: effective } });
  fireEvent.click(revoke);
  await screen.findByText("生效计划已保存");
  expect(screen.getByText("已授权")).toBeTruthy();
  expect(posts).toEqual([{ configuration: { action: "pool_authorization_batch", enabled: false, effective_at: new Date(effective).toISOString(),
    targets: [{ pool_id: pool.id, buyer_id: "buyer-a", expected_version: 2 }, { pool_id: pool.id, buyer_id: "buyer-b", expected_version: 5 }] } }]);
});

it("keeps one unit per rate group and preserves the source and explicit zero", () => {
  const row = { id: "chat", values: { price_summary: { status: "inherited", context_tiered: true, components: [
    { component: "input", label: "input", amount_atg: "200", per: "1000000", unit: "token" },
    { component: "output", label: "output", amount_atg: "700", per: "1000000", unit: "token" },
    { component: "cache", label: "cache", amount_atg: "0", per: "1000000", unit: "token" },
  ] } } };
  render(<><PoolPriceInheritanceNote rows={[row]} /><PoolModelPriceSummary row={row} /></>);
  expect(screen.getAllByText("默认跟随池价格")).toHaveLength(1);
  expect(screen.getByText("继承池价格").className).toBe("sr-only");
  expect(screen.getByText("基础单价")).toBeTruthy();
  expect(screen.getAllByText("ATG / 百万 Token")).toHaveLength(1);
  expect(screen.getByText("输入")).toBeTruthy();
  expect(screen.getByText("输出")).toBeTruthy();
  expect(screen.getByText("0")).toBeTruthy();
});

it("opens a model price editor from the refreshed book and keeps an in-progress edit through later refreshes", async () => {
  const path = "/api/v1/operators/platform/pricing";
  const model = { id: "chat", version: 1, values: {} };
  const key = ["resource", `${path}?model_id=chat`, []];
  const operation = { name: "model_pricing", label: "微调模型价格", fields: [], path, method: "POST" };
  function page(rate?: string) {
    return { title: "模型与定价", description: "", columns: [], row_operations: [], operations: [operation], items: [
      { ...model, values: { billing: { chat: { input: [{ modality: "all", template: "tokens" }], output: [{ modality: "all", template: "tokens" }] } },
        price_books: rate ? [{ status: "active", name: "客户零售价", price: { model_id: model.id, layer: "regular",
          scope: { kind: "retail", seller_id: "platform" }, rule: { mode: "manual", components:
            ["input", "cache", "output"].map(key => ({ key, unit: "token", per: "1000000", rate })) } } }] : [],
      } },
    ] };
  }
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: 60_000, retry: false } } });
  client.setQueryData(key, page());
  await client.invalidateQueries({ queryKey: key, exact: true, refetchType: "none" });
  let respond: (response: Response) => void = () => {};
  const fetchPrices = vi.fn(() => new Promise<Response>(resolve => { respond = resolve; }));
  vi.stubGlobal("fetch", fetchPrices);
  const { container } = render(<QueryClientProvider client={client}>
    <PoolModelPricingDetail operatorID="platform" model={model} viewer={[]} mayEdit allowDownstream={false} allowFollow={false} onBlockedChange={() => {}} />
  </QueryClientProvider>);
  await waitFor(() => expect(fetchPrices).toHaveBeenCalledTimes(1));
  expect(screen.queryByRole("button", { name: "微调模型价格" })).toBeNull();
  await act(async () => respond(Response.json(page("0.5"))));
  fireEvent.click(await screen.findByRole("button", { name: "微调模型价格" }));
  const rate = container.querySelector<HTMLInputElement>('[data-config-path="price.rule.components.0.rate"] input')!;
  expect(rate.value).toBe("0.5");
  fireEvent.change(rate, { target: { value: "0.6" } });
  act(() => { client.setQueryData(key, page("0.7")); });
  expect(rate.value).toBe("0.6");
});
