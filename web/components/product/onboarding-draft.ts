import { z } from "zod";
import { Connection } from "./onboarding-types";
const priceMap = z.record(z.string(), z.string());
const Edit = z.object({
  public_model_id: z.string().optional(),
  reference_provider: z.string().optional(),
  reference_model: z.string().optional(),
  operations: z.array(z.string()).optional(),
  update_existing: z.boolean().optional(),
  overrides: priceMap.optional(),
  buyerPrices: z.record(z.string(), priceMap).optional(),
});
const Draft = z.object({
  connection: Connection.optional(),
  selected: z.array(z.string()),
  edits: z.record(z.string(), Edit),
  policy: z.object({
    retail: z.string(),
    list: z.boolean(),
    date: z.string(),
    buyers: z.array(z.object({ value: z.string(), label: z.string(), multiplier: z.string() })),
  }),
});
export type Draft = z.infer<typeof Draft>;
export function restoreDraft(key: string): Draft | undefined {
  try {
    const data = Draft.safeParse(JSON.parse(window.localStorage.getItem(key) || "null"));
    return data.success ? data.data : undefined;
  } catch {
    return undefined;
  }
}
export function saveDraft(key: string, draft: Draft) {
  try {
    if (draft.connection) window.localStorage.setItem(key, JSON.stringify(draft));
    else window.localStorage.removeItem(key);
  } catch {
    /* Browser storage can be disabled. The current form remains usable. */
  }
}
