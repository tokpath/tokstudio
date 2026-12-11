// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import type { Entity, ResourcePage } from "@/lib/contracts";
import { ResourceCollection, ResourceScreen } from "./operator-resources";

const operatorID = "platform";
const scope = `/api/v1/operators/${operatorID}`;
const providersPath = `${scope}/providers`;
const connectionPath = `${scope}/supplier-connections/key-a`;
const managePermissions = ["providers.read", "catalog.manage"];
let permissions = managePermissions;
vi.mock("./context", () => ({ useProduct: () => ({ session: {
  kind: "staff",
  staff: { id: "technology-staff" },
  workspaces: [{ operator: { id: operatorID, kind: "platform", brand_id: "platform-brand" }, permissions }],
} }) }));

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.history.replaceState({}, "", "/");
  permissions = managePermissions;
});

const selected: Entity = { id: "key-a", version: 4, values: { record_kind: "credential", name: "Production key", key_preview: "sk-a••••1234" }, allowed_actions: ["delete_credential"] };
const other: Entity = { ...selected, id: "key-b", values: { ...selected.values, key_preview: "sk-b••••5678" } };
const linkedModel: Entity = { ...selected, id: "supplier-model", values: { record_kind: "supplier_model", name: "Linked supplier model" } };
const poolCredential: Entity = { ...selected, id: "pool-key", values: { ...selected.values, name: "Account pool", subscription_kind: "openai" } };
const unverifiable: Entity = { id: "key-read-only", values: { record_kind: "credential", name: "Record without a delete action" } };

function providers(items: Entity[]): ResourcePage {
  return {
    title: "模型供应商", description: "", items, operations: [],
    columns: [{ key: "key_preview", label: "密钥掩码", kind: "text" }],
    row_operations: [{ name: "delete_credential", label: "删除密钥", method: "POST", path: `${scope}/supplier-connections/{id}/delete`, permission: "catalog.manage", fields: [] }],
  };
}

const deletionPreview = {
  connection_id: selected.id,
  name: selected.values.name,
  credential_version: selected.version,
  confirmation_token: "first-preview",
  supplier_model_count: 1,
  directory_model_count: 3,
  route_count: 2,
  public_model_count: 2,
  pending_request_count: 0,
  public_models: [
    { id: "public-production", pool_name: "Production pool", call_name: "chat-fleet", remaining_routes: 0, remaining_enabled_routes: 0 },
    { id: "public-sandbox", pool_name: "Sandbox pool", call_name: "chat-fleet", remaining_routes: 2, remaining_enabled_routes: 1 },
  ],
};

function showProviders() {
  window.history.replaceState({}, "", `/manage/${operatorID}/providers`);
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 60_000 } } });
  return render(<QueryClientProvider client={cache}><ResourceScreen operatorID={operatorID} resource="providers" /></QueryClientProvider>);
}

it("requires the actual credential row action and catalog write permission", () => {
  const page = providers([selected, poolCredential, linkedModel, unverifiable]);
  const rendered = render(<ResourceCollection operatorID={operatorID} resource="providers" page={page} />);
  expect(screen.getAllByRole("button", { name: "删除密钥" })).toHaveLength(1);
  const action = within(screen.getByRole("row", { name: /sk-a••••1234/ })).getByRole("button", { name: "删除密钥" });
  expect(action).toBeTruthy();
  permissions = ["providers.read"];
  rendered.rerender(<ResourceCollection operatorID={operatorID} resource="providers" page={page} />);
  expect(screen.queryByRole("button", { name: "删除密钥" })).toBeNull();
});

it("previews the exact key and distinguishes affected model pools before deleting and refreshing", async () => {
  let deleted = false;
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (input === providersPath) return Response.json(providers(deleted ? [other] : [selected, other, linkedModel]));
    if (input === `${connectionPath}/delete-preview` && init?.method === "GET") return Response.json(deletionPreview);
    if (input === `${connectionPath}/delete` && init?.method === "POST") {
      deleted = true;
      return Response.json({ id: "key-a", status: "deleted" });
    }
    throw new Error(`Unexpected request ${String(input)}`);
  });
  vi.stubGlobal("fetch", fetch);
  showProviders();

  const row = await screen.findByRole("row", { name: /sk-a••••1234/ });
  fireEvent.click(within(row).getByRole("button", { name: "删除密钥" }));
  const dialog = within(await screen.findByRole("dialog"));
  await dialog.findByText("key-a", { exact: true });
  expect(dialog.getByText("Production key", { exact: true })).toBeTruthy();
  expect(dialog.getByText("sk-a••••1234", { exact: true })).toBeTruthy();
  expect(dialog.queryByText("sk-b••••5678", { exact: true })).toBeNull();
  expect(dialog.getByText("关联供应商模型").parentElement?.textContent).toBe("关联供应商模型1");
  expect(dialog.getByText("关联路由").parentElement?.textContent).toBe("关联路由2");
  expect(dialog.getByText("已发现的模型记录").parentElement?.textContent).toBe("已发现的模型记录3");
  expect(dialog.getAllByText("chat-fleet", { exact: true })).toHaveLength(2);
  expect(dialog.getByText("Production pool").closest("li")?.textContent).toContain("删除后没有已启用的路由");
  expect(dialog.getByText("Sandbox pool").closest("li")?.textContent).toContain("删除后剩余 1 条已启用路由");
  expect(deleted).toBe(false);

  fireEvent.click(dialog.getByRole("button", { name: "确认删除" }));
  await screen.findByText("已删除供应商密钥 Production key。");
  await waitFor(() => {
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.queryByText("sk-a••••1234", { exact: true })).toBeNull();
    expect(screen.queryByText("Linked supplier model", { exact: true })).toBeNull();
    expect(screen.getByText("sk-b••••5678", { exact: true })).toBeTruthy();
  });
  const writes = fetch.mock.calls.filter(([, init]) => init?.method === "POST");
  expect(writes).toHaveLength(1);
  expect(writes[0][0]).toBe(`${connectionPath}/delete`);
  expect(JSON.parse(String(writes[0][1]?.body))).toEqual({ confirmation_token: "first-preview" });
  expect(new Headers(writes[0][1]?.headers).get("Idempotency-Key")).toBeTruthy();
  expect(fetch.mock.calls.filter(([path]) => path === providersPath)).toHaveLength(2);
});

it("refreshes a blocked or changed preview and lets staff leave after a failed write", async () => {
  let reads = 0;
  let writes = 0;
  const changedMessage = "密钥或关联配置已变化。请重新查看影响并确认删除。";
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (input === providersPath) return Response.json(providers([selected]));
    if (input === `${connectionPath}/delete-preview` && init?.method === "GET") {
      reads++;
      return Response.json({ ...deletionPreview, credential_version: reads === 1 ? 4 : 5, confirmation_token: `preview-${reads}`, pending_request_count: reads === 1 ? 1 : 0 });
    }
    if (input === `${connectionPath}/delete` && init?.method === "POST") {
      writes++;
      if (writes === 1) return Response.json({ error: { code: "supplier_connection_delete_preview_changed", message: changedMessage, request_id: "request-a", retryable: false } }, { status: 409 });
      throw new Error("Connection closed");
    }
    throw new Error(`Unexpected request ${String(input)}`);
  });
  vi.stubGlobal("fetch", fetch);
  showProviders();

  fireEvent.click(await screen.findByRole("button", { name: "删除密钥" }));
  const dialog = within(await screen.findByRole("dialog"));
  await dialog.findByText(/仍有 1 个请求或视频结果/);
  expect(dialog.getByRole<HTMLButtonElement>("button", { name: "确认删除" }).disabled).toBe(true);
  expect(writes).toBe(0);

  fireEvent.click(dialog.getByRole("button", { name: "重新核对删除影响" }));
  await waitFor(() => expect(dialog.getByRole<HTMLButtonElement>("button", { name: "确认删除" }).disabled).toBe(false));
  expect(dialog.queryByText("sk-a••••1234", { exact: true })).toBeNull();
  fireEvent.click(dialog.getByRole("button", { name: "确认删除" }));
  await dialog.findByText(changedMessage);
  expect(dialog.getByRole<HTMLButtonElement>("button", { name: "确认删除" }).disabled).toBe(true);

  fireEvent.click(dialog.getByRole("button", { name: "重新核对删除影响" }));
  await waitFor(() => expect(dialog.getByRole<HTMLButtonElement>("button", { name: "确认删除" }).disabled).toBe(false));
  fireEvent.click(dialog.getByRole("button", { name: "确认删除" }));
  fireEvent.click(await dialog.findByRole("button", { name: "重试本次操作" }));
  const cancel = dialog.getByRole<HTMLButtonElement>("button", { name: "取消" });
  await waitFor(() => expect(cancel.disabled).toBe(false));
  fireEvent.click(cancel);
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(screen.getByText("sk-a••••1234")).toBeTruthy();

  const requests = fetch.mock.calls.filter(([, init]) => init?.method === "POST");
  expect(requests.map(([, init]) => JSON.parse(String(init?.body)).confirmation_token)).toEqual(["preview-2", "preview-3", "preview-3"]);
  const keys = requests.map(([, init]) => new Headers(init?.headers).get("Idempotency-Key"));
  expect(keys[0]).not.toBe(keys[1]);
  expect(keys[1]).toBe(keys[2]);
});
