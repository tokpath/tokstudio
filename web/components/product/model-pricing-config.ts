import { Decimal, type Entity, type JSONValue, type Operation } from "@/lib/contracts";
import { formatDecimal } from "@/lib/decimal";
import { cacheWriteLifetimes } from "@/lib/model-billing";
import { configurationSchema, groupResolutionPrices, resolutionPriceable, type ConfigNode } from "./operation-config";

type RecordValue = Record<string, JSONValue>;
export type BillingProfiles = Record<string, RecordValue>;
export type PriceBook = { price: RecordValue; name: string; status: string; changeID?: string; operations?: string[] };

export const billingOperationNames: Record<string, string> = {
  chat: "对话", responses: "Responses", embedding: "向量", image_generation: "图片生成",
  image_edit: "图片编辑", speech: "语音生成", transcription: "语音转写", video_generation: "视频生成",
};

export function pricingObject(value?: JSONValue): RecordValue {
  return value && typeof value === "object" && !Array.isArray(value) ? value : {};
}

export function records(value?: JSONValue): RecordValue[] {
  return Array.isArray(value) ? value.map(pricingObject) : [];
}

const directions = ["input", "output"] as const;

function defaultProfile(operation: string): RecordValue {
  switch (operation) {
    case "embedding": return { input: [{ modality: "all", template: "tokens" }], output: [] };
    case "image_generation":
    case "image_edit": return { input: [], output: [{ modality: "image", template: "images" }] };
    case "speech": return { input: [{ modality: "text", template: "characters" }], output: [] };
    case "transcription": return { input: [{ modality: "audio", template: "seconds" }], output: [] };
    case "video_generation": return { input: [], output: [{ modality: "video", template: "seconds" }] };
    default: return { input: [{ modality: "all", template: "tokens" }], output: [{ modality: "all", template: "tokens" }] };
  }
}

export function modelBillingProfiles(row: Entity): BillingProfiles {
  const billing = pricingObject(row.values.billing);
  // Prepared billing includes missing defaults and may include a pending capability change.
  const configured = Object.keys(billing).filter(operation => operation in billingOperationNames);
  const capabilities = Array.isArray(row.values.capabilities) ? row.values.capabilities : [];
  const operations = configured.length ? configured : capabilities.map(item => String(pricingObject(item).operation || item));
  return Object.fromEntries(operations.filter(operation => operation in billingOperationNames).map(operation => [
    operation, Object.hasOwn(billing, operation) ? pricingObject(billing[operation]) : defaultProfile(operation),
  ]));
}

export function billingProfileIdentity(profile: RecordValue) {
  return JSON.stringify(directions.map(direction => records(profile[direction]).map(item => ({
    modality: item.modality, template: item.template,
    cache_write: Array.isArray(item.cache_write) ? [...item.cache_write].sort() : [],
    variants: records(item.variants).map(variant => [variant.id, variant.name, variant.size || "", variant.quality || ""]),
  })).sort((a, b) => String(a.modality).localeCompare(String(b.modality)))));
}

export function groupBillingProfiles(profiles: BillingProfiles) {
  const groups = new Map<string, { operations: string[]; profile: RecordValue }>();
  for (const [operation, profile] of Object.entries(profiles)) {
    const key = billingProfileIdentity(profile);
    const existing = groups.get(key);
    if (existing) existing.operations.push(operation);
    else groups.set(key, { operations: [operation], profile });
  }
  return [...groups.values()];
}

const units: Record<string, string> = { tokens: "token", images: "image", megapixels: "megapixel", characters: "character", seconds: "second" };
const modalities: Record<string, string> = { text: "文本", image: "图片", audio: "音频", video: "视频" };

// These keys and units are the model-wide components derived by BillingComponents in Go.
// Prices follow the meter key, even when several operations use that meter.
export function billingComponents(profiles: BillingProfiles): RecordValue[] {
  const meters = new Map<string, { label: string; unit: string; per: string; operations: Set<string> }>();
  for (const [operation, profile] of Object.entries(profiles)) {
    for (const direction of directions) {
      for (const item of records(profile[direction])) {
        const modality = String(item.modality), template = String(item.template);
        const unit = units[template];
        if (!unit || (modality !== "all" && !modalities[modality])) continue;
        const output = direction === "output";
        const label = modality === "all" ? (output ? "输出（全部按 Token）" : "输入（全部按 Token）") : `${output ? "输出" : "输入"}${modalities[modality]}`;
        const key = modality === "all" ? direction : `${direction}_${modality}_${template}`;
        const per = template === "tokens" || template === "characters" ? "1000000" : "1";
        const add = (key: string, label: string) => {
          const current = meters.get(key);
          if (current) current.operations.add(operation);
          else meters.set(key, { label, unit, per, operations: new Set([operation]) });
        };
        for (const variant of records(item.variants)) {
          if (variant.id) add(`${key}:${variant.id}`, `${label} · ${variant.name}`);
        }
        add(key, label);
        if (output || template !== "tokens") continue;
        const suffix = modality === "all" ? "" : `_${modality}`;
        add(`cache${suffix}`, suffix ? `${label} · 缓存读取` : "缓存读取");
        for (const tier of Array.isArray(item.cache_write) ? item.cache_write : []) {
          const lifetime = cacheWriteLifetimes.find(([value]) => value === tier)?.[1];
          const writeLabel = tier === "all" ? "缓存写入" : `缓存写入（${lifetime}）`;
          if (tier === "all" || lifetime) add(`cache_write${suffix}${tier === "all" ? "" : `_${tier}`}`, suffix ? `${label} · ${writeLabel}` : writeLabel);
        }
      }
    }
  }
  return [...meters].map(([key, meter]) => ({ key, unit: meter.unit, per: meter.per,
    label: `${[...meter.operations].map(operation => billingOperationNames[operation] || operation).join("、")} · ${meter.label}`,
  }));
}

export function pricingEditorSchemas(operation: Operation, operatorID: string) {
  const template = configurationSchema({ ...operation, name: "template" }, operatorID)!;
  const source = configurationSchema({ ...operation, name: "price" }, operatorID)!;
  const price = source.fields!.price;
  const fields = price.fields!;
  const billingSchema: ConfigNode = { ...template, fields: {
    operation: { ...template.fields!.operation, readOnly: true }, billing: template.fields!.billing,
  } };
  const priceSchema: ConfigNode = { ...source, fields: { price: { ...price, label: "价目", fields: {
    layer: fields.layer, ends_at: fields.ends_at, rule: fields.rule,
  } } } };
  return { billingSchema, priceSchema };
}

export function priceTargetID(price: RecordValue) {
  return String(pricingObject(price.scope).buyer_id || "");
}

export function priceTargetScope(operatorID: string, targetID: string): RecordValue {
  return targetID ? { kind: "supply", seller_id: operatorID, buyer_id: targetID } : { kind: "retail", seller_id: operatorID };
}

export function modelPriceBooks(row: Entity): PriceBook[] {
  return records(row.values.price_books).flatMap(book => {
    const price = pricingObject(book.price);
    if (price.model_id !== row.id) return [];
    const combined = book.change_kind === "model_pricing";
    return [{ price, name: String(book.name || ""), status: String(book.status || ""),
      changeID: combined && typeof book.change_id === "string" ? book.change_id : undefined,
      operations: combined && Array.isArray(book.operations) ? book.operations.map(String) : undefined,
    }];
  });
}

export function inheritedModelPriceBooks(row: Entity): PriceBook[] {
  return records(row.values.inherited_prices).flatMap(target => {
    if (target.available !== true) return [];
    const price = pricingObject(target.price);
    return [{ price, name: String(target.name || ""), status: "active" }];
  });
}

function isPricingPlan(book: PriceBook) {
  return !!book.changeID || !!book.operations?.length;
}

export function priceBookForTarget(books: PriceBook[], targetID: string, layer: string): PriceBook | undefined {
  const candidates = books.filter(book => priceTargetID(book.price) === targetID && (book.price.layer || "regular") === layer);
  return candidates.find(isPricingPlan) ?? candidates.find(book => book.status === "active") ?? candidates[0];
}

export function selectedPriceBooks(books: PriceBook[], targets: string[], layer: string) {
  const selectedBooks = targets.map(target => priceBookForTarget(books, target, layer));
  const pending = selectedBooks.find(book => book && isPricingPlan(book));
  const plannedTargets = pending?.changeID
    ? books.filter(book => book.changeID === pending.changeID).map(book => priceTargetID(book.price))
    : pending ? [priceTargetID(pending.price)] : [];
  const plan = plannedTargets.length === targets.length && plannedTargets.every(target => targets.includes(target)) ? pending : undefined;
  return { selectedBooks, plannedTargets, plan };
}

function decimalIdentity(value?: JSONValue) {
  return typeof value === "string" ? formatDecimal(value, false) : value ?? "";
}

export function priceDraftIdentity(price: RecordValue) {
  const rule = pricingObject(price.rule);
  const rates = records(rule.components).map(component => [
    String(component.key), decimalIdentity(component.per), decimalIdentity(component.rate),
    records(component.resolutions).map(size => [String(size.size), decimalIdentity(size.rate)])
      .sort(([a], [b]) => String(a).localeCompare(String(b))),
  ]).sort(([a], [b]) => String(a).localeCompare(String(b)));
  const tiers = records(rule.context_tiers).sort((a, b) => Number(a.above_input_tokens) - Number(b.above_input_tokens)).map(tier => [
    tier.above_input_tokens,
    Object.entries(pricingObject(tier.rates)).sort(([a], [b]) => a.localeCompare(b)).map(([key, value]) => [key, decimalIdentity(value)]),
  ]);
  return JSON.stringify([price.layer, price.ends_at || "", rule.mode, decimalIdentity(rule.multiplier), rates, tiers]);
}

export function priceEditorDraft(books: (PriceBook | undefined)[], layer: string, meters: RecordValue[]) {
  const empty = projectPriceDraft({ layer, rule: { mode: "manual", components: [] } }, meters);
  const drafts = books.map(book => {
    if (!book) return empty;
    const rule = pricingObject(book.price.rule);
    return projectPriceDraft({ layer, rule: rule.mode === "follow"
      ? { mode: "follow", multiplier: rule.multiplier ?? "1" } : { mode: "manual", components: records(rule.components), context_tiers: records(rule.context_tiers) },
      ...(layer === "promotion" && book.price.ends_at && { ends_at: book.price.ends_at }),
    }, meters);
  });
  const first = drafts[0] ?? empty;
  const identity = priceDraftIdentity(first);
  const mixed = drafts.slice(1).some(draft => priceDraftIdentity(draft) !== identity);
  return { draft: mixed ? empty : first, mixed };
}

export function projectPriceDraft(draft: RecordValue, meters: RecordValue[]): RecordValue {
  const rule = pricingObject(draft.rule);
  if (rule.mode !== "manual") return draft;
  const saved = groupResolutionPrices(records(rule.components));
  const byKey = new Map(saved.map(item => [item.key, item]));
  const components = groupResolutionPrices(meters).map((meter): RecordValue => {
    const prior = byKey.get(meter.key);
    if (!prior || prior.unit !== meter.unit) return { ...meter, rate: "" };
    const editable = resolutionPriceable(String(meter.key), String(meter.unit));
    const priorSizes = records(prior.resolutions);
    const reservedSizes = new Set(priorSizes.map(row => row.size));
    const resolutions = [...records(meter.resolutions).filter(row => !reservedSizes.has(row.size)), ...priorSizes];
    return { ...meter, per: prior.per || meter.per, rate: prior.rate ?? "", ...(editable ? { resolutions } : {}) };
  });
  const nextRule: RecordValue = { ...rule, components };
  const tokenKeys = new Set(components.filter(meter => meter.unit === "token").map(meter => meter.key));
  if (!tokenKeys.size) delete nextRule.context_tiers;
  else if (Array.isArray(rule.context_tiers)) nextRule.context_tiers = records(rule.context_tiers).map(tier => ({
    ...tier, rates: Object.fromEntries(Object.entries(pricingObject(tier.rates)).filter(([key]) => tokenKeys.has(key))),
  }));
  return { ...draft, rule: nextRule };
}

const priceFractionDigits = 24;

function rateAtoms(value: JSONValue | undefined) {
  if (typeof value !== "string" || !Decimal.safeParse(value).success) return undefined;
  const [whole, fraction = ""] = value.split(".");
  return BigInt(whole + fraction.padEnd(priceFractionDigits, "0"));
}

function referenceTierRate(base: JSONValue | undefined, sourceBase: JSONValue | undefined, sourceTier: JSONValue | undefined) {
  const baseAtoms = rateAtoms(base), sourceBaseAtoms = rateAtoms(sourceBase), sourceTierAtoms = rateAtoms(sourceTier);
  if (!baseAtoms || !sourceBaseAtoms || sourceTierAtoms === undefined || sourceTierAtoms === sourceBaseAtoms) return undefined;
  const numerator = baseAtoms * sourceTierAtoms;
  const rounded = (2n * numerator + sourceBaseAtoms) / (2n * sourceBaseAtoms);
  if (numerator > 0n && rounded === 0n) return undefined;
  const digits = rounded.toString().padStart(priceFractionDigits + 1, "0");
  const fraction = digits.slice(-priceFractionDigits).replace(/0+$/, "");
  const value = digits.slice(0, -priceFractionDigits) + (fraction ? `.${fraction}` : "");
  return Decimal.safeParse(value).success ? value : undefined;
}

export function fillReferenceContextTiers(items: JSONValue[], meters: RecordValue[], reference: JSONValue): JSONValue[] {
  const directory = pricingObject(reference);
  const referenceBase = pricingObject(directory.base);
  const suggestions = new Map(records(directory.tiers).map(tier => {
    const referenceRates = pricingObject(tier.rates);
    const rates = Object.fromEntries(meters.flatMap(meter => {
      const key = String(meter.key);
      const amount = referenceTierRate(meter.rate, referenceBase[key], referenceRates[key]);
      return amount === undefined ? [] : [[key, amount]];
    }));
    return [tier.above_input_tokens, rates] as const;
  }));
  const thresholds = new Set(items.map(item => pricingObject(item).above_input_tokens));
  const existing = items.map(item => {
    const tier = pricingObject(item);
    const rates = suggestions.get(tier.above_input_tokens);
    return rates ? { ...tier, rates: { ...rates, ...pricingObject(tier.rates) } } : item;
  });
  return [...existing, ...[...suggestions].flatMap(([above_input_tokens, rates]) => thresholds.has(above_input_tokens) ? [] : [{ above_input_tokens, rates }])];
}

export function priceMeters(row: Entity, profiles: BillingProfiles, edited: boolean) {
  return !edited && Array.isArray(row.values.pricing_components) ? records(row.values.pricing_components) : billingComponents(profiles);
}

export function defaultFollowPriceRow(rows: Entity[], operatorID: string): Entity {
  const books = rows.flatMap(row => records(row.values.price_books)).filter(book => pricingObject(book.price).model_id === "*");
  const retail = books.find(book => book.status === "active" && pricingObject(pricingObject(book.price).scope).kind === "retail");
  const rule = pricingObject(pricingObject(retail?.price).rule);
  const pricedScopes = Object.fromEntries(books.map(book => {
    const scope = pricingObject(pricingObject(book.price).scope);
    return [`${scope.kind}:${scope.seller_id}:${scope.buyer_id || ""}`, true];
  }));
  return { id: "*", values: { priced_scopes: pricedScopes, configuration: { action: "price", price: {
    model_id: "*", scope: { kind: "retail", seller_id: operatorID }, layer: "regular", rule: { mode: "follow", multiplier: rule.multiplier ?? "1" },
  } } } };
}
