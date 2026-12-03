import type { Translator } from "./i18n";

export const cacheWriteLifetimes: [string, string][] = [["5m", "5 分钟"], ["30m", "30 分钟"], ["1h", "1 小时"], ["12h", "12 小时"]];
const inputModalities: Record<string, string> = { text: "输入文本", image: "输入图片", audio: "输入音频", video: "输入视频" };

// Generated labels may have an operator-authored specification suffix. Only
// system text is translated; the authored name stays literal in every locale.
export function billingLabel(value: string, t: Translator, component: string) {
  // Upcoming price changes only carry the component key.
  if (value === component) {
    const write = /^cache_write(?:_(text|image|audio|video))?(?:_(5m|30m|1h|12h))?$/.exec(component);
    if (write) {
      const lifetime = cacheWriteLifetimes.find(([key]) => key === write[2])?.[1];
      const label = lifetime ? t(`缓存写入（${lifetime}）`) : t("缓存写入");
      return write[1] ? `${t(inputModalities[write[1]])} · ${label}` : label;
    }
  }
  const parts = value.split(" · ");
  const cacheWrite = component === "cache_write" || component.startsWith("cache_write_");
  const authored = !cacheWrite && parts.length > 2 ? parts.splice(2).join(" · ") : undefined;
  const text = parts.map(part => part.split("、").map(name => t(name)).join("、")).join(" · ");
  return authored ? `${text} · ${authored}` : text;
}
