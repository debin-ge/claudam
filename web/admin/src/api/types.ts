// Names for the response types the pages use, taken from the types
// generated from api/public/openapi.yaml (src/api/schema.d.ts).
import type { components, paths } from "./schema";

type JSONOf<R> = R extends { content: { "application/json": infer T } } ? T : never;

export type StatusBrief = JSONOf<paths["/api/v1/status/brief"]["get"]["responses"][200]>;
export type LoginRequest = paths["/api/v1/session"]["post"]["requestBody"]["content"]["application/json"];
export type LoginResponse = JSONOf<paths["/api/v1/session"]["post"]["responses"][200]>;
export type WhoAmI = JSONOf<paths["/api/v1/session"]["get"]["responses"][200]>;
export type ReauthResponse = JSONOf<paths["/api/v1/session/reauth"]["post"]["responses"][200]>;
export type LoginOptions = JSONOf<paths["/api/v1/session/login-options"]["get"]["responses"][200]>;
export type AdminCredentialState = JSONOf<paths["/api/v1/system/admin-credential"]["get"]["responses"][200]>;
export type Session = components["schemas"]["Session"];
export type ErrorBody = components["schemas"]["Error"];
export type ErrorCode = ErrorBody["error"]["code"];

type GetJSON<P extends keyof paths> = paths[P] extends { get: { responses: { 200: infer R } } } ? JSONOf<R> : never;

export type Meta = GetJSON<"/api/v1/meta">;
export type Status = GetJSON<"/api/v1/status">;
export type TenantList = GetJSON<"/api/v1/tenants">;
export type TenantRow = NonNullable<TenantList["tenants"]>[number];
export type TenantDetail = GetJSON<"/api/v1/tenants/{id}">;
export type TenantHistory = GetJSON<"/api/v1/tenants/{id}/history">;
export type WorkMetrics = components["schemas"]["WorkMetrics"];
export type MetricPoint = components["schemas"]["MetricPoint"];
export type HostList = GetJSON<"/api/v1/hosts">;
export type Host = components["schemas"]["Host"];
export type AccessPoint = GetJSON<"/api/v1/hosts/{h}/access-point">;
export type TemplateList = GetJSON<"/api/v1/templates">;
export type TemplateRow = NonNullable<TemplateList["templates"]>[number];
export type Artifacts = GetJSON<"/api/v1/artifacts">;
export type ProxyList = GetJSON<"/api/v1/proxies">;
export type ProxyRow = NonNullable<ProxyList["proxies"]>[number];
export type HistoryEntry = components["schemas"]["HistoryEntry"];
export type BackupRemote = components["schemas"]["BackupRemote"];
export type EventList = GetJSON<"/api/v1/events">;
export type Event = components["schemas"]["Event"];
export type ActionRecord = GetJSON<"/api/v1/actions/{id}">;
export type ActionRef = components["schemas"]["ActionRef"];
export type SoftwareList = GetJSON<"/api/v1/software">;
export type SoftwareItem = components["schemas"]["SoftwareItem"];
/** One item with its script (GET /api/v1/software/{name}). */
export type SoftwareItemFull = GetJSON<"/api/v1/software/{name}">;
export type SoftwareProgress = components["schemas"]["SoftwareProgress"];

export type Condition = components["schemas"]["Condition"];
export type TenantStatus = components["schemas"]["TenantStatus"];
export type HostConfigStatus = components["schemas"]["HostConfigStatus"];
export type TemplateStatus = components["schemas"]["TemplateStatus"];
export type AccessPointStatus = components["schemas"]["AccessPointStatus"];
export type WaitingInfo = components["schemas"]["WaitingInfo"];
export type Access = components["schemas"]["Access"];
export type TenantServices = components["schemas"]["TenantServices"];
export type TenantServicePort = components["schemas"]["TenantServicePort"];
