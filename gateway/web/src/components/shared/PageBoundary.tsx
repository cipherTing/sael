import { Component, type ReactNode } from "react";
import { AlertTriangle, Home, RotateCcw } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";

export type PageBoundaryProps = {
  children: ReactNode;
  /** Optional custom handler for "重置筛选并返回"; defaults to stripping search params or going home. */
  onResetFilters?: () => void;
};

type State = {
  failed: boolean;
  errorMessage: string;
};

export class PageBoundary extends Component<PageBoundaryProps, State> {
  state: State = { failed: false, errorMessage: "" };

  static getDerivedStateFromError(error: unknown): State {
    const message =
      error instanceof Error && error.message
        ? error.message
        : "页面渲染出现异常";
    return { failed: true, errorMessage: message };
  }

  componentDidCatch() {
    toast.error("页面加载失败", { id: "page-load-failed" });
  }

  private handleRetry = () => {
    this.setState({ failed: false, errorMessage: "" });
  };

  private handleResetAndReturn = () => {
    if (this.props.onResetFilters) {
      this.setState({ failed: false, errorMessage: "" });
      this.props.onResetFilters();
      return;
    }
    // Clear potentially malformed query parameters without triggering a reload crash loop.
    if (typeof window !== "undefined") {
      const target =
        window.location.search && window.location.pathname !== "/"
          ? window.location.pathname
          : "/";
      window.history.replaceState(null, "", target);
      window.dispatchEvent(new PopStateEvent("popstate"));
    }
    this.setState({ failed: false, errorMessage: "" });
  };

  render() {
    if (this.state.failed) {
      return (
        <div className="mx-auto my-12 max-w-lg rounded-3xl border border-rose-500/25 bg-card p-8 text-center shadow-xl">
          <div className="mx-auto mb-4 inline-flex size-12 items-center justify-center rounded-2xl bg-rose-500/12 text-rose-500 ring-1 ring-rose-500/25">
            <AlertTriangle className="size-6" />
          </div>
          <h2 className="text-base font-semibold text-foreground">
            页面渲染遇到异常
          </h2>
          <p className="mt-2 text-xs leading-relaxed text-muted-foreground">
            {this.state.errorMessage || "可能是筛选参数无效或前端资源更新导致，可尝试重置筛选后继续。"}
          </p>
          <div className="mt-6 flex flex-wrap items-center justify-center gap-2.5">
            <Button
              type="button"
              size="sm"
              variant="default"
              onClick={this.handleResetAndReturn}
            >
              <Home className="size-3.5" />
              重置筛选并返回
            </Button>
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={this.handleRetry}
            >
              <RotateCcw className="size-3.5" />
              重试
            </Button>
          </div>
        </div>
      );
    }
    return this.props.children;
  }
}
