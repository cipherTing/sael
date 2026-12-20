import { useMemo, useState } from "react";
import { Check, Cpu, Plus, Sparkles, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { cn } from "@/lib/utils";

export type ModelScopePickerProps = {
  models: string[];
  observedModels: string[];
  configuredModels: string[];
  loadingObserved?: boolean;
  onChange: (next: string[]) => void;
};

export function ModelScopePicker({
  models,
  observedModels,
  configuredModels,
  loadingObserved = false,
  onChange,
}: ModelScopePickerProps) {
  const [query, setQuery] = useState("");
  const [open, setOpen] = useState(false);

  const selectedSet = useMemo(() => new Set(models), [models]);
  const observedSet = useMemo(() => new Set(observedModels), [observedModels]);

  const suggestions = useMemo(() => {
    const merged = new Set<string>([...observedModels, ...configuredModels]);
    const list = Array.from(merged).sort((a, b) => a.localeCompare(b));
    const q = query.trim().toLowerCase();
    if (!q) return list;
    return list.filter((item) => item.toLowerCase().includes(q));
  }, [observedModels, configuredModels, query]);

  const trimmedQuery = query.trim();
  const canCreateCustom =
    trimmedQuery.length > 0 &&
    !selectedSet.has(trimmedQuery) &&
    !suggestions.some((s) => s === trimmedQuery);

  function addModel(model: string) {
    const clean = model.trim();
    if (!clean || selectedSet.has(clean)) return;
    onChange([...models, clean]);
    setQuery("");
  }

  function removeModel(model: string) {
    onChange(models.filter((item) => item !== model));
  }

  function toggleModel(model: string) {
    if (selectedSet.has(model)) {
      removeModel(model);
    } else {
      addModel(model);
    }
  }

  return (
    <div className="space-y-2">
      <div className="flex items-center justify-between gap-2">
        <span className="inline-flex items-center gap-1.5 text-xs font-medium text-foreground">
          <Cpu className="size-3.5 text-primary" />
          <span>适用模型范围</span>
        </span>
        {models.length > 0 ? (
          <Button
            type="button"
            variant="ghost"
            size="xs"
            className="h-6 text-[11px] text-muted-foreground hover:text-foreground"
            onClick={() => onChange([])}
          >
            恢复为全部模型
          </Button>
        ) : (
          <span className="text-[11px] text-muted-foreground">
            留空表示对所有模型生效
          </span>
        )}
      </div>

      {/* Selected model pills */}
      <div className="flex flex-wrap items-center gap-1.5">
        {models.length === 0 ? (
          <span className="inline-flex items-center gap-1 rounded-lg border border-dashed border-border bg-well/60 px-2.5 py-1 text-xs text-muted-foreground">
            全部模型（不限）
          </span>
        ) : (
          models.map((model) => (
            <span
              key={model}
              className="inline-flex items-center gap-1.5 rounded-lg bg-teal-500/12 px-2.5 py-1 font-mono text-xs font-medium text-teal-700 ring-1 ring-teal-500/25 dark:text-teal-300 dark:ring-teal-400/25"
            >
              <span>{model}</span>
              <button
                type="button"
                aria-label={`移除模型 ${model}`}
                onClick={() => removeModel(model)}
                className="rounded p-0.5 transition-colors hover:bg-teal-500/20"
              >
                <X className="size-3" />
              </button>
            </span>
          ))
        )}
      </div>

      {/* Autocomplete input */}
      <div className="relative">
        <div className="flex gap-1.5">
          <Input
            value={query}
            placeholder={
              loadingObserved
                ? "正在加载线上观测模型…"
                : "搜索线上观测模型或输入自定义模型 ID，回车添加"
            }
            aria-label="搜索或添加模型范围"
            onFocus={() => setOpen(true)}
            onBlur={() => {
              // Delay close slightly so option button clicks register cleanly
              window.setTimeout(() => setOpen(false), 160);
            }}
            onChange={(e) => {
              setQuery(e.target.value);
              setOpen(true);
            }}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                e.preventDefault();
                if (trimmedQuery) {
                  addModel(trimmedQuery);
                }
              } else if (e.key === "Escape") {
                setOpen(false);
              }
            }}
            className="h-8 font-mono text-xs"
          />
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={!trimmedQuery || selectedSet.has(trimmedQuery)}
            onClick={() => addModel(trimmedQuery)}
            className="h-8 shrink-0 px-2.5 text-xs"
          >
            <Plus className="size-3.5" />
            添加
          </Button>
        </div>

        {open && (suggestions.length > 0 || canCreateCustom) && (
          <div
            role="listbox"
            aria-label="可选模型列表"
            className="absolute right-0 left-0 z-30 mt-1.5 max-h-52 overflow-y-auto rounded-xl border border-border bg-popover p-1.5 shadow-xl"
          >
            {canCreateCustom && (
              <button
                type="button"
                onMouseDown={(e) => {
                  e.preventDefault();
                  addModel(trimmedQuery);
                }}
                className="flex w-full items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left text-xs text-foreground transition-colors hover:bg-accent"
              >
                <span className="inline-flex items-center gap-1.5 font-mono">
                  <Plus className="size-3.5 text-primary" />
                  添加自定义模型「{trimmedQuery}」
                </span>
              </button>
            )}
            {suggestions.map((model) => {
              const picked = selectedSet.has(model);
              const isObserved = observedSet.has(model);
              return (
                <button
                  key={model}
                  type="button"
                  role="option"
                  aria-selected={picked}
                  onMouseDown={(e) => {
                    e.preventDefault();
                    toggleModel(model);
                  }}
                  className={cn(
                    "flex w-full items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left text-xs transition-colors hover:bg-accent",
                    picked && "bg-teal-500/10 text-foreground",
                  )}
                >
                  <span className="inline-flex min-w-0 items-center gap-2 font-mono">
                    <Check
                      className={cn(
                        "size-3.5 shrink-0 text-primary transition-opacity",
                        picked ? "opacity-100" : "opacity-0",
                      )}
                    />
                    <span className="truncate">{model}</span>
                  </span>
                  <span
                    className={cn(
                      "inline-flex shrink-0 items-center gap-1 rounded-md px-1.5 py-0.5 text-[10px] font-medium",
                      isObserved
                        ? "bg-blue-500/12 text-blue-600 dark:text-blue-300"
                        : "bg-slate-500/12 text-muted-foreground",
                    )}
                  >
                    {isObserved && <Sparkles className="size-2.5" />}
                    {isObserved ? "线上观测" : "策略已配"}
                  </span>
                </button>
              );
            })}
          </div>
        )}
      </div>
    </div>
  );
}
