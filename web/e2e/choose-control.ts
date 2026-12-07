import { expect, type Locator } from "@playwright/test";

// Reference fields are one searchable box. Ordinary selects stay native.
export async function chooseControl(locator: Locator, value: string | { label: string }) {
  await expect(locator).toBeEnabled();
  if (await locator.evaluate(element => element.tagName === "SELECT")) {
    await locator.selectOption(typeof value === "string" ? value : { label: value.label });
    return;
  }
  await locator.fill(typeof value === "string" ? value : value.label);
  if (await locator.getAttribute("data-record-picker-draft") !== null) {
    const listID = await locator.getAttribute("aria-controls");
    const list = locator.page().locator(`[id=${JSON.stringify(listID)}]`);
    const option = typeof value === "string"
      ? list.locator(`[role=option][value=${JSON.stringify(value)}]`)
      : list.getByRole("option", { name: value.label, exact: true });
    await option.click();
  }
}

export async function checkReference(group: Locator, searchLabel: string, value: string) {
  await group.getByRole("searchbox", { name: searchLabel, exact: true }).fill(value);
  await group.getByRole("checkbox").check();
}
