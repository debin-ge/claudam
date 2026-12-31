// What the browser's tests ask of test/portallab: mails, the operator's
// codes, and what a host's agent would report.
import { expect, type Page } from "@playwright/test";

export const PORTAL = "https://claudam.example";
export const ADMIN = "https://admin.claudam.example";
export const OTHER = "https://other.claudam.example";
export const GOOGLE = "https://accounts.google.example";

export interface Seen {
  host: string;
  method: string;
  path: string;
  origin: string;
  cookies: string[];
  status: number;
}

async function ask<T>(path: string, body: Record<string, unknown> = {}): Promise<T> {
  const res = await fetch(process.env.CLAUDAM_LAB! + path, { method: "POST", body: JSON.stringify(body) });
  const text = await res.text();
  if (!res.ok) throw new Error(`${path}: ${res.status} ${text}`);
  return JSON.parse(text) as T;
}

export const lab = {
  /** The operator's password, which every account here has too, and a fresh code. */
  operator: () => ask<{ password: string; code: string }>("/operator"),
  smtp: () => ask<{ host: string; port: number; username: string; password: string }>("/smtp"),
  google: () => ask<{ clientId: string; clientSecret: string }>("/google"),
  /** Another account in Google's list. */
  person: (claims: Record<string, unknown>) => ask("/person", claims),
  /** The text of the next mail to an address about something. */
  mail: async (to: string, about: string) => (await ask<{ text: string }>("/mail", { to, about })).text,
  /** The requests the control plane got since the last time. */
  seen: () => ask<Seen[]>("/seen"),
  expire: (id: string) => ask("/expire", { id }),
  resume: (id: string) => ask("/resume", { id }),
  deliver: (id: string) => ask("/deliver", { id }),
  /** What the entrance to a tenant's Meridian says to a key: 200, 401 or, closed, 404. */
  entrance: (id: string, port: string, key: string) => ask<number>("/entrance", { id, port, key }),
  gone: (id: string) => ask("/gone", { id }),
  /** An hour passes for the portal's rate limits: all browsers here have one address (12 §5). */
  later: () => ask("/later"),
};

export const address = (name: string) => `${name}@example.com`;

/** The one link of a mail that leads to a page of the portal. */
export function link(text: string, path: string): string {
  const found = text.match(new RegExp(`${PORTAL}${path}#[\\w-]+`));
  if (!found) throw new Error(`no link to ${path} in the mail`);
  return found[0];
}

let password = "";
export async function thePassword(): Promise<string> {
  if (password === "") ({ password } = await lab.operator());
  return password;
}

/** Makes an account by mail and is logged in with it. */
export async function register(page: Page, email: string) {
  await page.goto("/register");
  await page.getByLabel("邮箱").fill(email);
  await page.getByRole("checkbox").click();
  await page.getByRole("button", { name: "发链接给我" }).click();
  await expect(page.getByText("去邮箱里看一下")).toBeVisible();
  await page.goto(link(await lab.mail(email, "注册"), "/register/complete"));
  await expect(page).toHaveURL(`${PORTAL}/register/complete`);
  await page.getByLabel("密码").fill(await thePassword());
  await page.getByRole("button", { name: "建账号并登录" }).click();
  await expect(page.getByRole("heading", { name: "我的环境" })).toBeVisible();
}
