import { z } from "zod";
import { Decimal,SignedDecimal } from "./contracts";
import { formatLedgerAtoms, ledgerAtoms } from "./decimal";

const text = z.string(), count = z.number().int();
const record = z.object({ id: text, created_at: text, party_name: text.optional() });
const conversion = z.object({ currency: text, rate: Decimal, rate_date: text, rate_source:text.optional(), fetched_at:text.optional() });
const sale = { quantity: Decimal, amount: Decimal, paid_atg: Decimal };
const tier = z.object({ after_atg: Decimal, rate: Decimal });
const rules = z.object({ tiers: z.array(tier), currencies: z.array(text).min(1), withdrawal_minimum: Decimal });
const MethodSchema = z.object({id:text,name:text,provider:text,currencies:z.array(text),instructions:text,enabled:z.boolean(),address:text.optional()});
export const usdtNetworks = [
  {provider:"usdt_trc20", name:"USDT-TRC20", network:"TRON (TRC20)", pattern:"T[1-9A-HJ-NP-Za-km-z]{33}", prefix:"T…"},
  {provider:"usdt_bep20", name:"USDT-BEP20", network:"BNB Smart Chain (BEP20)", pattern:"0x[0-9a-fA-F]{40}", prefix:"0x…"},
] as const;
export function usdtNetwork(provider?:string) {
  return usdtNetworks.find(item=>item.provider===provider);
}
export function checkoutUSDT(value:string) {
  const [units,fraction=""]=value.split(".");
  return units+"."+fraction.replace(/0+$/, "").padEnd(4,"0");
}
export const SettingsSchema = rules.extend({ version: count, methods:z.array(MethodSchema) });
export type PaymentMethod = z.infer<typeof MethodSchema>;
export const PolicySchema = z.object({
  version: count, threshold_atg: Decimal, direct_rate: Decimal, indirect_rate: Decimal,
  invitee_atg: Decimal, inviter_atg: Decimal, kol_cross_activity_limit: count
});
export const StockSchema = z.object({
  balance: Decimal, held: Decimal, available: Decimal, threshold: Decimal, days: count, outflow: Decimal, low: z.boolean()
});
export const CampaignSchema = record.extend({
  promoter_id: text, name: text, starts_at: text, ends_at: text, concession: Decimal,
  per_customer: count, max_uses: count, enabled: z.boolean(), version: count
});
export const TermsSchema = rules.extend({ pending_order: z.object({id:text,expires_at:text,confirming:z.boolean()}).optional(), open: z.boolean(), methods:z.array(MethodSchema), offers: z.array(CampaignSchema), atg_per_usd: z.literal(100) });
export const TrialSchema = conversion.extend({
  ...sale, tier_subtotal: Decimal, concession: Decimal,
  segments: z.array(z.object({ quantity: Decimal, rate: Decimal, subtotal: Decimal }))
});
export const QuoteSchema = TrialSchema.extend({method_name:text, method_id:text, provider:text, valid_until: text,campaign_name: text.optional(),base_amount:Decimal.optional(),requested_quantity:Decimal.optional(),match_increment:Decimal.optional()});
export const PreviewSchema = QuoteSchema.extend({ token: text, instructions: text });
export const ExceptionSchema = record.extend({
  order_id:text, reference:text, currency:text, amount:Decimal, note:text, provider:text, exception_code:text.optional(),receiving_address:text.optional(),
  notified_at:text.optional(), paid_at:text.optional(), staff_id:text.optional(), resolved_at:text.optional(),
  resolved_by:text.optional(), resolution:text.optional(), supplied:z.boolean(),
  impact:z.object({quantity:Decimal,commission:Decimal,required:Decimal,available:Decimal,after:SignedDecimal}).optional()
});
export const OrderSchema = record.extend({
  ...sale, currency: text, customer_id: text, status: text, expires_at: text, completed_at: text.optional(),
  payment_status:text.optional(), delivery_status:text.optional(), has_exception:z.boolean().optional(),
  receipts:z.array(ExceptionSchema).optional(), paid_at:text.optional(), closed_at:text.optional(), delivery_error:text.optional(),
  instructions: text.optional(), address:text.optional(), verification_until:text.optional(), transaction_id:text.optional(), commission_atg: Decimal.optional(),
  quote: QuoteSchema.optional(),
  kvoucher:z.object({order_no:text.optional(),gross:Decimal,generation:count,state:text}).optional(),
  payer_fee:Decimal.optional()
});
export const HistoricalOrderSchema=record.extend({
  quantity:Decimal,bonus_atg:Decimal,amount:Decimal,status:text,kind:text,name:text.optional(),
  currency:text.optional(),seller:text.optional(),terms:text.optional(),terms_ref:text.optional(),contract_id:text.optional(),
  completed_at:text.optional(),closed_at:text.optional(),expires_at:text.optional(),
});
export const HistoryFactSchema=record.extend({
  kind:text,occurred_at:text.optional(),order_id:text.optional(),receipt_id:text.optional(),parent_ref:text.optional(),
  reference:text.optional(),evidence_ref:text.optional(),status:text.optional(),amount:z.string().optional(),
  currency:text.optional(),quantity:z.string().optional(),basis:Decimal.optional(),rate:Decimal.optional(),
  fee:Decimal.optional(),reversed:Decimal.optional()
});
export const HistoricalDetailSchema=z.object({order:HistoricalOrderSchema,facts:z.array(HistoryFactSchema)});
export const ReceiptSchema = z.object({ order: OrderSchema, payment:ExceptionSchema, exception: ExceptionSchema.optional() });
export const CommissionSchema = record.extend({ order_id: text, customer_id: text, hop: count, basis: Decimal, amount: Decimal, rate: Decimal });
export const PayoutSchema = record.extend({ rate: Decimal, rate_date:text, rate_source:text.optional(), fetched_at:text.nullish(), quoted_at:text.nullish(),
  quantity: Decimal, currency: text, amount: Decimal, status: text, note: text, customer_id: text, completed_at: text.optional()
});
export const PayoutQuoteSchema = conversion.extend({ quantity: Decimal, amount: Decimal, valid_until: text, token: text });
export const GiftSchema = record.extend({ quantity: Decimal, kind: text, customer_id: text, reason: text });
export const SupplySchema = record.extend({
  supplier_id: text, buyer_id: text, amount: Decimal, currency: text, quantity: Decimal, reference: text,
  received_at: text, proof_name:text.optional(), staff_id:text.optional(), reversed_by:text.optional(),
  supplier_before:Decimal.optional(),supplier_after:Decimal.optional(),supplier_reversal_before:Decimal.optional(),supplier_reversal_after:Decimal.optional(),
  stock_before:Decimal.optional(), stock_after:Decimal.optional(), reversal_before:Decimal.optional(), reversal_after:Decimal.optional(), reversed_at: text.optional(), reversal_reason: text.optional(), note: text.optional()
});
export type Order = z.infer<typeof OrderSchema>;
export type Campaign = z.infer<typeof CampaignSchema>;
export type Supply = z.infer<typeof SupplySchema>;
export type Payout = z.infer<typeof PayoutSchema>;
export type Terms = z.infer<typeof TermsSchema>;
export type Quote = z.infer<typeof QuoteSchema>;

// Ratios are exact decimal strings. Keep the displayed percentage reversible.
export function percent(rate: string) { return formatLedgerAtoms(ledgerAtoms(rate, "") * 100n); }
export function ratio(value: string) {
  if (!/^(0|[1-9]\d{0,2})(\.\d{1,16})?$/.test(value)) return undefined;
  return formatLedgerAtoms(ledgerAtoms(value, "") / 100n);
}
export function saleStatus(order: Order, now: number) {
  return order.status === "pending" && now >= Date.parse(order.expires_at) ? "expired" : order.status;
}
