import {expect,type Page} from "@playwright/test";
import {readFileSync} from "node:fs";
import {dirname,join} from "node:path";
import {randomUUID} from "node:crypto";
const fixturePath=process.env.TOKENHUB_FRONTEND_ACCEPTANCE_FILE;
export async function login(page: Page, person: { email: string; password: string }, staff = false) {
  await page.goto("/login");
  await page.getByLabel("邮箱", { exact: true }).fill(person.email);
  await page.getByRole("button", { name: "继续", exact: true }).click();
  await page.getByLabel("密码", { exact: true }).fill(person.password);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page).toHaveURL(staff ? /\/manage\// : /\/workspace/);
}
export async function get(page: Page, path: string) {
  const result = await page.request.get("/api/v1" + path);
  expect(result.status(), path).toBe(200);
  return result.json();
}
export async function post(page: Page, path: string, data: unknown, key = randomUUID()) {
  const me = await get(page, "/auth/me");
  return page.request.post("/api/v1" + path, { headers: { "X-CSRF-Token": me.csrf_token, "Idempotency-Key": key, Origin: new URL(page.url()).origin }, data });
}
export async function emailCode(email: string, subject: string) {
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

export const mobileScreen = { viewport: { width: 360, height: 810 }, hasTouch: true };
export const tabletScreen = { viewport: { width: 768, height: 1024 }, hasTouch: true };

export async function noPageOverflow(page: Page) {
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(1);
}
