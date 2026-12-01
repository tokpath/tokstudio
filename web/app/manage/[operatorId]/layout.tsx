import type { ReactNode } from "react";
import { WorkspaceShell } from "@/components/product/workspace-shell";

export default async function OperatorLayout({ children, params }: { children: ReactNode; params: Promise<{ operatorId: string }> }) {
  const { operatorId } = await params;
  return <WorkspaceShell operatorID={operatorId}>{children}</WorkspaceShell>;
}
