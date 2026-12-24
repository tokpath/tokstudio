import { AuthLoading } from "@/components/i18n";
import { Suspense } from "react";
import { StaffInvitation } from "@/components/product/staff-invitation";
export default function Page(){return <Suspense fallback={<AuthLoading invitation/>}><StaffInvitation/></Suspense>}
