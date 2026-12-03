import type { Entity, JSONValue, Operation } from "@/lib/contracts";
import { cacheWriteLifetimes } from "@/lib/model-billing";
import { configurationSchema, groupResolutionPrices, resolutionPriceable, type ConfigNode } from "./operation-config";

type RecordValue = Record<string, JSONValue>;
export type BillingProfiles = Record<string, RecordValue>;
type PriceBook = { price: RecordValue; status: string; operations?: string[] };

export const billingOperationNames: Record<string, string> = {
  chat: "对话", responses: "Responses", embedding: "向量", image_generation: "图片生成",
  image_edit: "图片编辑", speech: "语音生成", transcription: "语音转写", video_generation: "视频生成",
};

export function pricingObject(value?: JSONValue): RecordValue {
  return value && typeof value === "object" && !Array.isArray(value) ? value : {};
}

function records(value?: JSONValue): RecordValue[] {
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
    scope: fields.scope, layer: fields.layer, ends_at: fields.ends_at, rule: fields.rule,
  } } } };
  return { billingSchema, priceSchema };
}

export function priceSelection(price: RecordValue) {
  const scope = pricingObject(price.scope);
  return [scope.kind || "retail", scope.buyer_id || "", price.layer || "regular"].join(":");
}

export function modelPriceBooks(row: Entity): PriceBook[] {
  return records(row.values.price_books).flatMap(book => {
    const price = pricingObject(book.price);
    if (price.model_id !== row.id) return [];
    const operations = book.change_kind === "model_pricing" && Array.isArray(book.operations) ? book.operations.map(String) : undefined;
    return [{ price, status: String(book.status || ""), operations }];
  });
}

export function priceEditorDraft(row: Entity, operatorID: string, selection?: RecordValue) {
  const scope = pricingObject(selection?.scope);
  const layer = String(selection?.layer || "regular");
  const kind = String(scope.kind || "retail");
  const chosenScope = { kind, seller_id: operatorID, ...(kind === "supply" && scope.buyer_id ? { buyer_id: scope.buyer_id } : {}) };
  const candidates = modelPriceBooks(row).filter(book => priceSelection(book.price) === priceSelection({ scope: chosenScope, layer }));
  const book = candidates.find(book => book.operations?.length) || candidates.find(book => book.status === "active") || candidates[0];
  const saved = book?.price;
  const rule = pricingObject(saved?.rule);
  const draft: RecordValue = { scope: chosenScope, layer, rule: rule.mode === "follow"
    ? { mode: "follow", multiplier: rule.multiplier ?? "1" } : { mode: "manual", components: records(rule.components) } };
  if (layer === "promotion" && saved?.ends_at) draft.ends_at = saved.ends_at;
  return { draft, book };
}

export function projectPriceDraft(draft: RecordValue, meters: RecordValue[]): RecordValue {
  const rule = pricingObject(draft.rule);
  if (rule.mode !== "manual") return draft;
  const saved = groupResolutionPrices(records(rule.components));
  const byKey = new Map(saved.map(item => [item.key, item]));
  const components = groupResolutionPrices(meters).map(meter => {
    const prior = byKey.get(meter.key);
    if (!prior || prior.unit !== meter.unit) return { ...meter, rate: "" };
    const editable = resolutionPriceable(String(meter.key), String(meter.unit));
    const priorSizes = records(prior.resolutions);
    const reservedSizes = new Set(priorSizes.map(row => row.size));
    const resolutions = [...records(meter.resolutions).filter(row => !reservedSizes.has(row.size)), ...priorSizes];
    return { ...meter, per: prior.per || meter.per, rate: prior.rate ?? "", ...(editable ? { resolutions } : {}) };
  });
  return { ...draft, rule: { ...rule, components } };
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
