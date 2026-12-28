// Choosing install items and their order; a deleted one stays, marked.
import { fireEvent, render, screen, within } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it } from "vitest";
import type { SoftwareItem } from "../api/types";
import { listProblem, SoftwarePicker } from "./SoftwarePicker";

const item = (name: string, scriptBytes = 100, timeoutSeconds = 600, requires: string[] = []): SoftwareItem => ({
  name,
  revision: 1,
  description: `${name} 的说明`,
  requires,
  verify: `${name} --version`,
  timeoutSeconds,
  scriptSha256: "0".repeat(64),
  scriptBytes,
  usedBy: 0,
  updatedAt: "2026-12-16T12:00:00Z",
});

const items = [item("node"), item("meridian"), item("uv")];

function Harness({ start = [] as string[], list = items }) {
  const [v, setV] = useState(start);
  return (
    <>
      <SoftwarePicker items={list} value={v} onChange={setV} />
      <output data-testid="value">{v.join(",")}</output>
    </>
  );
}

const value = () => screen.getByTestId("value").textContent;

describe("SoftwarePicker", () => {
  it("appends a ticked item, moves it, and drops an unticked one", () => {
    render(<Harness />);
    expect(screen.getByTestId("software-sums").textContent).toBe("一项都不选：不装");
    fireEvent.click(screen.getByRole("checkbox", { name: "meridian" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "node" }));
    expect(value()).toBe("meridian,node");
    const chosen = within(screen.getByRole("list", { name: "选了的安装项" }));
    expect(chosen.getAllByRole("checkbox").map((c) => c.closest("label")?.textContent)).toEqual(["meridian", "node"]);
    expect((screen.getByRole("button", { name: "meridian 往前" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "node 往前" }));
    expect(value()).toBe("node,meridian");
    fireEvent.click(screen.getByRole("button", { name: "node 往后" }));
    expect(value()).toBe("meridian,node");
    expect(screen.getByTestId("software-sums").textContent).toBe("选了 2 项，脚本合计 200 字节，时限合计 1200 秒");
    fireEvent.click(screen.getByRole("checkbox", { name: "meridian" }));
    expect(value()).toBe("node");
    expect(within(screen.getByRole("list", { name: "没选的安装项" })).getAllByRole("checkbox")).toHaveLength(2);
  });

  it("keeps a deleted item in the list, marked, until it is taken out", () => {
    render(<Harness start={["node", "old-tool"]} />);
    expect(screen.getByText("已经没有这一项")).toBeTruthy();
    expect(screen.getByText(/已经没有这几项：old-tool/)).toBeTruthy();
    fireEvent.click(screen.getByRole("checkbox", { name: "old-tool" }));
    expect(value()).toBe("node");
    expect(screen.queryByText(/已经没有/)).toBeNull();
  });
});

describe("SoftwarePicker with items that require others", () => {
  // As claudam-control lists them, by name: what comes first is not first here.
  const list = [item("cli", 100, 600, ["meridian", "uv"]), item("meridian", 100, 600, ["node"]), item("node"), item("uv")];
  const tick = (name: string) => fireEvent.click(screen.getByRole("checkbox", { name }));

  it("brings along what is missing, in front, and leaves what is there where it is", () => {
    render(<Harness list={list} />);
    expect(screen.getByText("meridian 的说明 · 要先装 node")).toBeTruthy();
    tick("uv");
    tick("cli");
    expect(value()).toBe("uv,node,meridian,cli");
    expect(screen.queryByText(/：选上，排到它前面/)).toBeNull();
  });

  it("does not take a required item out again with the one that wanted it", () => {
    render(<Harness list={list} />);
    tick("meridian");
    expect(value()).toBe("node,meridian");
    tick("meridian");
    expect(value()).toBe("node");
  });

  it("says what a list lacks once an item is taken out or moved behind", () => {
    render(<Harness list={list} start={["node", "meridian"]} />);
    fireEvent.click(screen.getByRole("button", { name: "node 往后" }));
    expect(value()).toBe("meridian,node");
    expect(screen.getByText("meridian 要先装 node：选上，排到它前面")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "node 往前" }));
    expect(screen.queryByText(/要先装 node：/)).toBeNull();
    tick("node");
    expect(value()).toBe("meridian");
    expect(screen.getByText("meridian 要先装 node：选上，排到它前面")).toBeTruthy();
  });
});

describe("listProblem", () => {
  it("names what an item lacks in front of it, after unknown items", () => {
    const list = [item("a", 10, 60, ["b", "c"]), item("b", 10, 60), item("c", 10, 60)];
    expect(listProblem(list, ["b", "a", "c"])).toBe("a 要先装 c：选上，排到它前面");
    expect(listProblem(list, ["a"])).toBe("a 要先装 b、c：选上，排到它前面");
    expect(listProblem(list, ["a", "gone"])).toContain("gone");
    expect(listProblem(list, ["c", "b", "a"])).toBeNull();
  });

  it("names unknown items first, then the list limits", () => {
    expect(listProblem(items, ["node", "gone"])).toContain("gone");
    expect(listProblem(items, ["node", "meridian"])).toBeNull();
    const many = Array.from({ length: 17 }, (_, i) => item(`i${i}`, 10, 60));
    expect(listProblem(many, many.map((i) => i.name))).toContain("最多 16 项");
    const big = [item("a", 40 * 1024), item("b", 30 * 1024)];
    expect(listProblem(big, ["a", "b"])).toContain("64 KiB");
    const slow = [item("a", 10, 1800), item("b", 10, 1800), item("c", 10, 60)];
    expect(listProblem(slow, ["a", "b"])).toBeNull();
    expect(listProblem(slow, ["a", "b", "c"])).toContain("3600 秒");
  });
});
