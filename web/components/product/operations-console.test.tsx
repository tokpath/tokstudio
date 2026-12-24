// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import type { Entity, Operation, ResourcePage, Session } from "@/lib/contracts";
import { DataExportsScreen } from "./data-exports";
import { ManagementPage } from "./management";
import { ExternalSources } from "./external-sources";
import { poolGroupLabels, poolMatches, poolText } from "@/lib/pool-text";

let session: Session;
vi.mock("./context", () => ({ useProduct: () => ({ session }) }));
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.history.replaceState({}, "", "/");
});
function staff(permissions: string[]) {
  session = {
    kind: "staff",
    staff: { id: "staff-1", email: "staff@example.test", display_name: "负责人" },
    workspaces: ["one", "two"].map((id) => ({
      operator: {
        id,
        name: "空间" + id,
        kind: "oem",
        brand_id: "brand-" + id,
        lifecycle: "active",
        operation_api: true,
      },
      permissions,
    })),
  };
}
function page(items: Entity[] = []): ResourcePage {
  return {
    search_supported: true,
    status_supported: true,
    title: "业务记录",
    description: "",
    items,
    columns: [{ key: "id", label: "编号", kind: "text" }],
    operations: [],
    row_operations: [],
  };
}
function show(content: React.ReactNode) {
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrap = (view: React.ReactNode) => <QueryClientProvider client={cache}>{view}</QueryClientProvider>;
  const { rerender } = render(wrap(content));
  return (next: React.ReactNode) => rerender(wrap(next));
}
function response(data: unknown) {
  return new Response(JSON.stringify(data), { status: 200, headers: { "content-type": "application/json" } });
}
function button(name: string) {
  return screen.getByRole("button", { name, exact: true }) as HTMLButtonElement;
}
function preview(input: object, count: number, summary = false) {
  return response({
    ...input,
    record_count: count,
    row_count: summary ? 4 : count,
    limit: 100000,
    can_export: summary || (count > 0 && count <= 100000),
    over_limit: count > 100000,
  });
}

it("stops checking idle exports and grants a new job a fresh, bounded wait", async () => {
  staff(["reports.export"]);
  let id = "job-1",
    checks = 0,
    pending = true;
  vi.useFakeTimers();
  try {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url, init) => {
        if (String(url).endsWith("/preview")) return preview(JSON.parse(init.body), 1);
        checks++;
        return response(
          page([
            {
              id,
              status: pending ? "pending" : "ready",
              values: {
                kind: "orders",
                created_at: "2026-11-01T10:30:00Z",
                from_at: "2026-11-01T00:00:00Z",
                to_at: "2026-11-02T00:00:00Z",
                row_count: 1,
              },
            },
          ]),
        );
      }),
    );
    const tick = async (ms: number) =>
      act(async () => {
        await vi.advanceTimersByTimeAsync(ms);
      });
    show(<DataExportsScreen operatorID="one" />);
    await tick(10);
    await tick(5000);
    expect(checks).toBeGreaterThan(1);
    await tick(145000);
    const stopped = checks;
    await tick(30000);
    expect(checks).toBe(stopped);
    id = "job-2";
    fireEvent.click(button("刷新"));
    await tick(10);
    expect(checks).toBe(stopped + 1);
    pending = false;
    await tick(2200);
    expect(checks).toBe(stopped + 2);
    await tick(30000);
    expect(checks).toBe(stopped + 2);
    expect(screen.queryByRole("button", { name: "刷新" })).toBeNull();
  } finally {
    vi.useRealTimers();
  }
});

it("discards stale previews and blocks empty, invalid, oversized and failed exports until rechecked", async () => {
  staff(["reports.export"]);
  const previews: string[] = [];
  let finish!: (r: Response) => void;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url, init) => {
      if (!String(url).endsWith("/preview")) return response(page());
      const input = JSON.parse(init.body);
      previews.push(input.kind);
      switch (previews.length) {
        case 1:
          return new Promise<Response>((resolve) => {
            finish = resolve;
          });
        case 2:
          return preview(input, 0);
        case 3:
          return preview(input, 100001);
        case 4:
          throw new TypeError("unavailable");
        default:
          return preview(input, 91);
      }
    }),
  );
  show(<DataExportsScreen operatorID="one" />);
  await waitFor(() => expect(previews).toEqual(["orders"]));
  expect(button("生成 CSV").disabled).toBe(true);
  fireEvent.change(screen.getByLabelText("导出内容"), { target: { value: "payments" } });
  await screen.findByText("所选期间没有可导出的记录。");
  await act(async () => finish(preview({ kind: "orders", from: "a", to: "b" }, 300)));
  expect(screen.queryByText("300")).toBeNull();
  expect(button("生成 CSV").disabled).toBe(true);
  fireEvent.click(button("上月"));
  await screen.findByText("超过 100,000 行，请缩短日期范围。");
  expect(button("生成 CSV").disabled).toBe(true);
  fireEvent.click(button("重新统计"));
  await screen.findByText("统计失败，请重新统计。");
  expect(button("生成 CSV").disabled).toBe(true);
  fireEvent.click(button("重新统计"));
  await screen.findByText("91");
  expect(button("生成 CSV").disabled).toBe(false);
  fireEvent.change(screen.getByLabelText("开始日期"), { target: { value: "" } });
  expect(screen.queryByText("91")).toBeNull();
  expect(button("生成 CSV").disabled).toBe(true);
  expect(previews).toEqual(["orders", "payments", "payments", "payments", "payments"]);
});

it("uses only the linked financial filters from first preview through CSV, even with zero activity", async () => {
  staff(["reports.export", "reports.view"]);
  const range = { from: "2026-01-02T04:00:00Z", to: "2026-01-03T02:00:00Z" };
  const filter = { subject_id: "buyer", currency: "CNY", model_id: "m", pool_id: "p", provider: "vendor" };
  window.history.replaceState({}, "", "/?" + new URLSearchParams({ kind: "financial", ...range, ...filter }));
  const calls: object[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url, init) => {
      if (init.method !== "POST") return response(page());
      const input = JSON.parse(init.body);
      calls.push(input);
      return String(url).endsWith("/preview")
        ? preview(input, 0, true)
        : response({ id: "export-task", status: "queued" });
    }),
  );
  show(<DataExportsScreen operatorID="one" />);
  await screen.findByText("没有调用或收支，仍可导出库存等汇总。");
  expect(screen.getByText("4")).toBeTruthy();
  const body = { kind: "financial", ...range, filter };
  expect(calls).toEqual([body]);
  fireEvent.click(button("生成 CSV"));
  await screen.findByText("导出已提交，生成后可在下方下载。");
  expect(calls.slice(0, 2)).toEqual([body, body]);
  fireEvent.click(button("清除筛选"));
  await waitFor(() => expect(calls.at(-1)).toEqual({ kind: "financial", ...range }));
});

it("binds the two catalog buttons to the right source and hides technical identifiers until expanded", () => {
  const rows = ["Bifrost", "models.dev"].map((id, i) => ({
    id,
    values: {
      name: id,
      sync_interval_hours: i + 1,
      version_label: "v" + i,
      source_url: "https://example.test/" + i,
      sync_requested: i === 1,
    },
  }));
  const open = vi.fn();
  const actions = (row: Entity): Operation[] =>
    ["sync", "interval"].map((name) => ({
      name: name + "." + row.id,
      label: name,
      path: "/" + row.id,
      method: "POST",
      fields: [],
    }));
  show(<ExternalSources page={page(rows)} actions={actions} open={open} />);
  for (const row of rows) {
    const pane = within(screen.getByRole("region", { name: row.id }));
    fireEvent.click(pane.getByRole("button", { name: "立即同步" }));
    fireEvent.click(pane.getByRole("button", { name: "设置同步间隔" }));
  }
  expect(open.mock.calls.map(([action, row]) => [action.name, row.id])).toEqual([
    ["sync.Bifrost", "Bifrost"],
    ["interval.Bifrost", "Bifrost"],
    ["interval.models.dev", "models.dev"],
  ]);
  expect(screen.getByText("版本与来源").closest("details")?.open).toBe(false);
});

it("uses language, English and original in order, with all translations and aliases searchable", () => {
  const pool = {
    name: "Pool A",
    group_name: "百川",
    description: "原文",
    group_aliases: ["旧名称"],
    group_names: { en: "River" },
    descriptions: { en: "For chat" },
  };
  for (const locale of ["zh", "en", "ja", "ru", "hi", "ms", "th"] as const) {
    const p = {
      ...pool,
      names: { [locale]: locale + "-name" },
      group_names: { ...pool.group_names, [locale]: locale + "-group" },
      descriptions: { ...pool.descriptions, [locale]: locale + "-description" },
    };
    expect(poolText(p, locale)).toEqual({ name: locale+"-name", group: locale + "-group", description: locale + "-description" });
    expect(poolMatches(p, locale + "-NAME")).toBe(true);
    expect(poolMatches(p, locale + "-GROUP")).toBe(true);
    expect(poolMatches(p, "百川")).toBe(true);
    expect(poolMatches(p, "旧名称")).toBe(true);
    expect(poolText(pool, locale)).toEqual({ name:"Pool A", group: "River", description: "For chat" });
    expect(poolText({ ...pool, group_names: undefined, descriptions: undefined }, locale)).toEqual({
      name:"Pool A",
      group: "百川",
      description: "原文",
    });
  }
});

it("shows the original name only when translated group labels collide", () => {
  const groups = ["百川", "大河"].map((group_name) => ({ group_name, group_names: { en: "River" } }));
  expect(poolGroupLabels(groups, "ru", "Other")).toEqual(["River (百川)", "River (大河)"]);
  expect(poolGroupLabels(groups.slice(0, 1), "en", "Other")).toEqual(["River"]);
});

it("keeps the eight human actions scoped, shows a secret once and discards a previous workspace's drawer", async () => {
  staff(["*"]);
  const writes: Array<{
    action: string;
    methods?: string[];
    key_id?: string;
    expected_version?: number;
    name?: string;
  }> = [];
  const at = "2026-10-10T12:32:00Z";
  const row = {
    id: "agent",
    operator_id: "one",
    membership_id: "member",
    name: "实测工具",
    hint: "masked",
    version: 1,
    methods: ["system.info", "supplier.list"],
    status: "active",
    created_at: at,
    updated_at: at,
  };
  const methods = row.methods.map((method) => ({ method, mode: "read", external: false, paid: false, dry_run: false }));
  const fetch = vi.fn(async (url: string, init) => {
    const id = url.split("/")[4];
    if (init.method === "POST") {
      const body = JSON.parse(init.body);
      expect(id).toBe("one");
      writes.push(body);
      if (body.action !== "create") {
        expect(body.key_id).toBe(row.id);
        expect(body.expected_version).toBe(row.version);
        row.version++;
      }
      if (body.methods) row.methods = body.methods;
      if (body.name) row.name = body.name;
      row.status =
        ({ disable: "disabled", revoke: "revoked", enable: "active" } as Record<string, string>)[body.action] ||
        row.status;
      return response({
        key: row,
        secret: ["create", "rotate"].includes(body.action) ? "one-time-" + body.action : null,
      });
    }
    if (url.endsWith("/agent"))
      return response({
        key: row,
        grantor: { id: "issuer", name: "丁" },
        effective_methods: row.status === "active" ? row.methods : [],
        activity: [],
      });
    return response({
      operator_id: id,
      api_enabled: true,
      environment: "test",
      methods,
      items: id === "one" && writes.length ? [row] : [],
    });
  });
  vi.stubGlobal("fetch", fetch);
  const view = (operatorID: string) => <ManagementPage operatorID={operatorID} resource="operation-keys" />;
  const update = show(view("one"));
  await screen.findByText("签发运营 Key");
  fireEvent.click(button("签发运营 Key"));
  fireEvent.change(screen.getByLabelText("工具名称"), { target: { value: "旧工作区内容" } });
  update(view("two"));
  await screen.findByText("空间two");
  expect(screen.queryByDisplayValue("旧工作区内容")).toBeNull();
  expect(screen.queryByRole("dialog")).toBeNull();
  update(view("one"));
  fireEvent.click(await screen.findByRole("button", { name: "签发运营 Key" }));
  fireEvent.change(screen.getByLabelText("工具名称"), { target: { value: "实测工具" } });
  fireEvent.change(screen.getByLabelText("搜索操作"), { target: { value: "supplier.list" } });
  fireEvent.click(screen.getByLabelText(/supplier\.list/));
  fireEvent.click(button("保存"));
  await screen.findByText("one-time-create");
  expect(writes[0]).toEqual({ action: "create", name: "实测工具", methods: ["system.info", "supplier.list"] });
  const finish = () => fireEvent.click(screen.getByText("关闭", { selector: "button" }));
  finish();
  for (const label of ["编辑权限", "停用", "恢复", "轮换", "撤销"]) {
    fireEvent.click(await screen.findByRole("button", { name: "查看详情" }));
    fireEvent.click(await screen.findByRole("button", { name: label }));
    expect(screen.queryByText(/^one-time-/)).toBeNull();
    if (label === "编辑权限") {
      fireEvent.change(screen.getByLabelText("工具名称"), { target: { value: "新工具" } });
      fireEvent.change(screen.getByLabelText("搜索操作"), { target: { value: "supplier.list" } });
      fireEvent.click(screen.getByLabelText(/supplier\.list/));
      fireEvent.click(button("保存"));
    } else fireEvent.click(button(label));
    await screen.findByText(label === "轮换" ? "one-time-rotate" : "操作已完成");
    finish();
  }
  expect(writes.map((w) => w.action)).toEqual(["create", "edit", "disable", "enable", "rotate", "revoke"]);
  expect(writes[1].methods).toEqual(["system.info"]);
  fireEvent.click(await screen.findByRole("button", { name: "查看详情" }));
  await screen.findByText(/签发人.*丁/);
  expect(screen.queryByRole("button", { name: "恢复" })).toBeNull();
  expect(screen.queryByRole("button", { name: "轮换" })).toBeNull();
  expect(screen.queryByText(/^one-time-/)).toBeNull();
  const requests = fetch.mock.calls.length;
  staff(["staff.manage"]);
  update(view("two"));
  await screen.findByText("没有查看权限");
  expect(fetch.mock.calls).toHaveLength(requests);
});
