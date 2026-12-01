// @vitest-environment jsdom
import { useState } from "react";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import type { Operation } from "@/lib/contracts";
import { OperatorPanel } from "./operator-resources";
import { OperationForm } from "./operation-form";
import { RecordPicker } from "./record-picker";

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("stores the clicked record and keeps the dialog open", async () => {
  const fetch = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => new Response(JSON.stringify(init?.method === "POST" ? { id: "quote", status: "saved" } : { items: [{ value: "buyer-one", label: "直属渠道" }] }), { status: 200 }));
  vi.stubGlobal("fetch", fetch);
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  function Harness() {
    const [open, setOpen] = useState(true);
    return <OperatorPanel title="供货报价" description="选择采购方" open={open} close={() => setOpen(false)}>
      <OperationForm operatorID="operator-one" embedded operation={{ name: "quote", label: "向直属采购方发布供货报价", method: "POST", path: "/api/v1/operators/operator-one/procurement", fields: [{ name: "buyer_id", label: "直属采购方", kind: "text", lookup_url: "/api/v1/operators/operator-one/references/buyers", required: true }] }} />
    </OperatorPanel>;
  }
  render(<QueryClientProvider client={cache}><Harness /></QueryClientProvider>);
  const buyer = await screen.findByRole("combobox", { name: "直属采购方" });
  await waitFor(() => expect((buyer as HTMLInputElement).disabled).toBe(false));
  fireEvent.focus(buyer);
  const option = await screen.findByRole("option", { name: "直属渠道" });
  expect(getComputedStyle(option.closest("[data-record-picker-menu]")!).pointerEvents).toBe("auto");
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 20)); });
  fireEvent.pointerDown(option, { button: 0, ctrlKey: false, bubbles: true });
  fireEvent.click(option);
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 20)); });
  expect(screen.getByRole("dialog", { name: "供货报价" })).toBeTruthy();
  expect((buyer as HTMLInputElement).value).toBe("直属渠道");
  fireEvent.click(screen.getByRole("button", { name: "向直属采购方发布供货报价", exact: true }));
  await waitFor(() => expect(fetch.mock.calls.some(call => call[1]?.method === "POST")).toBe(true));
  expect(JSON.parse(String(fetch.mock.calls.find(call => call[1]?.method === "POST")?.[1]?.body))).toEqual({ buyer_id: "buyer-one" });
  fireEvent.keyDown(screen.getByRole("dialog", { name: "供货报价" }), { key: "Escape" });
  expect(screen.queryByRole("dialog", { name: "供货报价" })).toBeNull();
});

it("keeps a wheel on the open menu from scrolling the page", async () => {
  const options = Array.from({ length: 12 }, (_, index) => ({ value: `buyer-${index}`, label: `采购方 ${index}` }));
  render(<RecordPicker label="直属采购方" value="" displayLabel="" options={options} placeholder="按名称或编号搜索" emptyLabel="请选择实际业务记录" onQuery={() => undefined} onChoose={() => undefined} />);
  fireEvent.focus(screen.getByRole("combobox", { name: "直属采购方" }));
  const option = await screen.findByRole("option", { name: "采购方 11" });
  const menu = option.closest("[data-record-picker-menu]");
  expect(menu).toBeTruthy();
  const blockPageWheel = vi.fn((event: Event) => event.preventDefault());
  document.addEventListener("wheel", blockPageWheel);
  fireEvent.wheel(option, { deltaY: 80, cancelable: true });
  expect(blockPageWheel).not.toHaveBeenCalled();
  document.removeEventListener("wheel", blockPageWheel);
});

const supplierOperation: Operation = {
  name: "model", label: "添加供应商模型", method: "POST", path: "/api/v1/operators/operator-one/providers",
  fields: [{ name: "configuration", label: "配置 JSON", kind: "json", required: true }],
};
const shortModel = {
  value: "openai|gpt-4o|chat", label: "gpt-4o · openai · chat",
  defaults: { model: "gpt-4o", cost_provider: "openai", cost_model: "gpt-4o" },
};
const longModel = {
  value: "openai|gpt-4o-mini|chat", label: "gpt-4o-mini · openai · chat",
  defaults: { model: "gpt-4o-mini", cost_provider: "openai", cost_model: "gpt-4o-mini" },
};

function renderSupplierModel(existing = false) {
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={cache}>
    <OperatorPanel title="添加供应商模型" description="选择参考价目" open close={() => {}}>
      <OperationForm operatorID="operator-one" embedded operation={supplierOperation} initialValues={{ configuration: {
        supplier_model: {
          credential_id: "credential-one",
          capabilities: [{ operation: "chat", streaming: true }],
          ...(existing ? { ...shortModel.defaults, pricing_reference: shortModel.value } : {}),
        },
      } }} />
    </OperatorPanel>
  </QueryClientProvider>);
  return screen.getByRole("combobox", { name: /^Bifrost 参考计价模型/ }) as HTMLInputElement;
}

it("keeps focus and the full Bifrost search while results arrive in either order", async () => {
  const requests = new Map<string, (response: Response) => void>();
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") return Response.json({ id: "supplier-model", status: "saved" });
    const url = new URL(String(input), "https://example.test");
    if (!url.pathname.endsWith("/references/pricing-models")) return Response.json({ items: [] });
    return new Promise<Response>(resolve => requests.set(url.searchParams.get("q") ?? "", resolve));
  });
  vi.stubGlobal("fetch", fetch);
  const picker = renderSupplierModel();
  const model = screen.getByRole("textbox", { name: /^供应商模型名称/ }) as HTMLInputElement;
  await waitFor(() => expect(requests.has("")).toBe(true));
  act(() => picker.focus());
  expect(picker.disabled).toBe(false);
  expect(picker.value).toBe("");
  expect(picker.placeholder).toBe("按名称或业务编号搜索");
  expect(screen.queryByText(picker.placeholder)).toBeNull();

  fireEvent.change(picker, { target: { value: shortModel.value } });
  picker.setSelectionRange(8, 8);
  await waitFor(() => expect(requests.has(shortModel.value)).toBe(true));
  await act(async () => { requests.get(shortModel.value)!(Response.json({ items: [shortModel] })); });
  await screen.findByRole("option", { name: shortModel.label });
  expect(picker.value).toBe(shortModel.value);
  expect(picker.selectionStart).toBe(8);
  expect(document.activeElement).toBe(picker);
  expect(model.value).toBe("");

  const prefix = "openai|gpt-4o-mini";
  fireEvent.change(picker, { target: { value: prefix } });
  await waitFor(() => expect(requests.has(prefix)).toBe(true));
  expect(picker.disabled).toBe(false);
  expect(document.activeElement).toBe(picker);
  fireEvent.change(picker, { target: { value: longModel.value } });
  await waitFor(() => expect(requests.has(longModel.value)).toBe(true));
  await act(async () => { requests.get(longModel.value)!(Response.json({ items: [longModel] })); });
  const option = await screen.findByRole("option", { name: longModel.label });
  await act(async () => {
    requests.get(prefix)!(Response.json({ items: [longModel] }));
    requests.get("")!(Response.json({ items: [shortModel] }));
  });
  expect(picker.value).toBe(longModel.value);
  expect(document.activeElement).toBe(picker);
  expect(screen.queryByRole("option", { name: shortModel.label })).toBeNull();
  expect(model.value).toBe("");

  fireEvent.keyDown(picker, { key: "ArrowDown" });
  expect(picker.getAttribute("aria-activedescendant")).toBe(option.id);
  fireEvent.keyDown(picker, { key: "Enter" });
  expect(picker.value).toBe(longModel.label);
  expect(model.value).toBe(longModel.defaults.model);
  fireEvent.click(screen.getByRole("button", { name: supplierOperation.label, exact: true }));
  await waitFor(() => expect(fetch.mock.calls.some(call => call[1]?.method === "POST")).toBe(true));
  const payload = JSON.parse(String(fetch.mock.calls.find(call => call[1]?.method === "POST")?.[1]?.body));
  expect(payload.configuration.supplier_model).toMatchObject({ pricing_reference: longModel.value, ...longModel.defaults });
});

it("restores a selected Bifrost model on Escape and clears its cost when the input is emptied", async () => {
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    if (init?.method === "POST") return Response.json({ id: "supplier-model", status: "saved" });
    return Response.json({ items: String(input).includes("/references/pricing-models") ? [shortModel, longModel] : [] });
  });
  vi.stubGlobal("fetch", fetch);
  const picker = renderSupplierModel(true);
  const model = screen.getByRole("textbox", { name: /^供应商模型名称/ });
  await waitFor(() => expect(picker.value).toBe(shortModel.label));
  act(() => picker.focus());
  expect(picker.value).toBe(shortModel.label);
  fireEvent.change(picker, { target: { value: "gpt-4o-m" } });
  act(() => model.focus());
  expect(picker.value).toBe("gpt-4o-m");
  expect(picker.getAttribute("aria-expanded")).toBe("false");
  act(() => picker.focus());
  expect(picker.value).toBe("gpt-4o-m");

  const submit = screen.getByRole("button", { name: supplierOperation.label, exact: true });
  fireEvent.click(submit);
  expect(fetch.mock.calls.some(call => call[1]?.method === "POST")).toBe(false);
  expect(screen.getByRole("alert").textContent).toContain("请选择实际业务记录");
  fireEvent.keyDown(picker, { key: "Escape" });
  expect(screen.getByRole("dialog", { name: supplierOperation.label })).toBeTruthy();
  expect(picker.value).toBe(shortModel.label);
  expect(picker.getAttribute("aria-expanded")).toBe("false");

  fireEvent.click(picker);
  expect(picker.value).toBe(shortModel.label);
  await screen.findByRole("option", { name: longModel.label });
  fireEvent.change(picker, { target: { value: longModel.value } });
  expect(picker.value).toBe(longModel.value);
  const option = await screen.findByRole("option", { name: longModel.label });
  fireEvent.pointerDown(option, { button: 0, ctrlKey: false });
  fireEvent.mouseDown(option);
  fireEvent.click(option);
  expect(picker.value).toBe(longModel.label);
  fireEvent.change(picker, { target: { value: "" } });
  expect(picker.value).toBe("");
  expect(document.activeElement).toBe(picker);
  fireEvent.click(submit);
  await waitFor(() => expect(fetch.mock.calls.some(call => call[1]?.method === "POST")).toBe(true));
  const payload = JSON.parse(String(fetch.mock.calls.find(call => call[1]?.method === "POST")?.[1]?.body));
  expect(payload.configuration.supplier_model).not.toHaveProperty("pricing_reference");
  expect(payload.configuration.supplier_model).not.toHaveProperty("cost_provider");
  expect(payload.configuration.supplier_model).not.toHaveProperty("cost_model");
});
