import { describe, expect, it } from "vitest";
import { changeOf, emptyRow, MAX_PORTS, noteProblem, portProblem, rowsProblem, toRows, toSettings, type PortRow } from "./services";

const row = (port: string, o: Partial<PortRow> = {}): PortRow => ({ ...emptyRow(0), port, ...o });
const open = (port: number, o: object = {}) => ({ port, protocol: "http" as const, plainHttp: false, note: "", url: "", live: true, ...o });

describe("portProblem", () => {
  it("takes 1024 to 65535 apart from the platform's five (02 §4.4)", () => {
    for (const p of ["1024", "3456", " 9999 ", "65535"]) expect(portProblem([row(p)], 0), p).toBeNull();
    for (const p of ["", "80", "1023", "65536", "1080", "2222", "5353", "7890", "7891", "03456", "3456.0", "1e4", "-3456", "三千"])
      expect(portProblem([row(p)], 0), p).not.toBeNull();
  });
  it("names the second of two equal ports", () => {
    const rows = [row("3456"), row(" 3456")];
    expect(portProblem(rows, 0)).toBeNull();
    expect(portProblem(rows, 1)).toBe("3456 前面已经有了");
  });
});

describe("rowsProblem", () => {
  it("at most eight, and says which line", () => {
    const rows = Array.from({ length: MAX_PORTS }, (_, i) => row(String(3000 + i)));
    expect(rowsProblem(rows)).toBeNull();
    expect(rowsProblem([...rows, row("4000")])).toBe("一组最多开 8 个端口");
    expect(rowsProblem([row("3000"), row("80")])).toMatch(/^第 2 行：/);
    expect(rowsProblem([row("3000", { note: "x".repeat(101) })])).toBe("第 1 行：备注最多 100 个字");
    expect(rowsProblem([])).toBeNull();
  });
  it("counts characters in a note, and refuses control characters", () => {
    expect(noteProblem("😀".repeat(100))).toBeNull();
    expect(noteProblem("a\tb")).not.toBeNull();
  });
});

describe("changeOf", () => {
  const now = [open(3456, { note: "meridian" }), open(8443, { protocol: "https" as const })];
  const as = (rows: PortRow[]) => changeOf(now, toSettings(rows));

  it("the list as it is: nothing", () => {
    expect(as(toRows(now))).toMatchObject({ opened: [], closed: [], plain: [], any: false, cuts: false });
    expect(as([...toRows(now)].reverse()).any, "the order does not matter").toBe(false);
  });
  it("one more port while some are open does not cut connections; closing one does", () => {
    expect(as([...toRows(now), row("9000")])).toMatchObject({ opened: [9000], closed: [], plain: [], any: true, cuts: false });
    expect(as(toRows(now).slice(0, 1))).toMatchObject({ opened: [], closed: [8443], plain: [], any: true, cuts: true });
  });
  it("the first port cuts them too", () => {
    expect(changeOf([], toSettings([row("3456")]))).toMatchObject({ opened: [3456], closed: [], plain: [], any: true, cuts: true });
    expect(changeOf([], []).any).toBe(false);
  });
  it("http:// newly taken, by an open port or with a new one", () => {
    const rows = toRows(now);
    rows[0]!.plainHttp = true;
    expect(as([...rows, row("9000", { plainHttp: true })]).plain).toEqual([3456, 9000]);
    expect(changeOf([open(3456, { plainHttp: true })], toSettings([row("3456", { plainHttp: true })])).any).toBe(false);
  });
  it("a protocol or a note alone", () => {
    const rows = toRows(now);
    rows[0]!.note = "";
    expect(as(rows)).toMatchObject({ opened: [], closed: [], plain: [], any: true, cuts: false });
  });
  it("a Meridian: marked, over http and nothing else, and no opening to everybody", () => {
    const rows = toRows(now);
    rows[1] = { ...rows[1]!, meridian: true, plainHttp: true };
    const settings = toSettings(rows);
    expect(settings[1]).toEqual({ port: 8443, protocol: "http", plainHttp: false, note: "", meridian: true });
    expect(settings[0], "left out: as it was").toEqual({ port: 3456, protocol: "http", plainHttp: false, note: "meridian" });
    expect(changeOf(now, settings)).toMatchObject({ marked: [8443], opened: [], plain: [], moves: false, any: true, keysOf: null });
    expect(as([...toRows(now), row("9000", { meridian: true })])).toMatchObject({ added: [9000], opened: [], marked: [9000], moves: true });
    expect(rowsProblem([row("3000", { meridian: true }), row("3001", { meridian: true })])).toMatch(/^一组最多一个 Meridian/);
  });
  it("closing the Meridian takes the keys with it; leaving it as it is changes nothing", () => {
    const marked = [open(3456, { meridian: true }), open(8080)];
    expect(changeOf(marked, toSettings(toRows(marked))).any).toBe(false);
    expect(changeOf(marked, toSettings(toRows(marked).slice(1)))).toMatchObject({ closed: [3456], keysOf: 3456 });
    expect(changeOf(marked, toSettings(toRows(marked).slice(0, 1)))).toMatchObject({ closed: [8080], keysOf: null });
  });
  it("closed since a restore: only what is said about it changes", () => {
    const held = [open(3456, { held: true }), open(8080, { held: true }), open(9000, { held: true })];
    const rows = toRows(held);
    expect(changeOf(held, toSettings(rows)).any).toBe(false);
    rows[0]!.meridian = true;
    rows[1]!.release = true;
    const settings = toSettings(rows);
    expect(settings.map((p) => [p.meridian, p.held])).toEqual([[true, undefined], [undefined, false], [undefined, undefined]]);
    expect(changeOf(held, settings)).toMatchObject({ marked: [3456], released: [8080], opened: [], moves: false, any: true });
  });
});
