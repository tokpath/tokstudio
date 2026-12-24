import { AuthLoading } from "@/components/i18n";
import { Suspense } from "react";
import { AuthPage } from "@/components/product/auth";
export default function Page() { return <Suspense fallback={<AuthLoading/>}><AuthPage mode="register" /></Suspense>; }
