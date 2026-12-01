import type { ReactNode } from "react";
import { WorkspaceShell } from "@/components/product/workspace-shell";

export default function CustomerLayout({ children }: { children: ReactNode }) {
  return <WorkspaceShell>{children}</WorkspaceShell>;
}
