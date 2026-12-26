// The fixtures show every case of 11 §8.2, use only meta's codes (apart
// from the one deliberately unknown), and hold nothing that looks real.
import { describe, expect, it } from "vitest";
import { conditionTypes, meta } from "./build";
import {
  answer,
  fixtureAccessPoint,
  fixtureHosts,
  fixtureTenants,
  hostile,
  scenarios,
  unknownReason,
  type Scenario,
} from "./scenarios";

const tenantMeta = meta.resources?.Tenant;

describe("fixtures", () => {
  it("meta.json has the classes the API types promise", () => {
    for (const k of Object.values(meta.resources ?? {})) {
      for (const c of k.conditions ?? []) expect(["Step", "Health"]).toContain(c.class);
    }
  });

  it("has a tenant stopped at every step", () => {
    const stopped = new Set(
      fixtureTenants.flatMap((t) => (t.status?.conditions ?? []).filter((c) => c.class === "Step" && c.status !== "True").slice(0, 1).map((c) => c.type)),
    );
    for (const step of conditionTypes("Tenant", "Step")) expect(stopped, step).toContain(step);
  });

  it("has every agent phase and every Blocked reason (02 §7)", () => {
    const phases = new Set(fixtureTenants.map((t) => t.status?.phase));
    for (const p of tenantMeta?.phases ?? []) expect(phases, p).toContain(p);
    const reasons = new Set(fixtureTenants.map((t) => t.status?.blocked?.reason));
    for (const r of tenantMeta?.blockedReasons ?? []) expect(reasons, r).toContain(r);
  });

  it("has the control-plane cases of 11 §8.2", () => {
    const control = new Set(fixtureTenants.map((t) => t.phase));
    for (const p of ["Failed", "Degraded", "PendingDeletion", "Deleting", "Unschedulable", "Updating", "Declared"]) expect(control, p).toContain(p);
    expect(fixtureTenants.some((t) => t.phase === "Deleting" && t.reason?.startsWith("Delete/"))).toBe(true);
    expect(fixtureTenants.some((t) => t.status?.waiting && !t.status.waiting.overdue)).toBe(true);
    expect(fixtureTenants.some((t) => t.status?.waiting?.overdue)).toBe(true);
    expect(fixtureTenants.some((t) => (t.status?.observedGeneration ?? 0) < (t.generation ?? 0))).toBe(true);
    expect(fixtureHosts.some((h) => h.writeBlocked)).toBe(true);
    expect(fixtureHosts.some((h) => h.proxySwap?.suspended)).toBe(true);
    const accounts = new Set(fixtureAccessPoint.status?.accounts?.map((a) => a.state));
    expect([...accounts].sort()).toEqual(["Active", "Failed", "Inactive", "Pending"]);
  });

  it("uses only meta's condition types and reasons, apart from the unknown one", () => {
    const known = new Map((tenantMeta?.conditions ?? []).map((c) => [c.type, new Set(c.reasons)]));
    const generic = new Set([...(meta.genericStepReasons ?? []), "Done", "Healthy", "NotEvaluated", "InProgress"]);
    let unknownSeen = 0;
    for (const t of fixtureTenants) {
      for (const c of t.status?.conditions ?? []) {
        expect(known.has(c.type), c.type).toBe(true);
        if (c.reason === unknownReason) unknownSeen++;
        else expect(generic.has(c.reason ?? "") || known.get(c.type)!.has(c.reason ?? ""), `${t.id} ${c.type}/${c.reason}`).toBe(true);
      }
    }
    expect(unknownSeen).toBe(1);
  });

  it("puts untrusted text where the API marks it so", () => {
    const all = JSON.stringify(scenarios);
    expect(all.split(JSON.stringify(hostile).slice(1, -1)).length - 1).toBeGreaterThanOrEqual(6);
  });

  it("holds nothing that looks like a secret or a real address", () => {
    const all = JSON.stringify(scenarios);
    expect(all).not.toMatch(/AGE-SECRET-KEY|BEGIN [A-Z ]*PRIVATE KEY|"[a-z]*password"\s*:\s*"/i);
    // Session tokens only as an obvious filler.
    for (const m of all.matchAll(/cls_[A-Za-z0-9_-]{43}/g)) expect(m[0]).toBe("cls_" + "F".repeat(43));
    for (const m of all.matchAll(/\b(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})\b/g)) {
      expect(m[0], m[0]).toMatch(/^(192\.0\.2|198\.51\.100|203\.0\.113)\./);
    }
  });
});

describe("answer", () => {
  const s: Scenario = scenarios.followUp;
  it("plays a list in order and repeats the last", () => {
    const states = [0, 1, 2, 3].map((n) => (answer(s, "GET", "/api/v1/actions/act-0001", n)?.body as { state: string }).state);
    expect(states).toEqual(["Pending", "Running", "Succeeded", "Succeeded"]);
  });
  it("ignores the query unless a route names it, and has nothing for unknown routes", () => {
    expect(answer(s, "GET", "/api/v1/events?order=desc&limit=50", 0)?.status).toBe(200);
    expect(answer(s, "GET", "/api/v1/nothing", 0)).toBeNull();
    expect(answer(scenarios.unauthorized, "GET", "/api/v1/status/brief", 0)?.status).toBe(401);
  });
  it("loses a request whose reply has status 0", () => {
    expect(answer(scenarios.openRetry, "POST", "/api/v1/tenants", 0)).toBeNull();
    expect(answer(scenarios.openRetry, "POST", "/api/v1/tenants", 1)?.status).toBe(201);
  });
});
