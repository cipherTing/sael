import {
  Suspense,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ComponentType,
} from "react";
import { Navigate, Route, Routes, useLocation, useNavigate } from "react-router";
import {
  QueryClient,
  QueryClientProvider,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { Loader2 } from "lucide-react";
import { toast } from "sonner";
import {
  APIError,
  AUTH_EXPIRED_EVENT,
  consumeReturnPath,
} from "@/api/client";
import {
  getPolicy,
  getRuntime,
  getSession,
  logout as logoutRequest,
  patchPolicy,
  queryKeys,
} from "@/api/endpoints";
import type { PolicyPatch, PolicyResponse } from "@/api/types";
import { Toaster } from "@/components/ui/sonner";
import { TooltipProvider } from "@/components/ui/tooltip";
import { ErrorState } from "@/components/shared/ErrorState";
import { PageBoundary } from "@/components/shared/PageBoundary";
import { AppShell } from "@/layout/AppShell";
import {
  ConsoleContext,
  type ConsoleContextValue,
} from "@/layout/ConsoleContext";
import { LoginPage } from "@/layout/LoginPage";
import { notifyError, notifyRetry } from "@/lib/notifications";
import { ThemeProvider } from "@/lib/theme";

export type ConsolePages = {
  DashboardPage: ComponentType;
  RecordsPage: ComponentType;
  ControlsPage: ComponentType;
  ScenesPage: ComponentType;
  ReviewAPIPage: ComponentType;
  SettingsPage: ComponentType;
};

function PageLoader({ text = "加载中…" }: { text?: string }) {
  return (
    <div
      role="status"
      className="flex min-h-[260px] flex-col items-center justify-center gap-3 text-sm text-muted-foreground"
    >
      <Loader2 className="size-6 animate-spin text-primary" />
      <span>{text}</span>
    </div>
  );
}

function ConsoleInner({ pages }: { pages: ConsolePages }) {
  const client = useQueryClient();
  const location = useLocation();
  const navigate = useNavigate();
  const authExpiryHandled = useRef(false);

  const session = useQuery({
    queryKey: queryKeys.session,
    queryFn: ({ signal }) => getSession({ signal }),
    staleTime: Infinity,
    retry: false,
  });

  const authenticated = Boolean(session.data?.authenticated);

  const policy = useQuery({
    queryKey: queryKeys.policy,
    queryFn: ({ signal }) => getPolicy({ signal }),
    enabled: authenticated,
    staleTime: 60_000,
  });

  const runtime = useQuery({
    queryKey: queryKeys.runtime,
    queryFn: ({ signal }) => getRuntime({ signal }),
    enabled: authenticated,
    refetchInterval: 30_000,
    staleTime: 15_000,
  });

  useEffect(() => {
    const onExpired = () => {
      if (!authenticated || authExpiryHandled.current) return;
      authExpiryHandled.current = true;
      client.removeQueries({
        predicate: (query) => query.queryKey[0] !== queryKeys.session[0],
      });
      client.setQueryData(queryKeys.session, { authenticated: false });
      toast.error("登录已失效，请重新登录", { id: "auth-expired" });
    };
    window.addEventListener(AUTH_EXPIRED_EVENT, onExpired);
    return () => window.removeEventListener(AUTH_EXPIRED_EVENT, onExpired);
  }, [authenticated, client]);

  useEffect(() => {
    if (authenticated) authExpiryHandled.current = false;
  }, [authenticated]);

  useEffect(() => {
    if (
      session.error &&
      !(session.error instanceof APIError && session.error.status === 401)
    ) {
      notifyRetry(session.error, () => void session.refetch());
    }
  }, [session.error, session.refetch]);

  useEffect(() => {
    if (policy.error) {
      notifyRetry(policy.error, () => void policy.refetch());
    }
  }, [policy.error, policy.refetch]);

  const handleLogin = useCallback(() => {
    client.setQueryData(queryKeys.session, { authenticated: true });
    const returnPath = consumeReturnPath();
    if (
      returnPath &&
      returnPath !== `${location.pathname}${location.search}${location.hash}`
    ) {
      navigate(returnPath, { replace: true });
    }
  }, [client, location.hash, location.pathname, location.search, navigate]);

  const savePolicy = useCallback(
    async (patch: PolicyPatch): Promise<PolicyResponse> => {
      const updated = await patchPolicy(patch);
      const nextPolicy: PolicyResponse = {
        ...updated,
        questions: policy.data?.questions || [],
      };
      client.setQueryData(queryKeys.policy, nextPolicy);
      await Promise.all([
        client.invalidateQueries({ queryKey: ["analytics"] }),
        client.invalidateQueries({ queryKey: queryKeys.runtime }),
      ]);
      return nextPolicy;
    },
    [client, policy.data?.questions],
  );

  const reloadPolicy = useCallback(async () => {
    await policy.refetch();
  }, [policy]);

  const reloadRuntime = useCallback(async () => {
    await runtime.refetch();
  }, [runtime]);

  const handleLogout = useCallback(async () => {
    try {
      await logoutRequest();
    } catch (error) {
      if (!(error instanceof APIError && error.status === 401)) {
        notifyError(error);
        return;
      }
    }
    try {
      window.sessionStorage.removeItem("sael-scene-draft");
    } catch {
      // Ignore storage restriction errors.
    }
    client.removeQueries({
      predicate: (query) => query.queryKey[0] !== queryKeys.session[0],
    });
    client.setQueryData(queryKeys.session, { authenticated: false });
  }, [client]);

  const consoleCtx = useMemo<ConsoleContextValue | null>(
    () =>
      policy.data
        ? {
            policy: policy.data,
            runtime: runtime.data,
            savePolicy,
            reloadPolicy,
            reloadRuntime,
          }
        : null,
    [policy.data, runtime.data, savePolicy, reloadPolicy, reloadRuntime],
  );

  if (session.isPending) {
    return (
      <div className="sael-cockpit-bg flex min-h-screen items-center justify-center">
        <PageLoader text="正在连接控制台…" />
      </div>
    );
  }

  if (!authenticated) {
    if (
      session.error &&
      !(session.error instanceof APIError && session.error.status === 401)
    ) {
      return (
        <div className="sael-cockpit-bg flex min-h-screen items-center justify-center p-6">
          <div className="w-full max-w-md">
            <ErrorState
              error={session.error}
              title="无法连接到 Sael 网关"
              onRetry={() => void session.refetch()}
            />
          </div>
        </div>
      );
    }
    return <LoginPage onLogin={handleLogin} />;
  }

  const {
    DashboardPage,
    RecordsPage,
    ControlsPage,
    ScenesPage,
    ReviewAPIPage,
    SettingsPage,
  } = pages;

  return (
    <AppShell
      policy={policy.data}
      runtime={runtime.data}
      onLogout={handleLogout}
    >
      {policy.isError ? (
        <ErrorState
          error={policy.error}
          title="策略配置加载失败"
          onRetry={() => void policy.refetch()}
        />
      ) : !consoleCtx ? (
        <PageLoader text="加载策略配置…" />
      ) : (
        <ConsoleContext.Provider value={consoleCtx}>
          <PageBoundary
            key={location.pathname}
            onResetFilters={() =>
              navigate(location.pathname || "/", { replace: true })
            }
          >
            <Suspense fallback={<PageLoader />}>
              <Routes>
                <Route path="/" element={<DashboardPage />} />
                <Route path="/events" element={<RecordsPage />} />
                <Route path="/controls" element={<ControlsPage />} />
                <Route path="/scenes" element={<ScenesPage />} />
                <Route path="/review-api" element={<ReviewAPIPage />} />
                <Route path="/settings" element={<SettingsPage />} />
                <Route
                  path="/access"
                  element={<Navigate to="/settings?section=upstream" replace />}
                />
                <Route path="*" element={<Navigate to="/" replace />} />
              </Routes>
            </Suspense>
          </PageBoundary>
        </ConsoleContext.Provider>
      )}
    </AppShell>
  );
}

export function ConsoleRouter({ pages }: { pages: ConsolePages }) {
  const [client] = useState(
    () =>
      new QueryClient({
        defaultOptions: {
          queries: {
            retry: false,
            staleTime: 15_000,
            refetchOnWindowFocus: false,
          },
        },
      }),
  );

  return (
    <ThemeProvider>
      <QueryClientProvider client={client}>
        <TooltipProvider delayDuration={150}>
          <ConsoleInner pages={pages} />
          <Toaster position="bottom-right" richColors />
        </TooltipProvider>
      </QueryClientProvider>
    </ThemeProvider>
  );
}
