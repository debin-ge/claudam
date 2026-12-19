// Answers /api/ in the browser from src/fixtures/ (11 §8.2): requests
// never reach the web container's forwarding, and there is no control
// plane behind it anyway. Every test also checks the page asked nothing of
// another address and broke no rule of the content security policy.
import { test as base, expect, type Locator, type Page } from "@playwright/test";
import { answer, encodeReply, scenarios, type ScenarioName } from "../src/fixtures/scenarios";
import { NOW } from "../src/fixtures/build";

export const sessionToken = "cls_" + "F".repeat(43);

interface Harness {
  /** Answer /api/ from this scenario; returns the requests seen. */
  use(name: ScenarioName): Promise<string[]>;
  /** Start logged in: the session cookie the page would have written. */
  loggedIn(): Promise<void>;
}

export const test = base.extend<{ api: Harness }>({
  api: async ({ page, context, baseURL }, run) => {
    const origin = new URL(baseURL!).origin;
    const foreign: string[] = [];
    const csp: string[] = [];
    page.on("request", (r) => {
      const u = r.url();
      if (!u.startsWith(origin + "/") && !u.startsWith("data:")) foreign.push(u);
    });
    page.on("console", (m) => {
      if (/Content Security Policy|Refused to/i.test(m.text())) csp.push(m.text());
    });
    await page.clock.setFixedTime(new Date(NOW));

    const seen: string[] = [];
    await run({
      async use(name) {
        const s = scenarios[name];
        const counts = new Map<string, number>();
        await page.route(`${origin}/api/**`, async (route) => {
          const req = route.request();
          const u = new URL(req.url());
          const key = `${req.method()} ${u.pathname}${u.search}`;
          seen.push(key);
          const n = counts.get(key) ?? 0;
          counts.set(key, n + 1);
          const r = answer(s, req.method(), u.pathname + u.search, n);
          if (r === null) return route.abort("connectionrefused");
          const { body, headers } = encodeReply(r);
          await route.fulfill({ status: r.status, headers: { "Cache-Control": "no-store", ...headers }, body: body ?? "" });
        });
        return seen;
      },
      async loggedIn() {
        await context.addCookies([{ name: "claudam_session", value: sessionToken, url: origin, sameSite: "Strict" }]);
      },
    });

    expect(foreign, "requests to other addresses").toEqual([]);
    expect(csp, "content security policy violations").toEqual([]);
  },
});

export { expect };

/**
 * No style elements: style-src 'self' holds (11 §9 item 4). Style
 * attributes set by script (Base UI's positioning) are allowed by the
 * policy; any it refused shows as a violation, which every test checks.
 */
export async function noInlineStyles(page: Page): Promise<void> {
  expect(await page.evaluate(() => document.querySelectorAll("style").length)).toBe(0);
}

/** Picks an option of a shadcn/ui Select (Base UI): open it, click the option. */
export async function pick(combobox: Locator, option: string | RegExp): Promise<void> {
  await combobox.click();
  await combobox.page().getByRole("listbox").getByRole("option", { name: option, exact: typeof option === "string" ? true : undefined }).click();
}
