import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { StatusBrief } from "../api/types";
import { StatusBar } from "./StatusBar";

const now = new Date("2026-12-16T12:00:00Z");

function brief(over: { readOnly?: string | null; version?: string; lastOkAt?: string | null } = {}): StatusBrief {
  return {
    controller: { id: "ctl-1", epoch: 5, epochLabel: "5", readOnly: over.readOnly ?? null, version: over.version ?? "abc1234" },
    backup: { lastOkAt: over.lastOkAt === undefined ? "2026-12-16T09:00:00Z" : over.lastOkAt },
  };
}

describe("StatusBar", () => {
  it("shows versions, epoch, the last good backup and writable", () => {
    render(<StatusBar brief={brief()} failed={false} uiVersion="abc1234" now={now} />);
    const bar = screen.getByRole("status");
    expect(bar.textContent).toContain("界面 abc1234");
    expect(bar.textContent).toContain("控制面 abc1234");
    expect(bar.textContent).toContain("代际 5");
    expect(bar.textContent).toContain("上次备份成功 3小时前");
    expect(bar.textContent).toContain("可写");
    expect(bar.textContent).not.toContain("版本不一致");
  });

  it("flags different versions", () => {
    render(<StatusBar brief={brief({ version: "def5678" })} failed={false} uiVersion="abc1234" now={now} />);
    expect(screen.getByRole("status").textContent).toContain("版本不一致");
  });

  it("compares no versions in the dev server", () => {
    render(<StatusBar brief={brief({ version: "def5678" })} failed={false} uiVersion={null} now={now} />);
    const bar = screen.getByRole("status");
    expect(bar.textContent).toContain("界面 工作区");
    expect(bar.textContent).not.toContain("版本不一致");
  });

  it("turns into a banner with the reason when read-only", () => {
    render(<StatusBar brief={brief({ readOnly: "restored from a backup" })} failed={false} uiVersion="abc1234" now={now} />);
    const bar = screen.getByRole("status");
    expect(bar.className).toContain("bg-danger-soft");
    expect(bar.textContent).toContain("只读");
    expect(bar.textContent).toContain("restored from a backup");
    expect(bar.textContent).toContain("09 第 3.1 节");
  });

  it("shows the read-only reason as text", () => {
    const reason = '<img src=x onerror="alert(1)">';
    const { container } = render(<StatusBar brief={brief({ readOnly: reason })} failed={false} uiVersion="v" now={now} />);
    expect(container.querySelector("img")).toBeNull();
    expect(container.textContent).toContain(reason);
  });

  it("marks a backup older than a day, and none at all", () => {
    const { rerender } = render(<StatusBar brief={brief({ lastOkAt: "2026-12-14T12:00:00Z" })} failed={false} uiVersion="v" now={now} />);
    expect(screen.getByText(/上次备份成功/).className).toContain("text-warning");
    rerender(<StatusBar brief={brief({ lastOkAt: null })} failed={false} uiVersion="v" now={now} />);
    expect(screen.getByText("还没有成功的备份")).toBeTruthy();
  });

  it("says when the control plane cannot be reached", () => {
    render(<StatusBar brief={brief()} failed={true} uiVersion="abc1234" now={now} />);
    expect(screen.getByRole("status").textContent).toContain("连不上控制面");
  });
});
