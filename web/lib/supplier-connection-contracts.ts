import { z } from "zod";

export const SupplierConnectionSchema = z.object({
  id: z.string(),
  name: z.string(),
  base_url: z.string().nullish(),
  adapter: z.string().nullish(),
  discovery_status: z.string().nullish(),
  credential_id: z.string().optional(),
  legacy: z.boolean().optional(),
  version: z.number(),
  credential_version: z.number(),
  enabled: z.boolean(),
});
export const SupplierConnectionListSchema = z.object({ items: z.array(SupplierConnectionSchema) });
export const SupplierConnectionModelSchema = z.object({
  id: z.string(),
  model: z.string(),
  source_model: z.string().nullish(),
  public_model_id: z.string().nullish(),
  source: z.string().optional(),
  adapter: z.string().optional(),
  capability_source: z.string().optional(),
  context_length: z.number().optional(),
  input_token_limit: z.number().optional(),
  output_token_limit: z.number().optional(),
  input_modalities: z.array(z.string()).nullish(),
  output_modalities: z.array(z.string()).nullish(),
  reference_provider: z.string().nullish(),
  reference_model: z.string().nullish(),
  capabilities: z.array(z.object({ operation: z.string(), streaming: z.boolean().optional() })).nullish(),
  verifications: z.array(z.object({
    operation: z.string(),
    status: z.string(),
    code: z.string().optional(),
    checked_at: z.string(),
  })).nullish(),
  verification_code: z.string().nullish(),
  verification_status: z.string().nullish(),
  verified_operation: z.string().nullish(),
});
export const SupplierConnectionInventorySchema = z.object({
  connection: SupplierConnectionSchema,
  items: z.array(SupplierConnectionModelSchema),
  discovery_status: z.string().nullish(),
});

export const SupplierConnectionDeletePreviewSchema = z.object({
  connection_id: z.string().min(1),
  name: z.string(),
  credential_version: z.number().int().nonnegative(),
  confirmation_token: z.string().min(1),
  supplier_model_count: z.number().int().nonnegative(),
  route_count: z.number().int().nonnegative(),
  directory_model_count: z.number().int().nonnegative(),
  pending_request_count: z.number().int().nonnegative(),
  public_model_count: z.number().int().nonnegative(),
  public_models: z.array(z.object({
    id: z.string().min(1),
    call_name: z.string(),
    pool_names: z.record(z.string(),z.string()).nullish(), pool_name: z.string(),
    remaining_routes: z.number().int().nonnegative(),
    remaining_enabled_routes: z.number().int().nonnegative(),
  })),
});
export const SupplierConnectionDeleteResultSchema = z.object({
  id: z.string().min(1),
  status: z.literal("deleted"),
});
