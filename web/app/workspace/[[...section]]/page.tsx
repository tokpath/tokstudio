import { CustomerPage } from "@/components/product/customer";
export default async function Page({ params }: { params: Promise<{ section?: string[] }> }) {
  return <CustomerPage section={(await params).section?.join("/") || ""} />;
}
