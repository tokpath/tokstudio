import { z } from "zod";

// Amounts cross the API as decimal strings. No asset or price decision may use
// JavaScript Number. Integer counters/limits and timestamps have separate types.
export const Decimal = z.string().regex(/^(0|[1-9]\d*)(\.\d{1,24})?$/, { error: "请输入非负十进制金额，最多 24 位小数" });
type DecimalString = z.infer<typeof Decimal>;
export const SignedDecimal = z.string().regex(/^-?(0|[1-9]\d*)(\.\d{1,24})?$/);
const ID = z.string().min(1);
export const ThemeSchema = z.object({
  primary_color: z.string().regex(/^#[\da-fA-F]{6}$/).nullable().optional(),
  accent_color: z.string().regex(/^#[\da-fA-F]{6}$/).nullable().optional(),
  background_color: z.string().regex(/^#[\da-fA-F]{6}$/).nullable().optional(),
  text_color: z.string().regex(/^#[\da-fA-F]{6}$/).nullable().optional(),
  logo_url: z.string().nullable().optional(),
});
export type Theme = z.infer<typeof ThemeSchema>;
export const BrandSchema = z.object({ id: ID, name: z.string(), api_base_url: z.string(), theme: ThemeSchema });
export const OperatorSchema = z.object({ id: ID, name: z.string(), kind: z.enum(["platform", "oem", "channel"]), partner_api:z.boolean().optional(), operation_api:z.boolean().optional(), brand_id: ID, lifecycle:z.string().optional(), contact_email: z.string().optional(), legal_name: z.string().optional(), theme: ThemeSchema.optional() });
export const OperatorTransitionSchema=z.object({state:z.string(),brand_name:z.string(),takeover_id:ID,completed_at:z.string().optional()});
export type Operator = z.infer<typeof OperatorSchema>;
export const AvailabilitySchema = z.object({ capability: z.string(), enabled: z.boolean(), reason: z.string().optional(), next_action: z.string().optional() });
const SiteContextSchema = z.object({
  casdoor: z.boolean().optional(),
  casdoor_staff_linking: z.boolean().optional(),
  emergency_login: z.boolean().optional(),
  brand: BrandSchema,
  availability: z.array(AvailabilitySchema),
});
export const PublicContextSchema = z.union([
  SiteContextSchema.extend({
    internal: z.literal(true),
    google_sign_in: z.literal(false).optional(),
  }),
  SiteContextSchema.extend({
    internal: z.literal(false).optional(),
    casdoor_account_linking: z.boolean().optional(),
    operator: OperatorSchema,
    brand_operator: OperatorSchema.optional(),
    theme: ThemeSchema,
    invitation: z.object({ code: z.string(), status: z.enum(["valid", "invalid", "disabled", "wrong_brand"]), type: z.enum(["user", "channel"]).optional(), operator: OperatorSchema.optional(), inviter_display_name: z.string().optional(), message: z.string().optional() }).optional(),
    google_sign_in: z.boolean().optional(),
    staff_recovery_url: z.url().optional(),
  }),
]);
export type PublicContext = z.infer<typeof PublicContextSchema>;
export const CasdoorStaffLinkSchema = z.object({ link_id: z.string().regex(/^[a-f0-9]{64}$/), account: z.string() });
const PersonSchema = z.object({ id: ID, email: z.string(), display_name: z.string(), locale: z.enum(["", "zh", "en", "ja", "ru", "hi", "ms", "th"]).optional() });
export const SessionSchema = z.discriminatedUnion("kind", [
  z.object({ kind: z.literal("anonymous") }),
  z.object({ kind: z.literal("customer"), customer: PersonSchema, brand: BrandSchema, operator: OperatorSchema, csrf_token: z.string().optional() }),
  z.object({ kind: z.literal("staff"), requires_password_change:z.boolean().optional(), staff: PersonSchema, workspaces: z.array(z.object({ operator: OperatorSchema, transition:OperatorTransitionSchema.nullish(), permissions: z.array(z.string()) })), active_operator_id: z.string().optional(), csrf_token: z.string().optional() }),
]);
export const LoginResultSchema = z.union([SessionSchema, z.object({kind:z.literal("workspace_choice"),choices:z.array(z.enum(["customer","staff"]))})]);
export type Session = z.infer<typeof SessionSchema>;
export const APIErrorSchema = z.object({ error: z.object({ code: z.string(), message: z.string(), request_id: z.string(), retryable: z.boolean(), next_action: z.string().optional(), key_id: z.string().optional(), model_id: z.string().optional(), buyer_id: z.string().optional(), pool_id: z.string().optional() }) });
export const CommandResultSchema = z.object({ id: ID, status: z.string(), version: z.number().int().optional(), message: z.string().optional(),access_url:z.string().optional(),email:z.string().optional(),requires_password_change:z.boolean().optional() });
const VerificationCodeDeliverySchema = z.object({ message: z.string(), expires_at: z.iso.datetime({ offset: true }), server_time: z.iso.datetime({ offset: true }) });
export const RegistrationResultSchema = VerificationCodeDeliverySchema.extend({ registration_id: ID, verification_required: z.boolean(), operator: OperatorSchema.optional() });
export const CasdoorRegistrationSchema = RegistrationResultSchema.extend({ kind: z.literal("registration"), operator: OperatorSchema, verification_required: z.literal(true) });
export const CasdoorEmailSchema = z.discriminatedUnion("kind", [
  CasdoorRegistrationSchema,
  VerificationCodeDeliverySchema.extend({ kind: z.literal("link"), verification_id: ID }),
]);
export const EmailContinueResultSchema = z.discriminatedUnion("kind", [
  z.object({ kind: z.literal("password") }),
  RegistrationResultSchema.extend({ kind: z.literal("registration"), verification_required: z.literal(true) }),
]);
export const PasswordResetCodeResultSchema = VerificationCodeDeliverySchema.extend({ id: ID, status: z.literal("accepted") });
export const BalanceSchema = z.object({ available: Decimal, held: Decimal });
export const CreditsSchema = z.object({
  customer_atg: BalanceSchema.extend({ ordinary_remaining: Decimal, external_remaining: Decimal }),
  commission_atg: BalanceSchema.extend({ balance: Decimal, settled: Decimal }),
});
const ContextPriceAmount = z.object({ above_input_tokens: z.number().int().positive(), amount_atg: Decimal });
export type ContextPriceAmount = z.infer<typeof ContextPriceAmount>;
const WorkdayPriceAmount=z.object({start:z.string(),end:z.string(),amount_atg:Decimal,multiplier:z.string().optional()});
export type WorkdayPriceAmount=z.infer<typeof WorkdayPriceAmount>;
const PublicModelPrice=z.object({component:z.string(),label:z.string().optional(),per:z.string().optional(),amount_atg:Decimal,unit:z.string(),context_tiers:z.array(ContextPriceAmount).optional(),workday_windows:z.array(WorkdayPriceAmount).optional()});
export const ModelSchema = z.object({
  id: ID, name: z.string(), pool_id:ID.optional(), capabilities: z.array(z.string()),
  native_protocols: z.record(z.string(), z.array(z.string())).optional(),
  status: z.string(), prices: z.array(PublicModelPrice),
  upcoming_changes: z.array(z.object({ id: z.string(), kind: z.string(), effective_at: z.string(), status: z.string(), prices: z.array(PublicModelPrice.extend({ per: z.string() })).optional() })).nullable().optional(),
  unavailable_reason: z.string().optional(),
});
export type Model = z.infer<typeof ModelSchema>;
export const KeySchema = z.object({ id: ID, name: z.string(), prefix: z.string(), status: z.string(), pool_id: ID.optional(), pool_names: z.record(z.string(),z.string()).nullish(), pool_name: z.string().optional(), model_ids: z.array(z.string()).nullable(), budget: z.object({ limit_atg: Decimal.nullable(), period: z.enum(["lifetime", "month", "quarter", "year"]), timezone: z.string(), spent_atg: Decimal, held_atg: Decimal, overage_atg: Decimal, window_start: z.string().nullable(), window_end: z.string().nullable() }), rate_limit_rpm: z.number().int().nullable(), concurrency_limit: z.number().int().nullable(), version: z.number().int(), created_at: z.string() });
export const KeyRevealSchema = z.object({ secret: z.string().min(1) });
export type APIKey = z.infer<typeof KeySchema>;
export const KeySecretSchema = z.object({ key: KeySchema, secret: z.string().min(1) });
const RequestChargeComponent = z.object({
  component: z.string(), label: z.string().optional(), quantity: z.string(), unit: z.string(),
  price_atg: Decimal.optional(), price_description: z.string().optional(), amount_atg: SignedDecimal,
  price_component: z.string().optional(), price_label: z.string().optional(),
  price_basis: z.enum(["cache_write_unified", "cache_write_highest_tier", "cache_write_input"]).optional(),
});
export const OperatorCallsSchema = z.object({
  from: z.string(), to: z.string(), next_cursor: z.string().optional(),
  items: z.array(z.object({
    id: ID, customer_id: ID, customer_name: z.string(), model_id: ID, model_call_name: z.string().optional(),
    key_id: z.string().optional(), key_name: z.string().optional(), pool_id: z.string().optional(), pool_names: z.record(z.string(),z.string()).nullish(), pool_name: z.string().optional(),
    operation: z.string(), source: z.string(), streaming: z.boolean().optional(), status: z.string(), reason: z.string(),
    accepted_at: z.string(), completed_at: z.string().optional(), metering: z.string().optional(),
    actual_atg: Decimal, charged_atg: Decimal, corrected_atg: Decimal, corrected_charged_atg: Decimal,
    net_actual_atg: Decimal, net_charged_atg: Decimal,
    measurements: z.array(z.object({component:z.string(), quantity:z.string(), unit:z.string()})).optional(),
    components: z.array(RequestChargeComponent).optional(), unmeasured: z.array(z.string()).nullish(),
  })),
});
export type OperatorCall = z.infer<typeof OperatorCallsSchema>["items"][number];
export const RequestSchema = z.object({ id: ID, model_id: ID, reserved_atg:Decimal.optional(),released_atg:Decimal.optional(),meter_source:z.string().optional(),meter_origin:z.string().optional(),unmeasured:z.array(z.string()).nullish(), pool_names: z.record(z.string(),z.string()).nullish(), pool_name: z.string().optional(), key_name: z.string(), source: z.enum(["api", "playground"]).optional(), status: z.string(), charged_atg: Decimal, corrected_atg:Decimal.optional(),corrected_charged_atg:Decimal.optional(),net_actual_atg:Decimal.optional(),net_charged_atg:Decimal.optional(), held_atg: Decimal, created_at: z.string(), delivered_at: z.string().optional(), result_expires_at: z.string().nullable().optional(), result_url: z.string().nullable().optional(), reason: z.string().optional(), actual_atg: Decimal.optional(), merchant_shortfall_atg: Decimal.optional(), components: z.array(RequestChargeComponent).optional(), allocations: z.array(z.object({ source_name: z.string(), kind: z.string(), amount_atg: Decimal, sources: z.array(z.object({kind:z.string(),amount_atg:Decimal})).optional() })).optional() });
export const InviteCodeSchema = z.string().regex(/^[0-9A-Z]{6}$/);
export const ReferralSchema = z.object({
 invite_code:InviteCodeSchema,invite_url:z.string(),direct_count:z.number().int(),indirect_count:z.number().int(),qualified:z.boolean(),function_status:z.string(),
 paid_atg:Decimal,threshold_atg:Decimal.nullable(),direct_rate:Decimal,indirect_rate:Decimal,invitee_atg:Decimal,inviter_atg:Decimal,activity:z.boolean()
});
export const ChannelInvitationSchema = z.object({ invite_code: InviteCodeSchema, invite_url: z.string(), brand_name: z.string(), enabled: z.boolean(), registration_open: z.boolean() });
export const NotificationSchema = z.object({ id: ID, title: z.string(), body: z.string(), category: z.string(), necessary: z.boolean(), system_generated: z.boolean().optional(), read_at: z.string().nullable(), created_at: z.string(), action_url: z.string().optional(), delivery_status: z.string().optional() });
export const UnreadCountSchema = z.object({ count: z.number().int().nonnegative() });

export function collection<T extends z.ZodType>(item: T) { return z.object({ items: z.array(item), next_cursor: z.string().nullable().optional() }); }
export type JSONValue = string | number | boolean | null | JSONValue[] | { [key: string]: JSONValue };
export const JSONValueSchema: z.ZodType<JSONValue> = z.lazy(() => z.union([z.string(), z.number(), z.boolean(), z.null(), z.array(JSONValueSchema), z.record(z.string(), JSONValueSchema)]));
export const EntitySchema = z.object({ presentation: z.object({ title: z.string().optional(), title_kind:z.string().optional(), subtitle: z.string().optional(), labels: z.record(z.string(), z.string()) }).optional(), id: ID, status: z.string().optional(), version: z.number().int().optional(), values: z.record(z.string(), JSONValueSchema), allowed_actions: z.array(z.string()).optional() });
export type Entity = z.infer<typeof EntitySchema>;
export const FieldSchema = z.object({ name: z.string(), label: z.string(), kind: z.enum(["text", "email", "password", "decimal", "integer", "boolean", "select", "datetime", "textarea", "json", "file", "csv", "hidden", "read_only"]), derived_from: z.string().optional(), lookup_url:z.string().optional(),visible_when:z.object({field:z.string(),values:z.array(z.string()),not:z.boolean().optional(),fallback_fields:z.array(z.string()).optional()}).optional(), required: z.boolean().optional(), help: z.string().optional(), options: z.array(z.object({ value: z.string(), label: z.string() })).optional(), default_value: JSONValueSchema.optional() });
export type CommandField = z.infer<typeof FieldSchema>;
export const OperationSchema = z.object({ name: z.string(), label: z.string(), method: z.enum(["POST", "PATCH", "DELETE"]), path: z.string(), description: z.string().optional(), confirmation: z.string().optional(), fields: z.array(FieldSchema), permission: z.string().optional(), include_version: z.boolean().optional(), detail_only: z.boolean().optional() });
export type Operation = z.infer<typeof OperationSchema>;
export const ResourcePageSchema = z.object({can_edit_pricing:z.boolean().optional(), activity_restricted: z.boolean().optional(),  views:z.array(z.object({value:z.string(),label:z.string()})).optional(),
  request_subjects:z.array(z.object({operator_id:z.string(),name:z.string()})).optional(),
  title: z.string(), description: z.string(), items: z.array(EntitySchema), search_supported: z.boolean().optional(), status_supported: z.boolean().optional(), status_options: z.array(z.object({ value: z.string(), label: z.string() })).optional(),
  columns: z.array(z.object({ key: z.string(), label: z.string(), help: z.string().optional(), kind: z.enum(["text", "money", "atg", "decimal", "datetime", "status", "boolean", "link", "details"]) })),
  operations: z.array(OperationSchema), row_operations: z.array(OperationSchema),
  availability: z.array(AvailabilitySchema).optional(), next_cursor: z.string().nullable().optional(),
  summary: z.array(z.object({ label: z.string(), value: z.string(), unit: z.string().optional(), detail: z.string().optional() })).optional(),
});
export type ResourcePage = z.infer<typeof ResourcePageSchema>;

export type KeyInput = { name: string; pool_id?: string; model_ids: string[] | null; budget: { limit_atg: DecimalString | null; period: "lifetime" | "month" | "quarter" | "year" }; rate_limit_rpm: number | null; concurrency_limit: number | null };

export const PlaygroundResultSchema = z.object({
  request_id: ID, status: z.string(), charged_atg: Decimal, reason: z.string().optional(),
  tool_calls: z.array(z.object({id:z.string().optional(),name:z.string(),arguments:z.string()})).optional(),
  text: z.string().optional(), images: z.array(z.string()).optional(), media_kind: z.enum(["image", "audio", "video"]).optional(),
  vector_summary: z.object({ count: z.number().int().nonnegative(), dimensions: z.number().int().positive().optional() }).optional(),
  result_url: z.string().nullable().optional(), result_expires_at: z.string().nullable().optional(),
});
export type PlaygroundResult = z.infer<typeof PlaygroundResultSchema>;


export const TakeoverSnapshotSchema = z.object({
 customers:z.record(z.string(),z.number().int()),
 assets:z.array(z.object({account_id:ID,customer_id:ID,purpose:z.string(),unit:z.string(),balance:SignedDecimal,held:Decimal,version:z.number().int()})),
 stock_atg:Decimal,service_atg:Decimal,commission_atg:Decimal,
});
export const TakeoverSchema=z.object({
 id:ID,channel_id:ID,channel_name:z.string().optional(),brand_operator_id:ID,state:z.string(),terms_summary:z.string().optional(),evidence:z.string(),requested_by:ID,approved_by:ID.nullable().optional(),
 snapshot:TakeoverSnapshotSchema.nullable(),snapshot_fingerprint:z.string(),created_at:z.string(),completed_at:z.string().nullable().optional(),
 blockers:z.array(z.object({resource:z.string(),label:z.string(),count:z.number()})).nullish(),
});
export type Takeover=z.infer<typeof TakeoverSchema>;
export const ExitNoticeSchema=z.object({id:ID,operator_id:ID,operator_name:z.string(),kind:z.enum(["oem","channel"]),note:z.string(),created_at:z.string()});
export type ExitNotice=z.infer<typeof ExitNoticeSchema>;
export const TakeoversSchema=z.object({notices:z.array(ExitNoticeSchema).default([]),can_notify:z.boolean().default(false),items:z.array(TakeoverSchema),channels:z.array(z.object({id:ID,name:z.string(),legal_name:z.string(),lifecycle:z.string()}))});
const ReportSubjectSchema=z.object({
  operator_id:ID,parent_id:z.string(),kind:z.enum(["platform","oem","channel"]),name:z.string(),
});
const CallMetricsSchema=z.object({
  requests:z.number().int(), successful:z.number().int(), errors:z.number().int(), in_flight:z.number().int(),
  unknown:z.number().int(), active_customers:z.number().int(), successful_customers:z.number().int(),
  estimated:z.number().int(), partial:z.number().int(), unmetered:z.number().int(), billed_failures:z.number().int(),
  charged_atg:SignedDecimal, shortfall_atg:Decimal, success_rate:z.number().nullable()
});
const PerformanceSchema=ReportSubjectSchema.merge(CallMetricsSchema).extend({
  customers:z.number().int(),balance:Decimal,stock:Decimal,held:Decimal,sold_atg:Decimal,
  supplied_atg:SignedDecimal,purchased_atg:SignedDecimal,commission_atg:Decimal,gift_atg:Decimal,
  compensation_atg:Decimal,external_atg:SignedDecimal,
  money:z.array(z.object({
    currency:z.string(),income:SignedDecimal,retail:Decimal,supply:SignedDecimal,unmatched:Decimal,
    purchases:SignedDecimal,payouts:Decimal,cost:Decimal,cost_entries:z.number().int(),
    historical_in:Decimal,historical_out:Decimal,historical_fees:Decimal
  }))
});
export type PerformanceRow=z.infer<typeof PerformanceSchema>;
const CashMovementSchema=z.object({
  id:ID,operator_id:ID,kind:z.string(),source_id:z.string().optional(),reference:z.string().optional(),
  currency:z.string(),amount:SignedDecimal,quantity:SignedDecimal.optional(),provider:z.string().optional(),
  starts_at:z.string().optional(),occurred_at:z.string().optional(),registered_at:z.string(),applied_at:z.string()
});
export const SupplierQualitySchema = z.object({
  from: z.string(), to: z.string(),
  rows: z.array(z.object({
    route_id: z.string(), connection_id: z.string(), connection_name: z.string(),
    upstream_model: z.string(), pool_names: z.record(z.string(),z.string()).nullish(), pool_name: z.string(), model_name: z.string(),
    operation: z.string(), streaming: z.boolean(),
    attempts: z.number().int(), succeeded: z.number().int(), retries: z.number().int(), retry_succeeded: z.number().int(),
    timeouts: z.number().int(),
    limited: z.number().int(), access_errors: z.number().int(), rejections: z.number().int(),
    server_errors: z.number().int(), local_errors: z.number().int(), cancelled: z.number().int(),
    other_errors: z.number().int(), estimated: z.number().int(), partial: z.number().int(), unmetered: z.number().int(),
    duration_samples: z.number().int(), duration_p50_ms: z.number().nullable(), duration_p95_ms: z.number().nullable(),
    first_samples: z.number().int(), first_p50_ms: z.number().nullable(), first_p95_ms: z.number().nullable(),
    rate_samples: z.number().int(), effective_tps: z.number().nullable(),
    stream_samples: z.number().int(), stream_tps: z.number().nullable(),
  })),
});
export type SupplierQualityRow = z.infer<typeof SupplierQualitySchema>["rows"][number];

export const FinancialReportSchema=z.object({
  from:z.string(),to:z.string(),as_of:z.string(),self:PerformanceSchema,operators:z.array(PerformanceSchema),
  subjects:z.array(ReportSubjectSchema),models:z.array(CallMetricsSchema.extend({
    operator_id:ID,pool_id:z.string(), pool_names: z.record(z.string(),z.string()).nullish(),pool_name:z.string(),model_id:z.string(),model_name:z.string()
  })),
  movements:z.array(CashMovementSchema),has_more:z.boolean()
});
export type FinancialReport=z.infer<typeof FinancialReportSchema>;

export const InvoiceFilesSchema = z.object({instructions:z.string().optional(),files_available:z.boolean().optional(),orders:z.array(z.object({order_id:z.string(),name:z.string(),kind:z.string(),created_at:z.string().nullable(),amount_money:z.string(),currency:z.string()})).optional(),items:z.array(z.object({id:z.string(),filename:z.string(),content_type:z.string(),size_bytes:z.number().int(),state:z.string(),created_at:z.string(),download_url:z.string()})),details:z.object({title:z.string(),tax_id:z.string(),email:z.string(),address:z.string().optional()}).optional()});
