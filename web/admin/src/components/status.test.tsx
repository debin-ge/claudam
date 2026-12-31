// The rules of 11 §5 that the shared pieces carry: two rows from meta, the
// version not yet adopted, waiting is not failing, unknown codes as is.
import { fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { conditions, meta } from "../fixtures/build";
import { Code, Conditions, Waiting } from "./status";

describe("Conditions", () => {
  it("puts step and health conditions in two rows in meta's order", () => {
    render(<Conditions meta={meta} kind="Tenant" conditions={conditions("Tenant", { generation: 3 })} generation={3} observed={3} />);
    const steps = within(screen.getByRole("list", { name: "步骤条件" }))
      .getAllByRole("button")
      .map((b) => b.querySelector("code")?.textContent);
    const health = within(screen.getByRole("list", { name: "健康条件" }))
      .getAllByRole("button")
      .map((b) => b.querySelector("code")?.textContent);
    const table = meta.resources?.Tenant?.conditions ?? [];
    expect(steps).toEqual(table.filter((c) => c.class === "Step").map((c) => c.type));
    expect(health).toEqual(table.filter((c) => c.class === "Health").map((c) => c.type));
    expect(screen.queryByTestId("not-adopted")).toBeNull();
    expect(screen.getAllByRole("button")[0]?.className).toContain("text-success");
  });

  it("says the version is not adopted and shows nothing as done", () => {
    render(<Conditions meta={meta} kind="Tenant" conditions={conditions("Tenant", { generation: 4 })} generation={5} observed={4} />);
    expect(screen.getByTestId("not-adopted").textContent).toContain("等 agent 采纳第 5 版");
    for (const b of screen.getAllByRole("button")) expect(b.className).not.toContain("text-success");
  });

  it("says so when the agent reports a version the control plane has not declared", () => {
    render(<Conditions meta={meta} kind="Tenant" conditions={conditions("Tenant", { generation: 5 })} generation={4} observed={5} />);
    expect(screen.getByTestId("ahead").textContent).toContain("agent 报的是第 5 版，控制面这边只到第 4 版");
    expect(screen.queryByTestId("not-adopted")).toBeNull();
    for (const b of screen.getAllByRole("button")) expect(b.className).not.toContain("text-success");
  });

  it("does not count a condition for an older version as current", () => {
    const cs = conditions("Tenant", { generation: 5 });
    cs[0] = { ...cs[0], observedGeneration: 4 };
    render(<Conditions meta={meta} kind="Tenant" conditions={cs} generation={5} observed={5} />);
    const [first, second] = screen.getAllByRole("button");
    expect(first?.className).toContain("text-muted-foreground");
    expect(second?.className).toContain("text-success");
  });

  it("opens a condition's details, message and reason in Chinese", () => {
    const cs = conditions("Tenant", { generation: 3, stoppedAt: "ProxyVerified", stepReason: "ProxyAuthFailed", stepMessage: "<b>407</b>", details: { ProxyVerified: { rounds: 3 } } });
    render(<Conditions meta={meta} kind="Tenant" conditions={cs} generation={3} observed={3} />);
    const b = screen.getByRole("button", { name: /ProxyVerified/ });
    expect(b.className).toContain("text-danger-text");
    fireEvent.click(b);
    expect(b.getAttribute("aria-expanded")).toBe("true");
    expect(screen.getByText("代理认证失败")).toBeTruthy();
    expect(screen.getByText("<b>407</b>")).toBeTruthy();
    expect(screen.getByText(/"rounds": 3/)).toBeTruthy();
  });

  it("shows a step in progress as in progress, not failed, whether False or Unknown", () => {
    for (const stepStatus of ["False", "Unknown"] as const) {
      const cs = conditions("Tenant", { generation: 3, stoppedAt: "WorkCreated", stepStatus, stepReason: "InProgress" });
      const { unmount } = render(<Conditions meta={meta} kind="Tenant" conditions={cs} generation={3} observed={3} />);
      const b = screen.getByRole("button", { name: /WorkCreated/ });
      expect(b.className).toContain("text-progress-text");
      expect(b.className).not.toContain("text-danger-text");
      expect(b.querySelector(".lucide-loader-circle, .lucide-loader2, .animate-spin")).toBeTruthy();
      expect(b.querySelector(".lucide-x")).toBeNull();
      unmount();
    }
  });

  it("shows no cross for a step in progress in an older version's result", () => {
    const cs = conditions("Tenant", { generation: 4, stoppedAt: "WorkCreated", stepStatus: "False", stepReason: "InProgress" });
    render(<Conditions meta={meta} kind="Tenant" conditions={cs} generation={5} observed={4} />);
    const b = screen.getByRole("button", { name: /WorkCreated/ });
    expect(b.className).toContain("text-muted-foreground");
    expect(b.querySelector(".lucide-x")).toBeNull();
  });

  it("shows a condition meta does not list, as it is", () => {
    const cs = [...conditions("Tenant", { generation: 3 }), { type: "BrandNewCheck", class: "Health" as const, status: "False" as const, reason: "Odd", observedGeneration: 3 }];
    render(<Conditions meta={meta} kind="Tenant" conditions={cs} generation={3} observed={3} />);
    expect(within(screen.getByRole("list", { name: "健康条件" })).getByRole("button", { name: /BrandNewCheck/ })).toBeTruthy();
  });
});

describe("Waiting", () => {
  it("is in progress, not a failure", () => {
    render(<Waiting waiting={{ step: "WorkCreated", vmid: 1401, message: "VM 1401 is locked (clone)", since: "2026-12-16T11:59:00Z" }} />);
    const w = screen.getByTestId("waiting");
    expect(w.className).toContain("text-progress");
    expect(w.textContent).toContain("在等：VM 1401 is locked (clone)");
    expect(w.textContent).not.toContain("需要关注");
  });

  it("needs attention only when overdue", () => {
    render(<Waiting waiting={{ step: "Health", vmid: 1403, foreign: true, overdue: true, message: "a console is open" }} />);
    const w = screen.getByTestId("waiting");
    expect(w.className).toContain("text-warning");
    expect(w.textContent).toContain("需要关注");
  });
});

describe("Code", () => {
  it("shows the Chinese first, then the code (11 §5 rules 5 and 13)", () => {
    const { container } = render(<Code code="ProxyUnreachable" kind="reason" />);
    expect(container.textContent).toBe("代理连不上ProxyUnreachable");
  });

  it("shows an unknown code as is, with nothing made up", () => {
    const { container } = render(<Code code="SomethingNewInV2" kind="reason" />);
    expect(container.textContent).toBe("SomethingNewInV2");
  });
});
