import {test,expect} from "@playwright/test";
import {readFileSync} from "node:fs";
import {createHash} from "node:crypto";
import {translate} from "../lib/i18n-testing";
const ready=process.env.TOKENHUB_FRONTEND_ACCEPTANCE_FILE;
test.skip(!ready,"Requires the isolated reports fixture and PostgreSQL");
test("operator reviews sales then exports the same period as a private CSV",async({page},info)=>{
  test.setTimeout(90000); page.setDefaultTimeout(15000);
  const f=JSON.parse(readFileSync(ready!,"utf8"));
  await page.goto("/login");await page.getByLabel("邮箱",{exact:true}).fill(f.owner_email);
  await page.getByRole("button", { name: "继续", exact: true }).click();
  await page.getByLabel("密码",{exact:true}).fill(f.owner_password);await page.getByRole("button",{name:"登录",exact:true}).click();await page.waitForURL(/\/manage\//);
  await page.goto(`/manage/${f.operator_id}/reports`);
  await expect(page.getByRole("heading",{name:"下级经营情况",exact:true})).toBeVisible();
  await expect(page.getByText("对下级供货",{exact:true})).toBeVisible();
  await expect(page.getByRole("row").filter({hasText:"TokPath"}).first()).toBeVisible();
  await page.getByRole("button",{name:"近7天",exact:true}).click();
  await page.screenshot({path:info.outputPath("reports-desktop.png"),fullPage:true});
  const reportExport=page.getByRole("link",{name:"导出本期数据",exact:true});const target=new URL(await reportExport.getAttribute("href")||"",page.url());
  const preview=page.waitForResponse(r=>r.request().method()==="POST"&&r.url().endsWith("/exports/preview"));
  await reportExport.click();
  const measured=await preview;
  expect(measured.status()).toBe(200);
  const counts=await measured.json();
  expect(counts.can_export).toBe(true);
  await expect(page.getByText("预计 CSV 数据行",{exact:false}).last()).toContainText(String(counts.row_count));
  await expect(page.getByRole("combobox",{name:"导出内容",exact:true})).toHaveValue("financial");
  await expect(page.getByText("限定主体编号",{exact:false})).toHaveCount(0);
  const submitted=page.waitForResponse(r=>r.request().method()==="POST"&&r.url().endsWith("/exports"));await page.getByRole("button",{name:"生成 CSV",exact:true}).click();
  const result=await submitted;expect(result.status()).toBe(200);const exportResult=await result.json();const body=result.request().postDataJSON();expect(measured.request().postDataJSON()).toEqual(body);expect(body).toEqual({kind:"financial",from:target.searchParams.get("from"),to:target.searchParams.get("to")});
  const download=page.getByRole("link",{name:"下载 CSV",exact:true}).and(page.locator(`[href="/api/v1/operators/${f.operator_id}/exports/${exportResult.id}/download"]`));await expect(download).toBeVisible({timeout:15_000});
  const event=page.waitForEvent("download");await download.click();const file=await event;const path=info.outputPath("financial.csv");await file.saveAs(path);const csv=readFileSync(path,"utf8");
  const history = await page.request.get(`/api/v1/operators/${f.operator_id}/exports`);
  expect(history.status()).toBe(200);
  const task = (await history.json()).items.find((row:{id:string}) => row.id === exportResult.id);
  const bytes = readFileSync(path);
  expect(task.values.locale).toBe("zh");
  expect(task.values.sha256).toBe(createHash("sha256").update(bytes).digest("hex"));
  // Only this fixture's values are single-line. Embedded CSV newlines are
  // checked separately by the backend parser-based tests.
  expect(csv.trimEnd().split(/\r?\n/).length-1).toBe(counts.row_count);
  await expect(download.locator("xpath=ancestor::tr/td[3]")).toHaveText(String(counts.row_count),{useInnerText:true});
  const desktop=page.viewportSize()!;
  await page.setViewportSize({width:810,height:914});
  const visibleRow=download.locator("xpath=ancestor::tr");
  await expect(visibleRow.locator("td:nth-child(2) time").first()).toBeVisible();
  // The range may wrap between dates. Neither a date nor a status pill should split.
  for(const token of await visibleRow.locator("td:nth-child(2) time,td:nth-child(4) div > span").all()){
    expect(await token.evaluate(el=>{const r=document.createRange();r.selectNodeContents(el);return r.getClientRects().length})).toBe(1);
  }
  await page.setViewportSize(desktop);
  expect(csv).toContain(`TokPath,${f.oem_id},售出,`);expect(csv).toContain(",供货收款,");expect(csv).toContain(",调用净扣费,");expect(csv).toContain("原币明细,");expect(csv).not.toContain("毛利");expect(file.suggestedFilename()).toMatch(/\.csv$/);
  await page.screenshot({path:info.outputPath("exports-desktop.png"),fullPage:true});
  const byOperator = page.waitForResponse(r=>r.url().endsWith("/exports/preview") && r.request().postDataJSON().kind==="requests");
  await page.getByRole("combobox",{name:"导出内容",exact:true}).selectOption("requests");
  expect((await (await byOperator).json()).request_scope).toBe("platform");
  const byOEM = page.waitForResponse(r=>r.url().endsWith("/exports/preview") && r.request().postDataJSON().filter?.subject_id===f.oem_id);
  await page.getByRole("combobox",{name:"调用所属经营方"}).selectOption(f.oem_id);
  expect((await (await byOEM).json()).request_scope).toBe("subject");
  await page.screenshot({path:info.outputPath("exports-operator.png"),fullPage:true});
  await page.setViewportSize({width:390,height:844});await expect(download).toBeVisible();await page.screenshot({path:info.outputPath("exports-mobile.png"),fullPage:true});
  expect(await page.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth)).toBe(true);
  await page.goto(`/manage/${f.operator_id}/reports`);await expect(page.getByRole("heading",{name:"下级经营情况",exact:true})).toBeVisible();await page.screenshot({path:info.outputPath("reports-mobile.png"),fullPage:true});
  expect(await page.evaluate(()=>document.documentElement.scrollWidth<=window.innerWidth)).toBe(true);
  for (const locale of ["en","ja","ru","ms","hi","th","zh"] as const) {
    await page.getByTestId("language-selector").selectOption(locale);
    await expect(page.getByRole("heading",{name:translate(locale,"经营报表"),exact:true})).toBeVisible();
    const original=await page.request.get(`/api/v1/operators/${f.operator_id}/exports/${exportResult.id}/download`);
    expect(original.status()).toBe(200);
    expect((await original.body()).equals(bytes),locale).toBe(true);
    const layout=await page.evaluate(()=>({width:document.documentElement.scrollWidth, screen:window.innerWidth, elements:Array.from(document.querySelectorAll("main *")).filter(el=>el.getBoundingClientRect().right>window.innerWidth).slice(0,10).map(el=>el.tagName+"."+el.className+" "+el.textContent?.slice(0,22))}));
    expect(layout.width,locale+JSON.stringify(layout.elements)).toBeLessThanOrEqual(layout.screen);
  }
});
