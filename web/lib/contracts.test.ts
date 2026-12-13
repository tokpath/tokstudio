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
