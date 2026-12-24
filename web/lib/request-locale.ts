import { cookies, headers } from "next/headers";
import { localeCookie, resolveLocale } from "./i18n";

// A display hint only. No address lookup, storage, business rules,
// currency or authorization decisions depend on these headers.
export async function requestLocale() {
  const [jar, h] = await Promise.all([cookies(), headers()]);
  const country = h.has("cf-ray") && h.has("cf-connecting-ip") ? h.get("cf-ipcountry") : null;
  return resolveLocale(jar.get(localeCookie)?.value, h.get("accept-language") || "", country || "");
}
