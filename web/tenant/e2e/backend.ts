// Answers /api/ in the browser (12 §10): the real pages from the web image,
// no control plane. Every test also checks that the pages asked nothing of
// another address and broke no rule of the content security policy.
import { test as base, expect, type Page } from "@playwright/test";
import type { Activity, Announcement, ApiKey, Environment, Order, Me, Meridian, Options, Session, SoftwareItem, Subscription } from "../src/api/types";
import { activity, announcements, apiKeys, catalog, environment, maxPlan, me, meridian, options, sessions, software } from "../preview/data";

const PREFIX = "/api/user/v1";

export interface Answer {
  status?: number;
  body?: unknown;
  headers?: Record<string, string>;
}

export const refuse = (status: number, code: string, details: { reason?: string; field?: string } = {}, headers: Record<string, string> = {}): Answer => ({
  status,
  headers,
  body: { error: { code, message: "ENGLISH FOR DEVELOPERS", details } },
});

const later = (minutes: number) => new Date(Date.now() + minutes * 60_000).toISOString();

/** What the control plane has, and what it was asked. */
export class Backend {
  options: Options = { ...options };
  /** null: nobody is logged in. */
  me: Me | null = null;
  orders: Order[] = [];
  environments: Environment[] = [];
  sessions: Session[] = sessions;
  announcements: Announcement[] = announcements;
  activity: Activity[] = activity;
  software: SoftwareItem[] = software;
  /** In the first environment; for another one say so with on(). */
  meridian: Meridian = meridian;
  apiKeys: ApiKey[] = apiKeys;
  /** null: it does not answer. */
  subscriptions: Subscription[] | null = [maxPlan];
  /** Nothing answers. */
  down = false;
  /** Where a page may send the browser. */
  leaves = "";
  /** Every request with its body: "POST /session {…}". */
  readonly asked: string[] = [];
  private readonly answers = new Map<string, (body: Record<string, unknown>) => Answer>();

  /** Logged in; `verified` within the last minutes. */
  login(change: Partial<Me> = {}, verified = true): Me {
    this.me = { ...me, verifiedUntil: later(verified ? 9 : -1), ...change };
    return this.me;
  }

  /** How to answer a route, e.g. on("POST /session", …). */
  on(route: string, answer: (body: Record<string, unknown>) => Answer): void {
    this.answers.set(route, answer);
  }

  /** The changes asked for, without the reads. */
  get changes(): string[] {
    return this.asked.filter((a) => !a.startsWith("GET "));
  }

  answer(method: string, path: string, body: Record<string, unknown>): Answer {
    const own = this.answers.get(`${method} ${path}`);
    if (own) return own(body);
    if (method !== "GET") throw new Error(`no answer for ${method} ${path}`);
    if(path==="/products") return {body:catalog};
    if (path === "/options") return { body: this.options };
    if (path === "/google/pending") return refuse(404, "NotFound");
    if (this.me === null) return refuse(401, "Unauthorized");
    const lists: Record<string, unknown[]> = {
      "/orders": this.orders,
      "/environments": this.environments,
      "/sessions": this.sessions,
      "/announcements": this.announcements,
      "/activity": this.activity,
      "/software": this.software,
    };
    if (path === "/me") return { body: this.me };
    const first = `/environments/${environment.id}`;
    if (path === `${first}/meridian`) return { body: this.meridian };
    if (path === `${first}/api-keys`) return { body: { items: this.apiKeys } };
    if (path === `${first}/subscriptions`) return this.subscriptions === null ? refuse(503, "Unavailable", { reason: "MeridianUnavailable" }) : { body: { observedAt: new Date().toISOString(), items: this.subscriptions } };
    const items = lists[path];
    if (items === undefined) throw new Error(`no answer for ${method} ${path}`);
    return { body: { items } };
  }
}

export const test = base.extend<{ api: Backend }>({
  api: async ({ page, baseURL }, run) => {
    const origin = new URL(baseURL!).origin;
    const api = new Backend();
    const problems: string[] = [];
    page.on("request", (r) => {
      if (api.leaves !== "" && r.isNavigationRequest() && r.url().startsWith(api.leaves)) return;
      if (!r.url().startsWith(`${origin}/`) && !r.url().startsWith("data:")) problems.push(`asks ${r.url()}`);
    });
    page.on("pageerror", (e) => problems.push(e.message));
    page.on("console", (m) => {
      // The browser writes a line of its own for every refused request.
      if ((m.type() === "error" || m.type() === "warning") && !m.text().startsWith("Failed to load resource")) problems.push(`console: ${m.text()}`);
    });
    await page.route(`${origin}/api/**`, async (route) => {
      const r = route.request();
      if (api.down) return route.abort("connectionrefused");
      const path = new URL(r.url()).pathname.slice(PREFIX.length);
      const sent = r.postData();
      api.asked.push(`${r.method()} ${path}${sent === null ? "" : ` ${sent}`}`);
      if (r.method() !== "GET" && (sent === null || r.headers()["content-type"] !== "application/json")) problems.push(`${r.method()} ${path} without a JSON body`);
      try {
        const { status = 200, body, headers } = api.answer(r.method(), path, sent === null ? {} : (JSON.parse(sent) as Record<string, unknown>));
        await route.fulfill({
          status: body === undefined && status === 200 ? 204 : status,
          headers: { "Cache-Control": "no-store", "Content-Type": "application/json; charset=utf-8", Date: new Date().toUTCString(), ...headers },
          body: body === undefined ? "" : JSON.stringify(body),
        });
      } catch (err) {
        problems.push(String(err));
        await route.abort();
      }
    });
    await run(api);
    // Nothing of the API is for users to read.
    expect(await page.locator("body").textContent()).not.toContain("ENGLISH FOR DEVELOPERS");
    expect(problems).toEqual([]);
  },
});

export { environment, expect };

/** It draws, nothing sticks out sideways, no id is used twice, no style element (11 §4.3). */
export async function looksRight(page: Page): Promise<void> {
  const found = await page.evaluate(() => {
    const ids = [...document.querySelectorAll("[id]")].map((e) => e.id);
    return {
      wide: Math.max(0, document.documentElement.scrollWidth - document.documentElement.clientWidth),
      twice: ids.filter((id, n) => ids.indexOf(id) !== n),
      styles: document.querySelectorAll("style").length,
    };
  });
  expect(found, page.url()).toEqual({ wide: 0, twice: [], styles: 0 });
}
