import { useEffect, type ReactNode } from "react";
import { Loader2, RotateCcw, Save } from "lucide-react";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

export type FormNavigationGuardProps = {
  dirty: boolean;
  saving?: boolean;
  disabled?: boolean;
  message?: string;
  saveLabel?: string;
  resetLabel?: string;
  onSave: () => void | Promise<void>;
  onReset?: () => void;
  extra?: ReactNode;
  className?: string;
};

/**
 * Protects unsaved form changes with `beforeunload` warning and a sleek
 * sticky command-center save bar when dirty.
 */
export function FormNavigationGuard({
  dirty,
  saving = false,
  disabled = false,
  message = "您有未保存的配置更改",
  saveLabel = "保存更改",
  resetLabel = "放弃更改",
  onSave,
  onReset,
  extra,
  className,
}: FormNavigationGuardProps) {
  useEffect(() => {
    if (!dirty) return;
    const handleBeforeUnload = (event: BeforeUnloadEvent) => {
      event.preventDefault();
      event.returnValue = "";
    };
    window.addEventListener("beforeunload", handleBeforeUnload);
    return () => window.removeEventListener("beforeunload", handleBeforeUnload);
  }, [dirty]);

  if (!dirty) return null;

  return (
    <div
      role="status"
      aria-live="polite"
      className={cn(
        "sticky bottom-4 z-30 mt-6 flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-teal-500/35 bg-card/95 px-4 py-3 shadow-2xl ring-1 ring-teal-500/20 backdrop-blur-md dark:bg-slate-900/95",
        className,
      )}
    >
      <div className="flex items-center gap-2.5 text-sm font-medium text-foreground">
        <span className="relative flex size-2.5 shrink-0">
          <span className="sael-pulse-ring absolute inline-flex size-full rounded-full bg-amber-400" />
          <span className="relative inline-flex size-2.5 rounded-full bg-amber-500" />
        </span>
        <span>{message}</span>
      </div>
      <div className="flex flex-wrap items-center gap-2">
        {extra}
        {onReset && (
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={saving}
            onClick={onReset}
          >
            <RotateCcw className="size-3.5" />
            {resetLabel}
          </Button>
        )}
        <Button
          type="button"
          size="sm"
          disabled={saving || disabled}
          onClick={() => void onSave()}
        >
          {saving ? (
            <Loader2 className="size-3.5 animate-spin" />
          ) : (
            <Save className="size-3.5" />
          )}
          {saving ? "保存中…" : saveLabel}
        </Button>
      </div>
    </div>
  );
}
