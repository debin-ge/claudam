// The proxy pool: one proxy in each state.
import type { ProxyList } from "../api/types";
import { ago, meta } from "./build";
import { hostile, unknownReason } from "./common";

const proxyStates = meta.proxyStates ?? [];
export const proxies: ProxyList = {
  proxies: proxyStates.map((state, i) => ({
    id: 100 + i,
    address: `203.0.113.${100 + i}`,
    port: 1080,
    state,
    inUse: state === "Assigned",
    username: `user${i}`,
    originalHost: i === 1 ? "proxy.example.com" : null,
    stateReason: state === "Bad" ? "ProxyAuthFailed" : state === "Suspect" ? unknownReason : "",
    tenantId: state === "Assigned" ? "aB3xQ9" : null,
    lastCheckedAt: state === "Free" || state === "Assigned" ? ago(30) : null,
    egressIP: state === "Free" || state === "Assigned" ? `198.51.100.${200 + i}` : null,
    note: i === 0 ? hostile : "",
  })),
};
