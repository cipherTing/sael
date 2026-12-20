import { useEffect, useState, type FormEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Activity,
  CheckCircle2,
  ChevronDown,
  ExternalLink,
  Globe,
  Link2,
  Loader2,
  RefreshCw,
  RotateCcw,
  Save,
  Server,
  Sparkles,
  XCircle,
} from "lucide-react";
import {
  checkGatewayVersion,
  getAccess,
  getGatewayVersion,
  getUpstream,
  probeUpstream,
  queryKeys,
  updateUpstream,
} from "@/api/endpoints";
import type { UpstreamProbeResult } from "@/api/types";
import {
  CopyButton,
  ErrorState,
  FormNavigationGuard,
  StatusBadge,
  type StatusTone,
} from "@/components/shared";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { useConsole } from "@/layout/ConsoleContext";
import { formatDuration, formatTime } from "@/lib/format";
import { notifyError, notifySuccess } from "@/lib/notifications";
import { cn } from "@/lib/utils";

function validateUpstreamBaseUrl(raw: string): string {
  const trimmed = raw.trim();
  if (!trimmed) return "请输入上游服务根地址";
  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    return "请输入有效的 HTTP(S) 根地址，例如 https://api.openai.com";
  }
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
    return "上游地址必须使用 http:// 或 https:// 协议";
  }
  if (
    !parsed.hostname ||
    parsed.username ||
    parsed.password ||
    parsed.search ||
    parsed.hash ||
    (parsed.pathname && parsed.pathname !== "/")
  ) {
    return "上游地址必须是 HTTP(S) 根地址，不能包含路径、参数或凭证";
  }
  return "";
}

function joinEndpointUrl(base: string, path: string): string {
  const cleanBase = base.replace(/\/+$/, "");
  const cleanPath = path.startsWith("/") ? path : `/${path}`;
  return `${cleanBase}${cleanPath}`;
}

function formatGatewayVersion(raw?: string): string {
  const v = raw?.trim() ?? "";
  if (!v || v === "devel" || v === "(devel)") return "开发构建";
  return v;
}

export function UpstreamSection() {
  const queryClient = useQueryClient();
  const { runtime, reloadRuntime } = useConsole();

  const upstreamQuery = useQuery({
    queryKey: queryKeys.upstream,
    queryFn: ({ signal }) => getUpstream({ signal }),
  });

  const accessQuery = useQuery({
    queryKey: queryKeys.access,
    queryFn: ({ signal }) => getAccess({ signal }),
  });

  const versionQuery = useQuery({
    queryKey: queryKeys.version,
    queryFn: ({ signal }) => getGatewayVersion({ signal }),
    staleTime: 5 * 60_000,
  });

  const [baseUrl, setBaseUrl] = useState("");
  const [dirty, setDirty] = useState(false);
  const [saving, setSaving] = useState(false);
  const [validationError, setValidationError] = useState("");

  const [probing, setProbing] = useState(false);
  const [probeResult, setProbeResult] = useState<UpstreamProbeResult | null>(
    null,
  );
  const [probeError, setProbeError] = useState("");

  const [checkingVersion, setCheckingVersion] = useState(false);

  // Strict dirty guard: background refetch must NEVER wipe unsaved edits.
  useEffect(() => {
    if (!dirty && upstreamQuery.data) {
      setBaseUrl(upstreamQuery.data.base_url ?? "");
      setValidationError("");
    }
  }, [dirty, upstreamQuery.data]);

  function handleBaseUrlChange(next: string) {
    setBaseUrl(next);
    setDirty(true);
    if (validationError) setValidationError("");
  }

  function handleReset() {
    setBaseUrl(upstreamQuery.data?.base_url ?? "");
    setDirty(false);
    setValidationError("");
  }

  async function handleSave(event?: FormEvent) {
    event?.preventDefault();
    const err = validateUpstreamBaseUrl(baseUrl);
    if (err) {
      setValidationError(err);
      return;
    }
    setSaving(true);
    try {
      const saved = await updateUpstream(baseUrl.trim());
      queryClient.setQueryData(queryKeys.upstream, saved);
      setBaseUrl(saved.base_url);
      setDirty(false);
      setValidationError("");
      notifySuccess("上游地址已保存");
      void queryClient.invalidateQueries({ queryKey: queryKeys.runtime });
    } catch (error) {
      notifyError(error);
    } finally {
      setSaving(false);
    }
  }

  async function handleProbe() {
    setProbing(true);
    setProbeError("");
    try {
      const result = await probeUpstream();
      setProbeResult(result);
      void reloadRuntime();
    } catch (error) {
      const msg = error instanceof Error ? error.message : "实时探活请求失败";
      setProbeError(msg);
      notifyError(error);
    } finally {
      setProbing(false);
    }
  }

  async function handleCheckVersion() {
    setCheckingVersion(true);
    try {
      const latest = await checkGatewayVersion();
      queryClient.setQueryData(queryKeys.version, latest);
      if (latest.check_error) {
        notifyError(new Error(latest.check_error));
      } else if (latest.update_available && latest.latest_version) {
        notifySuccess(`发现新版本 ${latest.latest_version}`);
      } else {
        notifySuccess("已完成版本检查，当前已是最新版本");
      }
    } catch (error) {
      notifyError(error);
    } finally {
      setCheckingVersion(false);
    }
  }

  const cachedUpstream = runtime?.dependencies?.upstream;
  const ingressBase =
    accessQuery.data?.ingress_url?.trim() ||
    (typeof window !== "undefined" ? window.location.origin : "");

  const cachedTone: StatusTone =
    cachedUpstream?.status === "ok"
      ? "ok"
      : cachedUpstream?.status === "error"
        ? "danger"
        : "muted";

  const cachedLabel =
    cachedUpstream?.status === "ok"
      ? "连通正常"
      : cachedUpstream?.status === "error"
        ? "探活异常"
        : "尚未探测";

  return (
    <div className="space-y-6">
      {/* Upstream Proxy Configuration + Live Probe */}
      <section className="sael-card rounded-2xl p-5 sm:p-6">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="flex items-start gap-3">
            <span className="inline-flex size-10 shrink-0 items-center justify-center rounded-xl bg-teal-500/12 text-teal-600 ring-1 ring-teal-500/25 dark:text-teal-300">
              <Server className="size-5" />
            </span>
            <div>
              <div className="flex flex-wrap items-center gap-2">
                <h2 className="text-base font-semibold text-foreground">
                  上游服务地址
                </h2>
                {cachedUpstream && (
                  <StatusBadge
                    tone={cachedTone}
                    pulse={cachedUpstream.status === "ok"}
                    size="xs"
                  >
                    {cachedLabel}
                  </StatusBadge>
                )}
              </div>
              <p className="mt-0.5 text-xs leading-relaxed text-muted-foreground">
                配置 Sael 网关转发的目标上游根地址（不含 API 路径），并支持一键探活测速。
              </p>
            </div>
          </div>

          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={probing}
            onClick={() => void handleProbe()}
          >
            {probing ? (
              <Loader2 className="size-3.5 animate-spin" />
            ) : (
              <Activity className="size-3.5 text-teal-500" />
            )}
            <span>{probing ? "探活测速中…" : "实时探活测速"}</span>
          </Button>
        </div>

        {upstreamQuery.isError ? (
          <div className="mt-5">
            <ErrorState
              error={upstreamQuery.error}
              title="上游配置加载失败"
              onRetry={() => void upstreamQuery.refetch()}
              compact
            />
          </div>
        ) : (
          <form
            onSubmit={(e) => void handleSave(e)}
            className="mt-5 space-y-4"
          >
            <div className="space-y-2">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <label
                  htmlFor="upstream-base-url"
                  className="text-xs font-medium text-foreground"
                >
                  上游服务地址
                </label>
                {upstreamQuery.data?.updated_at &&
                  formatTime(upstreamQuery.data.updated_at) !== "—" && (
                    <span className="text-[11px] tabular-nums text-muted-foreground">
                      最近保存：{formatTime(upstreamQuery.data.updated_at)}
                    </span>
                  )}
              </div>
              <div className="flex flex-col gap-2.5 sm:flex-row">
                <Input
                  id="upstream-base-url"
                  type="url"
                  placeholder="https://api.openai.com"
                  value={baseUrl}
                  disabled={upstreamQuery.isLoading || saving}
                  aria-invalid={Boolean(validationError)}
                  onChange={(e) => handleBaseUrlChange(e.target.value)}
                  className="font-mono text-sm"
                />
                <div className="flex shrink-0 items-center gap-2">
                  {dirty && (
                    <Button
                      type="button"
                      variant="outline"
                      disabled={saving}
                      onClick={handleReset}
                    >
                      <RotateCcw className="size-3.5" />
                      重置
                    </Button>
                  )}
                  <Button
                    type="submit"
                    disabled={!dirty || saving || upstreamQuery.isLoading}
                  >
                    {saving ? (
                      <Loader2 className="size-4 animate-spin" />
                    ) : (
                      <Save className="size-4" />
                    )}
                    <span>{saving ? "保存中…" : "保存上游地址"}</span>
                  </Button>
                </div>
              </div>
              {validationError ? (
                <p role="alert" className="text-xs text-rose-600 dark:text-rose-400">
                  {validationError}
                </p>
              ) : (
                <p className="text-xs text-muted-foreground">
                  示例：<code className="font-mono text-foreground">https://api.openai.com</code> 或{" "}
                  <code className="font-mono text-foreground">https://your-relay.internal:8443</code>
                  ；各协议路径将按原始请求自动拼接转发。
                </p>
              )}
            </div>
          </form>
        )}

        {/* Live Probe Result Panel */}
        {probeError && (
          <div
            role="alert"
            className="mt-4 flex items-start gap-2.5 rounded-xl border border-rose-500/30 bg-rose-500/[0.06] px-4 py-3 text-xs text-rose-700 dark:text-rose-300"
          >
            <XCircle className="mt-0.5 size-4 shrink-0" />
            <div>
              <p className="font-semibold">实时探活请求失败</p>
              <p className="mt-0.5 opacity-90">{probeError}</p>
            </div>
          </div>
        )}

        {probeResult && (
          <div
            className={cn(
              "mt-4 rounded-2xl border p-4 transition-colors",
              probeResult.ok
                ? "border-emerald-500/30 bg-emerald-500/[0.05]"
                : "border-rose-500/30 bg-rose-500/[0.06]",
            )}
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                {probeResult.ok ? (
                  <CheckCircle2 className="size-4 text-emerald-500" />
                ) : (
                  <XCircle className="size-4 text-rose-500" />
                )}
                <StatusBadge
                  tone={probeResult.ok ? "ok" : "danger"}
                  dot={false}
                  size="xs"
                >
                  {probeResult.ok ? "探活成功" : "上游不可达"}
                </StatusBadge>
                {probeResult.status_code !== undefined &&
                  probeResult.status_code > 0 && (
                    <span className="rounded-md border border-border bg-card px-2 py-0.5 font-mono text-xs font-semibold tabular-nums text-foreground">
                      HTTP {probeResult.status_code}
                    </span>
                  )}
              </div>
              <span className="text-xs tabular-nums text-muted-foreground">
                探测时间：{formatTime(probeResult.probed_at, { seconds: true })}
              </span>
            </div>

            <div className="mt-3 flex flex-wrap items-center gap-4 text-xs">
              <div className="flex items-center gap-1.5 text-muted-foreground">
                <span>往返延迟</span>
                <span className="font-mono text-sm font-semibold tabular-nums text-foreground">
                  {formatDuration(probeResult.latency_ms)}
                </span>
              </div>
            </div>

            {(!probeResult.ok || probeResult.error) && (
              <div
                role="alert"
                className="mt-3 rounded-xl border border-rose-500/25 bg-rose-500/10 px-3.5 py-2 text-xs text-rose-700 dark:text-rose-300"
              >
                错误详情：{probeResult.error || "目标上游服务未返回有效响应"}
              </div>
            )}
          </div>
        )}

        {/* Runtime Cached Snapshot when no manual probe run yet */}
        {!probeResult &&
          cachedUpstream &&
          (cachedUpstream.status !== "unknown" || cachedUpstream.error) && (
            <div className="sael-well mt-4 flex flex-wrap items-center justify-between gap-3 rounded-xl px-4 py-2.5 text-xs">
              <div className="flex flex-wrap items-center gap-2 text-muted-foreground">
                <span>最近探活延迟</span>
                {cachedUpstream.latency_ms !== undefined &&
                  cachedUpstream.latency_ms > 0 && (
                    <span className="font-mono font-semibold tabular-nums text-foreground">
                      {formatDuration(cachedUpstream.latency_ms)}
                    </span>
                  )}
                {cachedUpstream.error && (
                  <span className="text-rose-600 dark:text-rose-400">
                    {cachedUpstream.error}
                  </span>
                )}
              </div>
              {cachedUpstream.last_probed_at &&
                formatTime(cachedUpstream.last_probed_at, { seconds: true }) !==
                  "—" && (
                  <span className="tabular-nums text-muted-foreground">
                    更新于{" "}
                    {formatTime(cachedUpstream.last_probed_at, { seconds: true })}
                  </span>
                )}
            </div>
          )}
      </section>

      {/* Gateway Access Endpoints */}
      <section className="sael-card rounded-2xl p-5 sm:p-6">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="flex items-start gap-3">
            <span className="inline-flex size-10 shrink-0 items-center justify-center rounded-xl bg-blue-500/12 text-blue-600 ring-1 ring-blue-500/25 dark:text-blue-300">
              <Globe className="size-5" />
            </span>
            <div>
              <h2 className="text-base font-semibold text-foreground">
                网关接入地址
              </h2>
              <p className="mt-0.5 text-xs leading-relaxed text-muted-foreground">
                将客户端请求地址指向 Sael 网关入口即可透明接入实时内容安全审核。
              </p>
            </div>
          </div>
          {accessQuery.data?.ingress_listen && (
            <StatusBadge tone="info" dot={false} size="xs" className="font-mono">
              监听 {accessQuery.data.ingress_listen}
            </StatusBadge>
          )}
        </div>

        {accessQuery.isError ? (
          <div className="mt-4">
            <ErrorState
              error={accessQuery.error}
              title="网关入口信息加载失败"
              onRetry={() => void accessQuery.refetch()}
              compact
            />
          </div>
        ) : accessQuery.isLoading ? (
          <div className="mt-4 space-y-2.5">
            <div className="sael-skeleton h-12 w-full rounded-xl" />
            <div className="sael-skeleton h-10 w-full rounded-xl" />
            <div className="sael-skeleton h-10 w-full rounded-xl" />
          </div>
        ) : (
          <div className="mt-4 space-y-4">
            <div className="sael-well flex flex-wrap items-center justify-between gap-3 rounded-xl px-4 py-3">
              <div className="min-w-0">
                <div className="text-[11px] font-medium text-muted-foreground">
                  网关接入地址
                </div>
                <div className="mt-0.5 truncate font-mono text-sm font-semibold text-foreground">
                  {ingressBase || "未配置对外地址"}
                </div>
              </div>
              {ingressBase && (
                <CopyButton
                  value={ingressBase}
                  text="复制入口地址"
                  label="复制网关入口地址"
                  variant="outline"
                  size="sm"
                />
              )}
            </div>

            {accessQuery.data?.endpoints &&
              accessQuery.data.endpoints.length > 0 && (
                <details className="group overflow-hidden rounded-xl border border-border bg-well/40">
                  <summary className="flex cursor-pointer list-none items-center justify-between gap-2 px-4 py-2.5 text-xs font-medium text-foreground select-none hover:bg-well/70">
                    <span>
                      支持协议路径 ({accessQuery.data.endpoints.length})
                    </span>
                    <ChevronDown
                      aria-hidden
                      className="size-4 text-muted-foreground transition-transform duration-200 group-open:rotate-180"
                    />
                  </summary>
                  <div className="divide-y divide-border border-t border-border">
                    {accessQuery.data.endpoints.map((ep) => {
                      const fullUrl = ingressBase
                        ? joinEndpointUrl(ingressBase, ep.path)
                        : ep.path;
                      return (
                        <div
                          key={ep.id}
                          className="flex flex-wrap items-center justify-between gap-2 bg-card px-4 py-2.5 text-xs transition-colors hover:bg-well/60"
                        >
                          <div className="flex min-w-0 items-center gap-2.5">
                            <Link2 className="size-3.5 shrink-0 text-teal-500" />
                            <span className="font-medium text-foreground">
                              {ep.name}
                            </span>
                            <code className="truncate rounded-md bg-well px-2 py-0.5 font-mono text-[11px] text-muted-foreground">
                              {fullUrl}
                            </code>
                          </div>
                          <CopyButton
                            value={fullUrl}
                            label={`复制 ${ep.name} 地址`}
                            size="icon-sm"
                          />
                        </div>
                      );
                    })}
                  </div>
                </details>
              )}
          </div>
        )}
      </section>

      {/* 1-Line Gateway Version Footer */}
      <footer className="flex flex-wrap items-center justify-between gap-3 border-t border-border/60 pt-4 text-xs text-muted-foreground">
        <div className="flex flex-wrap items-center gap-2">
          <span>网关版本</span>
          {versionQuery.data && (
            <span className="font-mono font-medium tabular-nums text-foreground">
              {formatGatewayVersion(versionQuery.data.current_version)}
            </span>
          )}
          {versionQuery.data?.revision && (
            <span className="font-mono text-[11px]">
              ({versionQuery.data.revision.slice(0, 8)})
            </span>
          )}
          {versionQuery.data?.update_available &&
          versionQuery.data.latest_version ? (
            <StatusBadge tone="warn" size="xs" dot={false}>
              <Sparkles className="size-3" />
              可升级至 {versionQuery.data.latest_version}
            </StatusBadge>
          ) : versionQuery.data?.latest_version &&
            !versionQuery.data.check_error ? (
            <StatusBadge tone="ok" size="xs">
              已是最新
            </StatusBadge>
          ) : null}
          {versionQuery.data?.check_error && (
            <span className="text-amber-600 dark:text-amber-400">
              {versionQuery.data.check_error}
            </span>
          )}
        </div>

        <div className="flex items-center gap-2">
          {versionQuery.data?.update_available &&
            versionQuery.data.release_url && (
              <Button variant="ghost" size="sm" asChild>
                <a
                  href={versionQuery.data.release_url}
                  target="_blank"
                  rel="noopener noreferrer"
                >
                  <span>发行说明</span>
                  <ExternalLink className="size-3.5" />
                </a>
              </Button>
            )}
          <Button
            type="button"
            variant="ghost"
            size="sm"
            disabled={checkingVersion || versionQuery.isLoading}
            onClick={() => void handleCheckVersion()}
          >
            {checkingVersion ? (
              <Loader2 className="size-3.5 animate-spin" />
            ) : (
              <RefreshCw className="size-3.5" />
            )}
            <span>{checkingVersion ? "检查中…" : "检查更新"}</span>
          </Button>
        </div>
      </footer>

      <FormNavigationGuard
        dirty={dirty}
        saving={saving}
        message="上游代理地址存在未保存的修改"
        saveLabel="保存更改"
        onSave={() => void handleSave()}
        onReset={handleReset}
      />
    </div>
  );
}
