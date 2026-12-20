import type { ComponentProps } from "react";
import { Slider as SliderPrimitive } from "radix-ui";
import { cn } from "@/lib/utils";

export function Slider({
  className,
  thumbLabel = "调节滑块",
  ...props
}: ComponentProps<typeof SliderPrimitive.Root> & { thumbLabel?: string }) {
  return (
    <SliderPrimitive.Root
      data-slot="slider"
      className={cn(
        "relative flex w-full touch-none items-center select-none data-[disabled]:opacity-50",
        className,
      )}
      {...props}
    >
      <SliderPrimitive.Track
        data-slot="slider-track"
        className="relative h-2 w-full grow overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800"
      >
        <SliderPrimitive.Range
          data-slot="slider-range"
          className="absolute h-full rounded-full bg-gradient-to-r from-teal-500 to-blue-500"
        />
      </SliderPrimitive.Track>
      <SliderPrimitive.Thumb
        data-slot="slider-thumb"
        aria-label={thumbLabel}
        className="block size-4.5 shrink-0 cursor-pointer rounded-full border-2 border-teal-500 bg-white shadow-md ring-offset-background transition-[transform,box-shadow] hover:scale-110 focus-visible:ring-3 focus-visible:ring-teal-500/40 focus-visible:outline-none disabled:pointer-events-none dark:border-teal-400 dark:bg-slate-950"
      />
    </SliderPrimitive.Root>
  );
}
