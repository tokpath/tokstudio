import { z } from "zod";

export const defaultModelPoolID = "00000000-0000-0000-0000-000000000001";

const PoolRate = z.object({
  component: z.string(), label: z.string().optional(), amount_atg: z.string(), per: z.string(), unit: z.string(),
  workday_windows: z.array(z.object({start:z.string(),end:z.string(),amount_atg:z.string(),multiplier:z.string().optional()})).optional(),
  context_tiers: z.array(z.object({ above_input_tokens: z.number().int().positive(), amount_atg: z.string() })).optional(),
});
const Localized = z.record(z.string(), z.string()).nullish();
export const ModelPoolOptionSchema = z.object({
  group_id: z.string().nullish(),
  names: Localized,
  group_names: Localized,
  group_aliases: z.array(z.string()).nullish(),
  descriptions: Localized,
  id: z.string(), name: z.string(), description: z.string().optional(), multiplier:z.string().optional(), group_name:z.string().optional(), models:z.array(z.string()).optional(), capabilities:z.record(z.string(),z.array(z.string())).optional(),example:z.string().optional(),rates:z.array(PoolRate).optional() });
export const ModelPoolSchema = ModelPoolOptionSchema.extend({
  group_version: z.number().int().nonnegative().optional(),
  review_pool_names: z.array(z.string()).nullish(),
  review_names: z.array(z.string()).nullish(),
  review_descriptions: z.array(z.string()).nullish(),
  version: z.number().int().nonnegative(), forwarding:z.enum(["auto","direct","standard"]).optional(),
  model_count: z.number().int().nonnegative(),
  listing_enabled: z.boolean().optional(),
  listing_version: z.number().int().nonnegative().optional(),
  listing_pending_enabled: z.boolean().optional(),
  listing_effective_at: z.string().nullish(),
  authorization_enabled: z.boolean().optional(),
  authorization_version: z.number().int().nonnegative().optional(),
  authorization_pending_enabled: z.boolean().optional(),
  authorization_effective_at: z.string().nullish(),
});

export const PoolPriceTargetSchema = z.object({
  buyer_id: z.string().nullish(), name: z.string(), multiplier: z.string().optional(), effective_at: z.string().nullish(),
  next_multiplier: z.string().nullish(), next_effective_at: z.string().nullish(),
  authorization_enabled: z.boolean().optional(), authorization_version: z.number().int().nonnegative().optional(),
  authorization_pending_enabled: z.boolean().optional(), authorization_effective_at: z.string().nullish(),
});
export const PoolModelPriceSummarySchema = z.object({
  status: z.enum(["inherited", "override", "promotion", "missing"]),
  components: z.array(PoolRate),
  context_tiered: z.boolean().optional(),
  pending_pool_price: z.object({
    multiplier: z.string(), reason: z.enum(["capabilities", "official"]),
  }).optional(),
});
export const PricingPoolSchema = ModelPoolSchema.extend({
  open_count:z.number().optional(), missing_count:z.number().optional(), override_count:z.number().optional(), following_count:z.number().optional(),
  listed: z.boolean().optional(),
  authorized: z.boolean().optional(),
  has_current_inherited_price: z.boolean().optional(),
  targets: z.array(PoolPriceTargetSchema).nullish(),
});

export type ModelPoolOption = z.infer<typeof ModelPoolOptionSchema>;
export type ModelPool = z.infer<typeof ModelPoolSchema>;
export type PricingPool = z.infer<typeof PricingPoolSchema>;
export type PoolPriceTarget = z.infer<typeof PoolPriceTargetSchema>;
