import {mobileScreen, tabletScreen, noPageOverflow} from "./acceptance-helpers";
import { test, expect, type Page } from "@playwright/test";

import { readFileSync } from "node:fs";
import { randomUUID } from "node:crypto";

const fixturePath = process.env.TOKENHUB_FRONTEND_ACCEPTANCE_FILE;
test.skip(!fixturePath, "Requires opt-in isolated PostgreSQL application and independent HTTP protocol service");

async function selectFixturePool(page: Page) {
  // Other acceptance cases can add a second visible pool. Select the pool
  // attached to this fixture's model, independent of presentation order.
  const pools = (await (await page.request.get("/api/v1/me/model-pools")).json()).items as {id:string;name:string}[];
  const pool = pools.find(p => p.id === "00000000-0000-0000-0000-000000000001");
  expect(pool).toBeDefined();
  if (pools.length > 1) await page.getByRole("dialog").last().getByRole("button",{name:pool!.name,exact:true}).click();
}

async function login(page: Page, kind: string, email: string, password: string) {
  await page.goto("/login");
  await page.getByLabel("邮箱", { exact: true }).fill(email);
  await page.getByRole("button", { name: "继续", exact: true }).click();
  await page.getByLabel("密码", { exact: true }).fill(password);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page).toHaveURL(kind === "staff" ? /\/manage\// : /\/workspace/);
}

test("real purchase, verified manual receipt, entitlement, API key and Bifrost request form one traceable customer journey", async ({ browser }, testInfo) => {
  test.setTimeout(180_000);
  const fixture = JSON.parse(readFileSync(fixturePath!, "utf8"));
  const customerContext = await browser.newContext(mobileScreen); const staffContext = await browser.newContext(tabletScreen);
  const customer = await customerContext.newPage(), staff = await staffContext.newPage();
  customer.setDefaultTimeout(15_000); staff.setDefaultTimeout(15_000);
  const failures: string[] = [];
  for (const page of [customer, staff]) page.on("pageerror", error => failures.push(error.message));
  try {
    await login(customer, "customer", fixture.customer_email, fixture.customer_password);
    await login(staff,"staff",fixture.owner_email,fixture.owner_password);
    const seller = `/manage/${fixture.oem_id}`;
    const endpoint = `/api/v1/operators/${fixture.oem_id}/atg/`;
    const inventory=async()=>await (await staff.request.get(endpoint+"inventory")).json();
    const before=await (await customer.request.get("/api/v1/me/credits")).json();
    const stock=await inventory();
    await staff.goto(seller+"/sales");
    await staff.locator('input[name="currencies"]').fill("USD");
    if(!await staff.locator('textarea[name="instructions"]').count()){
      await staff.getByRole("button",{name:"添加线下方式"}).click();
      await staff.getByLabel("方式名称").fill("Bank");
    }
    await staff.locator('textarea[name="instructions"]').first().fill("合成测试收款账户");
    while(await staff.getByRole("button",{name:"删除档位"}).count()) await staff.getByRole("button",{name:"删除档位"}).first().click();
    await staff.getByRole("button",{name:"添加档位"}).click();
    await staff.getByLabel(/^超过/).fill("50");
    await staff.getByLabel(/^计价比例/).fill("80");
    await staff.getByLabel("试算数量").fill("100");
    const trial=staff.waitForResponse(r=>r.url().endsWith(endpoint+"trial-price"));
    await staff.getByRole("button",{name:"试算",exact:true}).click();
    expect(await (await trial).json()).toMatchObject({currency:"USD",quantity:"100",amount:"0.9",paid_atg:"90"});
    await expect(staff.getByText("有偿购买价值")).toBeVisible();
    expect((await inventory()).held).toBe(stock.held);
    const saved=staff.waitForResponse(r=>r.url().endsWith(endpoint+"settings") && r.request().method()==="POST");
    await staff.getByRole("button",{name:"保存销售设置"}).click();
    expect((await saved).status()).toBe(200);
    await noPageOverflow(staff);
    await customer.goto("/workspace/buy");
    const quoted=customer.waitForResponse(r=>r.url().endsWith("/api/v1/me/atg/quote"));
    await customer.getByLabel(/^购买数量/).fill("100");
    const quote=await (await quoted).json();
    expect(quote).toMatchObject({quantity:"100",amount:"0.9",paid_atg:"90"});
    await expect(customer.getByText("下单后请在 15 分钟内完成付款。ATG 到账后永久有效，不支持退款。")).toBeVisible();
    const orderResponse=customer.waitForResponse(r=>r.url().endsWith("/api/v1/me/atg/orders")&&r.request().method()==="POST");
    await noPageOverflow(customer);
    await customer.getByRole("button",{name:"确认下单"}).click();
    const order=await (await orderResponse).json();
    expect(order).toMatchObject({quantity:"100",status:"pending",amount:"0.9",paid_atg:"90"});
    expect(Date.parse(order.expires_at)-Date.parse(order.created_at)).toBe(15*60*1000);
    await expect(customer.getByText("请在下单后 15 分钟内完成付款。")).toBeVisible();
    await expect(customer.getByText("合成测试收款账户",{exact:true})).toBeVisible();
    const held=await inventory();
    expect(Number(held.held)-Number(stock.held)).toBe(100);
    await noPageOverflow(customer);
    await staff.goto(seller+"/orders?record="+order.id);
    const receiptPanel=staff.getByRole("dialog",{name:"订单详情"});
    await expect(receiptPanel).toContainText(order.id);
    await expect(receiptPanel.locator('input[name="amount"]')).toHaveValue("0.9");
    const receiptID="test-"+randomUUID();
    // datetime-local normalizes zero seconds away. Use the same canonical
    // value so filling on an exact minute also matches what the browser reads.
    const paymentTime=await staff.evaluate(()=>{
      const now=new Date();
      return new Date(now.getTime()-now.getTimezoneOffset()*60000).toISOString().slice(0,now.getSeconds()===0?16:19);
    });
    await receiptPanel.locator('input[name="paid_at"]').fill(paymentTime);
    await receiptPanel.locator('input[name="reference"]').fill(receiptID);
    await receiptPanel.getByRole("button",{name:"核对收款信息"}).click();
    const receiptHTTP=staff.waitForResponse(r=>r.url().endsWith(endpoint+"receive")&&r.request().method()==="POST");
    await receiptPanel.getByRole("button",{name:"确认到账并发放"}).click();
    const result=await receiptHTTP;
    expect(result.status()).toBe(200);
    expect((await result.json()).order).toMatchObject({id:order.id,status:"completed"});
    await expect(receiptPanel.getByText("已确认收款并发放 ATG")).toBeVisible();
    await expect(receiptPanel.getByText(receiptID,{exact:true})).toHaveCount(1);
    await expect(receiptPanel.getByText("已确认收款",{exact:true})).toBeVisible();
    await staff.reload();
    await expect(receiptPanel.getByText(receiptID,{exact:true})).toHaveCount(1);
    const delivered=await inventory();
    expect(delivered.held).toBe(stock.held);
    expect(Number(stock.available)-Number(delivered.available)).toBe(100);
    const after=await (await customer.request.get("/api/v1/me/credits")).json();
    expect(Number(after.customer_atg.available)-Number(before.customer_atg.available)).toBe(100);
    await customer.goto(`/workspace/orders?record=${order.id}`);
    await expect(customer.getByText(order.id, { exact: true }).first()).toBeVisible();
    await noPageOverflow(staff);
    await noPageOverflow(customer);
    await customer.goto("/workspace/keys");
    await customer.getByRole("button", { name: "创建 Key", exact: true }).click();
    await customer.getByLabel("名称", { exact: true }).fill("真实联调-"+randomUUID().slice(0,6));
    await selectFixturePool(customer);
    await customer.getByText("预算与访问限制（可选）", { exact: true }).click();
    await customer.getByLabel("ATG 预算上限", { exact: true }).fill("10");
    const keyResponse = customer.waitForResponse(response => response.url().endsWith("/api/v1/me/keys") && response.request().method() === "POST");
    await customer.getByRole("button", { name: "创建 Key", exact: true }).last().click();
    const keyHTTP = await keyResponse; expect(keyHTTP.status()).toBe(200); const key = await keyHTTP.json();
    await expect(customer.getByText(key.secret, { exact: true })).toBeVisible();
    await customer.getByRole("button", { name: "关闭", exact: true }).click();
    await expect(customer.getByText(key.secret, { exact: true })).toHaveCount(0);
    const requestID = randomUUID(), body = { model: fixture.model_id, messages: [{ role: "user", content: "Synthetic frontend acceptance" }], max_completion_tokens: 20 };
    // Exercise the public Base URL advertised to clients, including the local reverse proxy.
    const invoke = () => customer.request.post("/v1/chat/completions", { headers: { Authorization: `Bearer ${key.secret}`, "Idempotency-Key": requestID }, data: body });
    const call = await invoke(); expect(call.status()).toBe(200); expect((await call.json()).choices.length).toBeGreaterThan(0);
    const recordedRequestID = call.headers()["x-tokenhub-request-id"];
    expect(recordedRequestID).toBeTruthy();
    const recordedRequest = await (await customer.request.get(`/api/v1/me/requests/${recordedRequestID}`)).json();
    expect(recordedRequest.charged_atg).toBe("0.017");
    const charged = await (await customer.request.get("/api/v1/me/credits")).json();
    const replay = await invoke(); expect(replay.status()).toBe(200);
    const replayed = await (await customer.request.get("/api/v1/me/credits")).json();
    expect(replayed.customer_atg.available).toBe(charged.customer_atg.available);
    expect(Number(charged.customer_atg.available)).toBeLessThan(Number(after.customer_atg.available));
    expect((await inventory()).available).toBe(delivered.available);
    await customer.goto("/workspace/requests");
    await expect(customer.getByText(fixture.model_id, { exact: true }).first()).toBeVisible();
    await noPageOverflow(customer);
    await customer.screenshot({ path: testInfo.outputPath("real-customer-usage.png"), fullPage: true });
    await staff.goto(`/manage/${fixture.oem_id}/customers`);
    await staff.getByLabel("搜索记录").fill(fixture.customer_email);
    await staff.getByRole("button", { name: "查询", exact: true }).click();
    await expect(staff.getByRole("link", { name: "客户工作台", exact: true })).toHaveCount(1);
    await staff.getByRole("link", { name: "客户工作台", exact: true }).click();
    await staff.getByRole("tab", { name: "模型调用", exact: true }).click();
    await expect(staff.getByRole("tabpanel", { name: "模型调用", exact: true }).getByText(fixture.model_id, { exact: true }).first()).toBeVisible();
    await staff.screenshot({ path: testInfo.outputPath("real-operator-customer.png"), fullPage: true });
    expect(failures).toEqual([]);
    await testInfo.attach("verified-business-facts", { body: JSON.stringify({ order_id: order.id, receipt_id: receiptID, granted_atg: "100", request_id: recordedRequestID, charged_atg: recordedRequest.charged_atg, replay_did_not_charge_again: true }), contentType: "application/json" });
  } finally { await customerContext.close().catch(() => {}); await staffContext.close().catch(() => {}); }
});

test("a customer inspects a tool call and downloaded image, then opens the bill after a rejected request", async ({ page }, info) => {
  test.setTimeout(120_000);
  const f = JSON.parse(readFileSync(fixturePath!, "utf8"));
  page.setDefaultTimeout(12_000);
  const models = f.personas.playground;
  test.skip(!models, "Requires the isolated tool, image and failure scenarios");
  await login(page, "customer", f.customer_email, f.customer_password);
  await page.setViewportSize({width:390,height:844});
  await page.goto("/workspace/keys");
  await page.getByRole("button", { name: "创建 Key", exact: true }).click();
  const name="试用-"+randomUUID().slice(0,6);
  await page.getByLabel("名称", {exact:true}).fill(name);
  await selectFixturePool(page);
  const created = page.waitForResponse(r=>r.url().endsWith("/api/v1/me/keys") && r.request().method()==="POST");
  await page.getByRole("button",{name:"创建 Key",exact:true}).last().click();
  const {key} = await (await created).json();
  await page.getByRole("button",{name:"关闭",exact:true}).click();
  const credits=async()=>(await (await page.request.get("/api/v1/me/credits")).json()).customer_atg;
  const before=await credits();
  async function submit(model:string, input:string, tool=false) {
    if(model===models.tool) await page.goto("/workspace/playground");
    else await page.getByRole("button",{name:"开始新的体验",exact:true}).first().click();
    await page.getByRole("combobox",{name:"API Key",exact:true}).selectOption(key.id);
    await page.getByRole("combobox",{name:"公开模型",exact:true}).selectOption(model);
    await page.getByRole("combobox",{name:"能力",exact:true}).selectOption(model===models.image?"image":"chat");
    await page.locator("textarea[required]").fill(input);
    if (tool) await page.getByLabel("附带工具声明").check();
    const result=page.waitForResponse(r=>r.url().endsWith("/api/v1/me/playground")&&r.request().method()==="POST");
    await noPageOverflow(page);
    await page.getByRole("button",{name:"确认计费并发送"}).click();
    const response=await result;
    const sent=response.request().postDataJSON();
    expect(sent.key_id).toBe(key.id);
    if(tool) expect(sent.parameters.tools[0].function.parameters.required).toEqual([]);
    return response.json();
  }
  const tool = await submit(models.tool, "请调用工具查询时间", true);
  expect(tool).toMatchObject({status:"completed",charged_atg:"0.017"});
  await expect(page.getByText("get_current_time",{exact:true}).first()).toBeVisible();
  await expect(page.getByText("仅展示模型请求的工具和参数，未执行工具。")).toBeVisible();
  await page.evaluate(()=>window.scrollTo(0,0));
  await noPageOverflow(page);
  await page.screenshot({path:info.outputPath("mobile-tool.png"),fullPage:true});
  const image=await submit(models.image,"显示本地测试图");
  expect(image).toMatchObject({status:"completed",charged_atg:"0.25"});
  const preview=page.getByRole("img",{name:/本次生成图像/}).first();
  await expect(preview).toBeVisible();
  await expect.poll(()=>preview.evaluate(el=>(el as HTMLImageElement).naturalWidth)).toBeGreaterThan(0);
  await page.evaluate(()=>window.scrollTo(0,0));
  await noPageOverflow(page);
  await page.screenshot({path:info.outputPath("mobile-image.png"),fullPage:true});
  for(let i=0;i<2;i++){
    const downloading=page.waitForEvent("download");
    await page.getByRole("link",{name:"下载原始结果"}).click();
    const download=await downloading;
    expect(await download.failure()).toBeNull();
    expect(readFileSync(await download.path()).length).toBeGreaterThan(100);
  }
  const failed=await submit(models.failure,"模拟上游拒绝");
  expect(failed.error?.request_id||failed.request_id).toBeTruthy();
  await expect(page.getByText(/请求编号|HTTP 追踪编号/).first()).toBeVisible();
  await page.evaluate(()=>window.scrollTo(0,0));
  await noPageOverflow(page);
  await page.screenshot({path:info.outputPath("mobile-error.png"),fullPage:true});
  const failureMessage = "模型服务未返回有效结果。请稍后重试或切换模型。";
  await expect(page.getByText(failureMessage)).toBeVisible();
  await page.getByRole("link",{name:"核对费用与任务状态"}).click();
  await expect(page).toHaveURL(/\/workspace\/requests\?record=/);
  const bill=page.getByRole("dialog",{name:"本次请求如何计费"});
  await expect(bill).toContainText(failed.request_id);
  await expect(bill).toContainText(failureMessage);
  await noPageOverflow(page);
  await bill.getByRole("button",{name:"收起详情"}).click();
  await expect(bill).not.toBeVisible();
  await expect(page.getByText(models.failure,{exact:true}).first()).toBeVisible();
  const recent=await (await page.request.get("/api/v1/me/requests?key_id="+key.id)).json();
  const charged=(id:string)=>recent.items.find((row:{model_id:string})=>row.model_id===id);
  expect(charged(models.failure)).toMatchObject({charged_atg:"0",held_atg:"0"});
  expect(charged(models.image)).toMatchObject({charged_atg:"0.25",held_atg:"0"});
  expect(charged(models.tool)).toMatchObject({charged_atg:"0.017",held_atg:"0"});
  const after=await credits();
  expect(after.held).toBe(before.held);
  expect(Number(before.available)-Number(after.available)).toBeCloseTo(0.267,8);
});
