// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { useEffect, StrictMode } from "react";
import { I18nProvider, LanguageControl, useI18n } from "./i18n";
import { Heading, Money, When } from "./product/shared";
import { request } from "@/lib/api-client";
import { CommandResultSchema } from "@/lib/contracts";
import { localeTags, translate } from "@/lib/i18n";

afterEach(() => { cleanup(); sessionStorage.clear(); vi.unstubAllGlobals(); document.cookie = "NEXT_LOCALE=; Max-Age=0; Path=/"; document.documentElement.lang = "zh-CN"; });
it("preserves a brand name that happens to match system copy", () => {
  render(<I18nProvider initialLocale="en"><Heading eyebrow="客户" title="模型与价格" /></I18nProvider>);
  expect(screen.getByText("客户")).toBeTruthy();
  expect(screen.getByRole("heading", { name: translate("en", "模型与价格") })).toBeTruthy();
});
it("persists language, preserves field identity, and sends it without changing action identity", async () => {
  const fetch = vi.fn(async () => new Response(JSON.stringify({ id: "same-operation", status: "pending" }), { status: 200 })); vi.stubGlobal("fetch", fetch);
  render(<I18nProvider><LanguageControl /><input aria-label="authored name" defaultValue="客户" /><Money value="12345.000000000000000001" unit="USD" /><When value="2026-10-18T12:34:00Z" /></I18nProvider>);
  const input = screen.getByRole("textbox"), date = new Date("2026-10-18T12:34:00Z");
  const original = { name: "客户", amount_money: "0.000000000000000001" };
  for (const locale of ["en", "ja", "ru", "hi", "ms", "th", "zh"] as const) {
    fireEvent.change(screen.getByTestId("language-selector"), { target: { value: locale } });
    expect(document.documentElement.lang).toBe(localeTags[locale]); expect(document.cookie).toContain(`NEXT_LOCALE=${locale}`);
    expect(screen.getByRole("textbox")).toBe(input); expect((input as HTMLInputElement).value).toBe("客户");
    expect(screen.getByLabelText(translate(locale, "显示语言"))).toBeTruthy();
    expect(screen.getByLabelText("12345.000000000000000001 USD")).toBeTruthy();
    expect(document.querySelector("time")!.textContent).toBe(new Intl.DateTimeFormat(localeTags[locale], { dateStyle: "medium", timeStyle: "short" }).format(date));
    await request("/api/v1/me/withdrawals", CommandResultSchema, { method: "POST", actionKey: "same-key", body: original });
    const [, options] = fetch.mock.calls.at(-1)! as unknown as [string, RequestInit];
    expect((options.headers as Headers).get("Accept-Language")).toBe(locale);
    expect((options.headers as Headers).get("Idempotency-Key")).toBe("same-key"); expect(options.body).toBe(JSON.stringify(original));
  }
});

it("prefers an account on another device but never saves inferred locale or resets a form", async () => {
  const save = vi.fn(async () => {});
  function Account({id}:{id:string}) {
    const { bindAccount } = useI18n();
    useEffect(() => bindAccount?.(id, id === "staff" ? "ja" : undefined, save), [bindAccount,id]);
    return <><LanguageControl/><input defaultValue="draft" /></>;
  }
  const app = (id:string) => <StrictMode><I18nProvider initialLocale="th"><Account id={id}/></I18nProvider></StrictMode>;
  const view = render(app("staff"));
  const field = screen.getByRole("textbox");
  const selector = screen.getByTestId("language-selector") as HTMLSelectElement;
  expect(selector.value).toBe("ja");
  expect(selector.options).toHaveLength(7);
  expect(save).not.toHaveBeenCalled();
  fireEvent.change(selector, {target:{value:"ms"}});
  await waitFor(() => expect(save).toHaveBeenCalledWith("ms"));
  view.rerender(app(""));
  fireEvent.change(selector, {target:{value:"ru"}});
  expect(save).toHaveBeenCalledTimes(1);
  view.rerender(app("staff"));
  await waitFor(() => expect(save).toHaveBeenLastCalledWith("ru"));
  expect(screen.getByRole("textbox")).toBe(field);
  expect(selector.value).toBe("ru");
});
