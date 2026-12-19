import { describe, expect, it } from "vitest";
import { applyMergePatch, jsonEqual, mergePatch, type JSONObject } from "./mergepatch";

const spec: JSONObject = {
  identity: { node: "metal-test01", hostNumber: 1 },
  ssh: { exposure: "Public", maxAuthTries: 3, passwordAuthentication: false },
  firewall: { enabled: true, localNetwork: "192.168.0.0/24", extraRules: [{ iface: "vmbr0", proto: "tcp", dport: 443, comment: "web" }] },
  pools: ["a", "b"],
  policies: { retryBudget: 5, deleteQuotaPerHour: 3 },
};

const edit = (f: (s: JSONObject) => void): JSONObject => {
  const s = structuredClone(spec);
  f(s);
  return s;
};

describe("mergePatch", () => {
  it("is empty when nothing changed, whatever the key order", () => {
    const reordered = JSON.parse(JSON.stringify({ policies: spec.policies, pools: spec.pools, firewall: spec.firewall, ssh: spec.ssh, identity: spec.identity }));
    expect(mergePatch(spec, reordered)).toEqual({ patch: {}, paths: [] });
  });

  it("sends only the changed leaf, dotted in paths", () => {
    const d = mergePatch(spec, edit((s) => ((s.policies as JSONObject).retryBudget = 7)));
    expect(d).toEqual({ patch: { policies: { retryBudget: 7 } }, paths: ["policies.retryBudget"] });
  });

  it("sends an array whole when any element changed, as one path", () => {
    const to = edit((s) => {
      const fw = s.firewall as JSONObject;
      fw.extraRules = [...(fw.extraRules as unknown[]), { iface: "vmbr0", proto: "tcp", dport: 8443, comment: "alt" }];
    });
    const d = mergePatch(spec, to);
    expect(d.paths).toEqual(["firewall.extraRules"]);
    expect(d.patch).toEqual({ firewall: { extraRules: (to.firewall as JSONObject).extraRules } });
    // Reordering a list is a change too (pools are sorted by the control plane).
    expect(mergePatch(spec, edit((s) => (s.pools = ["b", "a"]))).paths).toEqual(["pools"]);
  });

  it("removes a field with null, and adds new ones", () => {
    const d = mergePatch(
      spec,
      edit((s) => {
        delete (s.ssh as JSONObject).maxAuthTries;
        s.capacity = { cpuRatioPercent: 400 };
      }),
    );
    expect(d.patch).toEqual({ ssh: { maxAuthTries: null }, capacity: { cpuRatioPercent: 400 } });
    expect(d.paths).toEqual(["ssh.maxAuthTries", "capacity"]);
  });

  it("treats a typed null as removal only when there was a value", () => {
    expect(mergePatch(spec, edit((s) => ((s.policies as JSONObject).retryBudget = null))).patch).toEqual({ policies: { retryBudget: null } });
    expect(mergePatch(spec, edit((s) => (s.nothing = null)))).toEqual({ patch: {}, paths: [] });
  });

  it("replaces an object by a scalar and back", () => {
    expect(mergePatch(spec, edit((s) => (s.policies = 1))).patch).toEqual({ policies: 1 });
    expect(mergePatch({ a: 1 }, { a: { b: 2 } }).patch).toEqual({ a: { b: 2 } });
  });

  it("gives `to` back when applied to `from` (RFC 7396)", () => {
    const cases = [
      edit((s) => ((s.firewall as JSONObject).enabled = false)),
      edit((s) => delete s.pools),
      edit((s) => ((s.identity as JSONObject).extra = { deep: [1, 2] })),
      {},
      { only: true },
    ];
    for (const to of cases) {
      const { patch } = mergePatch(spec, to);
      expect(applyMergePatch(spec, patch)).toEqual(to);
    }
  });
});

describe("jsonEqual", () => {
  it("compares structure, not key order or identity", () => {
    expect(jsonEqual({ a: [1, { b: 2 }] }, { a: [1, { b: 2 }] })).toBe(true);
    expect(jsonEqual({ a: 1, b: 2 }, { b: 2, a: 1 })).toBe(true);
    expect(jsonEqual([1, 2], [2, 1])).toBe(false);
    expect(jsonEqual({ a: 1 }, { a: 1, b: undefined })).toBe(false);
    expect(jsonEqual(null, {})).toBe(false);
    expect(jsonEqual(1, "1")).toBe(false);
  });
});
