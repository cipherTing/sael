import type { ReactNode } from "react";
import { CircleHelp } from "lucide-react";
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/popover";
import { cn } from "@/lib/utils";

export type HelpTipProps = {
  /** Help text/nodes (either `content` or `children` works). */
  content?: ReactNode;
  children?: ReactNode;
  label?: string;
  side?: "top" | "right" | "bottom" | "left";
  align?: "start" | "center" | "end";
  className?: string;
};

/**
 * Touch-friendly help tip backed by Radix Popover (tap on mobile, click on desktop,
 * no nested TooltipProvider issues).
 */
export function HelpTip({
  content,
  children,
  label = "查看说明",
  side = "top",
  align = "center",
  className,
}: HelpTipProps) {
  return (
    <Popover>
      <PopoverTrigger asChild>
        <button
          type="button"
          aria-label={label}
          onClick={(e) => e.stopPropagation()}
          className={cn(
            "inline-flex size-5 shrink-0 cursor-pointer items-center justify-center rounded-full text-muted-foreground transition-colors hover:bg-accent hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none",
            className,
          )}
        >
          <CircleHelp className="size-3.5" />
        </button>
      </PopoverTrigger>
      <PopoverContent
        side={side}
        align={align}
        className="w-72 rounded-xl px-3.5 py-2.5 text-xs leading-relaxed text-popover-foreground shadow-xl"
      >
        {content ?? children}
      </PopoverContent>
    </Popover>
  );
}
