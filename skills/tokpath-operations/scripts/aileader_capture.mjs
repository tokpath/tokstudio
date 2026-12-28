#!/usr/bin/env node
// Read only the signed-in price page. A fresh browser context is discarded on
// exit. Do not import sessions, cookies or storage from another browser.
import { createRequire } from "node:module";
import { writeFile } from "node:fs/promises";
import { createInterface } from "node:readline/promises";
import { pathToFileURL } from "node:url";

export async function capturePrices(page) {
  function labels() {
    return Array.from(document.querySelectorAll("button[aria-pressed]"), el => ({
      label: el.innerText.trim().replace(/\s+/g, " "),
      active: el.getAttribute("aria-pressed") === "true",
    }));
  }
  async function choose(option) {
    if (!option.active) await page.getByRole("button", { name: option.label, exact: true }).click();
  }
  const groups = (await page.evaluate(labels)).filter(x => / \d+ 个分组$/.test(x.label));
  if (!groups.length) throw new Error("未找到中文价目分组");
  const rows = [];
  for (const group of groups) {
    const [, family, count] = group.label.match(/^(.+) (\d+) 个分组$/);
    await choose(group);
    const pools = (await page.evaluate(labels)).filter(x => x.label.includes("个模型"));
    if (pools.length !== Number(count)) throw new Error("分组数不符 " + family);
    for (const entry of pools) {
      const current = (await page.evaluate(labels)).find(x => x.label === entry.label);
      if (!current) throw new Error("价目已变化，请重新读取");
      await choose(current);
      const result = await page.evaluate(() => {
        const title = document.querySelector("h3");
        const grid = Array.from(document.querySelectorAll("table")).find(t => t.innerText.includes("模型 ID"));
        if (!title || !grid) return null;
        return {
          pool: title.innerText.trim(),
          notes: title.parentElement.parentElement.innerText,
          table: Array.from(grid.rows, r => Array.from(r.cells, c => c.innerText.trim())),
        };
      });
      if (!result || !entry.label.startsWith(result.pool + " ")) throw new Error("模型池和价目不一致");
      const summary = entry.label.slice(result.pool.length + 1).split(" · ")[0];
      rows.push({family, summary, ...result});
    }
  }
  return {families: groups.map(g => g.label), rows};
}

async function main() {
  const path = process.argv[2];
  if (!path) throw new Error("请指定未使用的快照路径");
  const {chromium} = createRequire(new URL("../../../web/package.json", import.meta.url))("playwright");
  const browser = await chromium.launch({headless: false, channel: process.env.PLAYWRIGHT_BROWSER_CHANNEL || undefined});
  try {
    const page = await browser.newPage({locale:"zh-CN", viewport:{width:1600,height:980}});
    await page.goto("https://aileader.work/available-channels");
    const input = createInterface({input: process.stdin, output:process.stdout});
    try {
      await input.question("请自行登录并打开中文模型价格页。价目加载完成后按回车。");
    } finally {
      input.close();
    }
    const url = new URL(page.url());
    if (url.origin !== "https://aileader.work" || url.pathname.replace(/\/$/,"") !== "/available-channels") throw new Error("页面不匹配");
    const snapshot = await capturePrices(page);
    await writeFile(path, JSON.stringify(snapshot), {flag:"wx",mode:0o600});
    console.log("已读取",snapshot.families.length,"个分组，", snapshot.rows.length,"个池。请继续做完整性检查。");
  } finally {
    await browser.close();
  }
}
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  main().catch(e=>{console.error(e.message);process.exitCode=1;});
}
