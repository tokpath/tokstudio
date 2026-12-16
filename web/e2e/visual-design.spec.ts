import { test, expect, type Page } from "@playwright/test";
import { translate } from "../lib/i18n-testing";

const brand = { id: "brand-visual", name: "TokPath", api_base_url: "https://models.example.test/v1", theme: { primary_color: "#2f62e8", background_color: "#ffffff", text_color: "#172334" } };
const operator = { id: "operator-visual", name: "TokPath", kind: "oem", brand_id: brand.id, legal_name: "视觉验收合成主体" };
const models = [{ id: "chat-pro", name: "Chat Pro", capabilities: ["chat"], status: "published", prices: [{ component: "输入", amount_atg: "0.000002", unit: "token" }] }, { id: "reasoning", name: "Reasoning", capabilities: ["chat"], status: "published", prices: [] }, { id: "vision", name: "Vision", capabilities: ["image"], status: "published", prices: [] }];
const customer = { kind: "customer", customer: { id: "customer-visual", email: "lin@example.test", display_name: "林同学" }, brand, operator, csrf_token: "visual-csrf" };
const staff = { kind: "staff", staff: { id: "staff-visual", email: "admin@example.test", display_name: "平台负责人" }, workspaces: [{ operator, permissions: ["*"] }], active_operator_id: operator.id, csrf_token: "visual-csrf" };
const pageResource = { title: "客户服务", description: "按姓名、邮箱查找本经营方客户，查看订单、资产及服务记录。", search_supported: true, status_supported: true, items: ["林同学", "合成客户", "开发团队"].map((name, i) => ({ id: `customer-${i}`, status: "active", presentation: { title: name, labels: {} }, values: { email: `customer${i}@example.test`, registered_at: "2026-10-20T08:00:00Z" } })), columns: [{ key: "email", label: "邮箱", kind: "text" }, { key: "registered_at", label: "注册", kind: "datetime" }], operations: [{ name: "gift", label: "人工赠送与补偿", method: "POST", path: `/api/v1/operators/${operator.id}/customers`, fields: [{ name: "name", label: "名称", kind: "text", required: true }, { name: "amount_atg", label: "赠送 ATG", kind: "decimal", required: true }], confirmation: "确认赠送额度与适用客户。" }], row_operations: [] };
async function api(page: Page, session: unknown) {
  await page.route("**/api/v1/**", route => {
    const path = new URL(route.request().url()).pathname;
    let data: unknown = { items: [] };
    if (path === "/api/v1/public/context") data = { brand, operator, theme: {}, google_sign_in: true, availability: [] };
    else if (path === "/api/v1/auth/me") data = session;
    else if (["/api/v1/public/model-pools", "/api/v1/me/model-pools"].includes(path)) data = { items: [{ id: "00000000-0000-0000-0000-000000000001", name: "Test Pool", description: "Pool for standard API access." }] };
    else if (["/api/v1/public/models", "/api/v1/me/models"].includes(path)) data = { items: models };
    else if (path === "/api/v1/me/credits") data = { customer_atg: { available: "1248.7506", held: "0.03", ordinary_remaining: "1248.7806",external_remaining:"0" }, commission_atg:{settled:"0",available:"12.5",held:"0",balance:"12.5"} };
    else if (path === "/api/v1/me/requests") data = { items: [{ id: "request-visual", model_id: "chat-pro", key_name: "我的开发应用", status: "completed", charged_atg: "0.0235", held_atg: "0", created_at: "2026-10-20T08:00:00Z" }] };
    else if (path.startsWith(`/api/v1/operators/${operator.id}/`)) data = pageResource;
    return route.fulfill({ json: data });
  });
}
async function noOverflow(page: Page) { await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(1); }

function headerLogo(page: Page) {
  return page.locator("header").getByRole("link", { name: "TokPath", exact: true }).locator("svg:visible");
}

async function onePublicToolbar(page: Page) {
  const bar = page.locator("header");
  const centers = await bar.locator('a[href="/"], a[href="/login"], select').evaluateAll(controls => controls.map(control => {
    const box=control.getBoundingClientRect();
    return box.top+box.height/2;
  }));
  expect(centers.length).toBeGreaterThanOrEqual(3);
  expect(Math.max(...centers)-Math.min(...centers)).toBeLessThan(2);
}

test("public brand, catalog and Google login retain clear hierarchy in seven languages", async ({ page }, info) => {
  await api(page, { kind: "anonymous" });
  await page.goto("/"); await expect(page.locator("#site-content code")).toHaveText(brand.api_base_url);
  await expect(headerLogo(page)).toHaveCSS("color", "rgb(16, 16, 16)");
  await expect(page.locator('head link[rel="icon"][href="/tokpath-icon.svg"]')).toHaveCount(1);
  await page.screenshot({ path: info.outputPath("public-home.png"), fullPage: true });
  await expect(page.getByRole("heading",{name:"Test Pool"})).toBeVisible();
  await expect(page.getByText("1 USD 对应 100 ATG")).toBeVisible();
  await page.getByTestId("language-selector").selectOption("en");
  await expect(page.locator('#site-content a[href="/workspace/buy"]').first()).toHaveText("Buy ATG");
  expect(translate("en", "已购 ATG")).toBe("Purchased ATG");
  expect(translate("en", "订购数量 ATG")).toBe("ATG ordered");
  await page.getByTestId("language-selector").selectOption("zh");
  for (const width of [360,390,768]) {
    await page.setViewportSize({ width, height:960 });
    await noOverflow(page);
    await onePublicToolbar(page);
  }
  await noOverflow(page);
  await expect(page.getByRole("button",{name:"Test Pool"})).toHaveAttribute("aria-pressed","true");
  await expect(page.getByRole("heading",{name:"Chat Pro"})).toBeVisible();
  await page.screenshot({path:info.outputPath("catalog-tablet.png"),fullPage:true});
  await page.goto("/login"); await expect(page.getByRole("button", { name: "使用 Google 账号继续" })).toBeVisible();
  await expect(page.locator('.th-auth-intro svg path[fill="#FF5C00"]')).toHaveCount(1);
  await page.screenshot({ path: info.outputPath("login.png"), fullPage: true });
  await expect(page.locator('header a[href="/login"]')).toHaveCount(0);
  await page.setViewportSize({ width: 360, height: 844 });
  for (const locale of ["zh", "en", "ja", "ru", "hi", "ms", "th"] as const) {
    await page.getByTestId("language-selector").selectOption(locale); await noOverflow(page);
    await onePublicToolbar(page);
    await expect(page.getByRole("button", { name: translate(locale, "使用 Google 账号继续"), exact: true })).toBeVisible();
  }
  await page.screenshot({ path: info.outputPath("thai-login-mobile.png"), fullPage: true });
});

test("customer surfaces and status colors stay distinct in light and dark modes", async ({ page }, info) => {
  await api(page, customer); await page.goto("/workspace");
  await expect(page.locator(".th-balance-card").getByLabel("1248.7506 ATG", { exact: true })).toBeVisible();
  const workspace = page.locator(".th-workspace"), card = page.locator(".th-balance-card");
  expect(await workspace.evaluate(el => getComputedStyle(el).backgroundColor)).not.toBe(await card.evaluate(el => getComputedStyle(el).backgroundColor));
  const status = page.getByText("已完成", { exact: true });
  expect(await status.evaluate(el => getComputedStyle(el).backgroundColor)).not.toBe("rgba(0, 0, 0, 0)");
  await page.screenshot({ path: info.outputPath("customer-overview.png"), fullPage: true });
  await page.getByLabel("显示主题").selectOption("dark"); await expect(page.locator("html")).toHaveClass(/dark/);
  await expect(headerLogo(page)).toHaveCSS("color", "rgb(255, 255, 255)");
  await expect(headerLogo(page)).toHaveAttribute("viewBox", "-16 -16 928 224");
  await expect.poll(()=>card.evaluate(el=>getComputedStyle(el).backgroundColor)).not.toBe("rgb(255, 255, 255)");
  await noOverflow(page); await page.screenshot({ path: info.outputPath("customer-dark.png"), fullPage: true });
  await page.setViewportSize({ width: 390, height: 844 });
  await page.getByTestId("language-selector").selectOption("ru"); await noOverflow(page);
  await expect(headerLogo(page)).toHaveAttribute("viewBox", "-24 -48 288 288");
  await page.screenshot({ path: info.outputPath("customer-russian-mobile.png"), fullPage: true });
});

test("operator list, form and help keep keyboard access and mobile containment", async ({ page }, info) => {
  await api(page, staff); await page.goto(`/manage/${operator.id}/customers`);
  await expect(page.getByRole("heading", { name: "客户服务", exact: true })).toBeVisible();
  await expect(headerLogo(page)).toBeVisible();
  await page.screenshot({ path: info.outputPath("operator-customers.png"), fullPage: true });
  await page.getByRole("button", { name: "人工赠送与补偿", exact: true }).click();
  const dialog = page.getByRole("dialog").last(); await expect(dialog.getByLabel("名称", { exact: false }).and(dialog.locator("input"))).toBeVisible();
  await page.screenshot({ path: info.outputPath("operator-form.png"), fullPage: true });
  await page.setViewportSize({ width: 390, height: 844 }); await noOverflow(page);
  await page.screenshot({ path: info.outputPath("operator-form-mobile.png"), fullPage: true });
  await page.keyboard.press("Escape"); await expect(dialog).toHaveCount(0);
});

test("OEM workspace and portalled form use its own palette on the platform login host", async ({ page }) => {
  const oemOperator = { ...operator, kind: "oem", brand_id: "oem-brand", name: "OEM 自有空间", theme: { primary_color: "#ba39e9", background_color: "#808080", text_color: "#172334" } };
  await api(page, { ...staff, workspaces: [{ operator: oemOperator, permissions: ["*"] }] });
  await page.goto(`/manage/${operator.id}/customers`);
  await page.getByLabel("显示主题").selectOption("light");
  const surface = page.locator(".product-theme");
  await expect(page.locator("header").getByRole("link", { name: oemOperator.name })).toBeVisible();
  await expect(page.locator('head link[href="/tokpath-icon.svg"]')).toHaveCount(0);
  await expect(surface).toHaveCSS("background-color", "rgb(128, 128, 128)");
  await expect.poll(() => page.getByRole("button", { name: "人工赠送与补偿", exact: true }).evaluate(element => {
    // color-mix() may serialize as color(srgb ...) instead of rgb(...).
    // Compare rendered channels so both representations test the same color.
    const canvas = document.createElement("canvas"), context = canvas.getContext("2d")!;
    context.fillStyle = getComputedStyle(element).backgroundColor;
    context.fillRect(0, 0, 1, 1);
    return Array.from(context.getImageData(0, 0, 1, 1).data);
  })).toEqual([186, 57, 233, 255]);
  await page.getByRole("button", { name: "人工赠送与补偿", exact: true }).click();
  await expect(page.getByRole("dialog").last()).toHaveCSS("background-color", "rgb(128, 128, 128)");
  await page.keyboard.press("Escape");
  await expect(page.locator("header").getByRole("link",{name:oemOperator.name})).toHaveAttribute("href","/");
  await page.locator("header").getByRole("link",{name:oemOperator.name}).click();
  await expect(page).toHaveURL("/");
  await expect(surface).toHaveCSS("background-color", "rgb(255, 255, 255)");
  await expect(page.locator("header").getByRole("link", { name: brand.name })).toBeVisible();
});

test("system theme, manual overrides and keyboard focus keep the default palette legible", async ({page},info) => {
  await api(page,{kind:"anonymous"});
  await page.route("**/api/v1/public/context",route=>route.fulfill({json:{brand:{...brand,theme:{}},operator,theme:{},availability:[]}}));
  await page.emulateMedia({colorScheme:"light"});
  await page.goto("/login");
  const theme=page.getByLabel("显示主题");
  await theme.selectOption("system");
  const field=page.getByLabel("邮箱",{exact:true});
  await field.fill("palette@example.test");
  const primary=page.getByRole("button",{name:"继续",exact:true});
  async function color(locator:typeof field,property:string,shade:number[]){
    await expect.poll(()=>locator.evaluate((el,property)=>{
      const ctx=document.createElement("canvas").getContext("2d")!;
      ctx.fillStyle=getComputedStyle(el).getPropertyValue(property);
      ctx.fillRect(0,0,1,1);
      return Array.from(ctx.getImageData(0,0,1,1).data);
    },property)).toEqual([...shade,255]);
  }
  for(const dark of [false,true]){
    await page.emulateMedia({colorScheme:dark?"dark":"light"});
    await page.mouse.move(0,0);
    await color(primary,"background-color",dark?[255, 255, 255]:[16, 16, 16]);
    await color(primary,"color",dark?[16, 16, 16]:[255, 255, 255]);
    await primary.hover();
    await color(primary,"background-color",dark?[229, 229, 232]:[48, 48, 51]);
    await field.focus();
    await page.keyboard.press("Tab");
    await expect(page.locator(":focus-visible").first()).toBeVisible();
    await color(field,"border-top-color",dark?[116, 116, 125]:[137, 137, 144]);
    const ratios=await primary.evaluate(el=>{
      const parent=el.closest(".product-theme")!;
      const sample=document.createElement("span");
      parent.append(sample);
      function lum(color:string){
        sample.style.color="var(--"+color+")";
        const [r,g,b]=getComputedStyle(sample).color.match(/\d+/g)!.map(v=>Number(v)/255).map(n=>n<=.04045?n/12.92:((n+.055)/1.055)**2.4);
        return .05+.2126*r+.7152*g+.0722*b;
      }
      const ratio=(fg:string,bg:string)=>Math.max(lum(fg),lum(bg))/Math.min(lum(fg),lum(bg));
      const text=["ink","ink-secondary","ink-mute","brand-emphasis","success","hold","degraded","danger"];
      const values={controls:Math.min(ratio("input-edge","canvas"),ratio("input-edge","canvas-raised")),
        text:Math.min(...text.flatMap(v=>[ratio(v,"canvas"),ratio(v,"canvas-raised")]),ratio("on-brand","brand"),
          ratio("on-brand-press","brand-press"),ratio("on-danger","danger"),ratio("code-ink","code"),ratio("brand-emphasis","brand-soft"))};
      sample.remove();
      return values;
    });
    expect(ratios.text).toBeGreaterThanOrEqual(4.5);
    expect(ratios.controls).toBeGreaterThanOrEqual(3);
    await page.screenshot({path:info.outputPath(dark?"theme-dark.png":"theme-light.png")});
    await page.mouse.move(0,0);
    await theme.selectOption(dark?"light":"dark");
    await color(primary,"background-color",dark?[16, 16, 16]:[255, 255, 255]);
    await theme.selectOption("system");
  }
});
