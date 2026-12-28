// The limits of 02 §4.3 as the editor checks them while typing.
import { describe, expect, it } from "vitest";
import { withRequired } from "./requires";
import { badChars, checkItem, checkList, checkTogether, keepUp, lacking, moveProblem, type ItemFields, type ListSums } from "./software";

const fakeFree: ListSums = { count: 16, scriptBytes: 1024, timeoutSeconds: 3600 };
const ok: ItemFields = { name: "node", description: "", requires: [], script: "#!/bin/sh\necho hi\n", verify: "node --version", timeoutSeconds: "" };

describe("badChars", () => {
  it("finds characters outside printable ASCII, with line and column", () => {
    const r = badChars("echo ok\necho \u201chi\u201d\n\tx\r\n", true);
    expect(r.total).toBe(3);
    expect(r.found).toEqual([
      { line: 2, column: 6, code: "U+201C", shown: "\u201c" },
      { line: 2, column: 9, code: "U+201D", shown: "\u201d" },
      { line: 3, column: 3, code: "U+000D", shown: "回车符 \\r" },
    ]);
  });

  it("names invisible characters and counts beyond the limit", () => {
    expect(badChars("a\u00a0b\u200bc\u3000", false).found.map((c) => c.shown)).toEqual(["不换行空格", "零宽空格", "全角空格"]);
    expect(badChars("a\nb", false).found).toEqual([{ line: 1, column: 2, code: "U+000A", shown: "换行" }]);
    const many = badChars("é".repeat(9), true, 5);
    expect(many.found).toHaveLength(5);
    expect(many.total).toBe(9);
  });

  it("takes tabs and newlines, and a character beyond the BMP counts once", () => {
    expect(badChars("a\tb\nc", true).total).toBe(0);
    expect(badChars("\u{1F600}x", true).found).toEqual([{ line: 1, column: 1, code: "U+1F600", shown: "\u{1F600}" }]);
  });
});

describe("checkItem", () => {
  it("passes a good item; an empty timeout takes the default", () => {
    expect(checkItem(ok)).toEqual({});
    expect(checkItem({ ...ok, timeoutSeconds: "60" })).toEqual({});
    expect(checkItem({ ...ok, timeoutSeconds: "1800" })).toEqual({});
  });

  it("refuses names outside the pattern", () => {
    for (const name of ["", "Node", "1node", "-x", "a".repeat(33), "no_de"]) expect(checkItem({ ...ok, name }).name, name).toBeDefined();
    for (const name of ["a", "node-22", "a".repeat(32)]) expect(checkItem({ ...ok, name }).name, name).toBeUndefined();
  });

  it("marks a script with non-ASCII, too long, or empty", () => {
    expect(checkItem({ ...ok, script: "echo \u201cx\u201d" }).script).toContain("2 个不收的字符");
    expect(checkItem({ ...ok, script: "x".repeat(16 * 1024) }).script).toBeUndefined();
    expect(checkItem({ ...ok, script: "x".repeat(16 * 1024 + 1) }).script).toContain("16385 字节");
    expect(checkItem({ ...ok, script: "" }).script).toBeDefined();
  });

  it("wants verify on one line of ASCII, at most 512 bytes", () => {
    expect(checkItem({ ...ok, verify: "a\nb" }).verify).toContain("一行");
    expect(checkItem({ ...ok, verify: "a\r" }).verify).toContain("一行");
    expect(checkItem({ ...ok, verify: "test \u201cx\u201d" }).verify).toContain("不收的字符");
    expect(checkItem({ ...ok, verify: "x".repeat(512) }).verify).toBeUndefined();
    expect(checkItem({ ...ok, verify: "x".repeat(513) }).verify).toContain("513 字节");
    expect(checkItem({ ...ok, verify: "" }).verify).toBeDefined();
  });

  it("counts the description in UTF-8 bytes and refuses control characters", () => {
    expect(checkItem({ ...ok, description: "装".repeat(66) }).description).toBeUndefined();
    expect(checkItem({ ...ok, description: "装".repeat(67) }).description).toContain("201 字节");
    expect(checkItem({ ...ok, description: "a\tb" }).description).toBeDefined();
    expect(checkItem({ ...ok, description: "a\u0085b" }).description).toBeDefined();
  });

  it("wants a timeout of 60 to 1800 seconds", () => {
    for (const t of ["59", "1801", "abc", "-1", "6e2"]) expect(checkItem({ ...ok, timeoutSeconds: t }).timeoutSeconds, t).toBeDefined();
  });
});

describe("items that require others", () => {
  const items = [
    { name: "a", requires: ["b", "c"] },
    { name: "b", requires: ["d"] },
    { name: "c", requires: ["d", "gone"] },
    { name: "d", requires: [] },
    // Never stored like this (03 §4.10); a page must not hang on it.
    { name: "x", requires: ["y"] },
    { name: "y", requires: ["x"] },
  ];

  it("adds each missing one once, in front", () => {
    expect(withRequired(items, [], "a")).toEqual(["d", "b", "c", "a"]);
    expect(withRequired(items, ["c"], "a")).toEqual(["c", "d", "b", "a"]);
    expect(withRequired(items, ["d"], "d")).toEqual(["d"]);
    expect(withRequired(items, ["d"], "gone")).toEqual(["d"]);
    expect(withRequired(items, [], "x")).toEqual(["y", "x"]);
  });

  it("finds the first item that lacks one", () => {
    expect(lacking(items, ["d", "b"])).toBeNull();
    expect(lacking(items, ["b", "d", "a"])).toEqual({ name: "b", requires: ["d"] });
    expect(lacking(items, ["d", "c"])).toEqual({ name: "c", requires: ["gone"] });
    expect(lacking(items, ["unknown"])).toBeNull();
  });

  it("knows which neighbours cannot change places", () => {
    const order = ["d", "b", "a"];
    expect(moveProblem(items, order, 0, 1)).toBe("b 要先装 d");
    expect(moveProblem(items, order, 1, -1)).toBe("b 要先装 d");
    expect(moveProblem(items, ["d", "x", "b"], 1, -1)).toBeNull();
    expect(moveProblem(items, ["d", "x", "b"], 1, 1)).toBeNull();
  });

  it("an order being made follows the list: gone items out, new ones last", () => {
    expect(keepUp(["b", "a", "d"], ["a", "b", "e"])).toEqual(["b", "a", "e"]);
  });
});

describe("checkTogether", () => {
  const f = (over: Partial<ItemFields>): ItemFields => ({ ...ok, ...over });
  const it1 = (name: string, scriptBytes: number, timeoutSeconds: number) => ({ name, scriptBytes, timeoutSeconds });

  it("holds all items to one tenant's limits, a new one and a changed one", () => {
    const some = [it1("a", 16 * 1024, 1800), it1("b", 16 * 1024, 1200)];
    expect(checkTogether(some, f({ name: "new" }))).toEqual({});
    expect(checkTogether(some, f({ name: "new", timeoutSeconds: "601" })).timeoutSeconds).toContain("存了就是 3601 秒");
    expect(checkTogether(some, f({ name: "b", timeoutSeconds: "1800" }))).toEqual({});
    const full = [...some, it1("c", 16 * 1024, 60), it1("d", 16 * 1024 - 10, 60)];
    expect(checkTogether(full, f({ name: "new", script: "x".repeat(11), timeoutSeconds: "60" })).script).toContain("64 KiB");
    const many = Array.from({ length: 16 }, (_, i) => it1(`i${i}`, 10, 60));
    expect(checkTogether(many, f({ name: "new", timeoutSeconds: "60" })).name).toContain("最多 16 项");
    expect(checkTogether(many, f({ name: "i3", timeoutSeconds: "60" }))).toEqual({});
  });

  it("lets items that are over already be made smaller", () => {
    const over = [it1("a", 10, 1800), it1("b", 10, 1800), it1("c", 10, 1800)];
    expect(checkTogether(over, f({ name: "c", script: "x", timeoutSeconds: "1700" }))).toEqual({});
    expect(checkTogether(over, f({ name: "c", script: "x", timeoutSeconds: "1800" }))).toEqual({});
  });
});

describe("checkList", () => {
  it("holds the list to 16 items, 64 KiB of scripts and 3600 seconds", () => {
    expect(checkList(fakeFree)).toBeNull();
    expect(checkList({ ...fakeFree, count: 17 })).toContain("最多 16 项");
    expect(checkList({ ...fakeFree, scriptBytes: 64 * 1024 })).toBeNull();
    expect(checkList({ ...fakeFree, scriptBytes: 64 * 1024 + 1 })).toContain("64 KiB");
    expect(checkList({ ...fakeFree, timeoutSeconds: 3601 })).toContain("3600 秒");
  });
});
