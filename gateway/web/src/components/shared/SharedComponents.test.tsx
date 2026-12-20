import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { toast } from "sonner";
import { ConfirmDialog } from "./ConfirmDialog";
import { DataTableShell } from "./DataTableShell";
import { FormNavigationGuard } from "./FormNavigationGuard";
import { HelpTip } from "./HelpTip";
import { PageBoundary } from "./PageBoundary";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Shared components", () => {
  it("locks ConfirmDialog until requirePhrase matches", async () => {
    const onConfirm = vi.fn();
    const onOpenChange = vi.fn();
    render(
      <ConfirmDialog
        open
        onOpenChange={onOpenChange}
        title="清空审核缓存"
        description="将清除全部缓存条目"
        tone="danger"
        requirePhrase="PURGE"
        confirmLabel="确认清空"
        onConfirm={onConfirm}
      />,
    );

    const confirmBtn = screen.getByRole("button", { name: "确认清空" });
    expect((confirmBtn as HTMLButtonElement).disabled).toBe(true);

    const input = screen.getByLabelText("输入确认口令 PURGE");
    fireEvent.change(input, { target: { value: "PURGE" } });
    expect((confirmBtn as HTMLButtonElement).disabled).toBe(false);

    fireEvent.click(confirmBtn);
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("shows sticky save bar when FormNavigationGuard is dirty", () => {
    const onSave = vi.fn();
    const onReset = vi.fn();
    render(
      <FormNavigationGuard
        dirty
        onSave={onSave}
        onReset={onReset}
        message="策略已修改"
      />,
    );
    expect(screen.getByText("策略已修改")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "放弃更改" }));
    expect(onReset).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: "保存更改" }));
    expect(onSave).toHaveBeenCalledTimes(1);
  });

  it("differentiates loading skeleton vs background fetching overlay in DataTableShell", () => {
    const { rerender } = render(
      <DataTableShell isLoading>
        <div>table-body</div>
      </DataTableShell>,
    );
    expect(screen.getByRole("status", { name: "表格加载中" })).toBeTruthy();
    expect(screen.queryByText("table-body")).toBeNull();

    rerender(
      <DataTableShell isLoading={false} isFetching>
        <div>table-body</div>
      </DataTableShell>,
    );
    expect(screen.getByText("table-body")).toBeTruthy();
    expect(screen.getByRole("status", { name: "正在刷新数据" })).toBeTruthy();
  });

  it("recovers cleanly in PageBoundary with 重置筛选并返回", () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const errorToast = vi.spyOn(toast, "error").mockImplementation(() => "id");
    const onReset = vi.fn();

    function Broken(): never {
      throw new Error("bad query state");
    }

    render(
      <PageBoundary onResetFilters={onReset}>
        <Broken />
      </PageBoundary>,
    );

    expect(errorToast).toHaveBeenCalledWith("页面加载失败", {
      id: "page-load-failed",
    });
    fireEvent.click(screen.getByRole("button", { name: "重置筛选并返回" }));
    expect(onReset).toHaveBeenCalledTimes(1);
  });

  it("opens HelpTip popover without needing a TooltipProvider", () => {
    render(<HelpTip content="这是帮助说明内容" />);
    fireEvent.click(screen.getByRole("button", { name: "查看说明" }));
    expect(screen.getByText("这是帮助说明内容")).toBeTruthy();
  });
});
