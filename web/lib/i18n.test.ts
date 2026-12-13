import { describe, expect, it, vi } from "vitest";
import { readFileSync, readdirSync } from "node:fs";
import ts from "typescript";
import { localizeNumberText, normalizeLocale, resolveLocale, translate } from "./i18n";
import { catalogs, messages } from "./i18n-catalogs";
import { billingLabel } from "./model-billing";

describe("seven-language presentation contract", () => {
  it("translates cache lifetimes in pricing and keeps a similarly named operator-defined variant literal", () => {
    const t = (value: string) => translate("en", value);
    const label = "对话 · 输入图片 · 缓存写入（5 分钟）";
    expect(billingLabel(label, t, "cache_write_image_5m")).toBe([t("对话"), t("输入图片"), "Cache write (5 minutes)"].join(" · "));
    expect(billingLabel("cache_write_image_5m", t, "cache_write_image_5m")).toBe([t("输入图片"), "Cache write (5 minutes)"].join(" · "));
    expect(billingLabel(label, t, "input_image_images:custom")).toBe([t("对话"), t("输入图片"), "缓存写入（5 分钟）"].join(" · "));
  });
  it("localizes the modality of old, new and key-only cache read labels", () => {
    const t = (value: string) => translate("en", value);
    const operations = [t("图片生成"), t("图片编辑")].join("、");
    for (const [key, modality] of [["text", "输入文本"], ["image", "输入图片"], ["audio", "输入音频"], ["video", "输入视频"]]) {
      const component = `cache_${key}`;
      const scoped = [t(modality), t("缓存读取")].join(" · ");
      expect(billingLabel(component, t, component)).toBe(scoped);
      expect(billingLabel("图片生成、图片编辑 · 缓存读取", t, component)).toBe(`${operations} · ${scoped}`);
      expect(billingLabel(`图片生成、图片编辑 · ${modality} · 缓存读取`, t, component)).toBe(`${operations} · ${scoped}`);
    }
    expect(billingLabel("cache", t, "cache")).toBe(t("缓存读取"));
  });
  it.each([
    ["ru-RU", "en-US,en;q=0.9", "ru"], ["ja", "ru;q=1", "ja"],
    ["invalid", "fr;q=1,ru-RU;q=0.8,en;q=0.3", "ru"], [undefined, "ja-JP;q=0.9,zh;q=0.2", "ja"],
    ["", "en;q=0,ru;q=NaN,ja;q=3", "zh"], ["", "ru;q=0.8,en;q=0.8", "ru"],
    ["zh-Hant", "en", "zh"], ["fr", "de,*", "zh"],
    ["hi-IN", "en", "hi"], ["MS_my", "th", "ms"], ["th-TH", "hi", "th"],
    [undefined, "hi-IN;q=0.9,ms-MY;q=0.8,th-TH;q=0.7", "hi"],
    ["invalid", "ms;q=0.6,th;q=0.9,en;q=0.3", "th"],
  ])("negotiates cookie %s and header %s as %s", (cookie, header, want) => {
    expect(resolveLocale(cookie, header)).toBe(want);
  });
  it("rejects unsupported or malformed cookie language names", () => {
    expect(normalizeLocale("ru; Path=/")).toBeUndefined();
    expect(normalizeLocale("JA_jp")).toBe("ja");
  });
  it("has complete locale entries and preserves every named/printf parameter", () => {
    const parameters = (text: string) => (text.match(/\{[A-Za-z_]\w*\}|%[sd]/g) || []).sort();
    for (const [catalog, entries] of Object.entries(catalogs)) {
      for (const [source, message] of Object.entries(entries)) {
        for (const locale of ["en", "ja", "ru", "hi", "ms", "th"] as const) {
          const value = message[locale];
          expect(value?.trim(), `${catalog}/${source}/${locale}`).toBeTruthy();
          expect(parameters(value), `${catalog}/${source}/${locale} parameters`).toEqual(parameters(source));
          if (locale !== "ja") expect(value, `${catalog}/${source}/${locale} contains untranslated Chinese`).not.toMatch(/\p{Script=Han}/u);
        }
      }
    }
  });
  it("covers explicitly marked Chinese system copy in every component", () => {
    function inspect(directory: URL) {
      for (const file of readdirSync(directory, { withFileTypes: true })) {
        const path = new URL(file.name + (file.isDirectory() ? "/" : ""), directory);
        if (file.isDirectory()) { inspect(path); continue; }
        if (!/\.tsx?$/.test(file.name) || /\.test\./.test(file.name)) continue;
        const tree = ts.createSourceFile(path.pathname, readFileSync(path, "utf8"), ts.ScriptTarget.Latest, true, file.name.endsWith("tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
        function visit(node: ts.Node) {
          if (ts.isCallExpression(node) && ts.isIdentifier(node.expression) && node.expression.text === "t") {
            const source = node.arguments[0];
            if (source && (ts.isStringLiteral(source) || ts.isNoSubstitutionTemplateLiteral(source)) && /\p{Script=Han}/u.test(source.text)) expect(messages[source.text], `${file.name}: ${source.text}`).toBeDefined();
          }
          ts.forEachChild(node, visit);
        }
        visit(tree);
      }
    }
    inspect(new URL("../components/", import.meta.url));
  });
  it("keeps interpolated financial values and authored names literal", () => {
    expect(translate("ru", "订单 {id}", { id: "客户" })).toBe("Заказ 客户");
    expect(translate("en", "超过 0.000000000000000001 ATG")).toBe("Above 0.000000000000000001 ATG");
    expect(translate("en", "模型池 Vietnam 的授权状态变更计划于 2026-12-13T00:00:00Z 生效。")).toBe("Access to model pool Vietnam will change on 2026-12-13T00:00:00Z.");
    expect(translate("ja", "Заказ order-123")).toBe("注文 order-123");
    expect(translate("en", "未收录的客户自定义说明")).toBe("未收录的客户自定义说明");
    expect(translate("en", "网络 {network}", { network: "{evil}" })).toBe("网络 {evil}");
  });
  it("retranslates already-visible validation copy without rebuilding its form", () => {
    const source = "请填写{name}";
    if (messages[source]) expect(translate("ru", translate("ja", source, { name: "external-id" }))).toBe(translate("ru", source, { name: "external-id" }));
    expect(translate("ja", translate("ru", "邮箱或密码错误"))).toBe(translate("ja", "邮箱或密码错误"));
    const detailed = "无法核实{label}，请重新选择业务记录后重试。";
    expect(translate("ru", translate("en", detailed, { label: "example" }))).toBe(translate("ru", detailed, { label: "example" }));
    expect(translate("ru", "请填写有效的foo")).toBe(translate("ru", "请填写有效的{label}", { label: "foo" }));
    const readiness = "仍有未满足事项：品牌未开放；负责人尚未开通经营方";
    expect(translate("ja", translate("en", readiness))).toBe(translate("ja", readiness));
    for (const locale of ["hi", "ms", "th"] as const) {
      expect(translate("en", translate(locale, readiness))).toBe(translate("en", readiness));
      expect(translate("en", translate(locale, detailed, { label: "external-id" }))).toBe(translate("en", detailed, { label: "external-id" }));
    }
  });
  it("changes display separators without rounding financial strings", () => {
    expect(localizeNumberText("12,345.000000000000000001", "ru")).toBe("12\u00a0345,000000000000000001");
    expect(localizeNumberText("0.000000000000000001", "en")).toBe("0.000000000000000001");
    expect(localizeNumberText("1,234,567.000000000000000001", "hi")).toBe("12,34,567.000000000000000001");
    for (const locale of ["hi", "ms", "th"] as const) {
      expect(localizeNumberText("0.000000000000000001", locale)).toBe("0.000000000000000001");
    }
  });
  it("formats a readiness error with only the source language available", async () => {
    vi.resetModules();
    const { translate } = await import("./i18n");
    expect(translate("zh", "仍有未满足事项：剩余额度；未结款项")).toBe("仍有未满足事项：剩余额度\n未结款项");
    expect(translate("zh", "仍有未满足事项：")).toBe("仍有未满足事项：");
  });

  it.each(["zh", "en", "ja", "ru", "hi", "ms", "th"] as const)("shows the configured settlement currency only in marked system templates in %s", locale => {
    const amount = translate(locale, "金额 结算币种", undefined, "CNY");
    expect(amount).toContain("CNY");
    expect(amount).not.toMatch(/结算币种|settlement currency|決済通貨|валюта расчётов/);
    const authoredName = "结算币种 settlement currency USD";
    expect(translate(locale, "{provider} · {amount} 结算币种 · 原开票方 {issuer}", { provider: authoredName, amount: "1.000000000000000001", issuer: "供货方" }, "CNY")).toContain(authoredName + " · 1.000000000000000001 CNY");
    expect(translate(locale, "自定义结算币种 USD 别名", undefined, "CNY")).toBe("自定义结算币种 USD 别名");
    expect(translate(locale, "结算币种（ISO 代码）", undefined, "CNY")).toBe(translate(locale, "结算币种（ISO 代码）"));
    expect(translate(locale, "美元 / 每秒", undefined, "CNY")).toBe(translate(locale, "美元 / 每秒"));
  });
});
