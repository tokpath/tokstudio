import type { Metadata } from "next";
import { headers } from "next/headers";
import "./globals.css";
import "./model-market.css";
import { isTokPathStore } from "@/lib/tokpath-site";
import { AppProviders } from "./providers";
import { localeTags } from "@/lib/i18n";
import { requestLocale } from "@/lib/request-locale";
import { catalogText, localeDictionary } from "@/lib/i18n-catalogs";
export async function generateMetadata(): Promise<Metadata> { const locale = await requestLocale(); return { title: "TokenHub", description: catalogText(locale, "品牌模型服务、独立经营与统一资产账务") }; }
export default async function RootLayout({ children }: { children: React.ReactNode }) { const locale = await requestLocale(); const store=isTokPathStore((await headers()).get("x-tokenhub-host")); return <html lang={localeTags[locale]} suppressHydrationWarning><body className="min-h-screen bg-canvas font-sans text-ink antialiased"><AppProviders store={store} locale={locale} dictionary={localeDictionary(locale)} chineseDictionary={localeDictionary("zh")}>{children}</AppProviders></body></html>; }
