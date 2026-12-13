import { z } from "zod";
import { Decimal } from "./contracts";
import { formatLedgerAtoms, ledgerAtoms } from "./decimal";

const text = z.string(), count = z.number().int();
const record = z.object({ id: text, created_at: text, party_name: text.optional() });
const conversion = z.object({ currency: text, rate: Decimal, rate_date: text });
const sale = { quantity: Decimal, amount: Decimal, paid_atg: Decimal };
const tier = z.object({ after_atg: Decimal, rate: Decimal });
const rules = z.object({ tiers: z.array(tier), currencies: z.array(text).min(1), withdrawal_minimum: Decimal });
export const SettingsSchema = rules.extend({ version: count, instructions: text });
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
export const TermsSchema = rules.extend({ open: z.boolean(), offers: z.array(CampaignSchema), atg_per_usd: z.literal(100) });
export const QuoteSchema = conversion.extend({
  ...sale, valid_until: text, tier_subtotal: Decimal, concession: Decimal, campaign_name: text.optional(),
  segments: z.array(z.object({ quantity: Decimal, rate: Decimal, subtotal: Decimal }))
});
export const PreviewSchema = QuoteSchema.extend({ token: text, instructions: text });
export const OrderSchema = record.extend({
  ...sale, currency: text, customer_id: text, status: text, expires_at: text, completed_at: text.optional(),
  instructions: text.optional(), reference: text.nullish(), note: text.nullish(), commission_atg: Decimal.optional(),
  quote: QuoteSchema.optional()
});
export const HistoricalOrderSchema = record.extend({ quantity: Decimal, status: text });
export const ExceptionSchema = record.extend({
  order_id: text, reference: text, currency: text, amount: Decimal, note: text, resolved_at: text.optional(), resolution: text.optional()
});
export const ReceiptSchema = z.object({ order: OrderSchema, exception: ExceptionSchema.optional() });
export const CommissionSchema = record.extend({ order_id: text, customer_id: text, hop: count, basis: Decimal, amount: Decimal, rate: Decimal });
export const PayoutSchema = record.extend({ rate: Decimal, rate_date:text,
  quantity: Decimal, currency: text, amount: Decimal, status: text, note: text, customer_id: text, completed_at: text.optional()
});
export const PayoutQuoteSchema = conversion.extend({ quantity: Decimal, amount: Decimal, valid_until: text, token: text });
export const GiftSchema = record.extend({ quantity: Decimal, kind: text, customer_id: text, reason: text });
export const SupplySchema = record.extend({
  supplier_id: text, buyer_id: text, amount: Decimal, currency: text, quantity: Decimal, reference: text,
  received_at: text, reversed_at: text.optional(), reversal_reason: text.optional(), note: text.optional()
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
export function localDateTime(date: Date) {
  return new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
}
