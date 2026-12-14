import {login,get,post,emailCode} from "./acceptance-helpers";
import { expect, test, type Locator, type Page } from "@playwright/test";
import { readFileSync } from "node:fs";
import { randomUUID } from "node:crypto";

const fixturePath = process.env.TOKENHUB_FRONTEND_ACCEPTANCE_FILE;
const fixture = fixturePath ? JSON.parse(readFileSync(fixturePath, "utf8")) : undefined;
test.skip(!fixturePath,"Requires the isolated real application and mail inbox");
test.setTimeout(240_000);

// Field help carries the same business name; match its form control precisely.
function control(scope: Page | Locator, label: string, exact = false) {
  return scope.locator("input,textarea,select").and(scope.getByLabel(label, { exact }));
}

async function fields(panel: Locator, values: Record<string, string | boolean>) {
  for (const summary of await panel.locator("details:not([open]) > summary").all()) await summary.click();
  for (const [name, value] of Object.entries(values)) {
    const field = panel.locator(`[data-command-field="${name}"]`);
    await expect(field).toBeVisible();
    if (typeof value === "boolean") await field.getByRole("radio", { name: value ? "是" : "否", exact: true }).check();
    else if (await field.locator("select").count()) await field.locator("select").selectOption(value);
    else await field.locator("input,textarea").first().fill(value);
  }
}
async function submit(page: Page, label: string, path: string, values: Record<string, string | boolean> = {}) {
  const panel = page.getByRole("dialog").last();
  await fields(panel, values);
  for (const box of await panel.locator('form > div input[type="checkbox"]').all()) await box.check();
  const response = page.waitForResponse(r => r.request().method() === "POST" && new URL(r.url()).pathname === path);
  await panel.getByRole("button", { name: label, exact: true }).click();
  const result = await response; const body = await result.json();
  expect(result.status(), `${label}: ${JSON.stringify(body)}`).toBe(200);
  await expect(panel.getByRole("status")).toBeVisible();
  await panel.getByRole("button", { name: "关闭办理面板", exact: true }).click();
  return body;
}

test("issuer registers a private invoice for the correct paid ATG quantity and original currency",async({browser})=>{
  const finance=await browser.newPage(), customer=await browser.newPage(),other=await browser.newPage();
  const manage=`/manage/${fixture.oem_id}`, base=`/api/v1/operators/${fixture.oem_id}`;
  const buyer={email:`invoice-${randomUUID().slice(0,10)}@frontend.test`,password:"Synthet1c-password"};
  const planName="357 ATG";
  const command=async(page:Page,path:string,body:unknown)=>{
    const res=await post(page,path,body);
    expect(res.status(),path).toBe(200);
    return res.json();
  };
  try{
    await login(finance,{email:fixture.owner_email,password:fixture.owner_password},true);
    const store=`/operators/${fixture.oem_id}/atg/`;
    const settings=await get(finance,store+"settings");
    await command(finance,store+"settings",{version:settings.version,currencies:["USD"],tiers:[],methods:[{name:"测试银行",currencies:["USD"],enabled:true,instructions:"测试收款账号"}]});
    await customer.goto("/register");
    const registered=await command(customer,"/auth/registrations",{...buyer,display_name:"发票申请客户"});
    const code=await emailCode(buyer.email,"验证邮箱并完成注册");
    await command(customer,"/auth/verify",{registration_id:registered.registration_id,code});
    await login(customer,buyer);
    const quote=await command(customer,"/me/atg/quote",{quantity:"357",currency:"USD"});
    const order=await command(customer,"/me/atg/orders",{token:quote.token});
    await command(finance,store+"receive",{order_id:order.id,reference:randomUUID(),currency:"USD",amount:"3.57",paid_at:order.created_at});
    await finance.goto(`${manage}/invoices`);
    await finance.getByRole("button", { name: "编辑开票说明", exact: true }).click();
    await submit(finance, "编辑开票说明", `${base}/invoices`, { instructions: "Synthetic invoice handling instructions" });
    await customer.goto("/workspace/invoices");
    await customer.getByRole("button", { name: "申请发票", exact: true }).click();
    const picker = customer.getByRole("combobox", { name: "购买订单", exact: true });
    await picker.click();
    await customer.getByRole("option", { name: new RegExp(planName) }).click();
    await expect(picker).toHaveValue(new RegExp(planName));
    await expect(customer.locator('[data-command-field="lines.0.amount_money"]')).toHaveCount(0);
    const invoice = await submit(customer, "申请发票", "/api/v1/me/invoices", { "details.title": "合成仿真客户", "details.tax_id": "SYNTHETIC-NOT-A-TAX-ID", "details.email": buyer.email });
    await finance.goto(`${manage}/invoices`);
    await control(finance, "搜索记录").fill(invoice.id);
    await finance.getByRole("button", { name: "查询", exact: true }).click();
    await expect(finance.getByRole("button", { name: "文件与下载", exact: true })).toHaveCount(0);
    await finance.getByRole("button", { name: "开具发票", exact: true }).click();
    const png = Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+cWZkAAAAASUVORK5CYII=", "base64");
    await control(finance, "票据文件（PDF/PNG/JPEG，不超过10MiB）").setInputFiles({ name: "synthetic-invoice.png", mimeType: "image/png", buffer: png });
    const uploaded = finance.waitForResponse(r => r.request().method() === "POST" && new URL(r.url()).pathname === `${base}/invoices/${invoice.id}/files`);
    await finance.getByRole("button", { name: "上传文件", exact: true }).click();
    expect((await uploaded).status()).toBe(200);
    await submit(finance, "开具发票", `${base}/invoices/${invoice.id}/register`, { invoice_reference: `SYNTHETIC-${randomUUID()}`, reason: "Local role simulation" });
    await customer.reload();
    await control(customer, "搜索记录").fill(invoice.id);
    await customer.getByRole("button", { name: "查询", exact: true }).click();
    await expect(customer.getByRole("button", { name: "文件与下载", exact: true })).toHaveCount(1);
    await customer.getByRole("button", { name: "文件与下载", exact: true }).click();
    const link = customer.getByRole("link", { name: "授权下载", exact: true });
    await expect(link).toBeVisible();
    const download = customer.waitForEvent("download");
    await link.click();
    expect((await download).suggestedFilename()).toBe("synthetic-invoice.png");
    const privateURL = await link.getAttribute("href");

    await login(other,{email:fixture.customer_email,password:fixture.customer_password});
    expect((await other.request.get(privateURL!)).status()).toBe(404);
  } finally {await Promise.all([finance,customer,other].map(p=>p.close()));}
});
