// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { PublicModelBatchForm } from "./public-model-batch-form";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
it("submits unique model names and shows which were already present", async () => {
  const posts: { path: string; body: unknown }[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (path: string, init?: RequestInit) => {
      if (init?.method === "POST") posts.push({ path, body: JSON.parse(String(init.body)) });
      return Response.json({
        items: [
          { id: "internal-a", call_name: "image-a", status: "created" },
          { id: "internal-b", call_name: "chat-b", status: "existing" },
        ],
      });
    }),
  );
  render(
    <QueryClientProvider client={new QueryClient()}>
      <PublicModelBatchForm operatorID="platform" poolID="chosen-pool" onBlockedChange={vi.fn()} />
    </QueryClientProvider>,
  );
  const input = screen.getByRole("textbox", { name: "公开模型 ID" });
  fireEvent.change(input, { target: { value: "image-a\ninvalid id" } });
  expect(screen.getByRole<HTMLButtonElement>("button", { name: /添加 \(2\)/ }).disabled).toBe(true);
  fireEvent.change(input, { target: { value: " image-a\nimage-a\nchat-b" } });
  fireEvent.click(screen.getByRole("button", { name: /添加 \(2\)/ }));
  await screen.findByText(/已存在，已跳过/);
  expect(screen.getByText("chat-b")).toBeTruthy();
  expect(screen.queryByText("internal-b")).toBeNull();
  expect(posts).toEqual([
    { path: "/api/v1/operators/platform/public-model-batches", body: { pool_id: "chosen-pool", model_ids: ["image-a", "chat-b"] } },
  ]);
});
