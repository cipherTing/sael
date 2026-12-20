import { useEffect, useState, type FormEvent } from "react";
import {
  Eye,
  EyeOff,
  Loader2,
  Lock,
  Moon,
  ShieldCheck,
  Sun,
} from "lucide-react";
import { APIError } from "@/api/client";
import { login } from "@/api/endpoints";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { notifyError } from "@/lib/notifications";
import { useTheme } from "@/lib/theme";

export type LoginPageProps = {
  onLogin: () => void;
};

export function LoginPage({ onLogin }: LoginPageProps) {
  const { resolvedTheme, toggleTheme } = useTheme();
  const [password, setPassword] = useState("");
  const [showPassword, setShowPassword] = useState(false);
  const [busy, setBusy] = useState(false);
  const [retryUntil, setRetryUntil] = useState(0);
  const [remaining, setRemaining] = useState(0);

  useEffect(() => {
    if (!retryUntil) return;
    const update = () => {
      const secs = Math.max(0, Math.ceil((retryUntil - Date.now()) / 1000));
      setRemaining(secs);
      if (secs === 0) setRetryUntil(0);
    };
    update();
    const timer = window.setInterval(update, 1000);
    return () => window.clearInterval(timer);
  }, [retryUntil]);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (busy || retryUntil > Date.now()) return;
    setBusy(true);
    try {
      await login(password);
      onLogin();
    } catch (error) {
      if (error instanceof APIError && error.status === 429) {
        const seconds = error.retryAfterSeconds || 60;
        setRemaining(seconds);
        setRetryUntil(Date.now() + seconds * 1000);
      }
      notifyError(
        error instanceof APIError && error.status === 401
          ? new Error("密码不正确")
          : error,
      );
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="sael-cockpit-bg relative flex min-h-screen flex-col items-center justify-center overflow-hidden px-4 py-10">
      {/* Subtle geometric background grid */}
      <div
        aria-hidden="true"
        className="pointer-events-none absolute inset-0 bg-[linear-gradient(to_right,rgba(148,163,184,0.06)_1px,transparent_1px),linear-gradient(to_bottom,rgba(148,163,184,0.06)_1px,transparent_1px)] bg-[size:48px_48px] [mask-image:radial-gradient(ellipse_60%_50%_at_50%_30%,#000_60%,transparent_100%)]"
      />

      {/* Top-right theme switcher */}
      <div className="absolute top-5 right-5 z-10">
        <Button
          type="button"
          variant="outline"
          size="icon-sm"
          onClick={toggleTheme}
          aria-label={resolvedTheme === "dark" ? "切换浅色模式" : "切换深色模式"}
          title={resolvedTheme === "dark" ? "切换浅色模式" : "切换深色模式"}
          className="rounded-xl bg-card/80 backdrop-blur-md"
        >
          {resolvedTheme === "dark" ? (
            <Sun className="size-4 text-amber-400" />
          ) : (
            <Moon className="size-4 text-slate-600" />
          )}
        </Button>
      </div>

      {/* Main Dark-Glass / Crisp Porcelain Card */}
      <div className="relative z-10 w-full max-w-md">
        {/* Ambient luminous ring behind card */}
        <div
          aria-hidden="true"
          className="pointer-events-none absolute -inset-px rounded-[26px] bg-gradient-to-b from-teal-500/35 via-blue-500/15 to-transparent opacity-70 blur-[1px] dark:opacity-100"
        />

        <form
          onSubmit={(event) => void submit(event)}
          className="relative rounded-3xl border border-border bg-card/95 p-8 shadow-2xl backdrop-blur-xl sm:p-9 dark:bg-slate-900/88"
        >
          <div className="mb-7 flex flex-col items-center text-center">
            <div className="mb-4 inline-flex size-14 items-center justify-center rounded-2xl bg-slate-950/90 p-2.5 shadow-lg ring-1 ring-teal-500/30 dark:bg-slate-950">
              <img
                src="/sael-logo.svg"
                alt="Sael"
                width={40}
                height={40}
                className="size-10"
              />
            </div>
            <div className="inline-flex items-center gap-1.5 rounded-full bg-teal-500/10 px-3 py-1 text-[11px] font-semibold tracking-wider text-teal-700 uppercase ring-1 ring-teal-500/25 dark:text-teal-300">
              <ShieldCheck className="size-3.5" />
              Sael Gateway
            </div>
            <h1 className="mt-3 text-xl font-semibold tracking-tight text-foreground">
              登录安全审核控制台
            </h1>
            <p className="mt-1.5 text-xs text-muted-foreground">
              请输入管理员密码以登录安全控制台
            </p>
          </div>

          <div className="space-y-4">
            <div className="space-y-2">
              <label
                htmlFor="sael-admin-password"
                className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground"
              >
                <Lock className="size-3.5" />
                <span>管理员密码</span>
              </label>
              <div className="relative">
                <Input
                  id="sael-admin-password"
                  autoFocus
                  type={showPassword ? "text" : "password"}
                  autoComplete="current-password"
                  aria-label="管理员密码"
                  placeholder="输入管理员密码"
                  value={password}
                  disabled={busy}
                  onChange={(event) => setPassword(event.target.value)}
                  required
                  className="h-11 rounded-xl pr-10 text-sm"
                />
                <button
                  type="button"
                  tabIndex={-1}
                  aria-label={showPassword ? "隐藏密码" : "显示密码"}
                  onClick={() => setShowPassword((prev) => !prev)}
                  className="absolute top-1/2 right-2.5 -translate-y-1/2 rounded-lg p-1.5 text-muted-foreground transition-colors hover:text-foreground"
                >
                  {showPassword ? (
                    <EyeOff className="size-4" />
                  ) : (
                    <Eye className="size-4" />
                  )}
                </button>
              </div>
            </div>

            {remaining > 0 && (
              <p
                role="status"
                className="rounded-xl border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs tabular-nums text-amber-700 dark:text-amber-300"
              >
                登录尝试过于频繁，请在 {remaining} 秒后重试
              </p>
            )}

            <Button
              type="submit"
              size="lg"
              disabled={busy || remaining > 0}
              className="h-11 w-full rounded-xl font-semibold shadow-md shadow-teal-500/15"
            >
              {busy && <Loader2 className="size-4 animate-spin" />}
              {remaining > 0
                ? `${remaining} 秒后重试`
                : busy
                  ? "验证中…"
                  : "登录控制台"}
            </Button>
          </div>
        </form>
      </div>
    </div>
  );
}
