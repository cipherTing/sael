import { useEffect, useRef, useState } from "react";
import {
  AlertTriangle,
  CheckCircle2,
  Download,
  FileJson,
  FileSpreadsheet,
  Loader2,
  XCircle,
} from "lucide-react";
import { exportEventsStream } from "@/api/endpoints";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import type { TimeRangeValue } from "@/components/shared/TimeRangePicker";
import { formatBytes, formatCount } from "@/lib/format";
import { errorMessage, notifySuccess } from "@/lib/notifications";
import { cn } from "@/lib/utils";
import {
  computeRangeSpanDays,
  MAX_EXPORT_DAYS,
  validateNdjsonCompletion,
} from "./recordsUtils";

type ExportFormat = "csv" | "ndjson";

type ExportDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  queryParams: URLSearchParams;
  range: TimeRangeValue;
};

type ExportPhase = "idle" | "streaming" | "success" | "cancelled" | "error";

function triggerBrowserDownload(blob: Blob, filename: string) {
  const url = URL.createObjectURL(blob);
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = filename;
  document.body.appendChild(anchor);
  anchor.click();
  anchor.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function ExportDialog({
  open,
  onOpenChange,
  queryParams,
  range,
}: ExportDialogProps) {
  const [format, setFormat] = useState<ExportFormat>("ndjson");
  const [phase, setPhase] = useState<ExportPhase>("idle");
  const [bytesReceived, setBytesReceived] = useState(0);
  const [exportedCount, setExportedCount] = useState<number | undefined>();
  const [errorText, setErrorText] = useState("");
  const abortRef = useRef<AbortController | null>(null);

  const spanDays = computeRangeSpanDays(range);
  const exceedsLimit = spanDays > MAX_EXPORT_DAYS;

  useEffect(() => {
    if (!open) {
      abortRef.current?.abort();
      abortRef.current = null;
      setPhase("idle");
      setBytesReceived(0);
      setExportedCount(undefined);
      setErrorText("");
    }
  }, [open]);

  function handleCancel() {
    abortRef.current?.abort();
    abortRef.current = null;
    setPhase("cancelled");
  }

  async function handleStartExport() {
    if (exceedsLimit || phase === "streaming") return;
    const controller = new AbortController();
    abortRef.current = controller;
    setPhase("streaming");
    setBytesReceived(0);
    setExportedCount(undefined);
    setErrorText("");

    try {
      const exportParams = new URLSearchParams(queryParams);
      exportParams.delete("before_time");
      exportParams.delete("before_id");
      exportParams.delete("offset");
      exportParams.delete("limit");
      exportParams.delete("paged");

      const response = await exportEventsStream(exportParams, format, {
        signal: controller.signal,
      });

      const chunks: Uint8Array<ArrayBuffer>[] = [];
      let totalBytes = 0;

      if (response.body && typeof response.body.getReader === "function") {
        const reader = response.body.getReader();
        while (true) {
          const { done, value } = await reader.read();
          if (done) break;
          if (value && value.byteLength > 0) {
            const copy = new Uint8Array(value.byteLength);
            copy.set(value);
            chunks.push(copy);
            totalBytes += copy.byteLength;
            setBytesReceived(totalBytes);
          }
        }
      } else {
        const text = await response.text();
        const encoded = new TextEncoder().encode(text);
        const copy = new Uint8Array(encoded.byteLength);
        copy.set(encoded);
        chunks.push(copy);
        totalBytes = copy.byteLength;
        setBytesReceived(totalBytes);
      }

      if (controller.signal.aborted) {
        setPhase("cancelled");
        return;
      }

      if (format === "ndjson") {
        const combined = new Uint8Array(totalBytes);
        let offset = 0;
        for (const c of chunks) {
          combined.set(c, offset);
          offset += c.byteLength;
        }
        const text = new TextDecoder().decode(combined);
        const check = validateNdjsonCompletion(text);
        if (!check.complete) {
          setPhase("error");
          setErrorText(check.error || "导出传输中断，文件不完整，请重试");
          return;
        }
        setExportedCount(check.exported);
      }

      const mime =
        format === "csv"
          ? "text/csv;charset=utf-8"
          : "application/x-ndjson;charset=utf-8";
      const blob = new Blob(chunks, { type: mime });
      const stamp = new Date().toISOString().replace(/[:.]/g, "-").slice(0, 19);
      triggerBrowserDownload(blob, `sael-events-${stamp}.${format}`);

      setPhase("success");
      notifySuccess(
        `审计记录导出完成 (${formatBytes(totalBytes)})`,
      );
    } catch (err) {
      if (
        controller.signal.aborted ||
        (err instanceof DOMException && err.name === "AbortError")
      ) {
        setPhase("cancelled");
        return;
      }
      setPhase("error");
      setErrorText(errorMessage(err, "导出请求失败，请稍后重试"));
    } finally {
      abortRef.current = null;
    }
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!next && phase === "streaming") {
          handleCancel();
        }
        onOpenChange(next);
      }}
    >
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Download className="size-4.5 text-primary" />
            导出审计记录
          </DialogTitle>
          <DialogDescription>
            将按当前筛选条件与时间范围（{range.label}）导出审计记录，单次窗口上限为{" "}
            {MAX_EXPORT_DAYS} 天。
          </DialogDescription>
        </DialogHeader>

        {/* Format Selection */}
        <div className="grid grid-cols-2 gap-3">
          <button
            type="button"
            disabled={phase === "streaming"}
            onClick={() => setFormat("ndjson")}
            className={cn(
              "flex cursor-pointer flex-col gap-1.5 rounded-2xl border p-3.5 text-left transition-all disabled:cursor-not-allowed disabled:opacity-60",
              format === "ndjson"
                ? "border-primary bg-teal-500/[0.08] ring-1 ring-primary/30"
                : "border-border bg-well hover:border-border/80",
            )}
          >
            <div className="flex items-center gap-2 text-sm font-semibold text-foreground">
              <FileJson className="size-4 text-teal-500" />
              NDJSON
            </div>
            <p className="text-xs leading-relaxed text-muted-foreground">
              完整保留评分与命中链路，并包含完整请求参数。
            </p>
          </button>

          <button
            type="button"
            disabled={phase === "streaming"}
            onClick={() => setFormat("csv")}
            className={cn(
              "flex cursor-pointer flex-col gap-1.5 rounded-2xl border p-3.5 text-left transition-all disabled:cursor-not-allowed disabled:opacity-60",
              format === "csv"
                ? "border-primary bg-teal-500/[0.08] ring-1 ring-primary/30"
                : "border-border bg-well hover:border-border/80",
            )}
          >
            <div className="flex items-center gap-2 text-sm font-semibold text-foreground">
              <FileSpreadsheet className="size-4 text-blue-500" />
              CSV
            </div>
            <p className="text-xs leading-relaxed text-muted-foreground">
              扁平化表格格式，可直接用 Excel 或电子表格软件打开分析。
            </p>
          </button>
        </div>

        {/* 31-Day Guard Warning */}
        {exceedsLimit && (
          <div
            role="alert"
            className="flex items-start gap-2.5 rounded-xl border border-amber-500/35 bg-amber-500/[0.08] p-3 text-xs text-amber-800 dark:text-amber-300"
          >
            <AlertTriangle className="mt-0.5 size-4 shrink-0 text-amber-500" />
            <div className="space-y-0.5">
              <p className="font-semibold">
                当前时间范围约 {Math.ceil(spanDays)} 天，超出单次导出上限（
                {MAX_EXPORT_DAYS} 天）
              </p>
              <p className="opacity-90">
                请先在页面顶部缩小时间范围至 {MAX_EXPORT_DAYS} 天以内后再导出。
              </p>
            </div>
          </div>
        )}

        {/* Live Streaming Status */}
        {phase === "streaming" && (
          <div
            role="status"
            className="sael-well space-y-2 rounded-xl p-3.5 text-xs"
          >
            <div className="flex items-center justify-between gap-2">
              <span className="inline-flex items-center gap-2 font-medium text-foreground">
                <Loader2 className="size-4 animate-spin text-primary" />
                正在下载导出文件…
              </span>
              <span className="font-mono font-semibold tabular-nums text-primary">
                {formatBytes(bytesReceived)}
              </span>
            </div>
            <div className="h-1.5 w-full overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800">
              <div className="sael-skeleton h-full w-full rounded-full bg-gradient-to-r from-teal-500 to-blue-500" />
            </div>
            <p className="tabular-nums text-muted-foreground">
              已下载 {formatBytes(bytesReceived)}，随时可点击“取消导出”中止。
            </p>
          </div>
        )}

        {phase === "success" && (
          <div className="flex items-start gap-2.5 rounded-xl border border-emerald-500/30 bg-emerald-500/[0.08] p-3 text-xs text-emerald-800 dark:text-emerald-300">
            <CheckCircle2 className="mt-0.5 size-4 shrink-0 text-emerald-500" />
            <div className="space-y-0.5">
              <p className="font-semibold">导出完成并已开始下载</p>
              <p className="tabular-nums opacity-90">
                文件大小 {formatBytes(bytesReceived)}
                {exportedCount !== undefined
                  ? ` · 共 ${formatCount(exportedCount)} 条记录`
                  : ""}
              </p>
            </div>
          </div>
        )}

        {phase === "cancelled" && (
          <div className="flex items-center gap-2 rounded-xl border border-border bg-well p-3 text-xs text-muted-foreground">
            <XCircle className="size-4 shrink-0 text-amber-500" />
            <span>导出已取消。</span>
          </div>
        )}

        {phase === "error" && (
          <div
            role="alert"
            className="flex items-start gap-2.5 rounded-xl border border-rose-500/35 bg-rose-500/[0.08] p-3 text-xs text-rose-700 dark:text-rose-300"
          >
            <XCircle className="mt-0.5 size-4 shrink-0 text-rose-500" />
            <div className="space-y-0.5">
              <p className="font-semibold">导出未完成</p>
              <p>{errorText}</p>
            </div>
          </div>
        )}

        <DialogFooter>
          {phase === "streaming" ? (
            <Button
              type="button"
              variant="destructive"
              onClick={handleCancel}
            >
              取消导出
            </Button>
          ) : (
            <>
              <Button
                type="button"
                variant="outline"
                onClick={() => onOpenChange(false)}
              >
                关闭
              </Button>
              <Button
                type="button"
                disabled={exceedsLimit}
                onClick={() => void handleStartExport()}
              >
                <Download className="size-4" />
                开始导出 {format.toUpperCase()}
              </Button>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
