import { useMemo, useRef, useState } from "react";
import {
  AlertTriangle,
  CheckCircle2,
  FileJson2,
  Upload,
  X,
} from "lucide-react";
import type { Action, Condition, Match, ReviewMode, Scene } from "@/api/types";
import { StatusBadge } from "@/components/shared/StatusBadge";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Textarea } from "@/components/ui/textarea";
import {
  DEFAULT_BLOCK_MESSAGE,
  normalizeScene,
  sceneReviewMode,
} from "@/lib/policy";
import { cn } from "@/lib/utils";
import { normalizeScenesList, prepareScenesForSave } from "./sceneHelpers";

export const POLICY_EXPORT_FORMAT = "sael-policy-v1" as const;
const MAX_IMPORT_FILE_BYTES = 2 * 1024 * 1024; // 2 MB

export type PolicyExportEnvelope = {
  format: typeof POLICY_EXPORT_FORMAT;
  exported_at: string;
  scenes: Scene[];
  block_message: string;
};

export type ParsedPolicyImport = {
  scenes: Scene[];
  blockMessage?: string;
  hasBlockMessage: boolean;
};

export type PolicyImportParseResult =
  | { ok: true; data: ParsedPolicyImport }
  | { ok: false; error: string };

function pad2(n: number): string {
  return String(n).padStart(2, "0");
}

export function formatPolicyExportFilename(now: Date = new Date()): string {
  const yyyy = now.getFullYear();
  const mm = pad2(now.getMonth() + 1);
  const dd = pad2(now.getDate());
  const hh = pad2(now.getHours());
  const min = pad2(now.getMinutes());
  return `sael-policy-${yyyy}${mm}${dd}-${hh}${min}.json`;
}

export function buildPolicyExportPayload(
  scenes: Scene[],
  blockMessage: string,
  ttlDraftById: Record<string, string>,
  now: Date = new Date(),
): PolicyExportEnvelope {
  return {
    format: POLICY_EXPORT_FORMAT,
    exported_at: now.toISOString(),
    scenes: prepareScenesForSave(scenes, ttlDraftById),
    block_message: blockMessage.trim() || DEFAULT_BLOCK_MESSAGE,
  };
}

function triggerJsonDownload(blob: Blob, filename: string) {
  const url = URL.createObjectURL(blob);
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = filename;
  document.body.appendChild(anchor);
  anchor.click();
  anchor.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function exportPolicyDraftAsJSON(
  scenes: Scene[],
  blockMessage: string,
  ttlDraftById: Record<string, string>,
  now: Date = new Date(),
): { filename: string; payload: PolicyExportEnvelope } {
  const filename = formatPolicyExportFilename(now);
  const payload = buildPolicyExportPayload(
    scenes,
    blockMessage,
    ttlDraftById,
    now,
  );
  const json = `${JSON.stringify(payload, null, 2)}\n`;
  const blob = new Blob([json], { type: "application/json;charset=utf-8" });
  triggerJsonDownload(blob, filename);
  return { filename, payload };
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

function validateStringArray(
  raw: unknown,
  fieldLabel: string,
  scenePrefix: string,
): { ok: true; value: string[] | undefined } | { ok: false; error: string } {
  if (raw === undefined || raw === null) {
    return { ok: true, value: undefined };
  }
  if (!Array.isArray(raw)) {
    return {
      ok: false,
      error: `${scenePrefix}的 ${fieldLabel} 必须为字符串数组`,
    };
  }
  for (const item of raw) {
    if (typeof item !== "string") {
      return {
        ok: false,
        error: `${scenePrefix}的 ${fieldLabel} 包含非字符串元素`,
      };
    }
  }
  return { ok: true, value: raw };
}

export function parsePolicyImportJSON(raw: string): PolicyImportParseResult {
  const trimmed = raw.trim();
  if (!trimmed) {
    return { ok: false, error: "请上传 .json 文件或粘贴策略 JSON 内容" };
  }

  let parsed: unknown;
  try {
    parsed = JSON.parse(trimmed);
  } catch (err) {
    const detail = err instanceof Error ? err.message : "语法错误";
    return { ok: false, error: `JSON 解析失败：${detail}` };
  }

  if (!isPlainObject(parsed)) {
    return {
      ok: false,
      error: "导入内容必须为 JSON 对象，且包含 scenes 数组",
    };
  }

  if (
    parsed.format !== undefined &&
    parsed.format !== null &&
    parsed.format !== POLICY_EXPORT_FORMAT
  ) {
    return {
      ok: false,
      error: `不支持的策略格式「${String(parsed.format)}」，仅支持 ${POLICY_EXPORT_FORMAT}`,
    };
  }

  if (!Array.isArray(parsed.scenes)) {
    return { ok: false, error: "JSON 缺少有效的 scenes 数组字段" };
  }

  const normalizedScenes: Scene[] = [];
  const seenIds = new Set<string>();

  for (let i = 0; i < parsed.scenes.length; i += 1) {
    const entry = parsed.scenes[i];
    const scenePrefix = `第 ${i + 1} 个场景`;

    if (!isPlainObject(entry)) {
      return { ok: false, error: `${scenePrefix}必须为合法对象结构` };
    }

    if (typeof entry.id !== "string" || !entry.id.trim()) {
      return { ok: false, error: `${scenePrefix}缺少有效的 id 标识` };
    }
    const id = entry.id.trim();
    if (seenIds.has(id)) {
      return { ok: false, error: `存在重复的场景 id「${id}」` };
    }
    seenIds.add(id);

    if (typeof entry.name !== "string" || !entry.name.trim()) {
      return { ok: false, error: `${scenePrefix}（${id}）缺少有效的 name 名称` };
    }
    const name = entry.name.trim();

    if (
      entry.note !== undefined &&
      entry.note !== null &&
      typeof entry.note !== "string"
    ) {
      return { ok: false, error: `${scenePrefix}「${name}」的 note 必须为字符串` };
    }

    if (entry.match !== "any" && entry.match !== "all") {
      return {
        ok: false,
        error: `${scenePrefix}「${name}」的 match 必须为 "any" 或 "all"`,
      };
    }
    const match: Match = entry.match;

    if (entry.action !== "allow" && entry.action !== "block") {
      return {
        ok: false,
        error: `${scenePrefix}「${name}」的 action 必须为 "allow" 或 "block"`,
      };
    }
    const action: Action = entry.action;

    let reviewMode: ReviewMode | undefined;
    if (entry.review_mode !== undefined && entry.review_mode !== null) {
      if (
        entry.review_mode !== "blocking" &&
        entry.review_mode !== "non_blocking"
      ) {
        return {
          ok: false,
          error: `${scenePrefix}「${name}」的 review_mode 必须为 "blocking" 或 "non_blocking"`,
        };
      }
      reviewMode = entry.review_mode;
    }

    if (entry.enabled !== undefined && typeof entry.enabled !== "boolean") {
      return {
        ok: false,
        error: `${scenePrefix}「${name}」的 enabled 必须为布尔值`,
      };
    }

    if (
      entry.needs_endpoint_selection !== undefined &&
      typeof entry.needs_endpoint_selection !== "boolean"
    ) {
      return {
        ok: false,
        error: `${scenePrefix}「${name}」的 needs_endpoint_selection 必须为布尔值`,
      };
    }

    const endpointsCheck = validateStringArray(
      entry.endpoints,
      "endpoints",
      `${scenePrefix}「${name}」`,
    );
    if (!endpointsCheck.ok) return endpointsCheck;

    const modelsCheck = validateStringArray(
      entry.models,
      "models",
      `${scenePrefix}「${name}」`,
    );
    if (!modelsCheck.ok) return modelsCheck;

    if (
      entry.session_block_enabled !== undefined &&
      typeof entry.session_block_enabled !== "boolean"
    ) {
      return {
        ok: false,
        error: `${scenePrefix}「${name}」的 session_block_enabled 必须为布尔值`,
      };
    }

    if (
      entry.session_block_ttl_seconds !== undefined &&
      (typeof entry.session_block_ttl_seconds !== "number" ||
        !Number.isFinite(entry.session_block_ttl_seconds) ||
        entry.session_block_ttl_seconds < 0)
    ) {
      return {
        ok: false,
        error: `${scenePrefix}「${name}」的 session_block_ttl_seconds 必须为非负数字`,
      };
    }

    if (!Array.isArray(entry.conditions)) {
      return {
        ok: false,
        error: `${scenePrefix}「${name}」缺少有效的 conditions 条件数组`,
      };
    }

    const conditions: Condition[] = [];
    for (let j = 0; j < entry.conditions.length; j += 1) {
      const cond = entry.conditions[j];
      const condPrefix = `${scenePrefix}「${name}」的第 ${j + 1} 条条件`;
      if (!isPlainObject(cond)) {
        return { ok: false, error: `${condPrefix}必须为对象结构` };
      }
      if (typeof cond.question !== "string" || !cond.question.trim()) {
        return { ok: false, error: `${condPrefix}缺少有效的 question 维度名` };
      }
      if (
        typeof cond.threshold !== "number" ||
        !Number.isFinite(cond.threshold) ||
        cond.threshold < 0
      ) {
        return {
          ok: false,
          error: `${condPrefix}（${cond.question}）的 threshold 必须为非负数字`,
        };
      }
      if (
        cond.record_only !== undefined &&
        typeof cond.record_only !== "boolean"
      ) {
        return {
          ok: false,
          error: `${condPrefix}（${cond.question}）的 record_only 必须为布尔值`,
        };
      }
      conditions.push({
        question: cond.question.trim(),
        threshold: cond.threshold,
        ...(cond.record_only !== undefined
          ? { record_only: cond.record_only }
          : {}),
      });
    }

    const cleanScene: Scene = {
      id,
      name,
      ...(typeof entry.note === "string" && entry.note.trim()
        ? { note: entry.note.trim() }
        : {}),
      enabled: entry.enabled,
      ...(entry.needs_endpoint_selection
        ? { needs_endpoint_selection: true }
        : {}),
      review_mode: reviewMode,
      match,
      action,
      endpoints: endpointsCheck.value,
      models: modelsCheck.value,
      session_block_enabled: entry.session_block_enabled,
      session_block_ttl_seconds: entry.session_block_ttl_seconds,
      conditions,
    };

    normalizedScenes.push(normalizeScene(cleanScene));
  }

  let blockMessage: string | undefined;
  let hasBlockMessage = false;
  if (parsed.block_message !== undefined && parsed.block_message !== null) {
    if (typeof parsed.block_message !== "string") {
      return { ok: false, error: "block_message 字段必须为字符串" };
    }
    if (parsed.block_message.trim()) {
      blockMessage = parsed.block_message;
      hasBlockMessage = true;
    }
  }

  return {
    ok: true,
    data: {
      scenes: normalizeScenesList(normalizedScenes),
      blockMessage,
      hasBlockMessage,
    },
  };
}

export type PolicyImportExportDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  currentSceneCount: number;
  onImport: (imported: { scenes: Scene[]; blockMessage?: string }) => void;
};

export function PolicyImportExportDialog({
  open,
  onOpenChange,
  currentSceneCount,
  onImport,
}: PolicyImportExportDialogProps) {
  const fileInputRef = useRef<HTMLInputElement>(null);
  const [rawJson, setRawJson] = useState("");
  const [fileName, setFileName] = useState<string | null>(null);
  const [fileError, setFileError] = useState<string | null>(null);
  const [isDragging, setIsDragging] = useState(false);

  const parsedResult = useMemo<PolicyImportParseResult | null>(() => {
    if (!rawJson.trim()) return null;
    return parsePolicyImportJSON(rawJson);
  }, [rawJson]);

  function resetState() {
    setRawJson("");
    setFileName(null);
    setFileError(null);
    setIsDragging(false);
    if (fileInputRef.current) {
      fileInputRef.current.value = "";
    }
  }

  function handleOpenChange(next: boolean) {
    if (!next) {
      resetState();
    }
    onOpenChange(next);
  }

  async function loadFile(file: File | undefined | null) {
    if (!file) return;
    setFileError(null);
    if (file.size > MAX_IMPORT_FILE_BYTES) {
      setFileError("策略文件超过 2 MB 上限，请确认是否选择了正确的 JSON 文件");
      return;
    }
    try {
      const content =
        typeof file.text === "function"
          ? await file.text()
          : await new Promise<string>((resolve, reject) => {
              const reader = new FileReader();
              reader.onload = () => resolve(String(reader.result ?? ""));
              reader.onerror = () => reject(new Error("文件读取失败"));
              reader.readAsText(file);
            });
      setFileName(file.name);
      setRawJson(content);
    } catch {
      setFileError("无法读取所选文件，请重试或直接粘贴 JSON 内容");
    }
  }

  function handleConfirmImport() {
    if (!parsedResult || !parsedResult.ok) return;
    onImport({
      scenes: parsedResult.data.scenes,
      blockMessage: parsedResult.data.blockMessage,
    });
    resetState();
    onOpenChange(false);
  }

  const validData = parsedResult?.ok ? parsedResult.data : null;
  const activeError =
    fileError || (parsedResult && !parsedResult.ok ? parsedResult.error : null);

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent className="sm:max-w-xl">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <FileJson2 className="size-4 text-primary" />
            导入策略 JSON 至草稿
          </DialogTitle>
          <DialogDescription>
            上传导出的{" "}
            <code className="rounded bg-well px-1 py-0.5 font-mono text-xs text-foreground">
              .json
            </code>{" "}
            策略文件或直接粘贴 JSON 文本。导入内容仅写入当前编辑器草稿，不会立即影响线上流量。
          </DialogDescription>
        </DialogHeader>

        <div className="space-y-4">
          {/* File upload dropzone */}
          <div
            onDragOver={(e) => {
              e.preventDefault();
              setIsDragging(true);
            }}
            onDragLeave={() => setIsDragging(false)}
            onDrop={(e) => {
              e.preventDefault();
              setIsDragging(false);
              void loadFile(e.dataTransfer.files?.[0]);
            }}
            className={cn(
              "flex flex-wrap items-center justify-between gap-3 rounded-xl border border-dashed px-3.5 py-3 transition-colors",
              isDragging
                ? "border-primary bg-primary/[0.06]"
                : "border-border bg-well/50",
            )}
          >
            <input
              ref={fileInputRef}
              type="file"
              accept=".json,application/json"
              aria-label="选择策略 JSON 文件"
              className="sr-only"
              onChange={(e) => {
                void loadFile(e.target.files?.[0]);
              }}
            />

            <div className="flex min-w-0 items-center gap-2.5 text-xs">
              <span className="inline-flex size-8 shrink-0 items-center justify-center rounded-lg border border-border bg-card text-primary">
                <Upload className="size-4" />
              </span>
              <div className="min-w-0">
                <div className="truncate font-medium text-foreground">
                  {fileName ? `已载入：${fileName}` : "拖拽或选择 .json 策略文件"}
                </div>
                <div className="text-[11px] text-muted-foreground">
                  支持 Sael 导出的 sael-policy-v1 或标准策略 JSON
                </div>
              </div>
            </div>

            <div className="flex items-center gap-1.5">
              {(rawJson || fileName) && (
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  onClick={resetState}
                  className="text-muted-foreground hover:text-foreground"
                >
                  <X className="size-3" />
                  清空
                </Button>
              )}
              <Button
                type="button"
                variant="outline"
                size="xs"
                onClick={() => fileInputRef.current?.click()}
              >
                选择文件
              </Button>
            </div>
          </div>

          {/* Direct JSON paste textarea */}
          <div className="space-y-1.5">
            <label
              htmlFor="policy-import-json-input"
              className="block text-xs font-medium text-foreground"
            >
              JSON 内容（支持直接粘贴或上传后二次微调）
            </label>
            <Textarea
              id="policy-import-json-input"
              aria-label="策略 JSON 内容"
              rows={7}
              value={rawJson}
              onChange={(e) => {
                setFileError(null);
                setRawJson(e.target.value);
              }}
              placeholder={
                '{\n  "format": "sael-policy-v1",\n  "scenes": [ ... ],\n  "block_message": "Request denied. {request_id}"\n}'
              }
              className="max-h-56 font-mono text-xs"
            />
          </div>

          {/* Validation error or crystal-clear preview */}
          {activeError && (
            <div
              role="alert"
              data-testid="policy-import-error"
              className="flex items-start gap-2 rounded-xl border border-rose-500/35 bg-rose-500/[0.07] px-3.5 py-2.5 text-xs text-rose-700 dark:text-rose-300"
            >
              <AlertTriangle className="mt-0.5 size-4 shrink-0 text-rose-600 dark:text-rose-400" />
              <span className="leading-relaxed">{activeError}</span>
            </div>
          )}

          {validData && !fileError && (
            <div
              data-testid="policy-import-preview"
              className="space-y-2.5 rounded-xl border border-teal-500/35 bg-teal-500/[0.07] p-3.5 text-xs"
            >
              <div className="flex items-start gap-2 text-teal-800 dark:text-teal-200">
                <CheckCircle2 className="mt-0.5 size-4 shrink-0 text-teal-600 dark:text-teal-400" />
                <p className="leading-relaxed font-medium">
                  将导入 {validData.scenes.length} 个场景
                  {validData.hasBlockMessage ? "及拦截提示模板" : ""}
                  至当前编辑器草稿；不会立即影响线上，可先在「策略仿真」验证后再保存
                </p>
              </div>

              {validData.scenes.length > 0 && (
                <ul className="space-y-1 pl-6">
                  {validData.scenes.slice(0, 5).map((scene, idx) => {
                    const mode = sceneReviewMode(scene);
                    return (
                      <li
                        key={scene.id}
                        className="flex flex-wrap items-center justify-between gap-2 text-[11px] text-foreground"
                      >
                        <span className="truncate font-medium">
                          #{idx + 1} {scene.name}
                        </span>
                        <span className="inline-flex shrink-0 items-center gap-1.5">
                          <StatusBadge
                            tone={
                              mode === "non_blocking"
                                ? "teal"
                                : scene.action === "block"
                                  ? "danger"
                                  : "warn"
                            }
                            size="xs"
                            dot={false}
                          >
                            {mode === "non_blocking"
                              ? "非阻塞观察"
                              : scene.action === "block"
                                ? "阻塞拦截"
                                : "仅记录"}
                          </StatusBadge>
                          <span className="tabular-nums text-muted-foreground">
                            {scene.conditions.length} 条件
                          </span>
                        </span>
                      </li>
                    );
                  })}
                  {validData.scenes.length > 5 && (
                    <li className="text-[11px] text-muted-foreground">
                      … 其余 {validData.scenes.length - 5} 个场景
                    </li>
                  )}
                </ul>
              )}

              {currentSceneCount > 0 && (
                <p className="pl-6 text-[11px] text-muted-foreground">
                  当前编辑器中的 {currentSceneCount} 个场景将在草稿内替换为导入结果；未保存前可随时点击「放弃未保存更改」还原线上策略。
                </p>
              )}
            </div>
          )}
        </div>

        <DialogFooter>
          <Button
            type="button"
            variant="outline"
            onClick={() => handleOpenChange(false)}
          >
            取消
          </Button>
          <Button
            type="button"
            disabled={!validData || Boolean(fileError)}
            onClick={handleConfirmImport}
          >
            <Upload className="size-3.5" />
            导入至草稿
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
