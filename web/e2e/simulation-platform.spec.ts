import {openFixtureModelPool} from "./public-model-draft";
import { expect, test, type Locator, type Page, type Response, type TestInfo } from "@playwright/test";
import { chooseControl } from "./choose-control";
import { readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { randomUUID } from "node:crypto";

const fixturePath = process.env.TOKENHUB_FRONTEND_ACCEPTANCE_FILE;
test.skip(!fixturePath || !JSON.parse(readFileSync(fixturePath,"utf8")).personas?.platform, "Requires the isolated application and independent HTTP model service");

// Field help carries the same business name; match its form control precisely.
function control(scope: Page | Locator, label: string, exact = false) {
  return scope.locator("input,textarea,select").and(scope.getByLabel(label, { exact }));
}

async function login(page: Page, account: { email: string; password: string }, kind = "staff") {
  await page.goto("/login");
  await control(page, "邮箱", true).fill(account.email);
  await page.getByRole("button", { name: "继续", exact: true }).click();
  await control(page, "密码", true).fill(account.password);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page).toHaveURL(kind === "staff" ? /\/manage\// : /\/workspace/);
}

async function panel(page: Page, label: string, row?: Locator) {
  await (row || page).getByRole("button", { name: label, exact: true }).first().click();
  const dialog = page.getByRole("dialog").last();
  for (const details of await dialog.locator("details:not([open]) > summary").all()) await details.click();
  return dialog;
}
async function submit(page: Page, dialog: Locator, label: string, path: string): Promise<Response> {
  const confirmation = dialog.locator('.th-review input[type="checkbox"]');
  if (await confirmation.count()) await confirmation.check();
  const pending = page.waitForResponse(response => new URL(response.url()).pathname === path && response.request().method() === "POST");
  await dialog.getByRole("button", { name: label, exact: true }).click();
  const result = await pending;
  expect(result.status(), await result.text()).toBe(200);
  await expect(dialog.getByRole("status")).toBeVisible();
  return result;
}
async function close(dialog: Locator) { await dialog.getByRole("button", { name: "关闭办理面板", exact: true }).click(); }
const localTime = (date: Date) => new Date(date.getTime() - date.getTimezoneOffset() * 60_000).toISOString().slice(0, 16);
async function evidence(info: TestInfo, name: string, facts: unknown) {
  const path = info.outputPath(`${name}.json`); writeFileSync(path, JSON.stringify(facts, null, 2));
  await info.attach(name, { path, contentType: "application/json" });
}
async function replay(page: Page, response: Response, fresh = false) {
  const request = response.request(), original = request.headers();
  return page.request.post(request.url(), { data: request.postDataJSON(), headers: { "X-CSRF-Token": original["x-csrf-token"], "Idempotency-Key": fresh ? randomUUID() : original["idempotency-key"] } });
}

test("brand administrator edits its own appearance and cannot manage child appearance or register OEM domains", async ({ browser }, testInfo) => {
  test.setTimeout(180_000);
  const fixture = JSON.parse(readFileSync(fixturePath!, "utf8")), p = fixture.personas.platform, base = `/api/v1/operators/${p.operator_id}`;
  const context = await browser.newContext(), page = await context.newPage(); page.setDefaultTimeout(20_000);
  try {
    await login(page, p.brand);
    await page.goto(`/manage/${p.operator_id}/branding`);
    let dialog = await panel(page, "编辑网站外观");
    await control(dialog, "主色", true).fill("#3159a8");
    await expect(dialog.getByLabel("客户支持网址（可选）")).toHaveCount(0);
    const saved = await submit(page, dialog, "保存外观", `${base}/branding`); await close(dialog);
    expect((await replay(page, saved)).status()).toBe(200); expect((await replay(page, saved, true)).status()).toBe(409);
    dialog = await panel(page, "编辑网站外观");
    await expect(control(dialog, "主色", true)).toHaveValue("#3159a8");
    await control(dialog, "背景色", true).fill("#f4f6fb");
    const logoBytes = await page.screenshot({ clip: { x: 0, y: 0, width: 32, height: 32 } });
    const uploaded = page.waitForResponse(response => new URL(response.url()).pathname === `${base}/branding/logo` && response.request().method() === "POST");
    await dialog.getByLabel("网站 Logo", { exact: true }).setInputFiles({ name: "simulation-logo.png", mimeType: "image/png", buffer: logoBytes });
    const uploadResponse = await uploaded;
    expect(uploadResponse.status()).toBe(200);
    const logo = await uploadResponse.json();
    await expect(dialog.getByRole("button", { name: "保存外观", exact: true })).toBeEnabled();
    await submit(page, dialog, "保存外观", `${base}/branding`); await close(dialog);
    const brands = await (await page.request.get(`${base}/branding`)).json();
    expect(brands.items).toHaveLength(1);
    const branded = brands.items[0];
    expect(branded.id).toBe(p.operator_id);
    expect(branded.values.effective_theme.primary_color).toBe("#3159a8");
    expect(branded.values.effective_theme.logo_url).toBe(logo.asset.url);
    expect((await page.request.get(`/api/v1/operators/${p.oem_id}/branding`)).status()).toBe(403);
    expect((await page.request.get(`/api/v1/operators/${p.channel_id}/channel-themes`)).status()).toBe(403);
    expect((await page.request.get(`${base}/channel-themes`)).status()).toBe(404);

    await page.goto(`/manage/${p.operator_id}/domains`);
    await expect(page.getByRole("heading", { name: "品牌域名", exact: true })).toBeVisible();
    await expect(page.getByRole("button", { name: "登记品牌域名", exact: true })).toHaveCount(0);
    const denied = await page.request.post(`${base}/domains`, {
      data: { target_operator_id: p.oem_id, hostname: `simulation-${randomUUID()}.example.test` },
      headers: { "X-CSRF-Token": saved.request().headers()["x-csrf-token"], "Idempotency-Key": randomUUID() },
    });
    expect(denied.status()).toBe(403);
    expect((await page.request.get(`/api/v1/operators/${p.oem_id}/customers`)).status()).toBe(403);
    expect((await page.request.get(`${base}/atg/supplies`)).status()).toBe(403);
    await page.screenshot({ path: testInfo.outputPath("platform-own-appearance-and-domain-management.png"), fullPage: true });
    await evidence(testInfo, "platform-brand-facts", { operator: p.operator_id, logo_url: logo.asset.url, denied_child_appearance: true, denied_register_oem_domain: true, denied_child_customers: true, denied_payments: true });
  } finally { await context.close(); }
});

test("owner invites an employee and delegates only technical permissions", async ({ browser }, testInfo) => {
  test.setTimeout(240_000);
  const fixture = JSON.parse(readFileSync(fixturePath!, "utf8")), p = fixture.personas.platform, base = `/api/v1/operators/${p.operator_id}`;
  const context = await browser.newContext(), employeeContext = await browser.newContext();
  const page = await context.newPage(), employee = await employeeContext.newPage();
  for (const current of [page, employee]) current.setDefaultTimeout(20_000);
  try {
    await login(employee, p.restricted);
    await employee.goto(`/manage/${p.operator_id}/staff`);
    await expect(employee.getByRole("button", { name: "开通或邀请经营人员", exact: true })).toHaveCount(0);
    expect((await employee.request.get(`${base}/catalog`)).status()).toBe(403);
    expect((await employee.request.get(`${base}/atg/supplies`)).status()).toBe(403);
    await employee.getByRole("button", { name: "退出", exact: true }).click();
    await expect(employee.getByRole("button", { name: "退出", exact: true })).toHaveCount(0);
    await login(page, { email: fixture.owner_email, password: fixture.owner_password });
    await page.goto(`/manage/${p.operator_id}/staff`);
    let dialog = await panel(page, "开通或邀请经营人员");
    const email = `invited-${randomUUID()}@simulation.test`, password = "invited-simulation-password";
    await dialog.getByRole("combobox", { name: "开通方式", exact: true }).selectOption("email");
    await control(dialog, "登录邮箱", true).fill(email);
    await dialog.getByRole("combobox", { name: "角色", exact: true }).selectOption("readonly");
    await submit(page, dialog, "开通或邀请经营人员", `${base}/staff`); await close(dialog);
    let invitationURL = "";
    await expect.poll(() => {
      try {
        const mailbox = JSON.parse(readFileSync(join(dirname(fixturePath!), "mailbox.json"), "utf8"));
        const messages = Array.isArray(mailbox) ? mailbox : mailbox.messages || [];
        const mail = messages.find((item: any) => (item.To || item.to) === email);
        invitationURL = String(mail?.Text || mail?.text || "").split("\n").find((line: string) => line.includes("/staff-invitation?token=")) || "";
      } catch { return false; }
      return !!invitationURL;
    }, { timeout: 45_000 }).toBe(true);
    await employee.goto(new URL(invitationURL).pathname + new URL(invitationURL).search);
    await control(employee, "显示名称", false).fill("已邀请受限员工");
    await control(employee, "经营人员密码", false).fill(password);
    await employee.getByRole("button", { name: "接受邀请", exact: true }).click();
    await expect(employee.getByText("邀请已接受。", { exact: false })).toBeVisible();
    await login(employee, { email, password });
    const session = await (await employee.request.get("/api/v1/auth/me")).json(), staffID = session.staff.id;
    const memberships = await (await page.request.get(`${base}/staff`)).json();
    const membershipID = memberships.items.find((item: any) => item.values.staff_id === staffID).id;
    await page.reload();
    const staffRow = page.getByRole("row").filter({ hasText: email });
    dialog = await panel(page, "调整当前成员角色", staffRow);
    await dialog.getByRole("combobox", { name: "角色", exact: false }).selectOption("custom");
    for (const label of ["查看合作主体", "查看人员", "查看经营汇总", "维护平台模型与路由"]) await dialog.getByRole("checkbox", { name: label, exact: true }).check();
    await dialog.evaluate(element => element.scrollTop = 0);
    await page.screenshot({ path: testInfo.outputPath("platform-fine-permission-form.png") });
    await submit(page, dialog, "调整当前成员角色", `${base}/staff/${membershipID}/membership`); await close(dialog);
    dialog = await panel(page, "调整当前成员角色", staffRow);
    for (const label of ["查看合作主体", "查看人员", "查看经营汇总", "维护平台模型与路由"]) await expect(dialog.getByRole("checkbox", { name: label, exact: true })).toBeChecked();
    await expect(dialog.getByRole("checkbox", { name: "管理收款", exact: true })).not.toBeChecked(); await close(dialog);
    await employee.reload(); await employee.goto(`/manage/${p.operator_id}/catalog`);
    const pool=await openFixtureModelPool(employee);
    await expect(pool.getByRole("button", { name: "批量添加公开模型", exact: true })).toBeVisible();
    expect((await employee.request.get(`${base}/atg/supplies`)).status()).toBe(403);
    expect((await employee.request.get(`${base}/exports`)).status()).toBe(403);
    await employee.goto(`/manage/${p.operator_id}/staff`);
    await expect(employee.getByRole("button", { name: "调整当前成员角色", exact: true })).toHaveCount(0);
    await expect(employee.getByRole("button", { name: "开通或邀请经营人员", exact: true })).toHaveCount(0);
  } finally { await context.close(); await employeeContext.close(); }
});

test("platform manually records and corrects supplier costs in the original currency", async({browser},testInfo)=>{
  test.setTimeout(180_000);
  const fixture = JSON.parse(readFileSync(fixturePath!, "utf8")), p = fixture.personas.platform, base = `/api/v1/operators/${p.operator_id}`;
  const context = await browser.newContext(), page = await context.newPage();
  page.setDefaultTimeout(20_000);
  const note = `独立联调：供应商账单合计，仅用于对比 ${randomUUID().slice(0,8)}`;
  try {
    await login(page, { email: fixture.owner_email, password: fixture.owner_password });
    let dialog: Locator;
    const suppliers = await (await page.request.get(`${base}/references/cost-suppliers`)).json();
    expect(suppliers.items.length).toBeGreaterThan(0);
    await page.goto(`/manage/${p.operator_id}/supplier-costs`);
    dialog = await panel(page, "登记实际费用");
    await chooseControl(dialog.getByRole("combobox", { name: "供应商", exact: true }), suppliers.items[0].value);
    await control(dialog, "期间开始", true).fill(localTime(new Date(Date.now() - 86_400_000)));
    await control(dialog, "期间结束", true).fill(localTime(new Date(Date.now() + 60_000)));
    await control(dialog, "账单原币币种", true).fill("JPY");
    await control(dialog, "账单原币实际费用", true).fill("92");
    await control(dialog, "备注", true).fill(note);
    const recorded = await submit(page, dialog, "登记实际费用", `${base}/supplier-costs`); const actual = await recorded.json(); await close(dialog);
    let row = page.getByRole("row").filter({ hasText: note });
    await expect(row).toBeVisible();
    dialog = await panel(page, "修改登记", row);
    await control(dialog, "账单原币实际费用", true).fill("91");
    await submit(page, dialog, "修改登记", `${base}/supplier-costs`); await close(dialog);
    const actuals = await (await page.request.get(`${base}/supplier-costs`)).json();
    expect(actuals.items.find((item: any) => item.id === actual.id).values).toMatchObject({ amount: "91", currency: "JPY" });
    for (const locale of ["en", "ja", "ru", "zh"]) {
      await page.getByTestId("language-selector").selectOption(locale);
      await expect(page.locator("html")).toHaveAttribute("lang", locale === "zh" ? "zh-CN" : locale);
      await page.screenshot({ path: testInfo.outputPath(`supplier-costs-${locale}.png`), fullPage: true });
    }
    await evidence(testInfo, "supplier-cost-entry", { actual_record_id: actual.id, actual_money: "91" });
  } finally { await context.close(); }
});
