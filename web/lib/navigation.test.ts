import { describe, expect, it } from "vitest";
import { canReadResource, customerSections, operatorNav, operatorLanding, operatorResourcePath, sectionForResource, staffNotificationPath, visibleOperatorSections } from "./navigation";

describe("task navigation and organization boundaries", () => {
  it("limits supplier quality to platform supplier managers", () => {
    const quality = (kind:string,permissions:string[]) => canReadResource({operator:{kind},permissions},"supplier-quality");
    expect(quality("platform",["providers.read"])).toBe(true);
    expect(quality("platform",["reports.read"])).toBe(false);
    for (const kind of ["channel","oem"]) expect(quality(kind,["*"])).toBe(false);
  });
  it("splits stock, retail and platform work without duplicate entries",()=>{
    const resources = operatorNav.flatMap(section => section.items.map(([resource]) => resource));
    expect(new Set(resources).size).toBe(resources.length);
    expect(resources).toEqual(expect.arrayContaining(["routes","pricing","sales","withdrawals","supplies","orders","marketing"]));
    const visible=(kind:string,resource:string,partner_api=false)=>canReadResource({operator:{kind,partner_api},permissions:["*"]},resource);
    for(const item of ["customers","marketing","sales","orders","procurement"]) {
      expect(visible("platform",item)).toBe(false);
      for (const kind of ["channel","oem"]) expect(visible(kind,item)).toBe(true);
    }
    for (const kind of ["platform","oem"]) expect(visible(kind,"supplies")).toBe(true);
    expect(visible("channel","supplies")).toBe(false);
    expect(visible("channel","partner-keys",true)).toBe(true);
    expect(visible("channel","partner-keys")).toBe(false);
    expect(canReadResource({operator:{kind:"channel",partner_api:true},permissions:["partner-keys.read"]},"partner-keys")).toBe(false);
    expect(operatorResourcePath("channel","exits")).toBe("/manage/channel/takeovers");
    expect(customerSections.map(s => s.id)).toEqual(["overview","keys","models","funds","promotion","account"]);
    expect(sectionForResource(customerSections,"keys")?.items).toEqual([["keys","API Key"]]);
    const paths=customerSections.flatMap(s=>s.items.map(i=>i[0]));
    expect(new Set(paths).size).toBe(15);
    for(const route of ["buy","credit-sources","invoices","activities","notifications","orders"]) expect(sectionForResource(customerSections, route)).toBeDefined();
  });
  it("does not grant a parent workspace any permission to downstream business", () => {
    expect(canReadResource({operator:{kind:"oem"},permissions:["organization.read","operators.read"]}, "customers")).toBe(false);
    expect(visibleOperatorSections({operator:{kind:"oem"},permissions:["operators.read"]})).toHaveLength(1);
  });
  it("keeps platform-only and parent-only tasks out of channel navigation even for owners", () => {
    const channel = {operator:{kind:"channel"},permissions:["*"]};
    for (const route of ["catalog","providers","routes","requests","jobs","payment-assets","operators","branding","domains"]) expect(canReadResource(channel, route)).toBe(false);
    expect(canReadResource(channel,"mail")).toBe(false);
    expect(sectionForResource(operatorNav,"mail")?.id).toBe("settings");
    expect(canReadResource({operator:{kind:"oem"},permissions:["mail.read"]},"mail")).toBe(true);
    expect(canReadResource(channel,"procurement")).toBe(true);
    expect(canReadResource(channel,"pricing")).toBe(true);
  });
  it("points the header bell at the current workspace when that workspace can read notifications", () => {
    const workspaces = [
      { operator: { id: "one", kind: "platform" }, permissions: ["notifications.read"] },
      { operator: { id: "two", kind: "channel" }, permissions: ["payments.read"] },
    ];
    expect(staffNotificationPath(workspaces, "/manage/one/payments")).toBe("/manage/one/notifications");
    expect(staffNotificationPath(workspaces, "/manage/two/payments")).toBeUndefined();
    expect(staffNotificationPath(workspaces, "/models", "two")).toBe("/manage/one/notifications");
  });
  it("lands staff on an authorized task instead of an inaccessible overview", () => {
    expect(operatorLanding({operator:{id:"finance",kind:"oem"},permissions:["payments.read"]})).toBe("/manage/finance/payments");
    expect(sectionForResource(operatorNav,"payments/record")?.id).toBe("inventory");
  });
  it("gives payout staff a direct entry without granting commission rule access", () => {
    const finance = {operator:{id:"finance",kind:"oem"},permissions:["withdrawals.read", "withdrawals.manage"]};
    expect(canReadResource(finance,"commissions")).toBe(false);
    expect(visibleOperatorSections(finance).flatMap(group=>group.items)).toEqual([["withdrawals","佣金提现"]]);
    expect(operatorLanding(finance)).toBe("/manage/finance/withdrawals");
    expect(operatorResourcePath("finance","withdrawals")).toBe("/manage/finance/withdrawals");
    expect(sectionForResource(customerSections,"withdrawals")?.id).toBe("promotion");
  });
});
