import { expect, test } from "@playwright/test";
import { readFileSync } from "node:fs";
import { randomUUID } from "node:crypto";

const fixturePath = process.env.TOKENHUB_FRONTEND_ACCEPTANCE_FILE;
test.skip(!fixturePath, "Requires the isolated employee console and operations service");
test("owner grants, edits and retires a single-space tool through the staff console", async ({
  page,
  playwright,
  baseURL,
}) => {
  test.setTimeout(100_000);
  const fixture = JSON.parse(readFileSync(fixturePath!, "utf8"));
  const space = fixture.operator_id;
  const name = "Test console " + randomUUID().slice(0, 6);
  const client = await playwright.request.newContext({ baseURL });
  async function call(token: string, method: string, status = 200) {
    const reply = await client.post("/api/admin/v1", {
      headers: { Authorization: "Bearer " + token },
      data: { method, params: {} },
    });
    expect(reply.status()).toBe(status);
    return (await reply.json()).result;
  }
  await page.goto("/login");
  await page.getByLabel("邮箱", { exact: true }).fill(fixture.owner_email);
  await page.getByRole("button", { name: "继续", exact: true }).click();
  await page.getByLabel("密码", { exact: true }).fill(fixture.owner_password);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await page.waitForURL(/\/manage\//);
  await page.goto(`/manage/${space}/operation-keys`);
  const panel = page.getByRole("dialog").last();
  const row = page.getByRole("row").filter({ hasText: name });
  const button = (label: string) => panel.getByRole("button", { name: label, exact: true });
  const oneTime = async () => {
    await expect(panel.getByText("管理密钥只显示一次，请立即保存到服务端。")).toBeVisible();
    const output = panel.locator("code").filter({ hasText: /^tho_[a-zA-Z0-9_-]{48}$/ });
    await expect(output).toHaveCount(1);
    const value = (await output.textContent())!;
    await button("关闭").click();
    await expect.poll(async () => (await page.locator("body").innerText()).includes(value)).toBe(false);
    return value;
  };
  async function detail() {
    await row.getByRole("button", { name: "查看详情" }).click();
    await expect(panel.getByText(/签发人/)).toBeVisible();
  }
  async function confirm(label: string) {
    await detail();
    await button(label).click();
    await button(label).click();
    if (label !== "轮换") {
      await expect(panel.getByText("操作已完成", { exact: true })).toBeVisible();
      await button("关闭").click();
    }
  }
  await page.getByRole("button", { name: "签发运营 Key", exact: true }).click();
  await panel.getByLabel("工具名称").fill(name);
  await panel.getByLabel("搜索操作").fill("pool.");
  const controls = panel.locator(".th-permission-footer");
  await expect.poll(() => controls.evaluate((el) => Math.abs(innerHeight - el.getBoundingClientRect().bottom))).toBeLessThanOrEqual(1);
  await panel.getByRole("checkbox", { name: /pool\.updateDescriptions/ }).focus();
  await expect.poll(() => panel.evaluate((el) =>
    document.activeElement!.getBoundingClientRect().bottom <= el.querySelector(".th-permission-footer")!.getBoundingClientRect().top,
  )).toBe(true);
  await panel.getByLabel("搜索操作").fill("source.list");
  await panel.getByRole("checkbox", { name: /source\.list/ }).check();
  await button("保存").click();
  const first = await oneTime();
  expect((await call(first, "system.info")).operator.id).toBe(space);
  expect((await call(first, "system.methods")).items.map((m: { method: string }) => m.method).sort()).toEqual([
    "source.list",
    "system.describe",
    "system.info",
    "system.methods",
  ]);
  await call(first, "source.list");
  await detail();
  await button("编辑权限").click();
  await panel.getByLabel("搜索操作").fill("source.list");
  await panel.getByRole("checkbox", { name: /source\.list/ }).uncheck();
  await button("保存").click();
  await expect(panel.getByText("操作已完成", { exact: true })).toBeVisible();
  await button("关闭").click();
  await call(first, "source.list", 403);
  await confirm("停用");
  await call(first, "system.info", 401);
  await confirm("恢复");
  await call(first, "system.info");
  await confirm("轮换");
  const rotated = await oneTime();
  await call(first, "system.info", 401);
  await call(rotated, "system.info");
  await call(rotated, "source.list", 403);
  await confirm("撤销");
  await call(rotated, "system.info", 401);
  await detail();
  await expect(button("恢复")).toHaveCount(0);
  await expect(button("轮换")).toHaveCount(0);
  await expect(panel.getByText("已撤销", { exact: true }).first()).toBeVisible();
  await expect(panel.getByRole("button", { name: /平台运营 API · 编辑/ })).toBeVisible();
  await panel.getByRole("button", { name: /平台运营 API · 编辑/ }).click();
  await expect(panel.getByText(/移除权限.*1/)).toBeVisible();
  await client.dispose();
});
