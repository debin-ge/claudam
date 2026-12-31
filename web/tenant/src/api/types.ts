// What the portal's API answers (03 §4.12), under the names the pages use.
// schema.d.ts is generated from api/user/openapi.yaml (`make tenant-types`).
import type { components } from "./schema";

type S = components["schemas"];

export type Options = S["Options"];
export type Me = S["Me"];
export type PendingGoogle = S["PendingGoogle"];
export type Session = S["Session"];
export type SoftwareItem = S["SoftwareItem"];
export type Order = S["Order"];
export type Checkout = S["Checkout"];
export type Catalog = S["Catalog"];
export type Product = S["Product"];
export type Announcement = S["Announcement"];
export type Activity = S["Activity"];
export type Access = S["EnvironmentAccess"];
export type ServicePort = S["EnvironmentService"];
export type Protocol = ServicePort["protocol"];
export type ServiceSetting = Pick<ServicePort, "port" | "protocol" | "plainHttp" | "note">;

/** 12 §6: worked out by the control plane from the phase. */
export type EnvironmentState = S["Environment"]["state"];

export type Environment = S["Environment"] & {
  /** Of 2 in 24 hours. Not in the API until resets open to users (08 §1.20). */
  resetsLeft?: number;
  /** Set while a reset would be refused. */
  resetAvailableAt?: string;
};

// The Meridian in an environment (docs/13).
export type Meridian = S["Meridian"];
export type ApiKey = S["ApiKey"];
/** A key with its value; only ever in the answer to a change. */
export type ApiKeyValue = S["ApiKeyValue"];
export type Subscriptions = S["Subscriptions"];
export type Subscription = S["Subscription"];
/** A missing reading is different from zero usage. */
export type QuotaWindow = S["QuotaWindow"];
