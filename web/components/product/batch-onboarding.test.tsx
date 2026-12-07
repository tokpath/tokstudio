// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { BatchOnboarding } from "./batch-onboarding";

afterEach(() => {
  cleanup();
  localStorage.clear();
  vi.unstubAllGlobals();
});

it("publishes only reviewed rows, requires a new preview after a price edit and keeps unresolved rows in the draft", async () => {
  const connection = {
    id: "conn",
    name: "Supplier",
    version: 1,
    credential_version: 1,
    enabled: true,
    adapter: "openai",
  };
  const items = [
    { id: "a", model: "ready-chat" },
    { id: "b", model: "unknown-model" },
  ];
  const previews: Record<string, unknown>[] = [];
  const publications: Record<string, unknown>[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "https://test.local").pathname;
      if (path.endsWith("/supplier-connections")) return Response.json({ items: [connection] });
      if (path.endsWith("/models")) return Response.json({ connection, items });
      if (path.endsWith("/preview")) {
        previews.push(JSON.parse(String(init?.body)));
        return Response.json({
          preview_id: "preview-" + previews.length,
          rows: [
            {
              model_id: "a",
              public_model_id: "ready-chat",
              status: "ready",
              prices: [
                {
                  component: "input",
                  per: "1000000",
                  unit: "token",
                  amount_atg: previews.length === 1 ? "75" : "60",
                },
              ],
            },
            { model_id: "b", public_model_id: "unknown-model", status: "needs_review", issues: ["补齐单价"] },
          ],
        });
      }
      if (path.endsWith("/publish")) {
        publications.push(JSON.parse(String(init?.body)));
        return Response.json({
          rows: [{ model_id: "a", public_model_id: "ready-chat", status: "published" }],
        });
      }
      return Response.json({ items: [] });
    }),
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <BatchOnboarding operatorID="platform" staffID="staff" canPrice />
    </QueryClientProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "批量接入模型" }));
  await screen.findByRole("option", { name: "Supplier" });
  fireEvent.change(screen.getByLabelText("已保存的连接"), { target: { value: "conn" } });
  await screen.findByRole("checkbox", { name: "ready-chat" });
  fireEvent.click(screen.getByRole("button", { name: "选择本页" }));
  fireEvent.click(screen.getByRole("button", { name: /预览变更/ }));
  const rate = await screen.findByLabelText(/^ATG 单价 input/);
  fireEvent.change(rate, { target: { value: "60" } });
  expect(screen.getByRole<HTMLButtonElement>("button", { name: /发布已就绪模型/ }).disabled).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: /预览变更/ }));
  await waitFor(() =>
    expect(screen.getByRole<HTMLButtonElement>("button", { name: /发布已就绪模型/ }).disabled).toBe(false),
  );
  expect(previews[1]).toMatchObject({
    connection_id: "conn",
    rows: [{ model_id: "a", overrides: { input: "60" } }, { model_id: "b" }],
  });
  fireEvent.click(screen.getByRole("button", { name: /发布已就绪模型/ }));
  await screen.findByText("发布结果");
  expect(publications).toEqual([{ preview_id: "preview-2", model_ids: ["a"] }]);
  fireEvent.click(screen.getByRole("button", { name: "关闭" }));
  fireEvent.click(screen.getByRole("button", { name: "批量接入模型" }));
  expect((await screen.findByRole<HTMLInputElement>("checkbox", { name: "unknown-model" })).checked).toBe(
    true,
  );
  expect(screen.getByRole<HTMLInputElement>("checkbox", { name: "ready-chat" }).checked).toBe(false);
});

it("reads the directory after saving a connection and keeps its secret out of the draft", async () => {
  const connection = {
    id: "new",
    name: "Gateway",
    version: 1,
    credential_version: 1,
    enabled: true,
    adapter: "openai",
    base_url: "https://gateway.example/v1",
  };
  const requests: string[] = [];
  let saved = false;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "https://test.local").pathname;
      if (init?.method === "POST") {
        const body = JSON.parse(String(init.body));
        if (path.endsWith("/supplier-connections")) {
          expect(body.api_key).toBe("synthetic-test-key");
          saved = true;
          requests.push("save");
          return Response.json(connection);
        }
        if (path.endsWith("/discover")) {
          requests.push("discover");
          return Response.json({ connection, items: [], discovery_status: "unsupported" });
        }
        throw Error("Unexpected POST " + path);
      }
      if (path.endsWith("/models")) return Response.json({ connection, items: [] });
      return Response.json({ items: saved ? [connection] : [] });
    }),
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <BatchOnboarding operatorID="platform" staffID="technical" canPrice={false} />
    </QueryClientProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "批量接入模型" }));
  fireEvent.click(screen.getByRole("button", { name: "添加连接" }));
  fireEvent.change(screen.getByLabelText("连接名称"), { target: { value: "Gateway" } });
  fireEvent.change(screen.getByLabelText("API Base URL"), { target: { value: connection.base_url } });
  fireEvent.change(screen.getByLabelText("供应商密钥"), { target: { value: "synthetic-test-key" } });
  fireEvent.click(screen.getByRole("button", { name: "保存并读取模型" }));
  expect(await screen.findByText("请粘贴上游模型 ID", { exact: true })).toBeTruthy();
  expect(requests).toEqual(["save", "discover"]);
  expect(screen.queryByText("定价与授权", { exact: true })).toBeNull();
  const draft = localStorage.getItem("tokstudio:onboarding:platform:technical:import");
  expect(draft).toContain("Gateway");
  expect(draft).not.toContain("synthetic-test-key");
});
