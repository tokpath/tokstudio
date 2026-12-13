import { expect,it } from "vitest";
import { defaultMonetary,PublicContextSchema } from "./contracts";

it("fills in missing settlement settings on earlier public context responses", () => {
  const context = {
    brand: { id: "brand-1", name: "Test Brand", api_base_url: "https://brand.example.test/v1", theme: {} },
    operator: { id: "operator-1", name: "Test Operator", kind: "platform", brand_id: "brand-1" },
    theme: {},
    availability: [],
    payment_methods: [],
  };

  expect(PublicContextSchema.parse(context).monetary).toEqual(defaultMonetary);
  const invalidMonetary = { ...defaultMonetary, atg_per_unit: "invalid" };
  expect(PublicContextSchema.safeParse({ ...context, monetary: invalidMonetary }).success).toBe(false);
});

it("requires a merchant and resolved theme only on retail hosts", () => {
  const common = {
    brand: { id: "platform", name: "Platform", api_base_url: "https://inner.example.test/v1", theme: {} },
    monetary: defaultMonetary,
    availability: [],
    google_sign_in: false,
  };
  expect(PublicContextSchema.parse({ ...common, internal: true }).internal).toBe(true);
  expect(PublicContextSchema.safeParse(common).success).toBe(false);
  expect(PublicContextSchema.safeParse({ ...common, internal: false, theme: {} }).success).toBe(false);
  const operator = { id: "oem", name: "OEM", kind: "oem", brand_id: "platform" };
  expect(PublicContextSchema.safeParse({ ...common, operator }).success).toBe(false);
  expect(PublicContextSchema.safeParse({ ...common, operator, theme: {}, internal: false }).success).toBe(true);
});
