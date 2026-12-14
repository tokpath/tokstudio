import {test,expect} from "@playwright/test";
import {readFileSync} from "node:fs";
import {randomUUID} from "node:crypto";
import {translate} from "../lib/i18n-testing";
import {emailCode,login} from "./acceptance-helpers";

const ready=process.env.TOKENHUB_FRONTEND_ACCEPTANCE_FILE;
const fixture=ready?JSON.parse(readFileSync(ready,"utf8")).personas?.operators:null;
test.skip(!fixture,"Requires the isolated branded channel and mailbox");

test("a channel owns its brand invitation and refreshes a filtered list after registration",async({browser},info)=>{
  test.setTimeout(90000);
  const f=fixture;
  const staff=await browser.newContext({baseURL:f.origin,locale:"zh-CN"});
  const visitor=await browser.newContext({baseURL:f.origin,locale:"zh-CN"});
  try {
    const page=await staff.newPage();
    await login(page,f.other_owner,true);
    await page.goto(`/manage/${f.other_channel_id}/customers`);
    const code=f.other_invite;
    expect(code).toMatch(/^[0-9A-Z]{6}$/);
    await expect(page.getByText(code,{exact:true})).toBeVisible();
    await staff.grantPermissions(["clipboard-read","clipboard-write"]);
    await page.getByRole("button",{name:"复制渠道邀请链接",exact:true}).click();
    await expect.poll(()=>page.evaluate(()=>navigator.clipboard.readText())).toBe(`https://operators.localhost/register?invite=${code}`);
    for (const locale of ["en","ja","ru","zh"] as const) {
      await page.getByTestId("language-selector").selectOption(locale);
      await expect(page.getByRole("heading",{name:translate(locale,"渠道邀请"),exact:true})).toBeVisible();
      await expect(page.getByText(code,{exact:true})).toBeVisible();
    }
    await page.screenshot({path:info.outputPath("channel-invitation-desktop.png"),fullPage:true});
    await page.setViewportSize({width:390,height:844});
    expect(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth)).toBe(true);
    await page.screenshot({path:info.outputPath("channel-invitation-mobile.png"),fullPage:true});
    await page.setViewportSize({width:1365,height:960});
    const email="invite-"+randomUUID().slice(0,12)+"@frontend.test";
    const search=page.getByPlaceholder("搜索姓名、邮箱、客户号或外部用户 ID");
    await search.fill(email);
    const query=async(count:number)=>{
      const result=page.waitForResponse(response=>{
        const url=new URL(response.url());
        return url.pathname===`/api/v1/operators/${f.other_channel_id}/customers`&&url.searchParams.get("q")===email;
      });
      await page.getByRole("button",{name:"查询",exact:true}).click();
      expect((await (await result).json()).items).toHaveLength(count);
    };
    await query(0);
    const signup=await visitor.newPage();
    // The brand contract uses HTTPS, this isolated ingress listens on local HTTP.
    await signup.goto("/register?invite="+code);
    const invite=signup.getByLabel("邀请码（可选）",{exact:true});
    await expect(invite).toHaveValue(code);
    await invite.fill(code.toLowerCase());
    await expect(invite).toHaveValue(code);
    await expect(signup.getByText(/无用户邀请人/)).toBeVisible();
    await expect(signup.getByText(/仿真独立渠道/).first()).toBeVisible();
    await signup.getByLabel("显示名称",{exact:true}).fill("独立渠道客户");
    await signup.getByLabel("邮箱",{exact:true}).fill(email);
    await signup.getByLabel("密码",{exact:true}).fill("Synthet1c-customer");
    await signup.getByRole("button",{name:"确认归属并发送验证码",exact:true}).click();
    await expect(signup.getByText("已发送验证码，请在5分钟内使用",{exact:true})).toBeVisible();
    await signup.getByLabel("邮箱验证码",{exact:true}).fill(await emailCode(email,"验证邮箱并完成注册"));
    const verified=signup.waitForResponse(r=>r.url().endsWith("/api/v1/auth/verify")&&r.request().method()==="POST");
    await signup.getByRole("button",{name:"完成注册",exact:true}).click();
    expect((await verified).status()).toBe(200);
    await query(1);
    await expect(search).toHaveValue(email);
    await expect(page.getByText("独立渠道客户",{exact:true})).toBeVisible();
    await page.screenshot({path:info.outputPath("unchanged-query-refreshed.png"),fullPage:true});
  } finally {await visitor.close();await staff.close()}
});
