import {test,expect,type Page} from "@playwright/test";
import {readFileSync} from "node:fs";
import {randomUUID} from "node:crypto";
import {login,post,get,emailCode,mobileScreen,tabletScreen,noPageOverflow} from "./acceptance-helpers";

const file=process.env.TOKENHUB_FRONTEND_ACCEPTANCE_FILE;
test.skip(!file,"Requires the isolated application, local email inbox and PostgreSQL");

async function apply(page:Page,path:string,body:unknown){
  const response=await post(page,path,body);
  const data=await response.json();
  expect(response.status(),path+" "+data.code+" "+data.message).toBe(200);
  return data;
}

test("a paid order qualifies the promoter, a gift does not. An unpaid checkout restores its slot, and payment credits commission once",async({browser},info)=>{
  test.setTimeout(120000);
  const f=JSON.parse(readFileSync(file!,"utf8"));
  const staff=await browser.newPage(tabletScreen),promoter=await browser.newPage(mobileScreen),buyer=await browser.newPage(mobileScreen);
  for(const p of [staff,promoter,buyer])p.setDefaultTimeout(12000);
  const atg="/me/atg/",store=`/operators/${f.oem_id}/atg/`;
  try{
    await login(staff,{email:f.owner_email,password:f.owner_password},true);
    await login(promoter,{email:f.customer_email,password:f.customer_password});
    const settings=await get(staff,store+"settings");
    await apply(staff,store+"settings",{version:settings.version,tiers:[],currencies:["USD"],methods:[{name:"测试银行",provider:"offline",currencies:["USD"],enabled:true,instructions:"合成收款账户"}],withdrawal_minimum:"0"});
    await staff.goto(`/manage/${f.oem_id}/marketing`);
    for(const [name,value] of Object.entries({threshold:"50",direct:"10",indirect:"1",inviter:"1",invitee:"60",cross:"0"})){
      await staff.locator(`input[name="${name}"]`).fill(value);
    }
    await staff.getByLabel("变更说明").fill("验证购买达标与邀请奖励");
    const updated=staff.waitForResponse(r=>r.url().endsWith(store+"policy")&&r.request().method()==="POST");
    await staff.getByRole("button",{name:"保存设置"}).click();
    const policy=await updated;
    expect(policy.status(),(await policy.text())+" "+policy.request().postData()).toBe(200);
    const purchase=async(page:Page,campaign_id="")=>{
      const quote=await apply(page,atg+"quote",{quantity:"100",currency:"USD",campaign_id});
      return apply(page,atg+"orders",{token:quote.token});
    };
    const receive=async(o:{id:string,amount:string})=>{
      const body={order_id:o.id,reference:randomUUID(),currency:"USD",amount:o.amount,paid_at:o.created_at};
      for(let i=0;i<2;i++){
        const receipt=await apply(staff,store+"receive",body);
        expect(receipt.order.status).toBe("completed");
      }
    };
    await receive(await purchase(promoter));
    const ref=await get(promoter,"/me/referrals");
    expect(ref.qualified).toBe(true);
    await promoter.goto("/workspace/activities");
    await promoter.getByRole("button",{name:"创建活动"}).click();
    const dialog=promoter.getByRole("dialog");
    const name="推广-"+randomUUID().slice(0,8);
    await dialog.getByLabel("活动名称").fill(name);
    await dialog.getByLabel(/^让利比例/).fill("2");
    await dialog.getByLabel("每人上限").fill("1");
    const published=promoter.waitForResponse(r=>r.url().endsWith(atg+"campaigns")&&r.request().method()==="POST");
    await dialog.getByRole("button",{name:"保存活动"}).click();
    const campaign=await (await published).json();
    expect(campaign).toMatchObject({name,per_customer:1,concession:"0.02"});
    const email=`invited-${randomUUID().slice(0,10)}@frontend.test`;
    const stock=async()=>Number((await get(staff,store+"inventory")).available);
    const before=await stock();
    const person={email,password:"Synthet1c-password"};
    await buyer.goto(`/register?invite=${ref.invite_code}`);
    const registration=await apply(buyer,"/auth/registrations",{...person,display_name:"新受邀客户",invite_code:ref.invite_code});
    const code=await emailCode(email,"验证邮箱并完成注册");
    await apply(buyer,"/auth/verify",{registration_id:registration.registration_id,code});
    await login(buyer,person);
    // A qualified KOL receives purchase commission, never the ordinary inviter gift.
    expect(before-await stock()).toBeCloseTo(60,7);
    expect((await get(buyer,"/me/credits")).customer_atg.ordinary_remaining).toBe("60");
    expect(await get(buyer,"/me/referrals")).toMatchObject({qualified:false,paid_atg:"0"});
    const offered=async()=>(await get(buyer,atg+"terms")).offers.some((c:{id:string})=>c.id===campaign.id);
    expect(await offered()).toBe(true);
    const abandoned=await purchase(buyer,campaign.id);
    expect(await offered()).toBe(false);
    await apply(buyer,atg+"orders/"+abandoned.id+"/close",{});
    expect(await offered()).toBe(true);
    const order=await purchase(buyer,campaign.id);
    expect(order.amount).toBe("0.98");
    expect(await get(buyer,"/me/referrals")).toMatchObject({qualified:false,paid_atg:"0"});
    await receive(order);
    expect(await offered()).toBe(false);
    expect(await get(buyer,"/me/referrals")).toMatchObject({qualified:true,paid_atg:"98"});
    expect(before-await stock()).toBeCloseTo(60+100+7.84,7);
    await promoter.goto("/workspace/commissions");
    await expect(promoter.getByLabel("7.84 ATG",{exact:true}).first()).toBeVisible();
    await noPageOverflow(promoter);
    await promoter.screenshot({path:info.outputPath("commission.png"),fullPage:true});
    const balance=async()=>Number((await get(promoter,"/me/credits")).commission_atg.available);
    const initial=await balance();
    await promoter.goto("/workspace/withdrawals");
    await promoter.getByRole("button",{name:"转入调用余额",exact:true}).click();
    await promoter.getByLabel(/^佣金数量/).fill("1");
    await promoter.getByRole("button",{name:"核对数量"}).click();
    await promoter.getByRole("button",{name:"确认转入"}).click();
    await expect.poll(balance).toBeCloseTo(initial-1,7);
    expect(before-await stock()).toBeCloseTo(167.84,7);
    const destination="synthetic destination "+randomUUID();
    await promoter.getByRole("button",{name:"佣金提现",exact:true}).click();
    await promoter.getByLabel(/^佣金数量/).fill("5");
    await promoter.getByLabel(/^收款信息/).fill(destination);
    await promoter.getByRole("button",{name:"查看报价"}).click();
    const pending=promoter.waitForResponse(r=>r.request().method()==="POST"&&r.url().endsWith("/me/atg/payouts"));
    await noPageOverflow(promoter);
    await promoter.getByRole("button",{name:"确认提现"}).tap();
    const withdrawal=await (await pending).json();
    expect(withdrawal).toMatchObject({amount:"0.05",currency:"USD",status:"pending"});
    expect(JSON.stringify(withdrawal)).not.toContain(destination);
    expect(await balance()).toBeCloseTo(initial-6,7);
    await staff.goto(`/manage/${f.oem_id}/withdrawals`);
    await staff.getByRole("button",{name:"办理",exact:true}).first().click();
    const drawer=staff.getByRole("dialog").last();
    await expect(drawer.getByText(destination)).toBeVisible();
    await noPageOverflow(staff);
    await drawer.locator('input[name="note"]').fill("paid-"+randomUUID());
    const payment=staff.waitForResponse(r=>r.request().method()==="POST"&&r.url().endsWith(store+"payouts"));
    await drawer.getByRole("button",{name:"确认已付款"}).click();
    expect(await (await payment).json()).toMatchObject({id:withdrawal.id,status:"paid"});
    expect(await balance()).toBeCloseTo(initial-6,7);
    expect((await get(promoter,"/me/credits")).commission_atg.held).toBe("0");
    expect(before-await stock()).toBeCloseTo(167.84,7);
  }finally{
    await Promise.all([staff.close(),promoter.close(),buyer.close()]);
  }
});
