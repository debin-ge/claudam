import { describe, expect, it } from "vitest";
import { meta } from "../fixtures/build";
import { conditionLabel, eventLabel, phaseLabel, reasonLabel, stateLabel } from "./labels";

// meta.json is generated from internal/resources (11 §8.2), so a code the
// agent or control plane gains shows up here first.
describe("every code in meta has its Chinese", () => {
  const resources = Object.entries(meta.resources ?? {});

  it("phases", () => {
    const missing = resources.flatMap(([, r]) => [...(r.phases ?? []), ...(r.controlPhases ?? [])]).filter((p) => phaseLabel(p) === undefined);
    expect(missing).toEqual([]);
  });

  it("condition types", () => {
    const missing = resources.flatMap(([, r]) => (r.conditions ?? []).map((c) => c.type ?? "")).filter((t) => conditionLabel(t) === undefined);
    expect(missing).toEqual([]);
  });

  it("reasons", () => {
    const all = [
      ...resources.flatMap(([, r]) => (r.conditions ?? []).flatMap((c) => c.reasons ?? [])),
      ...resources.flatMap(([, r]) => r.blockedReasons ?? []),
      ...(meta.genericStepReasons ?? []),
      "Done",
      "Healthy",
      "NotEvaluated",
      "InProgress",
    ];
    expect(all.filter((r) => reasonLabel(r) === undefined)).toEqual([]);
  });

  it("events", () => {
    expect(Object.keys(meta.events ?? {}).filter((c) => eventLabel(c) === undefined)).toEqual([]);
  });

  it("proxy states", () => {
    expect((meta.proxyStates ?? []).filter((s) => stateLabel(s) === undefined)).toEqual([]);
  });
});

describe("reasonLabel", () => {
  it("explains the compound reasons of the list and /status", () => {
    expect(reasonLabel("ProxyHealthy/ProxyUnreachable")).toBe("代理正常：代理连不上");
    expect(reasonLabel("Delete/ApplyFailed")).toBe("删除：应用失败");
    expect(reasonLabel("Rejected:InvariantViolation")).toBe("下发被拒");
  });

  it("gives nothing for a code it does not know, whole or in part", () => {
    expect(reasonLabel("SomethingNewInV2")).toBeUndefined();
    expect(reasonLabel("GatewayHealthy/SomethingNewInV2")).toBeUndefined();
    expect(reasonLabel("toString")).toBeUndefined();
    expect(reasonLabel("/")).toBeUndefined();
  });

  it("keeps the explanation of the part it knows", () => {
    expect(reasonLabel("NewCondition/ProxyUnreachable")).toBe("代理连不上");
  });
});
