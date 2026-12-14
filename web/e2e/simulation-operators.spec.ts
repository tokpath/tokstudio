import { fixturePoolID, openFixtureModelPool, openPoolAccess, selectPoolBuyer } from "./public-model-draft";
import { test, expect, type Page, type Locator } from "@playwright/test";
import { readFileSync } from "node:fs";
import { randomUUID } from "node:crypto";

const fixtureFile = process.env.TOKENHUB_FRONTEND_ACCEPTANCE_FILE;
test.skip(!fixtureFile||!JSON.parse(readFileSync(fixtureFile,"utf8")).personas?.operators, "Requires the isolated live application and independent protocol service");
test.use({ actionTimeout: 20_000 });

// Field help carries the same business name; match its form control precisely.
function control(scope: Page | Locator, label: string, exact = false) {
  return scope.locator("input,textarea,select").and(scope.getByLabel(label, { exact }));
}

async function login(page: Page, person: { email: string; password: string }, kind = "staff") {
  await page.goto("/login");
  await control(page, "邮箱", true).fill(person.email);
  await page.getByRole("button", { name: "继续", exact: true }).click();
  await control(page, "密码", true).fill(person.password);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page).toHaveURL(kind === "staff" ? /\/manage\// : /\/workspace/);
}
async function submit(page: Page, label: string, path: string, status = 200) {
  const panel = page.getByRole("dialog").last();
  const confirmation = panel.locator(".th-review input[type=checkbox]");
  if (await confirmation.count()) await confirmation.check();
  const response = page.waitForResponse(r => new URL(r.url()).pathname === path && r.request().method() === "POST");
  await panel.getByRole("button", { name: label, exact: true }).last().click();
  const received = await response, data = await received.json();
  expect(received.status(), JSON.stringify(data)).toBe(status);
  if (status === 200) await expect(panel.getByRole("status")).toBeVisible();
  await panel.getByRole("button", { name: "关闭办理面板", exact: true }).click();
  return data;
}
async function workspaceAPI(page: Page, path: string, options?: { headers: Record<string, string>; data: unknown }) {
  const response = await page.evaluate(async ({ path, options }) => {
    const result = await fetch(path, options && {
      method: "POST",
      headers: { ...options.headers, "Content-Type": "application/json" },
      body: JSON.stringify(options.data),
    });
    return { status: result.status, body: await result.text() };
  }, { path, options });
  return {
    status: () => response.status,
    json: async () => JSON.parse(response.body),
    text: async () => response.body,
  };
}


async function call(page:Page,path:string, data?:unknown, key=randomUUID()){
  const session = await (await workspaceAPI(page, "/api/v1/auth/me")).json();
  return workspaceAPI(page, path, data===undefined?undefined:{headers:{"X-CSRF-Token":session.csrf_token,"Idempotency-Key":key},data});
}
async function expectOK(page:Page,path:string,data?:unknown,key?:ReturnType<typeof randomUUID>){
  const response=await call(page,path,data,key);
  expect(response.status(),path).toBe(200);
  return response.json();
}
async function openSales(page:Page,id:string){
  await page.goto(`/manage/${id}/business-status`);
  const enable=page.getByRole("button",{name:"开启 模型调用",exact:true});
  const pause=page.getByRole("button",{name:"暂停 模型调用",exact:true});
  await expect(enable.or(pause)).toBeVisible();
  if(await enable.isVisible())await enable.click();
  await expect(pause).toBeEnabled();
}
test("a brand supplies its channel, authorizes a pool at the platform price and takes over its assets without double deductions",async({browser},info)=>{
  test.setTimeout(180000);
  const f=JSON.parse(readFileSync(fixtureFile!,"utf8")).personas.operators;
  const accounts=[f.oem_owner,f.channel_owner,f.finance,f.support,f.readonly,f.customer];
  const contexts=await Promise.all(accounts.map(()=>browser.newContext({baseURL:f.origin})));
  const pages=await Promise.all(contexts.map(c=>c.newPage()));
  const [oem,channel,finance,support,readonly,customer]=pages;
  const ob=`/api/v1/operators/${f.oem_id}`,cb=`/api/v1/operators/${f.channel_id}`;
  const inventory=async(page:Page,base:string)=>Number((await expectOK(page,base+"/atg/inventory")).available);
  try{
    await Promise.all(pages.map((p,i)=>login(p,accounts[i],i===5?"customer":"staff")));
    expect((await call(oem,cb+"/customers")).status()).toBe(403);
    expect((await call(channel,`/api/v1/operators/${f.other_channel_id}/customers`)).status()).toBe(403);
    expect((await call(channel,cb+"/operators",{kind:"channel",name:"invalid",legal_name:"invalid"})).status()).toBe(400);
    expect((await call(channel,cb+"/atg/supplies")).status()).toBe(403);
    expect((await call(readonly,ob+"/atg/supplies",{})).status()).toBe(403);
    expect((await call(support,cb+"/atg/receive",{})).status()).toBe(403);
    await expectOK(finance,cb+"/atg/incoming");
    const paid={buyer_id:f.channel_id,received_at:new Date().toISOString(),quantity:"1000",currency:"JPY",amount:"1290",reference:"brand-"+randomUUID()};
    const initial=await inventory(oem,ob),before=await inventory(channel,cb);
    const key=randomUUID();
    const supply=await expectOK(oem,ob+"/atg/supplies",paid,key);
    expect((await expectOK(oem,ob+"/atg/supplies",paid,key)).id).toBe(supply.id);
    expect(await inventory(oem,ob)).toBe(initial-1000);
    expect(await inventory(channel,cb)).toBe(before+1000);
    expect((await expectOK(finance,cb+"/atg/incoming")).items.some((s:{id:string})=>s.id===supply.id)).toBe(true);
    const start=Number((await expectOK(customer,"/api/v1/me/credits")).customer_atg.available);
    await channel.goto(`/manage/${f.channel_id}/gifts`);
    await channel.getByRole("button",{name:"发放 ATG",exact:true}).click();
    const grant=channel.getByRole("dialog",{name:"发放 ATG"});
    await grant.getByRole("combobox",{name:"客户"}).fill(f.customer.email);
    await channel.getByRole("option").filter({hasText:f.customer.email}).click();
    await control(grant,"发放数量").fill("50");
    await control(grant,"原因").fill("customer onboarding");
    await grant.getByRole("button",{name:"核对发放信息"}).click();
    await expect(grant.getByText("客户到账",{exact:true})).toBeVisible();
    await expect(grant.getByText("本方库存",{exact:true})).toBeVisible();
    await expect(grant.getByLabel("50 ATG",{exact:true})).toHaveCount(2);
    await expect(grant.getByLabel((before+950)+" ATG",{exact:true})).toBeVisible();
    await grant.screenshot({path:info.outputPath("gift-review.png")});
    const posting=channel.waitForResponse(r=>r.url().endsWith(cb+"/atg/gifts")&&r.request().method()==="POST");
    await grant.getByRole("button",{name:"确认发放"}).click();
    const posted=await posting;
    expect(posted.status()).toBe(200);
    expect(posted.request().postDataJSON()).toMatchObject({kind:"gift",customer_id:f.customer.id,reason:"customer onboarding",quantity:"50"});
    await expect(grant).not.toBeVisible();
    await expect(channel.getByText("customer onboarding",{exact:true})).toBeVisible();
    const filter=channel.getByRole("combobox",{name:"客户"});
    await filter.fill(f.customer.email);
    await channel.getByRole("option").filter({hasText:f.customer.email}).click();
    await expect.poll(()=>new URL(channel.url()).searchParams.get("customer")).toBe(f.customer.id);
    expect(decodeURIComponent(channel.url())).not.toContain(f.customer.email);
    await channel.reload();
    await expect(channel.getByText("customer onboarding",{exact:true})).toBeVisible();
    expect(await inventory(channel,cb)).toBe(before+950);
    const stock=await inventory(oem,ob);
    await oem.goto(`/manage/${f.oem_id}/pricing`);
    const pool=await openFixtureModelPool(oem);
    await expect(pool.getByRole("button",{name:"设置价格倍率"})).toHaveCount(0);
    const permissions=await openPoolAccess(oem,pool,"authorization");
    await selectPoolBuyer(oem,permissions,ob,f.channel_id);
    await submit(oem,"授权选中下级",ob+"/pricing");
    await channel.goto(`/manage/${f.channel_id}/pricing`);
    const managed=await openFixtureModelPool(channel);
    await openPoolAccess(channel,managed,"listing");
    await submit(channel,"上架模型池",cb+"/model-pools/"+fixturePoolID+"/listing");
    await openSales(oem,f.oem_id);
    await openSales(channel,f.channel_id);
    await customer.goto("/workspace/keys");
    await customer.getByRole("button",{name:"创建 Key",exact:true}).first().click();
    await customer.getByLabel("名称",{exact:true}).fill("接管前的 Key");
    const response=customer.waitForResponse(r=>r.url().endsWith("/me/keys")&&r.request().method()==="POST");
    await customer.getByRole("button",{name:"创建 Key",exact:true}).last().click();
    const created=await response;
    expect(created.status()).toBe(200);
    const apiKey=await created.json();
    const invoke=async()=> {
      const r=await workspaceAPI(customer,"/v1/chat/completions",{headers:{Authorization:"Bearer "+apiKey.secret,"Idempotency-Key":randomUUID()},data:{model:f.model_id,messages:[{role:"user",content:"Reply OK"}],max_completion_tokens:20}});
      expect(r.status()).toBe(200);
    };
    await invoke();
    expect(await inventory(channel,cb)).toBe(before+950);
    const balance=await expectOK(customer,"/api/v1/me/credits");
    expect(Number(balance.customer_atg.available)).toBeCloseTo(start+50-0.017,6);
    await oem.goto(`/manage/${f.oem_id}/takeovers`);
    await oem.getByRole("button",{name:"接管渠道",exact:true}).first().click();
    const panel=oem.getByRole("dialog").last();
    await panel.getByRole("combobox",{name:/^直属渠道/}).selectOption(f.channel_id);
    await panel.getByRole("checkbox").check();
    const pending=oem.waitForResponse(r=>r.url().endsWith(ob+"/takeovers")&&r.request().method()==="POST");
    await panel.getByRole("button",{name:"开始准备",exact:true}).click();
    const request=await pending;
    expect(request.status()).toBe(200);
    const prepared=await request.json();
    await expect(oem.getByRole("button",{name:"确认接管",exact:true})).toBeVisible({timeout:15000});
    const reviewed=(await expectOK(oem,ob+"/takeovers")).items.find((v:{id:string})=>v.id===prepared.id);
    expect(reviewed.snapshot.customers[f.customer.id]).toBeGreaterThan(0);
    await oem.screenshot({path:info.outputPath("takeover.png"),fullPage:true});
    await oem.getByRole("button",{name:"确认接管",exact:true}).click();
    await panel.getByRole("checkbox").check();
    const result=oem.waitForResponse(r=>r.url().endsWith(`${ob}/takeovers/${prepared.id}/execute`)&&r.request().method()==="POST");
    await panel.getByRole("button",{name:"确认提交",exact:true}).click();
    expect((await result).status()).toBe(200);
    await customer.reload();
    expect((await expectOK(customer,"/api/v1/auth/me")).operator.id).toBe(f.oem_id);
    expect((await expectOK(customer,"/api/v1/me/credits")).customer_atg.available).toBe(balance.customer_atg.available);
    expect(await inventory(oem,ob)).toBe(stock+before+950);
    await invoke();
    expect(Number((await expectOK(customer,"/api/v1/me/credits")).customer_atg.available)).toBeCloseTo(start+50-0.034,6);
  } finally {await Promise.all(contexts.map(c=>c.close()))}
});
