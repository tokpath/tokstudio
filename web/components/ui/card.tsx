import * as React from "react";
import { cn } from "@/lib/utils";

export function Card({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) {
  return <section className={cn("th-card rounded-card border border-hairline bg-canvas-raised p-6", className)} {...props} />;
}
