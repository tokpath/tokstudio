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

type ListingState = { listing_enabled: boolean; listing_version: number; listing_pending_enabled?: boolean; listing_effective_at?: string };
type ListingRequest = { enabled: boolean; expected_version: number; effective_at?: string };

function showPoolListing(initial: ListingState, save?: (change: ListingRequest) => Response) {
  let state = initial;
  const posts: ListingRequest[] = [];
  vi.stubGlobal("fetch", vi.fn(async (_path: string, init?: RequestInit) => {
    if (init?.method !== "POST") return Response.json({ ...pool, ...state });
    const change: ListingRequest = JSON.parse(String(init.body));
    posts.push(change);
    if (save) return save(change);
    state = change.effective_at ? { ...state, listing_pending_enabled: change.enabled, listing_effective_at: change.effective_at }
      : { listing_enabled: true, listing_version: 1 };
    return Response.json({ id: pool.id, status: change.effective_at ? "announced" : "configured" });
  }));
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
    <ModelPoolFlagForm operatorID="platform" pool={pool} mode="listing" onBlockedChange={() => {}} />
  </QueryClientProvider>);
  return { posts, setState: (next: ListingState) => { state = next; } };
}

it("offers a first listing immediately with the listing revision", async () => {
  const { posts } = showPoolListing({ listing_enabled: false, listing_version: 0 });
  const listing = await screen.findByRole<HTMLButtonElement>("button", { name: "上架模型池" });
  expect(screen.getByText("尚未上架")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "下架模型池" })).toBeNull();
  expect(screen.getByLabelText<HTMLInputElement>(/^生效时间/).required).toBe(false);
  fireEvent.click(listing);
  await screen.findByText("模型池已上架");
  expect(posts).toEqual([{ enabled: true, expected_version: 0 }]);
  await screen.findByText("已上架", { exact: true });
});

it.each([
  { listed: true, version: 4, action: "下架模型池", status: "已上架", pending: "下架待生效" },
  { listed: false, version: 5, action: "上架模型池", status: "尚未上架", pending: "上架待生效" },
])("requires an effective time for $action at an existing listing revision", async ({ listed, version, action, status, pending }) => {
  const { posts } = showPoolListing({ listing_enabled: listed, listing_version: version });
  const submit = await screen.findByRole<HTMLButtonElement>("button", { name: action });
  expect(submit.disabled).toBe(true);
  expect(screen.getByText(status, { exact: true })).toBeTruthy();
  const effective = "2030-06-04T06:30";
  const time = screen.getByLabelText<HTMLInputElement>(/^生效时间/);
  expect(time.required).toBe(true);
  fireEvent.change(time, { target: { value: effective } });
  fireEvent.click(submit);
  await screen.findByText("生效计划已保存");
  expect(posts).toEqual([{ enabled: !listed, expected_version: version, effective_at: new Date(effective).toISOString() }]);
  await screen.findByText(pending);
  expect(screen.getByText(status, { exact: true })).toBeTruthy();
});

it("offers a changed schedule or keeping the current state when an unlisting is pending", async () => {
  const old = "2030-06-04T06:30";
  const { posts } = showPoolListing({ listing_enabled: true, listing_version: 4, listing_pending_enabled: false, listing_effective_at: new Date(old).toISOString() });
  const reschedule = await screen.findByRole<HTMLButtonElement>("button", { name: "调整下架时间" });
  const keep = screen.getByRole<HTMLButtonElement>("button", { name: "保持上架" });
  expect(screen.getByText("已上架", { exact: true })).toBeTruthy();
  expect(screen.getByText("下架待生效").parentElement?.querySelector("time")?.dateTime).toBe(new Date(old).toISOString());
  expect(reschedule.disabled).toBe(true);
  expect(keep.disabled).toBe(true);
  const time = screen.getByLabelText<HTMLInputElement>(/^生效时间/);
  fireEvent.change(time, { target: { value: old } });
  expect(reschedule.disabled).toBe(true);
  const effective = "2030-06-04T07:30";
  fireEvent.change(time, { target: { value: effective } });
  expect(reschedule.disabled).toBe(false);
  fireEvent.click(keep);
  await screen.findByText("生效计划已保存");
  expect(posts).toEqual([{ enabled: true, expected_version: 4, effective_at: new Date(effective).toISOString() }]);
  await screen.findByText("保持上架", { exact: true });
  expect(screen.getByText("已上架", { exact: true })).toBeTruthy();
});

it("refreshes a stale listing revision and discards the old schedule before accepting a new action", async () => {
  const { setState, posts } = showPoolListing({ listing_enabled: true, listing_version: 4 }, () => {
    setState({ listing_enabled: false, listing_version: 5 });
    return Response.json({ error: { code: "version_conflict", message: "内容已变化，请刷新后重新确认", request_id: "listing-conflict", retryable: false } }, { status: 409 });
  });
  const submit = await screen.findByRole("button", { name: "下架模型池" });
  fireEvent.change(screen.getByLabelText(/^生效时间/), { target: { value: "2030-06-04T06:30" } });
  fireEvent.click(submit);
  fireEvent.click(await screen.findByRole("button", { name: "刷新" }));
  const relist = await screen.findByRole<HTMLButtonElement>("button", { name: "上架模型池" });
  expect(relist.disabled).toBe(true);
  expect(screen.getByLabelText<HTMLInputElement>(/^生效时间/).value).toBe("");
  expect(posts).toHaveLength(1);
});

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

const pendingPriceCases = [
  { reason: "official", label: "缺少可用的官方参考价", allowFollow: false, capabilities: [{ operation: "chat" }] },
  { reason: "procurement", label: "缺少可用的上级采购价", allowFollow: true, capabilities: [{ operation: "chat" }] },
  { reason: "capabilities", label: "待配置模型能力", allowFollow: false, capabilities: [] },
] as const;

it.each(pendingPriceCases)("shows the inherited multiplier while the price waits for $reason", ({ reason, label }) => {
  const row = { id: "chat", values: { price_summary: {
    status: "missing", components: [], pending_pool_price: { multiplier: "1.5", reason },
  } } };
  render(<PoolModelPriceSummary row={row} />);
  expect(screen.getByText(`跟随池倍率 × 1.5 · ${label}`)).toBeTruthy();
  expect(screen.queryByText(/ATG/)).toBeNull();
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
    <PoolModelPricingDetail operatorID="platform" modelID={model.id} viewer={[]} mayEdit allowDownstream={false} allowFollow={false} onBlockedChange={() => {}} />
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

it("refreshes the full pricing detail until its scheduled publication has applied", async () => {
  vi.useFakeTimers();
  try {
    const path = "/api/v1/operators/platform/pricing?model_id=chat";
    function detail(rate: string, pending: boolean) {
      return {
        title: "模型与定价", description: "", columns: [], row_operations: [], operations: [], items: [{ id: "chat", values: {
          pending_changes: pending ? [{ status: "announced", kind: "model_pricing" }] : [],
          price_books: [{ status: "active", name: "客户零售价", price: {
            model_id: "chat", layer: "regular", scope: { kind: "retail", seller_id: "platform" },
            rule: { mode: "manual", components: [{ key: "input", unit: "token", per: "1000000", rate }] },
          } }],
        } }],
      };
    }
    const fetch = vi.fn(async (_input: RequestInfo | URL) => Response.json(detail("0.6", false)));
    vi.stubGlobal("fetch", fetch);
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: 60_000, retry: false } } });
    client.setQueryData(["resource", path, []], detail("0.5", true));
    render(<QueryClientProvider client={client}>
      <PoolModelPricingDetail operatorID="platform" modelID="chat" viewer={[]} mayEdit={false} allowDownstream={false} allowFollow={false} onBlockedChange={() => {}} />
    </QueryClientProvider>);
    expect(screen.getByLabelText("0.5 ATG")).toBeTruthy();
    await act(async () => { await vi.advanceTimersByTimeAsync(3001); });
    expect(fetch.mock.calls.map(([input]) => input)).toEqual([path]);
    expect(screen.getByLabelText("0.6 ATG")).toBeTruthy();
    await act(async () => { await vi.advanceTimersByTimeAsync(6001); });
    expect(fetch).toHaveBeenCalledTimes(1);
  } finally {
    vi.useRealTimers();
  }
});

it.each(pendingPriceCases)("explains the current multiplier and pending $reason in the pricing detail", async ({ allowFollow, capabilities, label }) => {
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({
    title: "模型与定价", description: "", columns: [], row_operations: [], operations: [],
    items: [{ id: "chat", status: "disabled", values: { capabilities, inherited_prices: [{ name: "客户零售价", multiplier: "1.5", available: false }] } }],
  })));
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
    <PoolModelPricingDetail operatorID="seller" modelID="chat" viewer={[]} mayEdit={false} allowDownstream={false} allowFollow={allowFollow} onBlockedChange={() => {}} />
  </QueryClientProvider>);
  expect(await screen.findByText(label)).toBeTruthy();
  expect(screen.getByText("跟随池倍率 × 1.5")).toBeTruthy();
  expect(screen.getByText("计费项目有可用的基准价后，系统会按当前倍率自动计算。")).toBeTruthy();
  expect(screen.queryByText("尚未定价")).toBeNull();
});

it("restores a model-specific multiplier even when there is no separate price book", async () => {
  const path = "/api/v1/operators/platform/pricing";
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: 60_000, retry: false } } });
  client.setQueryData(["resource", path + "?model_id=chat", []], {
    title: "模型与定价", description: "", columns: [], row_operations: [],
    operations: [{ name: "model_pricing", label: "微调模型价格", fields: [], path, method: "POST" }],
    items: [{ id: "chat", version: 1, values: { inherited_prices: [
      { name: "客户零售价", multiplier: "1", overridden: true, available: true },
      { buyer_id: "channel", name: "Channel", multiplier: "1", overridden: true, available: true },
    ] } }],
  });
  render(<QueryClientProvider client={client}>
    <PoolModelPricingDetail operatorID="platform" modelID="chat" viewer={[]} mayEdit allowDownstream allowFollow={false} onBlockedChange={() => {}} />
  </QueryClientProvider>);
  fireEvent.click(await screen.findByRole("button", { name: "恢复池价格" }));
  expect(await screen.findByRole("checkbox", { name: "客户零售价" })).toBeTruthy();
  expect(screen.getByRole("checkbox", { name: "Channel" })).toBeTruthy();
});
