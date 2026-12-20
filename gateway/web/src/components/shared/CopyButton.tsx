import { useState } from "react";
import { Check, Copy } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

export type CopyButtonProps = {
  value: string;
  label?: string;
  text?: string;
  variant?: "ghost" | "outline" | "secondary";
  size?: "icon-xs" | "icon-sm" | "xs" | "sm";
  className?: string;
};

export function CopyButton({
  value,
  label = "复制",
  text,
  variant = "ghost",
  size,
  className,
}: CopyButtonProps) {
  const [copied, setCopied] = useState(false);
  const resolvedSize = size ?? (text ? "sm" : "icon-sm");

  async function handleCopy(event: React.MouseEvent<HTMLButtonElement>) {
    event.stopPropagation();
    try {
      await navigator.clipboard.writeText(value);
      setCopied(true);
      toast.success("已复制到剪贴板");
      window.setTimeout(() => setCopied(false), 1500);
    } catch {
      setCopied(false);
      toast.error("复制失败");
    }
  }

  return (
    <Button
      type="button"
      size={resolvedSize}
      variant={variant}
      aria-label={label}
      title={label}
      className={cn("text-muted-foreground hover:text-foreground", className)}
      onKeyDown={(event) => {
        if (event.key === "Enter" || event.key === " ") event.stopPropagation();
      }}
      onClick={(event) => void handleCopy(event)}
    >
      {copied ? (
        <Check className="size-3.5 text-emerald-500" />
      ) : (
        <Copy className="size-3.5" />
      )}
      {text && <span>{copied ? "已复制" : text}</span>}
    </Button>
  );
}
