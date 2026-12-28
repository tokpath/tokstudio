import type { Translator } from "./i18n";

export const cacheWriteLifetimes: [string, string][] = [["5m", "5 分钟"], ["30m", "30 分钟"], ["1h", "1 小时"], ["12h", "12 小时"]];
export const cacheWriteFallbackHelp = "已确认的写入量按匹配时长计费。时长未知或未定价时，依次使用统一写入价、同项已配置的最高时长价、普通输入价。写入量无法确认时，按普通输入计费。";
export const contextPriceHelp = "按整次请求的输入 Token 数选择超过的最高门槛。该档位未设置单价的项目使用基础单价。";
const cacheReadPricePattern = /^cache(?:_(text|image|audio|video))?$/;
const cacheWritePricePattern = /^cache_write(?:_(text|image|audio|video))?(?:_(5m|30m|1h|12h))?$/;
const inputModalities: Record<string, string> = { text: "输入文本", image: "输入图片", audio: "输入音频", video: "输入视频" };

export function isCacheReadPriceComponent(key: string) {
  return cacheReadPricePattern.test(key);
}

export function isCacheWritePriceComponent(key: string) {
  return cacheWritePricePattern.test(key);
}

// Generated labels may have an operator-authored specification suffix. Only
// system text is translated; the authored name stays literal in every locale.
export function billingLabel(value: string, t: Translator, component: string) {
  if (value === component || !value) {
    if (component === "input") value = "普通输入";
    if (component === "output") value = "输出";
  }
  const read = cacheReadPricePattern.exec(component);
  if (read && (!value || value === component)) value = "缓存读取";
  // Upcoming price changes only carry the component key.
  if (value === component) {
    const fallback = /^cache_write_fallback:(?:input|input_(text|image|audio|video)_tokens)$/.exec(component);
    if (fallback) {
      const label = t("缓存写入（未匹配档位）");
      return fallback[1] ? `${t(inputModalities[fallback[1]])} · ${label}` : label;
    }
    const write = cacheWritePricePattern.exec(component);
    if (write) {
      const lifetime = cacheWriteLifetimes.find(([key]) => key === write[2])?.[1];
      const label = lifetime ? t(`缓存写入（${lifetime}）`) : t("缓存写入");
      return write[1] ? `${t(inputModalities[write[1]])} · ${label}` : label;
    }
  }
  const parts = value.split(" · ");
  const cache = /^cache(?:_|$)/.test(component);
  const authored = !cache && parts.length > 2 ? parts.splice(2).join(" · ") : undefined;
  const labels = parts.map(part => part.split("、").map(name => t(name)).join("、"));
  // Older price and usage rows can omit the modality from the label.
  const modality = read?.[1] && t(inputModalities[read[1]]);
  if (modality && !labels.includes(modality)) labels.splice(labels.length - 1, 0, modality);
  const text = labels.join(" · ");
  return authored ? `${text} · ${authored}` : text;
}

export const workdayPriceHelp = "周一至周五按上海时间（UTC+8）和请求受理时刻计价。其余时段和周末使用基础单价。";
