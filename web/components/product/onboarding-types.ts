import { z } from "zod";

export const adapters = ["openai", "anthropic", "gemini", "elevenlabs", "openrouter"] as const;
export const modelOperations = [
  "chat",
  "responses",
  "messages",
  "embedding",
  "image_generation",
  "image_edit",
  "speech",
  "transcription",
  "video_generation",
] as const;

export const Connection = z.object({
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
export type Connection = z.infer<typeof Connection>;
export const ConnectionList = z.object({ items: z.array(Connection) });
export const SourceModel = z.object({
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
  verifications: z
    .array(
      z.object({
        operation: z.string(),
        status: z.string(),
        code: z.string().optional(),
        checked_at: z.string(),
      }),
    )
    .nullish(),
  verification_code: z.string().nullish(),
  verification_status: z.string().nullish(),
  verified_operation: z.string().nullish(),
});
export type SourceModel = z.infer<typeof SourceModel>;
export const Inventory = z.object({
  connection: Connection,
  items: z.array(SourceModel),
  discovery_status: z.string().nullish(),
});

export const Preset = z.object({
  name: z.string(),
  retail_multiplier: z.string(),
  list: z.boolean(),
  version: z.number(),
  targets: z
    .array(z.object({ operator_id: z.string(), name: z.string().optional(), multiplier: z.string() }))
    .nullish(),
});
export const PresetList = z.object({ items: z.array(Preset) });
export const Price = z.object({
  component: z.string(),
  label: z.string().optional(),
  source: z.string().nullish(),
  source_provider: z.string().nullish(),
  source_model: z.string().nullish(),
  source_version: z.string().nullish(),
  unit: z.string(),
  per: z.string(),
  source_price: z.string().nullish(),
  suggested_atg: z.string().nullish(),
  source_component: z.string().nullish(),
  source_currency: z.string().optional(),
  method: z.string().optional(),
  amount_atg: z.string().nullish(),
  buyer_id: z.string().nullish(),
  previous_atg: z.string().nullish(),
});
const ReviewMessage = z.object({ template: z.string(), params: z.record(z.string(), z.string()).optional() });
const TargetState = z.object({
  operator_id: z.string(),
  name: z.string().optional(),
  authorization: z.string().optional(),
  listing: z.string().optional(),
});
export const PreviewRow = z.object({
  model_id: z.string(),
  public_model_id: z.string(),
  status: z.string(),
  targets: z.array(TargetState).nullish(),
  issue_details: z.array(ReviewMessage).nullish(),
  difference_details: z.array(ReviewMessage).nullish(),
  issues: z.array(z.string()).nullish(),
  differences: z.array(z.string()).nullish(),
  capability_evidence: z.record(z.string(), z.string()).nullish(),
  prices: z.array(Price).nullish(),
  operations: z.array(z.string()).nullish(),
  existing: z
    .object({
      listed: z.boolean(),
      route_ids: z.array(z.string()).nullish(),
      routing_strategy: z.string().optional(),
    })
    .nullish(),
  official: z
    .object({
      source: z.string(),
      version: z.string(),
      synced_at: z.string(),
      input_modalities: z.array(z.string()).nullish(),
      output_modalities: z.array(z.string()).nullish(),
      limits: z.object({ context: z.number(), output: z.number() }),
    })
    .nullish(),
  reference_provider: z.string().nullish(),
  reference_model: z.string().nullish(),
});
export const Preview = z.object({
  preview_id: z.string(),
  rows: z.array(PreviewRow),
  expires_at: z.string().optional(),
  fx_issue_detail: ReviewMessage.nullish(),
  fx_issue: z.string().nullish(),
  fx_quote: z
    .object({
      base_currency: z.string(),
      quote_currency: z.string(),
      rate: z.string(),
      source: z.string(),
      as_of: z.string().optional(),
    })
    .nullish(),
});
export type Preview = z.infer<typeof Preview>;
export const Published = z.object({
  rows: z.array(
    z.object({
      model_id: z.string(),
      public_model_id: z.string().optional(),
      status: z.string(),
      targets: z.array(TargetState).nullish(),
      issue_details: z.array(ReviewMessage).nullish(),
      difference_details: z.array(ReviewMessage).nullish(),
      issues: z.array(z.string()).nullish(),
      differences: z.array(z.string()).nullish(),
    }),
  ),
});
export type Published = z.infer<typeof Published>;
export type RowEdit = {
  public_model_id?: string;
  reference_provider?: string;
  reference_model?: string;
  operations?: string[];
  update_existing?: boolean;
  overrides?: Record<string, string>;
  buyerPrices?: Record<string, Record<string, string>>;
};
