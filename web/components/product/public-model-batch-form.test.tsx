// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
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
      <PublicModelBatchForm operatorID="platform" pool={{ id: "chosen-pool", name: "Studio pool" }} />
    </QueryClientProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "批量添加公开模型" }));
  const dialog = within(screen.getByRole("dialog"));
  const input = dialog.getByRole("textbox", { name: "公开模型 ID" });
  fireEvent.change(input, { target: { value: "image-a\ninvalid id" } });
  expect(dialog.getByRole<HTMLButtonElement>("button", { name: /添加 \(2\)/ }).disabled).toBe(true);
  fireEvent.change(input, { target: { value: " image-a\nimage-a\nchat-b" } });
  fireEvent.click(dialog.getByRole("button", { name: /添加 \(2\)/ }));
  await dialog.findByText(/已存在，已跳过/);
  expect(dialog.getByText("chat-b")).toBeTruthy();
  expect(dialog.queryByText("internal-b")).toBeNull();
  expect(posts).toEqual([
    { path: "/api/v1/operators/platform/public-model-batches", body: { pool_id: "chosen-pool", model_ids: ["image-a", "chat-b"] } },
  ]);
});
