import { useEffect, useState, type ReactNode } from "react";
import { AlertTriangle, Loader2, ShieldAlert } from "lucide-react";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { cn } from "@/lib/utils";

export type ConfirmDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  description: ReactNode;
  confirmLabel?: string;
  cancelLabel?: string;
  tone?: "danger" | "warn" | "default";
  /**
   * When set, requires the operator to type this exact phrase before confirming
   * (graduated friction for destructive actions like purging cache or rolling back policy).
   */
  requirePhrase?: string;
  requirePhraseHint?: string;
  loading?: boolean;
  onConfirm: () => void | Promise<void>;
};

export function ConfirmDialog({
  open,
  onOpenChange,
  title,
  description,
  confirmLabel = "确认执行",
  cancelLabel = "取消",
  tone = "default",
  requirePhrase,
  requirePhraseHint,
  loading = false,
  onConfirm,
}: ConfirmDialogProps) {
  const [typed, setTyped] = useState("");
  const [internalBusy, setInternalBusy] = useState(false);

  useEffect(() => {
    if (!open) {
      setTyped("");
      setInternalBusy(false);
    }
  }, [open]);

  const busy = loading || internalBusy;
  const phraseMatched = !requirePhrase || typed.trim() === requirePhrase;

  async function handleConfirm() {
    if (!phraseMatched || busy) return;
    setInternalBusy(true);
    try {
      await onConfirm();
      onOpenChange(false);
    } finally {
      setInternalBusy(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={(next) => !busy && onOpenChange(next)}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <div className="flex items-start gap-3">
            {tone !== "default" && (
              <span
                className={cn(
                  "mt-0.5 inline-flex size-9 shrink-0 items-center justify-center rounded-xl ring-1",
                  tone === "danger"
                    ? "bg-rose-500/12 text-rose-600 ring-rose-500/25 dark:text-rose-400"
                    : "bg-amber-500/12 text-amber-600 ring-amber-500/25 dark:text-amber-400",
                )}
              >
                {tone === "danger" ? (
                  <ShieldAlert className="size-4.5" />
                ) : (
                  <AlertTriangle className="size-4.5" />
                )}
              </span>
            )}
            <div className="min-w-0 space-y-1.5">
              <DialogTitle>{title}</DialogTitle>
              <DialogDescription asChild={typeof description !== "string"}>
                {typeof description === "string" ? (
                  description
                ) : (
                  <div className="text-sm leading-relaxed text-muted-foreground">
                    {description}
                  </div>
                )}
              </DialogDescription>
            </div>
          </div>
        </DialogHeader>

        {requirePhrase && (
          <div className="space-y-2 rounded-xl border border-border bg-well p-3.5">
            <label className="block text-xs text-muted-foreground">
              {requirePhraseHint || (
                <>
                  请输入{" "}
                  <code className="rounded bg-card px-1.5 py-0.5 font-mono font-semibold text-foreground ring-1 ring-border">
                    {requirePhrase}
                  </code>{" "}
                  以确认此高危操作
                </>
              )}
            </label>
            <Input
              autoFocus
              aria-label={`输入确认口令 ${requirePhrase}`}
              placeholder={requirePhrase}
              value={typed}
              disabled={busy}
              onChange={(e) => setTyped(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter" && phraseMatched && !busy) {
                  e.preventDefault();
                  void handleConfirm();
                }
              }}
              className="font-mono"
            />
          </div>
        )}

        <DialogFooter className="mt-1">
          <Button
            type="button"
            variant="outline"
            disabled={busy}
            onClick={() => onOpenChange(false)}
          >
            {cancelLabel}
          </Button>
          <Button
            type="button"
            variant={tone === "danger" ? "destructive" : "default"}
            disabled={!phraseMatched || busy}
            onClick={() => void handleConfirm()}
          >
            {busy && <Loader2 className="size-4 animate-spin" />}
            {confirmLabel}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
