// The operator's side of the user portal (03 §4.13, 11 §5 M14): users,
// their requests, who owns a tenant, announcements, and the portal's
// settings. A Meridian's ports are with the tenant's services (ops.ts).
import { useQuery } from "@tanstack/react-query";
import { request } from "./client";
import { pagePoll } from "./queries";
import type { components, paths } from "./schema";
import { usePaged } from "./secondbatch";

export type PortalUser = components["schemas"]["PortalUser"];
export type PortalUserRef = NonNullable<components["schemas"]["PortalUserRef"]>;
export type Product = components["schemas"]["Product"];
export type Order = components["schemas"]["Order"];
export type PaymentStatus = components["schemas"]["PaymentStatus"];
export type StripeKeys = components["schemas"]["StripeKeys"];
export type StripeSettings = components["schemas"]["StripeSettings"];
export type TenantOwnership = components["schemas"]["TenantOwnership"];
export type OwnershipCleanup = NonNullable<components["schemas"]["OwnershipCleanup"]>;
export type Announcement = components["schemas"]["Announcement"];
export type PortalMail = components["schemas"]["PortalMail"];
export type PortalMailInput = components["schemas"]["PortalMailInput"];
export type PortalGoogle = components["schemas"]["PortalGoogle"];
export type PortalRegistration = components["schemas"]["PortalRegistration"];

type Body<P extends keyof paths, M extends "post" | "patch"> = paths[P][M] extends {
  requestBody: { content: { "application/json": infer B } };
}
  ? B
  : never;
export type AnnouncementBody = Body<"/api/v1/announcements", "post">;
export type AnnouncementPatch = Body<"/api/v1/announcements/{id}", "patch">;
export type MailTestBody = Body<"/api/v1/system/mail/test", "post">;
export type MailTestAnswer = paths["/api/v1/system/mail/test"]["post"]["responses"][200]["content"]["application/json"];
export interface OwnerAnswer {
  owner?: components["schemas"]["PortalUserRef"];
  ownership?: TenantOwnership;
}

const e = encodeURIComponent;
const polled = { refetchInterval: pagePoll, refetchIntervalInBackground: false } as const;

// ---------- users ----------

export interface UserFilter {
  state?: string;
  /** Part of an address, or a whole id. */
  q?: string;
}

export function useUsers(filter: UserFilter) {
  return usePaged<PortalUser>(["users", filter], "/api/v1/users", { ...filter });
}

export function useUser(id: string, enabled = true) {
  return useQuery({
    queryKey: ["user", id],
    queryFn: ({ signal }) => request<PortalUser>("GET", `/api/v1/users/${e(id)}`, { signal }),
    enabled,
    ...polled,
  });
}

/** How many users the picker shows. */
export const PICK_MAX = 10;

/** The newest users matching what was typed; asked only once something is. */
export function useUserSearch(q: string) {
  return useQuery({
    queryKey: ["users", "search", q],
    queryFn: ({ signal }) => request<{ items?: PortalUser[]; nextBefore?: string | null }>("GET", `/api/v1/users?q=${e(q)}&limit=${PICK_MAX}`, { signal }),
    enabled: q !== "",
  });
}

export const patchUser = (id: string, body: { disabled?: boolean; tenantLimit?: number }) => request<PortalUser>("PATCH", `/api/v1/users/${e(id)}`, { body });

/** The API wants the id as confirm; the page has the address typed (11 §6). */
export const deleteUser = (id: string) => request<{ deleted?: boolean }>("DELETE", `/api/v1/users/${e(id)}?confirm=${e(id)}`);

export const useProducts = () =>
  useQuery({ queryKey: ["products"], queryFn: ({ signal }) => request<{ items: Product[] }>("GET", "/api/v1/products", { signal }), ...polled });
export const usePayments = () =>
  useQuery({ queryKey: ["payments"], queryFn: ({ signal }) => request<PaymentStatus>("GET", "/api/v1/payments/status", { signal }), ...polled });
/** Which keys are set: they are write-only, as the other accounts below. */
export const useStripe = () =>
  useQuery({ queryKey: ["payments", "stripe"], queryFn: ({ signal }) => request<StripeSettings>("GET", "/api/v1/payments/stripe", { signal }), ...polled });
export type StripeMode = "test" | "live";
export const putStripe = (mode: StripeMode, body: { apiKey?: string; webhookSecret?: string }) => request<StripeSettings>("PUT", `/api/v1/payments/stripe/${mode}`, { body });
export const deleteStripe = (mode: StripeMode, confirm: string) => request<StripeSettings>("DELETE", `/api/v1/payments/stripe/${mode}?confirm=${e(confirm)}`);
export const useOrders = (filter: Record<string, string>) => usePaged<Order>(["orders", filter], "/api/v1/orders", filter);
// ---------- the owner of a tenant ----------

/** null for nobody. 200: theirs now; 202: handed over, once the work VM was made anew. */
export const putOwner = (tenant: string, user: string | null) => request<OwnerAnswer>("PUT", `/api/v1/tenants/${e(tenant)}/owner`, { body: { user } });

// ---------- announcements ----------

export function useAnnouncements() {
  return useQuery({
    queryKey: ["announcements"],
    queryFn: ({ signal }) => request<{ items?: Announcement[]; recipients?: number }>("GET", "/api/v1/announcements", { signal }),
    ...polled,
  });
}

export const createAnnouncement = (body: AnnouncementBody) => request<Announcement>("POST", "/api/v1/announcements", { body });
export const patchAnnouncement = (id: string, body: AnnouncementPatch) => request<Announcement>("PATCH", `/api/v1/announcements/${e(id)}`, { body });
export const deleteAnnouncement = (id: string) => request<{ deleted?: boolean }>("DELETE", `/api/v1/announcements/${e(id)}`);

// ---------- the settings (system page) ----------
// The SMTP password and Google's client secret are write-only: plain
// requests from the dialog's own state, in no cache (11 §5 "系统").

export function usePortalMail() {
  return useQuery({
    queryKey: ["system", "mail"],
    queryFn: ({ signal }) => request<PortalMail | null>("GET", "/api/v1/system/mail", { signal }),
    ...polled,
  });
}

export function usePortalGoogle() {
  return useQuery({
    queryKey: ["system", "google-login"],
    queryFn: ({ signal }) => request<PortalGoogle>("GET", "/api/v1/system/google-login", { signal }),
    ...polled,
  });
}

export function useRegistration() {
  return useQuery({
    queryKey: ["system", "registration"],
    queryFn: ({ signal }) => request<PortalRegistration>("GET", "/api/v1/system/registration", { signal }),
    ...polled,
  });
}

export const putPortalMail = (body: PortalMailInput) => request<PortalMail>("PUT", "/api/v1/system/mail", { body });
/** Sends one mail and saves nothing; a refusal by the mail server is a 200 with the result. */
export const testPortalMail = (body: MailTestBody) => request<MailTestAnswer>("POST", "/api/v1/system/mail/test", { body });
export const deletePortalMail = (confirm: string) => request<void>("DELETE", `/api/v1/system/mail?confirm=${e(confirm)}`);

export const putPortalGoogle = (body: { clientId: string; clientSecret?: string }) => request<PortalGoogle>("PUT", "/api/v1/system/google-login", { body });
export const deletePortalGoogle = (confirm: string) => request<void>("DELETE", `/api/v1/system/google-login?confirm=${e(confirm)}`);

export const setRegistration = (open: boolean) => request<PortalRegistration>("PUT", "/api/v1/system/registration", { body: { open } });
