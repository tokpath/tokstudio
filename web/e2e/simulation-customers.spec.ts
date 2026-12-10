import { test, expect, type Page, type BrowserContext } from "@playwright/test";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { randomUUID } from "node:crypto";

const fixturePath = process.env.TOKENHUB_FRONTEND_ACCEPTANCE_FILE;
test.skip(!fixturePath, "Requires the isolated real application, PostgreSQL and independent HTTP model service");
const fixture = () => JSON.parse(readFileSync(fixturePath!, "utf8"));
type Persona = { id: string; email: string; password: string; invite_code: string };
async function login(page: Page, person: Persona | { email: string; password: string }, staff = false) {
  await page.goto("/login");
  await page.getByLabel("邮箱", { exact: true }).fill(person.email);
  await page.getByRole("button", { name: "继续", exact: true }).click();
  await page.getByLabel("密码", { exact: true }).fill(person.password);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page).toHaveURL(staff ? /\/manage\// : /\/workspace/);
}
async function get(page: Page, path: string) {
  const result = await page.request.get("/api/v1" + path);
  expect(result.status(), path).toBe(200);
  return result.json();
}
async function post(page: Page, path: string, data: unknown, key = randomUUID()) {
  const me = await get(page, "/auth/me");
  return page.request.post("/api/v1" + path, { headers: { "X-CSRF-Token": me.csrf_token, "Idempotency-Key": key, Origin: new URL(page.url()).origin }, data });
}
async function emailCode(email: string, subject: string) {
  let code = "";
  await expect.poll(() => {
    try {
      const mailbox = JSON.parse(readFileSync(join(dirname(fixturePath!), "mailbox.json"), "utf8"));
      const messages = Array.isArray(mailbox) ? mailbox : mailbox.messages;
      const message = messages.find((item: { to: string; subject: string }) => item.to === email && item.subject === subject);
      code = message?.text.match(/^[0-9A-Z]{8}$/m)?.[0] || "";
      return !!code && !message.text.includes("token=");
    } catch { return false; }
  }, { timeout: 40_000 }).toBe(true);
  return code;
}
async function createKey(page: Page, name: string, budget: string) {
  await page.goto("/workspace/keys");
  await page.getByRole("button", { name: "创建 Key", exact: true }).click();
  await page.getByLabel("名称", { exact: true }).fill(name);
  await page.getByText("预算与访问限制（可选）", { exact: true }).click();
  await page.getByLabel("ATG 预算上限", { exact: true }).fill(budget);
  const response = page.waitForResponse(response => response.url().endsWith("/api/v1/me/keys") && response.request().method() === "POST");
  await page.getByRole("button", { name: "创建 Key", exact: true }).last().click();
  const http = await response; expect(http.status()).toBe(200); const result = await http.json();
  await expect(page.getByText(result.secret, { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "关闭", exact: true }).click();
  await expect(page.getByText(result.secret, { exact: true })).toHaveCount(0);
  return result;
}
async function purchase(page: Page, plan: string, operatorActivity?: string, kolActivity?: string, renew = false) {
  await page.goto(`/workspace/plans?plan=${plan}`);
  if (operatorActivity) await page.getByLabel("经营方套餐活动", { exact: false }).selectOption(operatorActivity);
  if (kolActivity) await page.getByLabel("直属邀请 KOL 活动", { exact: false }).selectOption(kolActivity);
  const quoted = page.waitForResponse(response => response.url().endsWith("/api/v1/me/orders/quotes") && response.request().method() === "POST");
  await page.getByRole("button", { name: "继续，核对成交条款" }).click();
  const quoteHTTP = await quoted; expect(quoteHTTP.status()).toBe(200); const quote = await quoteHTTP.json();
  const monetary = await get(page, "/public/context");
  await expect(page.getByLabel(`本次使用 ${monetary.monetary.currency} 支付余额`, { exact: true })).toHaveValue(quote.amount_money);
  await expect(page.getByLabel("使用可用佣金补足", { exact: false })).not.toBeChecked();
  await expect(page.getByLabel("授权到期自动续费", { exact: true })).not.toBeChecked();
  if (renew) await page.getByLabel("授权到期自动续费", { exact: true }).check();
  await page.getByLabel("我确认本次价格", { exact: false }).check();
  const ordered = page.waitForResponse(response => response.url().endsWith("/api/v1/me/orders") && response.request().method() === "POST");
  await page.getByRole("button", { name: "确认购买并核实到账", exact: true }).click();
  const orderHTTP = await ordered; const order = await orderHTTP.json(); expect(orderHTTP.status(), JSON.stringify(order)).toBe(200);
  await expect(page.getByText("服务额度已到账，可以开始使用。", { exact: true })).toBeVisible();
  return { order, quote };
}
async function playground(page: Page, model: string, key: { id: string; name: string }) {
  await page.goto("/workspace/playground");
  await page.getByRole("combobox", { name: "公开模型", exact: true }).selectOption(model);
  await page.getByRole("combobox", { name: "能力", exact: true }).selectOption("chat");
  await page.getByRole("combobox", { name: "API Key", exact: true }).selectOption(key.id);
  await page.getByLabel("本次输入", { exact: true }).fill("Synthetic customer simulation, count actual HTTP model usage.");
  const response = page.waitForResponse(response => response.url().endsWith("/api/v1/me/playground") && response.request().method() === "POST");
  await page.getByRole("button", { name: "确认计费并发送", exact: true }).click();
  const http = await response; const result = await http.json();
  expect([200, 202], JSON.stringify(result)).toContain(http.status());
  expect(http.request().postDataJSON().key_id).toBe(key.id);
  await expect(page.getByRole("heading", { name: "本次体验结果", exact: true })).toBeVisible();
  await expect.poll(async () => {
    const record = await get(page, `/me/requests/${result.request_id}`);
    return { keyName: record.key_name, source: record.source, charged: Number(record.charged_atg) > 0 };
  }, { timeout: 25_000 }).toEqual({ keyName: key.name, source: "playground", charged: true });
  return result;
}
async function resourceAction(page: Page, name: string, fields: Record<string, string>, path: string) {
  await page.getByRole("button", { name, exact: true }).last().click();
  const panel = page.getByRole("dialog").last();
  for (const [label, value] of Object.entries(fields)) {
    const exact = panel.getByLabel(label, { exact: true }).and(panel.locator("input,select,textarea"));
    const field = await exact.count() ? exact : panel.getByLabel(label, { exact: false }).and(panel.locator("input,select,textarea"));
    if (await field.evaluate(element => element.tagName === "SELECT")) { await expect(field).toBeEnabled(); await field.selectOption(value); }
    else await field.fill(value);
  }
  for (const box of await panel.getByRole("checkbox").all()) await box.check();
  const response = page.waitForResponse(response => response.url().endsWith(path) && response.request().method() === "POST");
  await panel.getByRole("button", { name, exact: true }).click();
  const http = await response; const body = await http.json();
  const close = panel.getByRole("button", { name: "关闭办理面板", exact: true });
  if (await close.isVisible()) await close.click();
  return { status: http.status(), body };
}

test("new customer uses emailed registration and recovery codes and preserves their selected invitation", async ({ browser }, testInfo) => {
  test.setTimeout(150_000);
  const root = fixture(), f = root.personas.customers;
  const email = f.new_email.replace("@", `+${randomUUID().slice(0,8)}@`);
  const context = await browser.newContext({ locale: "zh-CN" }); const page = await context.newPage();
  try {
    await page.goto("/register?invite=INVALID-SYNTHETIC-CODE");
    await expect(page.getByRole("button", { name: "确认归属并发送验证码", exact: true })).toBeDisabled();
    await page.getByLabel("邀请码（可选）", { exact: true }).fill(f.kol.invite_code);
    await expect(page.getByText(/邀请人：合成直属 KOL/)).toBeVisible();
    await page.getByLabel("显示名称", { exact: true }).fill("真实浏览器注册的合成客户");
    await page.getByLabel("邮箱", { exact: true }).fill(email);
    await page.getByLabel("密码", { exact: true }).fill(f.new_password);
    const registration = page.waitForResponse(response => response.url().endsWith("/api/v1/auth/registrations") && response.request().method() === "POST");
    await page.getByRole("button", { name: "确认归属并发送验证码", exact: true }).click();
    const registered = await registration;
    expect(registered.status()).toBe(200);
    const { registration_id } = await registered.json();
    await expect(page.getByText("已发送验证码，请在5分钟内使用", { exact: true })).toBeVisible();
    const code = await emailCode(email, "验证邮箱并完成注册");
    await page.getByLabel("邮箱验证码", { exact: true }).fill(code);
    const verified = page.waitForResponse(response => response.url().endsWith("/api/v1/auth/verify") && response.request().method() === "POST");
    await page.getByRole("button", { name: "完成注册", exact: true }).click();
    const verifiedHTTP = await verified;
    expect(verifiedHTTP.status()).toBe(200);
    const { id: customerID } = await verifiedHTTP.json();
    const replay = await page.request.post("/api/v1/auth/verify", { headers: { "Idempotency-Key": verifiedHTTP.request().headers()["idempotency-key"], Origin: new URL(page.url()).origin }, data: { registration_id, code } });
    expect(replay.status()).toBe(200);
    expect(await replay.json()).toMatchObject({ id: customerID });
    const newPassword = `New-${randomUUID().slice(0, 16)}`;
    await page.goto("/forgot-password");
    await page.getByLabel("邮箱", { exact: true }).fill(email);
    const requested = page.waitForResponse(response => response.url().endsWith("/api/v1/auth/password-resets") && response.request().method() === "POST");
    await page.getByRole("button", { name: "发送验证码", exact: true }).click();
    expect((await requested).status()).toBe(200);
    await expect(page.getByText("已发送验证码，请在5分钟内使用", { exact: true })).toBeVisible();
    await page.getByLabel("邮箱验证码", { exact: true }).fill(await emailCode(email, "重置客户登录密码"));
    await page.getByLabel("密码", { exact: true }).fill(newPassword);
    const reset = page.waitForResponse(response => response.url().endsWith("/api/v1/auth/password-resets/complete") && response.request().method() === "POST");
    await page.getByRole("button", { name: "更新密码", exact: true }).click();
    expect((await reset).status()).toBe(200);
    await expect(page.getByRole("link", { name: "重新登录", exact: true })).toBeVisible();
    await login(page, { email, password: newPassword });
    const me = await get(page, "/auth/me"); expect(me.operator.id).toBe(f.operator_id);
    await page.goto(`/register?invite=${f.other_channel_code}`);
    const unchanged = await get(page, "/auth/me"); expect(unchanged.operator.id).toBe(f.operator_id);
    await page.goto("/workspace/referrals");
    await expect(page.getByRole("heading", { name: "成为 KOL，开启推广收益" })).toBeVisible();
    const duplicate = await post(page, "/auth/registrations", { email, password: f.new_password, display_name: "不得重复注册", invite_code: f.other_channel_code });
    expect([403, 409]).toContain(duplicate.status());
    await page.screenshot({ path: testInfo.outputPath("registered-ordinary-customer.png"), fullPage: true });
    await testInfo.attach("registration-facts", { body: JSON.stringify({ customer_id: me.customer.id, operator_id: me.operator.id, verified_twice_without_duplicate: true, reset_with_email_code: true, duplicate_cross_channel_status: duplicate.status() }), contentType: "application/json" });
  } finally { await context.close(); }
});

test("KOL activity, explicit combination, paid entitlement, shared Key budget, two-hop commissions, withdrawal precision and service stop are real business journeys", async ({ browser }, testInfo) => {
  test.setTimeout(300_000);
  const root = fixture(), f = root.personas.customers;
  const contexts: BrowserContext[] = [], errors: string[] = [];
  async function persona(person: Persona, staff = false) { const context = await browser.newContext(); contexts.push(context); const page = await context.newPage(); page.on("pageerror", error => errors.push(error.stack || error.message)); page.setDefaultTimeout(20_000); await login(page, person, staff); return page; }
  const kol = await persona(f.kol), buyer = await persona(f.buyer), upstream = await persona(f.upstream), other = await persona(f.other_kol);
  const staff = await persona({ id: "", invite_code: "", email: root.owner_email, password: root.owner_password }, true);
  try {
    await kol.goto("/workspace/activities");
    await kol.getByRole("button", { name: "创建推广活动", exact: true }).click();
    await kol.getByLabel("适用套餐", { exact: true }).selectOption(f.plan_id);
    await kol.getByRole("textbox", { name: "本人让利百分点", exact: true }).fill("16");
    await kol.getByLabel("每位客户最多使用次数", { exact: true }).fill("10");
    await kol.getByLabel("我确认活动让利", { exact: false }).check();
    await kol.getByRole("button", { name: "确认发布活动", exact: true }).click();
    await expect(kol.getByText("请填写大于 0 且不超过 15 的让利百分点，最多 16 位小数。", { exact: true })).toBeVisible();
    await kol.getByRole("textbox", { name: "本人让利百分点", exact: true }).fill("10");
    const publishing = kol.waitForResponse(response => response.url().endsWith("/api/v1/me/activities") && response.request().method() === "POST");
    await kol.getByRole("button", { name: "确认发布活动", exact: true }).click();
    const published = await publishing; expect(published.status()).toBe(200); const activity = await published.json();
    await expect(kol.getByText("让利 10 个百分点", { exact: true })).toBeVisible();
    await kol.screenshot({ path: testInfo.outputPath("kol-created-activity.png"), fullPage: true });
    await buyer.goto(`/workspace/plans?plan=${f.plan_id}`);
    await buyer.getByLabel("经营方套餐活动", { exact: false }).selectOption(f.merchant_campaign_id);
    await buyer.getByLabel("直属邀请 KOL 活动", { exact: false }).selectOption(activity.id);
    await expect(buyer.getByText("所选活动未开放组合，请只保留一种。", { exact: true })).toBeVisible();
    await expect(buyer.getByRole("button", { name: "继续，核对成交条款" })).toBeDisabled();
    await staff.goto(`/manage/${f.operator_id}/marketing`);
    const kolCard = staff.locator(`[data-campaign-id="${activity.id}"]`);
    await expect(kolCard.getByRole("button", { name: "修订活动", exact: true })).toHaveCount(0);
    await staff.locator(`[data-campaign-id="${f.merchant_campaign_id}"]`).getByRole("button", { name: "组合 KOL 优惠", exact: true }).click();
    await expect(staff.getByRole("combobox", { name: "同套餐 KOL 活动" })).toBeEnabled();
    await staff.getByRole("combobox", { name: "同套餐 KOL 活动" }).fill(activity.id);
    const combination = staff.waitForResponse(response => response.url().endsWith(`/operators/${f.operator_id}/marketing`) && response.request().method() === "POST");
    await staff.getByRole("button", { name: "组合 KOL 优惠", exact: true }).last().click();
    expect((await combination).status()).toBe(200);
    await staff.getByRole("button", { name: "关闭办理面板", exact: true }).click();
    const wrongKOL = await post(buyer, "/me/orders/quotes", { plan_id: f.plan_id, kol_activity_id: f.other_kol_campaign_id });
    expect([403, 409]).toContain(wrongKOL.status());
    const wrongChannel = await post(buyer, "/me/orders/quotes", { plan_id: f.other_plan_id });
    expect([403, 404, 409]).toContain(wrongChannel.status());
    const owned = await get(other, "/me/activities/workspace"); expect(owned.items.some((item: { id: string }) => item.id === activity.id)).toBe(false);
    const before = await get(buyer, "/me/credits");
    const { order, quote } = await purchase(buyer, f.plan_id, f.merchant_campaign_id, activity.id, true);
    const foreignOrder = await other.request.get(`/api/v1/me/orders/${order.id}`); expect([403, 404]).toContain(foreignOrder.status());
    expect(quote).toMatchObject({ amount_money: "80", purchase_atg: "80", plan_gift_atg: "20", operator_gift_atg: "20", kol_gift_atg: "10", total_atg: "130" });
    // Delivery uses PostgreSQL's authoritative effective time. Wait for that
    // actual grant to be spendable instead of treating a rendered receipt as
    // proof that a near-boundary asset read has already crossed effective_at.
    await expect.poll(async () => Number((await get(buyer, "/me/credits")).customer_atg.available) - Number(before.customer_atg.available), { timeout: 10_000 }).toBe(130);
    const after = await get(buyer, "/me/credits");
    expect(Number(after.customer_atg.available) - Number(before.customer_atg.available)).toBe(130);
    expect(Number(before.money_balance.available) - Number(after.money_balance.available)).toBe(80);
    expect(after.qualification.confirmed_money).toBe("0");
    const subscriptions = await get(buyer, "/me/plans");
    expect(subscriptions.items).toHaveLength(1); expect(subscriptions.items[0]).toMatchObject({ auto_renew: true, allow_commission: false });
    const key = await createKey(buyer, "共享额度应用 A", "5");
    const tight = await createKey(buyer, "共享额度应用 B", "5");
    expect((await get(buyer, "/me/credits")).customer_atg.available).toBe(after.customer_atg.available);
    const invokeID = randomUUID(), body = { model: f.model_id, messages: [{ role: "user", content: "Synthetic real customer API call" }], max_completion_tokens: 20 };
    const invoke = (secret: string, id = invokeID, data = body) => buyer.request.post("/api/v1/chat/completions", { headers: { Authorization: `Bearer ${secret}`, "Idempotency-Key": id }, data });
    const called = await invoke(key.secret); expect(called.status()).toBe(200);
    const frozen = await get(kol, "/me/credits"), indirectFrozen = await get(upstream, "/me/credits");
    expect(Number(frozen.commission_money.frozen)).toBeGreaterThan(0); expect(indirectFrozen.commission_money.frozen).toBe(frozen.commission_money.frozen);
    const charged = await get(buyer, "/me/credits"); expect(Number(charged.customer_atg.available)).toBeLessThan(Number(after.customer_atg.available));
    const replay = await invoke(key.secret); expect(replay.status()).toBe(200);
    expect((await get(buyer, "/me/credits")).customer_atg.available).toBe(charged.customer_atg.available);
    expect((await invoke(key.secret, invokeID, { ...body, messages: [{ role: "user", content: "different" }] })).status()).toBe(409);
    const secondApplication = await invoke(tight.secret, randomUUID()); expect(secondApplication.status()).toBe(200);
    const sharedAfter = await get(buyer, "/me/credits"); expect(Number(sharedAfter.customer_atg.available)).toBeLessThan(Number(charged.customer_atg.available));
    const keysBeforeEdit = await get(buyer, "/me/keys"), priorBudget = keysBeforeEdit.items.find((item: { id: string }) => item.id === tight.key.id).budget.spent_atg;
    await buyer.goto("/workspace/keys");
    await buyer.locator("section").filter({ has: buyer.getByRole("heading", { name: "共享额度应用 B", exact: true }) }).getByRole("button", { name: "编辑配置", exact: true }).click();
    await buyer.getByLabel("ATG 预算上限", { exact: true }).fill("0.001");
    const budgetEdit = buyer.waitForResponse(response => response.url().endsWith(`/api/v1/me/keys/${tight.key.id}`) && response.request().method() === "PATCH");
    await buyer.getByRole("button", { name: "保存配置", exact: true }).click(); expect((await budgetEdit).status()).toBe(200);
    const keysAfterEdit = await get(buyer, "/me/keys"); expect(keysAfterEdit.items.find((item: { id: string }) => item.id === tight.key.id).budget.spent_atg).toBe(priorBudget);
    const refused = await invoke(tight.secret, randomUUID()); expect([402, 403, 409, 429]).toContain(refused.status());
    expect((await get(buyer, "/me/credits")).customer_atg.available).toBe(sharedAfter.customer_atg.available);
    const experience = await playground(buyer, f.model_id, key.key);
    await expect.poll(async () => (await get(kol, "/me/credits")).commission_money.frozen, { timeout: 25_000 }).toBe("0");
    const released = await get(kol, "/me/credits"); expect(Number(released.commission_money.available)).toBeGreaterThan(0);
    const commissions = await get(kol, "/me/commissions"), indirect = await get(upstream, "/me/commissions");
    expect(commissions.items).toHaveLength(3); expect(indirect.items).toHaveLength(3);
    for (const item of commissions.items) { expect(item.hop).toBe(1); expect(Number(item.amount_money)).toBeCloseTo(Number(item.basis_money) * 0.05, 12); }
    for (const item of indirect.items) { expect(item.hop).toBe(2); expect(Number(item.amount_money)).toBeCloseTo(Number(item.basis_money) * 0.05, 12); }
    await kol.goto("/workspace/commissions");
    await expect(kol.getByText("有偿消费基数", { exact: true })).toHaveCount(3);
    await kol.screenshot({ path: testInfo.outputPath("confirmed-two-hop-commissions.png"), fullPage: true });
    const walletBefore = await get(kol, "/me/credits");
    await kol.goto("/workspace/withdrawals");
    const payoutAmount = walletBefore.commission_money.available;
    await kol.getByLabel(/^提现金额 /).fill(payoutAmount);
    await kol.getByLabel("收款人姓名", { exact: true }).fill("Synthetic Payee");
    await kol.getByLabel("开户银行", { exact: true }).fill("Synthetic Bank");
    await kol.getByLabel("银行卡号", { exact: true }).fill("6222021234567890123");
    await expect(kol.getByRole("button", { name: "提交提现申请", exact: true })).toBeDisabled();
    await expect(kol.getByRole("alert").filter({ hasText: "不足最小支付单位的尾数仍留在佣金钱包" })).toBeVisible();
    const retainedCommission = await get(kol, "/me/credits");
    expect(retainedCommission.commission_money.held).toBe("0");
    expect(retainedCommission.commission_money.available).toBe(walletBefore.commission_money.available);
    await kol.goto("/workspace/account");
    expect((await resourceAction(kol, "开始注销清算", { "补充说明（可选）": "本人明确退出后续推广分佣，既有正确佣金继续结清" }, "/api/v1/me/account/lifecycle/begin-close")).status).toBe(200);
    expect((await get(kol, "/me/credits")).commission_money.available).toBe(retainedCommission.commission_money.available);
    const afterExitCall = await invoke(key.secret, randomUUID()); expect(afterExitCall.status()).toBe(200);
    const afterExitDirect = await get(kol, "/me/commissions"), afterExitIndirect = await get(upstream, "/me/commissions");
    expect(afterExitDirect.items).toHaveLength(3); expect(afterExitIndirect.items).toHaveLength(4);
    expect((await get(kol, "/me/referrals")).function_status).toBe("terminated");
    const cannotEraseCommission = await resourceAction(kol, "核实清算并完成注销", { "补充说明（可选）": "验证有未结佣金时不得完成注销" }, "/api/v1/me/account/lifecycle/complete-close");
    expect(cannotEraseCommission.status).toBe(409);
    expect((await get(kol, "/me/credits")).commission_money.available).toBe(retainedCommission.commission_money.available);
    await buyer.goto("/workspace/notifications");
    await expect(buyer.getByText(/日常通知在站内查看/)).toBeVisible();
    await expect(buyer.getByRole("button", { name: "保存邮件授权", exact: true })).toHaveCount(0);
    await staff.goto(`/manage/${f.operator_id}/notifications`);
    await staff.getByRole("button", { name: "发送站内通知", exact: true }).click();
    const noticePanel = staff.getByRole("dialog").last();
    const recipient = noticePanel.locator('[data-command-field="recipient_id"]');
    await expect(recipient.getByRole("combobox")).toBeEnabled();
    await recipient.getByRole("combobox").fill(f.buyer.email);
    await staff.getByRole("option").filter({ hasText: f.buyer.email }).click();
    await noticePanel.getByLabel("通知类别", { exact: false }).and(noticePanel.locator("input,select,textarea")).selectOption("mandatory");
    const necessaryTitle = "站内履约通知 " + randomUUID().slice(0,8);
    await noticePanel.getByLabel("标题", { exact: false }).and(noticePanel.locator("input,select,textarea")).fill(necessaryTitle);
    await noticePanel.getByLabel("通知正文", { exact: false }).and(noticePanel.locator("input,select,textarea")).fill("合成订单履约核对通知，必要业务授权保留。");
    const noticed = staff.waitForResponse(response => response.url().endsWith(`/api/v1/operators/${f.operator_id}/notifications`) && response.request().method() === "POST");
    await noticePanel.getByRole("button", { name: "发送站内通知", exact: true }).click();
    const noticedHTTP = await noticed; expect(noticedHTTP.status()).toBe(200); const notice = await noticedHTTP.json(); expect(notice.status).toBe("published");
    await noticePanel.getByRole("button", { name: "关闭办理面板", exact: true }).click();
    await buyer.reload(); await expect(buyer.getByRole("heading", { name: necessaryTitle, exact: true })).toBeVisible();
    const notifications = await get(buyer, "/me/notifications"); expect(notifications.items.find((item: { id: string }) => item.id === notice.id).necessary).toBe(true);
    const read = buyer.waitForResponse(response => response.url().endsWith(`/api/v1/me/notifications/${notice.id}/read`) && response.request().method() === "POST");
    await buyer.locator("section").filter({ has: buyer.getByRole("heading", { name: necessaryTitle, exact: true }) }).getByRole("button", { name: "标为已读", exact: true }).click();
    expect((await read).status()).toBe(200);
    const assetsBeforeStop = await get(buyer, "/me/credits");
    await buyer.goto("/workspace/account");
    expect((await resourceAction(buyer, "停止使用服务", { "补充说明（可选）": "本人暂停模型使用；请保留已购买资产" }, "/api/v1/me/account/lifecycle/stop")).status).toBe(200);
    const stoppedAssets = await get(buyer, "/me/credits"); expect(stoppedAssets.customer_atg).toEqual(assetsBeforeStop.customer_atg); expect(stoppedAssets.money_balance).toEqual(assetsBeforeStop.money_balance);
    expect((await get(buyer, "/me/plans")).items[0].auto_renew).toBe(false);
    const stoppedKey = await invoke(key.secret, randomUUID()); expect(stoppedKey.status()).toBe(401);
    expect((await stoppedKey.json()).error.code).toBe("invalid_api_key");
    expect((await resourceAction(buyer, "恢复使用", { "补充说明（可选）": "本人恢复使用，稍后自行重新授权 Key" }, "/api/v1/me/account/lifecycle/resume")).status).toBe(200);
    const keys = await get(buyer, "/me/keys"); expect(keys.items.filter((item: { status: string }) => item.status === "active")).toHaveLength(0);
    expect((await get(buyer, "/me/plans")).items[0].auto_renew).toBe(false);
    expect((await resourceAction(buyer, "开始注销清算", { "补充说明（可选）": "本人申请清算，保留购买ATG和现金余额，不作放弃" }, "/api/v1/me/account/lifecycle/begin-close")).status).toBe(200);
    expect((await resourceAction(buyer, "核实清算并完成注销", { "补充说明（可选）": "验证剩余购买资产和现金不能点击抹去" }, "/api/v1/me/account/lifecycle/complete-close")).status).toBe(409);
    const retainedAssets = await get(buyer, "/me/credits"); expect(retainedAssets.customer_atg).toEqual(assetsBeforeStop.customer_atg); expect(retainedAssets.money_balance).toEqual(assetsBeforeStop.money_balance);
    expect(errors).toEqual([]);
    await testInfo.attach("customer-business-facts", { body: JSON.stringify({ order_id: order.id, total_atg: quote.total_atg, api_replay_preserved_balance: true, budget_rejected_status: refused.status(), playground_request_id: experience.request_id, direct_commissions: commissions.items.map((item: { amount_money: string; basis_money: string; status: string }) => ({ amount_money: item.amount_money, basis_money: item.basis_money, status: item.status })), sub_minor_commission_remained_spendable: true, exited_direct_kol_no_new_commission_indirect_continues: true, stop_preserved_assets_cancelled_renewal_and_keys: true, closure_rejected_while_cash_or_purchased_assets_remain: true }), contentType: "application/json" });
  } finally { for (const context of contexts) await context.close(); }
});

test("ordinary inviter cannot publish KOL promotion and gets no commission from invited customer's paid usage", async ({ browser }, testInfo) => {
  test.setTimeout(150_000);
  const f = fixture().personas.customers;
  const ordinaryContext = await browser.newContext(), childContext = await browser.newContext();
  const ordinary = await ordinaryContext.newPage(), child = await childContext.newPage();
  try {
    await login(ordinary, f.ordinary); await login(child, f.ordinary_child);
    await ordinary.goto("/workspace/activities");
    await expect(ordinary.getByText("当前尚未取得可用的 KOL 推广资格。", { exact: false })).toBeVisible();
    await expect(ordinary.getByRole("button", { name: "创建推广活动", exact: true })).toHaveCount(0);
    const invalid = await post(ordinary, "/me/activities", { configuration: { package_id: f.plan_id, concession_rate: "0.1", gift_atg: "0", eligibility: "any", starts_at: new Date(Date.now()-60000).toISOString(), ends_at: new Date(Date.now()+3600000).toISOString(), per_customer_limit: 1, enabled: true } });
    expect([403, 409]).toContain(invalid.status());
    const { quote } = await purchase(child, f.plan_id);
    expect(quote.total_atg).toBe("100");
    const key = await createKey(child, "普通受邀客户应用", "5");
    const used = await playground(child, f.model_id, key.key);
    const commissions = await get(ordinary, "/me/commissions"); expect(commissions.items).toHaveLength(0);
    const wallet = await get(ordinary, "/me/credits"); expect(wallet.commission_money.available).toBe("0"); expect(wallet.commission_money.frozen).toBe("0");
    await expect.poll(async () => Number((await get(child, "/me/credits")).qualification.confirmed_money), { timeout: 20_000 }).toBeGreaterThan(0);
    const childQualification = (await get(child, "/me/credits")).qualification;
    expect(childQualification.qualified_at).toBeNull(); expect(Number(childQualification.confirmed_money)).toBeLessThan(60);
    await ordinary.goto("/workspace/referrals"); await ordinary.screenshot({ path: testInfo.outputPath("ordinary-inviter-without-commission.png"), fullPage: true });
    await testInfo.attach("ordinary-customer-facts", { body: JSON.stringify({ denied_activity_status: invalid.status(), paid_usage_request_id: used.request_id, ordinary_commissions: 0, child_confirmed_money: childQualification.confirmed_money, child_remains_ordinary: true }), contentType: "application/json" });
  } finally { await ordinaryContext.close(); await childContext.close(); }
});
