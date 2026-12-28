import { describe, expect, it } from "vitest";
import { installOrder } from "./software";

const item = (name: string, ...requires: string[]) => ({ name, description: "", requires });

describe("installOrder", () => {
  // By name, as the list comes: meridian in front of the nodejs it needs.
  const items = [item("cli", "meridian"), item("golang"), item("meridian", "nodejs"), item("nodejs")];

  it("adds what is needed in front, whatever was ticked first", () => {
    expect(installOrder(items, ["meridian"])).toEqual(["nodejs", "meridian"]);
    expect(installOrder(items, ["nodejs", "meridian"])).toEqual(["nodejs", "meridian"]);
    expect(installOrder(items, ["meridian", "nodejs"])).toEqual(["nodejs", "meridian"]);
    expect(installOrder(items, ["nodejs", "cli", "golang"])).toEqual(["nodejs", "meridian", "cli", "golang"]);
  });

  it("keeps the order of the list otherwise, and drops what is no longer offered", () => {
    expect(installOrder(items, ["nodejs", "golang"])).toEqual(["golang", "nodejs"]);
    expect(installOrder(items, ["gone", "nodejs"])).toEqual(["nodejs"]);
    expect(installOrder(items, [])).toEqual([]);
  });
});
