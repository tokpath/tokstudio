// @vitest-environment jsdom
import { cleanup,render,screen } from "@testing-library/react";
import { QueryClient,QueryClientProvider } from "@tanstack/react-query";
import { afterEach,expect,it,vi } from "vitest";
import { I18nProvider } from "@/components/i18n";
import type { ResourcePage } from "@/lib/contracts";
import { MonetaryProvider } from "./monetary";
import { ResourceCollection } from "./operator-resources";

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });
function show(children: React.ReactNode) {
  return render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><I18nProvider><MonetaryProvider value={{ currency: "CNY", atg_per_unit: "10.25", status: "locked", version: 7 }}>{children}</MonetaryProvider></I18nProvider></QueryClientProvider>);
}
const page: ResourcePage = { title: "收款", description: "", columns: [{ key: "amount_money", label: "金额", kind: "money" }], items: [{ id: "receipt", values: { name: "Original USD receipt", currency: "USD", amount_money: "3" } }], operations: [], row_operations: [] };

it("uses the original receipt currency without guessing from global settings", () => {
  show(<ResourceCollection page={page} resource="payments" />);
  expect(screen.getByRole("columnheader", { name: "金额" })).toBeTruthy();
  expect(screen.getByLabelText("3 USD")).toBeTruthy();
  expect(screen.queryByLabelText("3 CNY")).toBeNull();
});

it("shows only the registered statement amount in the original currency in the list", () => {
  show(<ResourceCollection page={{ ...page, items: [{ id: "cost", values: { provider_name: "Supplier", model_name: "Model", reference_amount: "4", reference_currency: "USD", amount: "5", currency: "MYR" } }] }} resource="supplier-costs" />);
  expect(screen.getByLabelText("5 MYR")).toBeTruthy();
  expect(screen.queryByLabelText("4 USD")).toBeNull();
  expect(screen.queryByLabelText("5 CNY")).toBeNull();
});

it("shows the frozen currency on operator order amounts", () => {
  show(<ResourceCollection page={{ ...page, items: [{ id: "order", values: { name: "Order", amount_money: "6", monetary_snapshot: { currency: "EUR", atg_per_unit: "2.5", version: 4 } } }] }} resource="orders" />);
  expect(screen.getByLabelText("6 EUR")).toBeTruthy();
  expect(screen.queryByLabelText("6 CNY")).toBeNull();
});
