"use client";

import { type ComponentProps, useId, useState } from "react";
import { Eye, EyeOff } from "lucide-react";
import { useI18n } from "@/components/i18n";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";

export function AuthPasswordInput({ caption, ...props }: ComponentProps<typeof Input> & { caption?: string }) {
  const { t } = useI18n();
  const id = useId();
  const [visible, setVisible] = useState(false);
  const label = t(visible ? "隐藏密码" : "显示密码");
  const Icon = visible ? EyeOff : Eye;
  return <div>
    <label htmlFor={id} className="block text-sm">{caption ?? t("密码")}</label>
    <div className="relative mt-2">
      <Input {...props} id={id} type={visible ? "text" : "password"} className="pr-12" />
      <Button type="button" size="icon" variant="ghost" className="absolute inset-y-0 right-0 h-11 w-11"
        aria-controls={id} aria-label={label} title={label} disabled={props.disabled} onClick={() => setVisible(previous => !previous)}>
        <Icon aria-hidden="true" className="h-4 w-4" />
      </Button>
    </div>
  </div>;
}
