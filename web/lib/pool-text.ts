import type { Locale } from "./i18n";
import type { ModelPoolOption } from "./model-pool-contracts";

type Text = Partial<
  Pick<ModelPoolOption, "name" | "names" | "group_name" | "group_names" | "description" | "descriptions" | "group_aliases">
>;

// Financial and activity records keep the source name and the stable ID.
export function recordedPoolName(row: { pool_name?: string | null; pool_names?: ModelPoolOption["names"] }, language: Locale) {
  return row.pool_names?.[language] || row.pool_names?.en || row.pool_name || "";
}

export function poolText(pool: Text, language: Locale) {
  return {
    name: pool.names?.[language] || pool.names?.en || pool.name || "",
    group: pool.group_names?.[language] || pool.group_names?.en || pool.group_name || "",
    description: pool.descriptions?.[language] || pool.descriptions?.en || pool.description || "",
  };
}

// Treat the stable group ID as identity. When two translated labels coincide,
// keep the source name visible in both the catalog and the Key picker.
export function poolGroupLabels(groups: Text[], language: Locale, ungrouped: string) {
  const counts = new Map<string, number>();
  const labels = groups.map((p) => {
    const text = poolText(p, language).group || ungrouped;
    counts.set(text, (counts.get(text) ?? 0) + 1);
    return text;
  });
  return labels.map((text, index) => {
    const source = groups[index].group_name;
    return (counts.get(text) ?? 0) > 1 && source && source !== text ? text + " (" + source + ")" : text;
  });
}

export function poolMatches(pool: Text & { name: string }, query: string) {
  const search = query.trim().toLowerCase();
  return [
    pool.name,
    pool.group_name,
    pool.description,
    ...Object.values(pool.names || {}),
    ...Object.values(pool.group_names || {}),
    ...Object.values(pool.descriptions || {}),
    ...(pool.group_aliases || []),
  ].some((text) => text?.toLowerCase().includes(search));
}
