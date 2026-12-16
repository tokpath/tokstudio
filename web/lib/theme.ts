import type { Theme } from "./contracts";
export function resolveTheme(brand: Theme = {}, channel: Theme = {}): Theme {
  return {
    primary_color: channel.primary_color ?? brand.primary_color,
    accent_color: channel.accent_color ?? brand.accent_color,
    logo_url: channel.logo_url ?? brand.logo_url,
    background_color: channel.background_color ?? brand.background_color,
    text_color: channel.text_color ?? brand.text_color,
  };
}

const validColor = (hex: string) => /^#[\da-f]{6}$/i.test(hex);
const rgb = (hex: string) => [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16));
function luminance(hex: string) {
  const channels = rgb(hex)
    .map((c) => c / 255)
    .map((v) => (v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4));
  return channels[0] * 0.2126 + channels[1] * 0.7152 + channels[2] * 0.0722;
}
function contrast(a: string, b: string) {
  const x = luminance(a),
    y = luminance(b);
  return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05);
}

/** Keep custom fills, using black on mid-tones where navy and white both fall short. */
export function brandForeground(color?: string | null): string {
  if (!color || !validColor(color)) return "#ffffff";
  if (contrast(color, "#ffffff") >= 4.5) return "#ffffff";
  return contrast(color, "#172334") >= 4.5 ? "#172334" : "#000000";
}

/** The accent used as text must remain readable on cards and tinted selections. */
export function brandInk(primary: string, surface: string) {
  if (!validColor(primary) || !validColor(surface)) return undefined;
  const colors = rgb(primary),
    bg = rgb(surface);
  const mix = (to: number[], fraction: number) =>
    "#" +
    colors
      .map((v, i) =>
        Math.round(v * (1 - fraction) + to[i] * fraction)
          .toString(16)
          .padStart(2, "0"),
      )
      .join("");
  const tinted = mix(bg, 0.88);
  const ink = rgb(brandForeground(surface) === "#ffffff" ? "#ffffff" : "#000000");
  for (let step = 0; step <= 20; step++) {
    const candidate = mix(ink, step / 20);
    if (contrast(candidate, surface) >= 4.5 && contrast(candidate, tinted) >= 4.5) return candidate;
  }
  return brandForeground(surface);
}
