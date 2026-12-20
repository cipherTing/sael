import { useState, type ReactNode } from "react";
import { Link, NavLink, useLocation } from "react-router";
import {
  Activity,
  ChevronRight,
  FileSearch,
  KeyRound,
  LogOut,
  Menu,
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  Settings2,
  ShieldAlert,
  SlidersHorizontal,
  Sun,
  type LucideIcon,
} from "lucide-react";
import type { PolicyResponse, RuntimeStatus } from "@/api/types";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import { StatusBadge, type StatusTone } from "@/components/shared/StatusBadge";
import { useTheme } from "@/lib/theme";
import { cn } from "@/lib/utils";

export type NavItem = {
  path: string;
  name: string;
  shortName: string;
  icon: LucideIcon;
  group: string;
};

export type NavGroup = {
  id: string;
  label: string;
  items: NavItem[];
};

export const NAV_GROUPS: NavGroup[] = [
  {
    id: "ops",
    label: "监控与处置",
    items: [
      {
        path: "/",
        name: "监控总览",
        shortName: "总览",
        icon: Activity,
        group: "监控与处置",
      },
      {
        path: "/events",
        name: "审计记录",
        shortName: "记录",
        icon: FileSearch,
        group: "监控与处置",
      },
      {
        path: "/controls",
        name: "实时风控",
        shortName: "风控",
        icon: ShieldAlert,
        group: "监控与处置",
      },
    ],
  },
  {
    id: "platform",
    label: "规则与平台",
    items: [
      {
        path: "/scenes",
        name: "策略与仿真",
        shortName: "策略",
        icon: SlidersHorizontal,
        group: "规则与平台",
      },
      {
        path: "/review-api",
        name: "审核 API",
        shortName: "API",
        icon: KeyRound,
        group: "规则与平台",
      },
      {
        path: "/settings",
        name: "系统管理",
        shortName: "管理",
        icon: Settings2,
        group: "规则与平台",
      },
    ],
  },
];

const ALL_NAV_ITEMS: NavItem[] = NAV_GROUPS.flatMap((g) => g.items);
const SIDEBAR_STORAGE_KEY = "sael-sidebar-collapsed";

function readCollapsedPreference(): boolean {
  if (typeof window === "undefined") return false;
  try {
    return window.localStorage.getItem(SIDEBAR_STORAGE_KEY) === "1";
  } catch {
    return false;
  }
}

export function computeDependencyHealth(runtime?: RuntimeStatus): {
  healthy: number;
  total: number;
  tone: StatusTone;
  label: string;
  shortLabel: string;
  hasPrefix: boolean;
} {
  const deps = runtime?.dependencies;
  if (!deps) {
    const classifierOk = runtime?.classifier === "ok";
    return {
      healthy: classifierOk ? 5 : 0,
      total: 5,
      tone: runtime ? (classifierOk ? "ok" : "warn") : "muted",
      label: runtime ? (classifierOk ? "系统健康 5/5" : "检测中") : "系统健康 —",
      shortLabel: runtime ? (classifierOk ? "5/5" : "检测中") : "—",
      hasPrefix: !runtime || classifierOk,
    };
  }

  const statuses = [
    deps.postgres?.status,
    deps.redis?.status,
    deps.review_cache?.status,
    deps.classifier?.status,
    deps.upstream?.status,
  ];

  let healthy = 0;
  let hasError = false;
  let hasWarn = false;

  for (const st of statuses) {
    if (st === "ok" || st === "disabled") {
      healthy += 1;
    } else if (st === "error") {
      hasError = true;
    } else if (st === "degraded" || st === "unconfigured") {
      hasWarn = true;
    } else if (st === "unknown") {
      // Upstream not yet probed counts neutrally until probed.
      hasWarn = true;
    }
  }

  const tone: StatusTone = hasError
    ? "danger"
    : hasWarn
      ? "warn"
      : healthy === 5
        ? "ok"
        : "info";

  return {
    healthy,
    total: 5,
    tone,
    label: `系统健康 ${healthy}/5`,
    shortLabel: `${healthy}/5`,
    hasPrefix: true,
  };
}

export type AppShellProps = {
  policy?: PolicyResponse;
  runtime?: RuntimeStatus;
  onLogout: () => void | Promise<void>;
  children: ReactNode;
};

export function AppShell({
  policy,
  runtime,
  onLogout,
  children,
}: AppShellProps) {
  const location = useLocation();
  const { resolvedTheme, toggleTheme } = useTheme();
  const [mobileOpen, setMobileOpen] = useState(false);
  const [collapsed, setCollapsed] = useState<boolean>(readCollapsedPreference);

  const activeNav =
    ALL_NAV_ITEMS.find((item) =>
      item.path === "/"
        ? location.pathname === "/"
        : location.pathname.startsWith(item.path),
    ) || ALL_NAV_ITEMS[0];

  const reviewPaused = policy !== undefined && !policy.enabled;
  const activeBlocks = runtime?.active_session_blocks ?? 0;
  const depHealth = computeDependencyHealth(runtime);
  const healthAbnormal =
    depHealth.tone === "danger" || depHealth.tone === "warn";
  const showExceptionPills = reviewPaused || healthAbnormal;

  function toggleCollapsed() {
    setCollapsed((prev) => {
      const next = !prev;
      try {
        window.localStorage.setItem(SIDEBAR_STORAGE_KEY, next ? "1" : "0");
      } catch {
        // Ignore storage errors.
      }
      return next;
    });
  }

  const renderSidebarContent = (isCompact: boolean, isMobile = false) => (
    <div className="flex h-full flex-col">
      {/* Brand header */}
      <div
        className={cn(
          "flex h-16 shrink-0 items-center border-b border-border px-4",
          isCompact ? "justify-center px-2" : "justify-between",
        )}
      >
        <Link
          to="/"
          onClick={() => isMobile && setMobileOpen(false)}
          className="flex min-w-0 items-center gap-2.5 focus-visible:outline-none"
        >
          <img
            src="/sael-logo.svg"
            alt="Sael"
            width={30}
            height={30}
            className="size-8 shrink-0"
          />
          {!isCompact && (
            <div className="min-w-0">
              <div className="flex items-center gap-1.5">
                <span className="text-base font-bold tracking-tight text-foreground">
                  Sael
                </span>
                <span className="rounded-md bg-teal-500/12 px-1.5 py-0.5 text-[10px] font-semibold tracking-wide text-teal-700 dark:text-teal-300">
                  OPS
                </span>
              </div>
              <p className="truncate text-[11px] text-muted-foreground">
                AI 安全审核网关
              </p>
            </div>
          )}
        </Link>
        {!isMobile && !isCompact && (
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            onClick={toggleCollapsed}
            aria-label="收起侧边栏"
            title="收起侧边栏"
            className="text-muted-foreground hover:text-foreground"
          >
            <PanelLeftClose className="size-4" />
          </Button>
        )}
      </div>

      {/* 2-Group 6-Item Navigation */}
      <nav
        aria-label="主导航"
        className="flex-1 space-y-6 overflow-y-auto px-3 py-5"
      >
        {NAV_GROUPS.map((group) => (
          <div key={group.id} className="space-y-1.5">
            {!isCompact ? (
              <div className="px-2.5 text-[11px] font-semibold tracking-wider text-muted-foreground/80 uppercase">
                {group.label}
              </div>
            ) : (
              <div
                className="mx-auto my-2 h-px w-6 bg-border"
                aria-hidden="true"
              />
            )}
            <div className="space-y-1">
              {group.items.map((item) => {
                const Icon = item.icon;
                const showFrozenBadge =
                  item.path === "/controls" && activeBlocks > 0;
                const link = (
                  <NavLink
                    key={item.path}
                    to={item.path}
                    end={item.path === "/"}
                    onClick={() => isMobile && setMobileOpen(false)}
                    className={({ isActive }) =>
                      cn(
                        "group relative flex items-center gap-3 rounded-xl px-3 py-2.5 text-sm font-medium transition-all outline-none focus-visible:ring-2 focus-visible:ring-ring",
                        isCompact && "justify-center px-0",
                        isActive
                          ? "bg-teal-500/12 text-teal-700 ring-1 ring-teal-500/25 dark:bg-teal-400/12 dark:text-teal-300 dark:ring-teal-400/25"
                          : "text-muted-foreground hover:bg-accent hover:text-foreground",
                      )
                    }
                  >
                    {({ isActive }) => (
                      <>
                        {isActive && !isCompact && (
                          <span
                            aria-hidden="true"
                            className="absolute left-0 h-5 w-1 rounded-r-full bg-gradient-to-b from-teal-400 to-blue-500"
                          />
                        )}
                        <Icon
                          className={cn(
                            "size-[18px] shrink-0 transition-colors",
                            isActive
                              ? "text-teal-600 dark:text-teal-300"
                              : "text-muted-foreground group-hover:text-foreground",
                          )}
                        />
                        {!isCompact && (
                          <span className="flex-1 truncate">{item.name}</span>
                        )}
                        {showFrozenBadge && !isCompact && (
                          <span className="rounded-full bg-rose-500/15 px-1.5 py-0.5 text-[11px] font-semibold tabular-nums text-rose-600 dark:text-rose-300">
                            {activeBlocks}
                          </span>
                        )}
                        {showFrozenBadge && isCompact && (
                          <span
                            aria-label={`冻结中 ${activeBlocks}`}
                            className="absolute top-1.5 right-1.5 size-2 rounded-full bg-rose-500"
                          />
                        )}
                      </>
                    )}
                  </NavLink>
                );

                if (isCompact) {
                  return (
                    <Tooltip key={item.path}>
                      <TooltipTrigger asChild>{link}</TooltipTrigger>
                      <TooltipContent side="right" sideOffset={8}>
                        {item.name}
                        {showFrozenBadge ? ` (${activeBlocks})` : ""}
                      </TooltipContent>
                    </Tooltip>
                  );
                }
                return link;
              })}
            </div>
          </div>
        ))}
      </nav>

      {/* Sidebar footer */}
      <div className="shrink-0 border-t border-border p-3">
        {isCompact ? (
          <div className="flex flex-col items-center gap-2">
            {!isMobile && (
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                onClick={toggleCollapsed}
                aria-label="展开侧边栏"
                title="展开侧边栏"
                className="text-muted-foreground hover:text-foreground"
              >
                <PanelLeftOpen className="size-4" />
              </Button>
            )}
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              onClick={() => void onLogout()}
              aria-label="退出登录"
              title="退出登录"
              className="text-muted-foreground hover:text-rose-500"
            >
              <LogOut className="size-4" />
            </Button>
          </div>
        ) : (
          <Button
            type="button"
            size="sm"
            variant="ghost"
            className="w-full justify-start text-muted-foreground hover:text-rose-600 dark:hover:text-rose-400"
            onClick={() => void onLogout()}
          >
            <LogOut className="size-4" />
            <span>退出登录</span>
          </Button>
        )}
      </div>
    </div>
  );

  return (
    <div className="sael-cockpit-bg flex min-h-screen w-full text-foreground">
      {/* Desktop collapsible sidebar */}
      <aside
        className={cn(
          "sticky top-0 hidden h-screen shrink-0 border-r border-border bg-well/85 backdrop-blur-xl transition-[width] duration-200 lg:block",
          collapsed ? "w-[72px]" : "w-60",
        )}
      >
        {renderSidebarContent(collapsed, false)}
      </aside>

      {/* Main viewport column */}
      <div className="flex min-w-0 flex-1 flex-col">
        {/* Top Telemetry Command Bar */}
        <header className="sticky top-0 z-30 flex h-16 shrink-0 items-center justify-between gap-3 border-b border-border bg-canvas/85 px-4 backdrop-blur-xl sm:px-6">
          {/* Left: Mobile Drawer Trigger + Breadcrumb */}
          <div className="flex min-w-0 items-center gap-2 text-sm">
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              aria-label="打开导航"
              onClick={() => setMobileOpen(true)}
              className="lg:hidden"
            >
              <Menu className="size-5" />
            </Button>

            <nav
              aria-label="面包屑"
              className="flex min-w-0 items-center gap-1.5 text-xs sm:text-sm"
            >
              <span className="hidden text-muted-foreground sm:inline">
                {activeNav.group}
              </span>
              <ChevronRight className="hidden size-3.5 shrink-0 text-muted-foreground/60 sm:inline" />
              <strong className="truncate font-semibold text-foreground">
                {activeNav.name}
              </strong>
            </nav>
          </div>

          {/* Right: Exception-Driven Status Pills + Theme Control */}
          <div className="flex shrink-0 items-center gap-2">
            {reviewPaused && (
              <Link
                to="/settings?section=storage"
                className="transition-opacity hover:opacity-85"
                title="前往系统管理切换全局审核开关"
              >
                <StatusBadge tone="warn" pulse size="sm">
                  审核已关闭
                </StatusBadge>
              </Link>
            )}

            {healthAbnormal && (
              <Link
                to="/"
                className="transition-opacity hover:opacity-85"
                title={
                  runtime?.health_score !== undefined
                    ? `系统健康 ${depHealth.shortLabel} · 综合评分 ${runtime.health_score}/100`
                    : "查看系统运行健康详情"
                }
              >
                <StatusBadge
                  tone={depHealth.tone}
                  pulse={depHealth.tone === "danger"}
                  size="sm"
                  className="tabular-nums"
                >
                  {depHealth.hasPrefix ? (
                    <>
                      <span className="hidden sm:inline">系统健康 </span>
                      {depHealth.shortLabel}
                    </>
                  ) : (
                    depHealth.label
                  )}
                </StatusBadge>
              </Link>
            )}

            {showExceptionPills && (
              <span
                className="mx-0.5 hidden h-5 w-px bg-border sm:block"
                aria-hidden="true"
              />
            )}

            {/* Theme Toggle */}
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              onClick={toggleTheme}
              aria-label={
                resolvedTheme === "dark" ? "切换浅色模式" : "切换深色模式"
              }
              title={resolvedTheme === "dark" ? "切换浅色模式" : "切换深色模式"}
              className="text-muted-foreground hover:text-foreground"
            >
              {resolvedTheme === "dark" ? (
                <Sun className="size-4 text-amber-400" />
              ) : (
                <Moon className="size-4 text-slate-600" />
              )}
            </Button>
          </div>
        </header>

        {/* Page Content Container */}
        <main className="mx-auto w-full max-w-[1440px] flex-1 px-4 py-6 sm:px-6 lg:px-8">
          {children}
        </main>
      </div>

      {/* Mobile Drawer Sheet */}
      <Sheet open={mobileOpen} onOpenChange={setMobileOpen}>
        <SheetContent side="left" className="w-64 p-0">
          <SheetHeader className="sr-only">
            <SheetTitle>导航菜单</SheetTitle>
            <SheetDescription>Sael 安全审核网关控制台导航</SheetDescription>
          </SheetHeader>
          {renderSidebarContent(false, true)}
        </SheetContent>
      </Sheet>
    </div>
  );
}
