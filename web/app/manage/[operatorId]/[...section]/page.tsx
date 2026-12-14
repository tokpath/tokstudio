import { ManagementPage } from "@/components/product/management";
import { operatorResourcePath } from "@/lib/navigation";
import { redirect } from "next/navigation";

type Search = Record<string, string | string[] | undefined>;

function invoiceLink(operatorID: string, received: boolean, search: Search, record?: string) {
  const params = new URLSearchParams({ section: received ? "received" : "issued" });
  for (const key of ["q", "status", "cursor", "previous", "detail"]) {
    const value = search[key];
    if (typeof value === "string") params.set(key, value);
    else if (key === "previous") value?.forEach(cursor => params.append(key, cursor));
  }
  if (record) {
    params.set("detail", record);
    // A standalone notification can refer to a row beyond the first page.
    if (!params.has("q") && !params.has("cursor")) params.set("q", record);
  }
  return operatorResourcePath(operatorID, "invoices") + "?" + params;
}

export default async function Page({ params, searchParams }: {
  params: Promise<{ operatorId: string; section: string[] }>;
  searchParams: Promise<Search>;
}) {
  const { operatorId, section } = await params;
  const search = await searchParams;
  const record = typeof search.record === "string" ? search.record : undefined;
  if (section.length === 1 && section[0] === "procurement-invoices") redirect(invoiceLink(operatorId, true, search, record));
  if (section.length === 1 && section[0] === "invoices" && record) redirect(invoiceLink(operatorId, search.section === "received", search, record));
  if (section[0] === "exits") redirect(operatorResourcePath(operatorId, "takeovers"));
  return <ManagementPage operatorID={operatorId} resource={section.map(encodeURIComponent).join("/")} record={record} />;
}
