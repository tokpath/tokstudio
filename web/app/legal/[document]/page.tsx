import { cookies, headers } from "next/headers";
import { notFound } from "next/navigation";
import { PolicyDocument } from "@/components/legal/document";
import { localeCookie, resolveLocale } from "@/lib/i18n";
import { catalogText } from "@/lib/i18n-catalogs";
import { isTokPathStore, notices, type NoticeName } from "@/lib/tokpath-site";

type Props={params:Promise<{document:string}>};

async function pageName({params}:Props) {
  const {document}=await params;
  if(!isTokPathStore((await headers()).get("x-tokenhub-host"))||!Object.hasOwn(notices,document))notFound();
  return document as NoticeName;
}

export async function generateMetadata(props:Props) {
  const name=await pageName(props);
  const locale=resolveLocale((await cookies()).get(localeCookie)?.value,(await headers()).get("accept-language")||"");
  return {title:catalogText(locale,notices[name])+" · TokPath"};
}

export default async function Page(props:Props) {
  return <PolicyDocument name={await pageName(props)}/>;
}
