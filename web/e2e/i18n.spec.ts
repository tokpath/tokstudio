import { expect, test, type Page } from "@playwright/test";
import { localeNames, locales, translate, type Locale } from "../lib/i18n-testing";

const brand = { id: "brand-i18n", name: "山海模型", api_base_url: "https://api.shanhai.example/v1", theme: { primary_color: "#2444aa" } };
const operator = { id: "operator-i18n", name: "星河渠道", kind: "channel", brand_id: brand.id, contact_email: "support@example.test", legal_name: "星河服务主体" };
const publicContext = { brand, operator, theme: {}, availability: [], payment_methods: [] };
const customer = { kind: "customer", customer: { id: "customer-i18n", email: "customer@example.test", display_name: "林同学" }, brand, operator, csrf_token: "csrf_i18n" };
const staff = { kind: "staff", staff: { id: "staff-i18n", email: "staff@example.test", display_name: "财务" }, workspaces: [{ operator, permissions: ["*"] }], active_operator_id: operator.id, csrf_token: "csrf_i18n" };
const credits = { customer_atg: { available: "12.000000000000000001", held: "0.01", ordinary_remaining: "12.010000000000000001",external_remaining:"0"},commission_atg:{settled:"0",balance:"3",available:"2",held:"1"} };
const model = { id: "public-chat", name: "公开文本模型", capabilities: ["chat"], status: "published", prices: [{ component: "输入", amount_atg: "0.00000001", unit: "token" }] };
const existingKey = { id: "key-existing-i18n", name: "应用密钥", prefix: "th_existing_prefix", status: "active", model_ids: null, budget: { limit_atg: "5.000000000000000001", period: "month", timezone: "Asia/Shanghai", spent_atg: "0", held_atg: "0", overage_atg: "0", window_start: null, window_end: null }, rate_limit_rpm: null, concurrency_limit: null, version: 3, created_at: "2026-10-16T00:00:00Z" };
function resource(title = "业务记录") { return { title, description: "当前经营范围的真实记录；金额按原始高精度十进制展示", items: [], columns: [], operations: [], row_operations: [] }; }
function text(locale: Locale, source: string) { const value = translate(locale, source); if (locale !== "zh" && /[\u3400-\u9fff]/.test(source)) expect(value, `Missing ${locale} catalog entry: ${source}`).not.toBe(source); return value; }
async function api(page: Page, session: unknown = customer) {
  await page.route("**/api/v1/**", async route => {
    const path = new URL(route.request().url()).pathname;
    let data: unknown = { items: [] };
    if (path === "/api/v1/public/context") data = publicContext;
    else if (path === "/api/v1/auth/me") data = session;
    else if (path === "/api/v1/auth/locale") data = {locale: route.request().postDataJSON().locale};
    else if (path === "/api/v1/me/credits") data = credits;
    else if (["/api/v1/public/model-pools", "/api/v1/me/model-pools"].includes(path)) data = { items: [{ id: "00000000-0000-0000-0000-000000000001", name: "Test Pool", description: "Pool for standard API access." }] };
    else if (["/api/v1/public/models", "/api/v1/me/models"].includes(path)) data = { items: [model] };
    else if (path === "/api/v1/me/keys") data = { items: [existingKey] };
    else if (path.endsWith("/workspace") || path.startsWith("/api/v1/operators/")) data = resource();
    await route.fulfill({ json: data });
  });
}

// Public pages are server-rendered with the request locale; browser API mocks
// intentionally affect only the product data fetched during hydration.
for (const [locale, acceptLanguage] of [["ru", "ru-RU"], ["ja", "ja-JP"], ["hi", "hi-IN"], ["ms", "ms-MY"], ["th", "th-TH"]] as const) {
  test(`initial ${acceptLanguage} request renders the matching html language`, async ({ browser, baseURL }) => {
    const isolated = await browser.newContext({ baseURL, locale: acceptLanguage });
    try {
      const page = await isolated.newPage(); await api(page, { kind: "anonymous" });
      const response = await page.goto("/"); expect(response?.ok()).toBe(true);
      expect(await response!.text()).toMatch(new RegExp(`<html[^>]*lang="${locale}"`));
      await expect(page.locator("html")).toHaveAttribute("lang", locale);
      await expect(page.getByTestId("language-selector")).toHaveValue(locale);
      await expect(page.getByRole("link", { name: text(locale, "模型与价格"), exact: true })).toBeVisible();
    } finally { await isolated.close(); }
  });
}

test("public selector offers seven languages and its host cookie survives reload and navigation", async ({ page, context }) => {
  await api(page, { kind: "anonymous" }); await page.goto("/");
  const selector = page.getByTestId("language-selector"); await expect(selector.locator("option")).toHaveCount(locales.length);
  await expect(selector.locator("option")).toHaveText(locales.map(locale => localeNames[locale]));
  for (const locale of ["en", "ja", "ru", "hi", "ms", "th", "zh"] as const) {
    await selector.selectOption(locale); await expect(page.locator("html")).toHaveAttribute("lang", locale === "zh" ? "zh-CN" : locale);
    await expect(page.getByRole("link", { name: text(locale, "模型与价格"), exact: true })).toBeVisible();
    await page.screenshot({ path: test.info().outputPath(`public-${locale}.png`), fullPage: true });
  }
  await selector.selectOption("th");
  const cookie = (await context.cookies()).find(item => item.name === "NEXT_LOCALE");
  expect(cookie).toMatchObject({ value: "th", domain: new URL(page.url()).hostname, path: "/", sameSite: "Lax" });
  expect(cookie!.expires).toBeGreaterThan(Date.now() / 1000 + 300 * 24 * 60 * 60);
  await page.reload(); await expect(selector).toHaveValue("th"); await expect(page.locator("html")).toHaveAttribute("lang", "th");
  await page.getByRole("link", { name: text("th", "模型与价格"), exact: true }).click();
  await expect(page).toHaveURL(/\/models$/); await expect(selector).toHaveValue("th"); await expect(page.getByRole("heading", { name: text("th", "模型与价格"), exact: true })).toBeVisible();
});

test("customer Key edits retain authored input, precise money, and the existing Key ID across all languages", async ({ page }) => {
  await api(page); const writes: { path: string; body: Record<string, any> }[] = [];
  await page.route(`**/api/v1/me/keys/${existingKey.id}`, async route => {
    const body = route.request().postDataJSON(); writes.push({ path: new URL(route.request().url()).pathname, body });
    await route.fulfill({ json: { ...existingKey, ...body, version: 4, budget: { ...existingKey.budget, ...body.budget } } });
  });
  await page.goto("/workspace/keys"); await page.getByRole("button", { name: text("zh", "编辑配置"), exact: true }).click();
  await page.getByLabel("名称", { exact: true }).fill("查看详情"); await page.getByLabel("ATG 预算上限", { exact: true }).fill("7.000000000000000001");
  const selector = page.getByRole("dialog").getByTestId("language-selector");
  for (const locale of ["en", "ja", "ru", "hi", "ms", "th", "zh"] as const) {
    await selector.selectOption(locale);
    await expect(page.getByLabel(text(locale, "名称"), { exact: true })).toHaveValue("查看详情");
    await expect(page.getByLabel(text(locale, "ATG 预算上限"), { exact: true })).toHaveValue("7.000000000000000001");
    const editor = page.getByRole("dialog", { name: text(locale, "编辑 Key 配置"), exact: true });
    await expect(editor.getByText(existingKey.name, { exact: true })).toBeVisible();
    const helpTitle = text(locale, "Key 预算如何生效");
    const trigger = editor.getByRole("button", { name: translate(locale, "了解{title}", { title: helpTitle }), exact: true });
    await trigger.click();
    const help = page.getByRole("dialog", { name: helpTitle, exact: true });
    await expect(help).toBeVisible();
    await expect(help.getByText(text(locale, "例如：账号有 100 ATG，给某个 Key 设置每月 20 ATG 预算，该 Key 当月最多使用 20 ATG；创建时不会划走这 20 ATG，其他 Key 仍共享账号可用额度。"), { exact: true })).toBeVisible();
    expect(writes).toHaveLength(0);
    await page.keyboard.press("Escape");
    await expect(help).toHaveCount(0);
    await expect(trigger).toBeFocused();
    await expect(page.getByLabel(text(locale, "名称"), { exact: true })).toHaveValue("查看详情");
    await expect(page.getByLabel(text(locale, "ATG 预算上限"), { exact: true })).toHaveValue("7.000000000000000001");
  }
  await selector.selectOption("ru");
  await page.getByRole("button", { name: text("ru", "保存配置"), exact: true }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].path).toBe(`/api/v1/me/keys/${existingKey.id}`);
  expect(writes[0].body).toMatchObject({ name: "查看详情", budget: { limit_atg: "7.000000000000000001", period: "month" }, version: 3 });
  expect(writes[0].body.budget.limit_atg).toEqual(expect.any(String));
});

for (const locale of ["ru", "hi", "ms", "th"] as const) {
test(`an unresolved financial modal switches to ${locale} and retries the exact JSON and idempotency key`, async ({ page }) => {
  await api(page,staff);
  if (locale==="ru") await page.route("**/api/v1/auth/locale", route=>route.abort("failed"));
  const attempts: { key: string; body: string | null }[] = [];
  const base=`/api/v1/operators/${operator.id}`;
  const gift={customer_id:"customer-a",kind:"gift",quantity:"0.000000000000000001",reason:"查看详情"};
  await page.route(`**${base}/references/customers**`,route=>route.fulfill({json:{items:[{value:gift.customer_id,label:"小乔 · Test Member"}]}}));
  await page.route(`**${base}/atg/gifts**`, async route=>{
    if(route.request().method()==="GET")return route.fulfill({json:{items:[],has_more:false}});
    attempts.push({key:route.request().headers()["idempotency-key"],body:route.request().postData()});
    if(attempts.length===1)await route.abort("connectionreset");
    else await route.fulfill({json:{id:"gift-1",created_at:new Date().toISOString(),...gift}});
  });
  await page.goto(`/manage/${operator.id}/gifts`);
  await page.getByRole("button",{name:"发放 ATG",exact:true}).click();
  const dialog=page.getByRole("dialog").last();
  await dialog.getByRole("combobox",{name:"客户"}).fill("小乔");
  await page.getByRole("option",{name:/小乔/}).click();
  await dialog.getByLabel(/^发放数量/).fill(gift.quantity);
  await dialog.getByRole("textbox",{name:"原因"}).fill(gift.reason);
  await dialog.getByRole("button",{name:"核对发放信息"}).click();
  await dialog.getByRole("button",{name:"确认发放"}).click();
  await expect(dialog.getByRole("button",{name:"重试本次操作",exact:true})).toBeVisible();
  await dialog.getByTestId("language-selector").selectOption(locale);
  if (locale==="ru") await expect(dialog.getByText(text(locale,"语言偏好仅保存在此浏览器。"))).toBeVisible();
  await page.setViewportSize({width:390,height:844});
  expect(await dialog.evaluate(element=>element.scrollWidth<=element.clientWidth)).toBe(true);
  const quantity=dialog.getByLabel(text(locale,"发放数量"));
  await expect(quantity).toHaveValue(gift.quantity);
  await expect(quantity).toBeDisabled();
  await expect(dialog.getByLabel(text(locale,"原因"))).toHaveValue(gift.reason);
  await expect(dialog.getByRole("button",{name:text(locale,"返回修改")})).toBeDisabled();
  await dialog.getByRole("button",{name:text(locale,"重试本次操作"),exact:true}).click();
  await expect(dialog).not.toBeVisible();
  expect(attempts).toHaveLength(2); expect(attempts[0]).toEqual(attempts[1]); expect(attempts[0].key).toMatch(/^[0-9a-f-]{36}$/);
  expect(JSON.parse(attempts[0].body!)).toEqual(gift);
});
}

test("operator server metadata translates while authored Chinese names and evidence remain verbatim", async ({ page }) => {
  await api(page, staff);
  await page.route(`**/api/v1/operators/${operator.id}/invoices**`, route => route.fulfill({ json: { ...resource("待复核事项"), items: [{ id: "invoice-i18n", status: "completed", values: { name: "核实收款", record_kind: "order", evidence: "查看详情", original_amount: "1.000000000000000001" } }], columns: [{ key: "name", label: "显示名称", kind: "text" }, { key: "record_kind", label: "记录类型", kind: "text" }, { key: "evidence", label: "银行核实凭证", kind: "text" }, { key: "original_amount", label: "原币金额", kind: "money" }] } }));
  await page.route(`**/api/v1/operators/${operator.id}/invoices/invoice-i18n/files`, route => route.fulfill({json:{items:[],files_available:false,orders:[],details:{title:"核实收款",tax_id:"TEST",email:"billing@example.test"}}}));
  await page.goto(`/manage/${operator.id}/invoices`); await page.getByTestId("language-selector").selectOption("en");
  await expect(page.getByRole("heading", { name: text("en", "票据办理"), exact: true })).toBeVisible();
  await expect(page.getByRole("columnheader", { name: text("en", "名称与事项"), exact: true })).toBeVisible();
  await expect(page.getByRole("cell", { name: "核实收款", exact: true })).toBeVisible(); await expect(page.getByRole("cell", { name: "查看详情", exact: true })).toBeVisible();
  await page.getByRole("button", { name: "View details", exact: true }).click(); const dialog = page.getByRole("dialog");
  await expect(dialog.getByRole("heading", { name: "核实收款", exact: true })).toBeVisible();
  await expect(dialog.getByText("Record type", { exact: true }).filter({ visible: true })).toBeVisible();
  await expect(dialog.getByText("Order", { exact: true }).filter({ visible: true })).toBeVisible();
  await dialog.getByTestId("language-selector").selectOption("ru");
  await expect(dialog.getByRole("heading", { name: "核实收款", exact: true })).toBeVisible();
  await expect(dialog.getByText(text("ru", "银行核实凭证"), { exact: true }).filter({ visible: true })).toBeVisible();
  await expect(dialog.getByText("查看详情", { exact: true }).first()).toBeVisible();
});

for (const locale of ["ru", "hi", "ms", "th"] as const) {
test(`${locale} public and customer mobile layouts stay within the viewport`, async ({ page }) => {
  await api(page); await page.setViewportSize({ width: 390, height: 844 }); await page.goto("/"); await page.getByTestId("language-selector").selectOption(locale);
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(1);
  await page.goto("/workspace/keys"); await expect(page.getByTestId("language-selector")).toHaveValue(locale);
  await page.getByRole("button", { name: text(locale, "打开工作台导航"), exact: true }).click();
  await expect(page.getByRole("navigation", { name: text(locale, "移动工作台"), exact: true })).toBeVisible();
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(1);
  await page.getByRole("button", { name: text(locale, "编辑配置"), exact: true }).click();
  await expect(page.getByLabel(text(locale, "ATG 预算上限"), { exact: true })).toHaveValue(existingKey.budget.limit_atg);
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(1);
  await page.screenshot({ path: test.info().outputPath(`i18n-${locale}-mobile.png`), fullPage: true });
});

}


for (const locale of ["zh", "en", "ja", "ru", "hi", "ms", "th"] as const) {
  test(`invoice workspace and original purchase details render in ${locale}`, async ({ page }) => {
    await api(page, staff);
    await page.route(`**/api/v1/operators/${operator.id}/invoices**`, route => route.fulfill({json:route.request().url().endsWith("/files") ? {
      items:[],files_available:false,details:{title:"Buyer Inc",tax_id:"TEST-1",email:"buyer@example.test"},orders:[{order_id:"purchase-one",name:"ATG purchase A",kind:"购买订单",created_at:"2026-11-06T10:00:00Z",amount_money:"40",currency:"MYR"}]
    } : {...resource("我方开票"),status_supported:true,search_supported:true,items:[{id:"invoice-one",status:"requested",values:{name:"Invoice application",applicant:"Buyer Inc",applicant_kind:"客户购买",amount_money:"40",currency:"MYR"}}],columns:[{key:"applicant",label:"申请人",kind:"text"},{key:"applicant_kind",label:"申请类型",kind:"text"},{key:"amount_money",label:"开票金额",kind:"money"}]} }));
    await page.route(`**/api/v1/operators/${operator.id}/procurement-invoices**`, route => route.fulfill({json:{...resource("我方收票"),status_supported:true,search_supported:true,items:[{id:"received-one",status:"requested",values:{name:"Supplier invoice"}}],summary:[{label:"Supplier",value:"Three working days"}]}}));
    await page.goto(`/manage/${operator.id}/invoices`);
    await page.getByTestId("language-selector").selectOption(locale);
    await expect(page.getByRole("tab",{name:text(locale,"我方开票"),exact:true})).toBeVisible();
    await expect(page.getByRole("tab",{name:text(locale,"我方收票"),exact:true})).toBeVisible();
    await expect(page.getByRole("cell",{name:text(locale,"客户购买"),exact:true})).toBeVisible();
    await page.getByRole("button",{name:text(locale,"查看详情"),exact:true}).click();
    const dialog=page.getByRole("dialog");
    await expect(dialog.getByRole("heading",{name:text(locale,"本次开票的购买订单")})).toBeVisible();
    await expect(dialog.getByText(text(locale,"订单实付金额"),{exact:true})).toBeVisible();
    await expect(dialog.getByText("buyer@example.test",{exact:true})).toBeVisible();
    await expect(dialog.getByText(text(locale,"购买订单")+" · ATG purchase A",{exact:true})).toBeVisible();
    await page.screenshot({path:test.info().outputPath(`invoice-details-${locale}.png`),fullPage:true});
    await dialog.getByRole("button",{name:text(locale,"关闭办理面板"),exact:true}).click();
    await page.setViewportSize({width:360,height:800});
    const status = page.getByRole("combobox", { name:text(locale,"筛选状态"), exact:true });
    await expect(status).toBeVisible();
    await expect.poll(() => status.evaluate(el => el.getBoundingClientRect().right <= (el.closest("form")?.getBoundingClientRect().right ?? 0) + 1)).toBe(true);
    await expect.poll(()=>page.evaluate(()=>document.documentElement.scrollWidth-window.innerWidth)).toBeLessThanOrEqual(1);
    await page.getByRole("tab",{name:text(locale,"我方收票"),exact:true}).click();
    await expect(page.getByText("Supplier invoice",{exact:true})).toBeVisible();
    await expect(page.getByText("Three working days",{exact:true})).toBeVisible();
    await expect(page.getByRole("button",{name:text(locale,"文件与下载"),exact:true})).toHaveCount(0);
    await page.setViewportSize({width:390,height:844});
    await expect.poll(()=>page.evaluate(()=>document.documentElement.scrollWidth-window.innerWidth)).toBeLessThanOrEqual(1);
    await page.screenshot({path:test.info().outputPath(`invoice-received-mobile-${locale}.png`),fullPage:true});
  });
}

for (const locale of ["zh","en","ja","ru","hi","ms","th"] as const) {
 test(`optional invoice instructions can be saved and cleared in ${locale}`,async({page})=>{
  await api(page,staff);
  let note="",version=0;
  const submissions:Record<string,unknown>[]=[];
  await page.route(`**/api/v1/operators/${operator.id}/invoices**`,async route=>{
   if(route.request().method()==="POST"){
    const body=route.request().postDataJSON();submissions.push(body);note=body.instructions||"";version++;
    await route.fulfill({json:{id:operator.id,status:"configured",version}});return;
   }
   await route.fulfill({json:{...resource("我方开票"),summary:note?[{label:"开票说明",value:note}]:[],operations:[{name:"instructions",label:"编辑开票说明",method:"POST",path:`/api/v1/operators/${operator.id}/invoices`,permission:"invoices.manage",fields:[{name:"instructions",label:"开票补充说明（可选）",kind:"textarea",required:false,default_value:note},{name:"expected_version",label:"版本",kind:"hidden",default_value:version}]}]}});
  });
  await page.goto(`/manage/${operator.id}/invoices`);
  await page.getByTestId("language-selector").selectOption(locale);
  await expect(page.getByText(text(locale,"办理设置"),{exact:true})).toHaveCount(0);
  for(const value of ["Within three working days",""]){
   await page.getByRole("button",{name:text(locale,"编辑开票说明"),exact:true}).click();
   const panel=page.getByRole("dialog");
   await expect(panel.getByRole("checkbox")).toHaveCount(0);
   await expect(panel.getByRole("textbox")).toHaveCount(1);
   await panel.getByRole("textbox").fill(value);
   if(value) await page.screenshot({path:test.info().outputPath(`invoice-instructions-${locale}.png`),fullPage:true});
   await panel.getByRole("button",{name:text(locale,"编辑开票说明"),exact:true}).click();
   await expect(panel.getByRole("status")).toBeVisible();
   await panel.getByRole("button",{name:text(locale,"关闭办理面板"),exact:true}).click();
   await expect(panel).toHaveCount(0);
   await expect.poll(()=>submissions.at(-1)?.instructions??"").toBe(value);
  }
  expect(submissions).toHaveLength(2);
  expect(submissions.every(x=>!("rules_reference" in x)&&!("enabled" in x)&&!("party_kind" in x))).toBe(true);
  await page.setViewportSize({width:390,height:844});
  await expect.poll(()=>page.evaluate(()=>document.documentElement.scrollWidth-window.innerWidth)).toBeLessThanOrEqual(1);
  await page.screenshot({path:test.info().outputPath(`invoice-simple-${locale}.png`),fullPage:true});
 });
}

test("old receipt and exit links retain the invoice, list filters and correct tab", async ({page})=>{
  await api(page, staff);
  const base = "/manage/"+operator.id;
  const original = new URLSearchParams({q:"Finance & Trade", status:"requested", cursor:"next", previous:"", detail:"received-one", section:"issued"});
  await page.route("**/api/v1/operators/"+operator.id+"/procurement-invoices**",route=>{
    const query = new URL(route.request().url());
    if(query.pathname.endsWith("/files")) return route.fulfill({json:{items:[],files_available:false}});
    return route.fulfill({json:{
      ...resource("我方收票"), search_supported:true, status_supported:true,
      items: query.searchParams.get("q")==="received-one" ||
        (query.searchParams.get("q")===original.get("q") && query.searchParams.get("cursor")==="next" && query.searchParams.get("status")==="requested")
        ? [{id:"received-one",status:"requested",values:{name:"Supplier invoice"}}] : []
    }});
  });
  await page.goto(base+"/procurement-invoices?"+original);
  const received = page.getByRole("tab", {name:"我方收票",exact:true});
  await expect(page.getByRole("dialog")).toContainText("received-one");
  await page.reload();
  await page.getByRole("button",{name:"关闭办理面板", exact:true}).click();
  await expect(page.getByRole("dialog")).not.toBeVisible();
  await expect(received).toHaveAttribute("aria-selected","true");
  const restored = new URL(page.url());
  expect(restored.pathname).toBe(base+"/invoices");
  expect(restored.searchParams.get("section")).toBe("received");
  for(const key of ["q","status","cursor","previous"]) expect(restored.searchParams.getAll(key)).toEqual(original.getAll(key));
  expect(restored.searchParams.has("detail")).toBe(false);
  await page.goto(base+"/procurement-invoices?record=received-one");
  await expect(page.getByRole("dialog")).toContainText("received-one");
  await page.route("**/api/v1/operators/"+operator.id+"/takeovers",route=>route.fulfill({json:{items:[],channels:[]}}));
  await page.goto(base+"/exits");
  await expect(page).toHaveURL(base+"/takeovers");
  await expect(page.getByRole("heading",{name:"停业与接管",exact:true})).toBeVisible();
});

test.describe("touch and keyboard navigation",()=>{
  test.use({hasTouch:true,viewport:{width:768,height:1024}});

  test("page search respects scoped permissions and Chinese composition",async({page})=>{
    await api(page,{...staff,workspaces:[{operator,permissions:["invoices.read","notifications.read"]}]});
    const base = "/manage/"+operator.id;
    await page.goto(base+"/invoices");
    const button = page.getByRole("button",{name:"搜索页面和操作",exact:true});
    await button.tap();
    const dialog=page.getByRole("dialog",{name:"搜索页面和操作"});
    const search=dialog.getByRole("textbox");
    await expect(search).toBeFocused();
    const destinations=await dialog.getByRole("link").evaluateAll(nodes=>nodes.map(node=>node.getAttribute("href")).sort());
    expect(destinations).toEqual([base+"/invoices",base+"/notifications"]);
    await search.fill("供应商");
    await expect(dialog.getByRole("status")).toContainText("没有匹配的页面");
    await search.dispatchEvent("compositionstart");
    await search.fill("通知");
    await search.dispatchEvent("keydown",{key:"Enter",code:"Enter",isComposing:true});
    await search.dispatchEvent("compositionend",{data:"通知"});
    await expect(dialog).toBeVisible();
    await expect(search).toHaveValue("通知");
    await search.press("Enter");
    await expect(page).toHaveURL(base+"/notifications");
    await expect(dialog).not.toBeVisible();
    await page.keyboard.press("Control+k");
    await expect(search).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(dialog).not.toBeVisible();
    await expect(page).toHaveURL(base+"/notifications");
  });
});

test("account language wins across browsers and only an explicit selection is saved", async ({ page, context }) => {
  const member = { ...customer, customer: { ...customer.customer, locale: "ja" } };
  await api(page, member);
  const writes: string[] = [];
  await page.route("**/api/v1/auth/locale", async route => {
    const request = route.request();
    expect(request.method()).toBe("POST");
    expect(request.headers()["x-csrf-token"]).toBe(customer.csrf_token);
    member.customer.locale = request.postDataJSON().locale;
    writes.push(member.customer.locale);
    await route.fulfill({ json: { locale: member.customer.locale } });
  });
  await page.goto("/workspace/keys");
  const selector = page.getByTestId("language-selector");
  await expect(selector).toHaveValue("ja");
  await expect(selector.locator("option")).toHaveCount(7);
  expect(writes).toEqual([]);
  await selector.selectOption("ms");
  await expect(page.locator("html")).toHaveAttribute("lang", "ms");
  await expect.poll(() => writes).toEqual(["ms"]);
  await context.clearCookies();
  await page.reload();
  await expect(selector).toHaveValue("ms");
  expect(writes).toEqual(["ms"]);
});

test("first visit uses a supported browser language then the country indication, without account writes", async ({ request }) => {
  const country = { "cf-ray": "fixture", "cf-connecting-ip": "192.0.2.13", "cf-ipcountry": "TH" };
  for (const [accept, expected] of [["fr-FR", "th"], ["en;q=0.4,ja;q=0.9", "ja"]] as const) {
    const response = await request.get("/", { headers: { ...country, "accept-language": accept } });
    expect(await response.text()).toMatch(new RegExp(`<html[^>]*lang="${expected}"`));
  }
});

test("operator call history keeps the current query when collapsing the group and inspecting a charge", async ({ page }, info) => {
  await api(page, staff);
  const row = {
    id: "5fad9ccb-1eed-4fa6-a093-169102fc1793", customer_id: "cust-01", customer_name: "Wave",
    model_id: "model-01", model_call_name: "chat-a", key_id: "key-01", key_name: "Mobile client",
    pool_id: "pool-01", pool_name: "通用池", pool_names: { en: "General pool", ja: "標準プール" },
    operation: "chat", source: "api", streaming: true, status: "completed", reason: "",
    accepted_at: "2026-12-23T19:00:08Z", completed_at: "2026-12-23T19:00:09Z",
    actual_atg: "1.3", charged_atg: "1.3", corrected_atg: "0.2", corrected_charged_atg: "0.2",
    net_actual_atg: "1.1", net_charged_atg: "1.1",
    measurements: [{component:"output", quantity:"13", unit:"token"}],
    components: [{component:"output", quantity:"13", unit:"token", price_atg:"0.1", amount_atg:"1.3"}],
  };
  const queries: URLSearchParams[] = [];
  await page.route("**/api/v1/operators/*/reports/calls*", async route => {
    const query = new URL(route.request().url()).searchParams;
    queries.push(query);
    await route.fulfill({json:{from:row.accepted_at,to:row.completed_at,items:[row]}});
  });
  await page.goto(`/manage/${operator.id}/calls`);
  await expect(page.getByRole("heading", {name:"调用记录",exact:true})).toBeVisible();
  const group = page.getByRole("button",{name:"经营分析", exact:true});
  const search = page.getByRole("search");
  const modelFilter = search.locator('input[name="model"]');
  await modelFilter.fill(row.model_call_name);
  const originalURL = page.url();
  await group.click();
  await expect(group).toHaveAttribute("aria-expanded","false");
  await expect(page.getByRole("link",{name:"调用记录",exact:true})).toBeHidden();
  await group.click();
  await expect(group).toHaveAttribute("aria-expanded","true");
  await expect(modelFilter).toHaveValue(row.model_call_name);
  expect(page.url()).toBe(originalURL);
  await search.locator('select[name="source"]').selectOption("api");
  await search.getByRole("button",{name:"查询", exact:true}).click();
  await expect.poll(() => queries.some(q => q.get("model")===row.model_call_name && q.get("source")==="api")).toBe(true);
  await page.getByTestId("language-selector").selectOption("en");
  await expect(page.locator("main")).toContainText("General pool");
  await expect(page.locator("main")).toContainText("1.1");
  await page.screenshot({path: info.outputPath("operator-history.png")});
  await page.getByRole("button",{name:text("en","查看详情"),exact:true}).first().click();
  const drawer = page.getByRole("dialog");
  await expect(drawer).toContainText(row.id);
  await expect(drawer).toContainText("Mobile client");
  await expect(drawer).toContainText("0.2");
  expect(queries.some(q => q.get("record")===row.id)).toBe(true);
  await drawer.getByTestId("language-selector").selectOption("ja");
  await expect(drawer).toContainText("標準プール");
  await page.setViewportSize({width:390,height:844});
  expect(await drawer.evaluate(d => d.scrollWidth-d.clientWidth)).toBeLessThan(2);
  await page.keyboard.press("Escape");
  await expect(drawer).toHaveCount(0);
  await expect(modelFilter).toHaveValue(row.model_call_name);
  expect(new URL(page.url()).searchParams.get("source")).toBe("api");
  const advanced = search.locator('select[name="source"]');
  await expect(advanced).toBeHidden();
  await page.screenshot({path: info.outputPath("operator-history-mobile.png"),fullPage:true});
  await search.getByRole("button",{name:text("ja","更多筛选") + " (1)"}).click();
  await expect(advanced).toBeVisible();
  await expect(advanced).toHaveValue("api");
  await search.getByRole("button",{name:text("ja","重置筛选")}).click();
  await expect(modelFilter).toHaveValue("");
  await expect(advanced).toHaveValue("");
  await expect.poll(() => new URL(page.url()).searchParams.size).toBe(0);
  await expect.poll(() => queries.at(-1)?.size).toBe(0);
  await expect(page.locator("main")).toContainText(row.key_name);
});

test("business settings never expose the resource slug as a page title", async ({ page }) => {
  await api(page, staff);
  await page.route("**/api/v1/operators/*/business-status*", route =>
    route.fulfill({json:resource("business-status")}));
  await page.goto(`/manage/${operator.id}/business-status`);
  const heading = page.locator("main h1");
  await expect(heading).toHaveText("营业设置");
  for (const language of locales) {
    await page.getByTestId("language-selector").selectOption(language);
    await expect(heading).toHaveText(text(language, "营业设置"));
  }
});
