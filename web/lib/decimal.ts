import { Decimal, SignedDecimal } from "./contracts";

export const ledgerScale = 10n ** 18n;
export const ledgerAmountLimit = 10n ** 38n;

export function ledgerAtoms(value: unknown, invalidMessage: string): bigint {
  if (typeof value !== "string" || !/^(0|[1-9][0-9]*)(\.[0-9]{1,18})?$/.test(value)) throw new Error(invalidMessage);
  const [whole, fraction = ""] = value.split(".");
  if (whole.length > 20) throw new Error("金额超出支持范围。");
  return BigInt(whole + fraction.padEnd(18, "0"));
}

export function formatLedgerAtoms(value: bigint): string {
  const digits = value.toString().padStart(19, "0");
  const fraction = digits.slice(-18).replace(/0+$/, "");
  return digits.slice(0, -18) + (fraction ? `.${fraction}` : "");
}

// Match the ledger's truncation toward zero at 18 fractional digits.
export function purchasedCreditAtoms(amount: bigint, atgPerUnit: string) {
  const ratio = ledgerAtoms(atgPerUnit, "ATG 比例须为正数，整数最多 20 位，小数最多 18 位。");
  if (ratio <= 0n) throw new Error("ATG 基础比例必须大于 0。");
  const paid = amount * ratio / ledgerScale;
  if (paid <= 0n) throw new Error("金额过小，换算后不足最小 ATG 单位。");
  if (paid >= ledgerAmountLimit) throw new Error("金额超出支持范围。");
  return { paid, ratio };
}

export function subtractDecimal(a:string,b:string):string {
  const scale=(value:string)=>{SignedDecimal.parse(value);const negative=value.startsWith("-"),[whole,fraction=""]=(negative?value.slice(1):value).split(".");return BigInt(whole+fraction.padEnd(24,"0"))*(negative?-1n:1n);};
  const value=scale(a)-scale(b),negative=value<0n,digits=(negative?-value:value).toString().padStart(25,"0");
  const fraction=digits.slice(-24).replace(/0+$/,"");return (negative?"-":"")+digits.slice(0,-24)+(fraction?"."+fraction:"");
}

export function formatDecimal(value: string, group = true): string {
  const negative = value.startsWith("-");
  const raw = negative ? value.slice(1) : value;
  if (!Decimal.safeParse(raw).success) return value;
  const [whole, fraction = ""] = raw.split(".");
  const digits = fraction.replace(/0+$/, "");
  const integer = group ? whole.replace(/\B(?=(\d{3})+(?!\d))/g, ",") : whole;
  return `${negative ? "−" : ""}${integer}${digits ? `.${digits}` : ""}`;
}
// Presentation only: original strings remain the source of every asset decision.
export function previewDecimal(value:string,places=6):string {
  const negative=value.startsWith("-"),raw=negative?value.slice(1):value;
  if(!Decimal.safeParse(raw).success)return value;
  const [whole,fraction=""]=raw.split("."),tail=fraction.slice(places);
  if(!/[1-9]/.test(tail))return formatDecimal(value);
  const scaled=BigInt(whole+fraction.slice(0,places).padEnd(places,"0"));
  if(scaled===0n)return `${negative?"−":""}<0.${"0".repeat(places-1)}1`;
  const rounded=scaled+(tail[0]>="5"?1n:0n),digits=rounded.toString().padStart(places+1,"0");
  return "≈"+formatDecimal((negative?"-":"")+digits.slice(0,-places)+"."+digits.slice(-places));
}
export function compareDecimal(a: string, b: string): -1 | 0 | 1 {
  Decimal.parse(a); Decimal.parse(b);
  const scale = (value: string) => { const [whole, fraction = ""] = value.split("."); return BigInt(whole + fraction.padEnd(24, "0")); };
  const left = scale(a), right = scale(b);
  return left < right ? -1 : left > right ? 1 : 0;
}
export function safeAssetURL(value?: string | null): string | undefined {
  if (!value) return undefined;
  if (value.startsWith("/") && !value.startsWith("//")) return value;
  try { const parsed = new URL(value); if (parsed.protocol === "https:" || parsed.protocol === "http:") return parsed.toString(); } catch { /* Invalid URL stays unavailable. */ }
  return undefined;
}
