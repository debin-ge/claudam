/// <reference types="vitest/config" />
import { readFileSync } from "node:fs";
import { defineConfig, type Plugin } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

// The version shown in the status bar; the web image and claudam-control are
// built with the same one (09 §10, 11 §2.1).
const version = process.env.CLAUDAM_VERSION ?? "dev";

/** The session token `web/dev.sh` mounts into the dev container (11 §8.1). */
function readDevToken(): string | null {
  const file = process.env.CLAUDAM_DEV_SESSION_FILE ?? "/run/claudam-dev/session";
  try {
    const token = readFileSync(file, "utf8").trim();
    return /^cls_[A-Za-z0-9_-]{43}$/.test(token) ? token : null;
  } catch {
    return null;
  }
}

// The dev server's /api/ forwarding (11 §8.1). Loaded only when serving:
// none of it reaches dist/ (scripts/check-dist.mjs checks).
async function devPlugin(writes: boolean): Promise<Plugin> {
  const { devProxy } = await import("./dev/proxy.ts");
  const proxy = devProxy({
    upstream: process.env.CLAUDAM_DEV_API ?? "claudam-control:7080",
    token: readDevToken(),
    writes,
    // The port published on this computer, not the one in the container.
    host: `dev.localhost:${process.env.CLAUDAM_DEV_PORT ?? "5173"}`,
  });
  return {
    name: "claudam-dev-proxy",
    configureServer(server) {
      // Added before Vite's own middlewares (its host check still runs
      // first): /api/ never reaches the rest. Vite checks no Origin, so
      // devProxy does, and checks Host again.
      server.middlewares.use(proxy);
    },
  };
}

export default defineConfig(async ({ command, mode }) => {
  const dev = command === "serve" && mode !== "test";
  const writes = dev && process.env.CLAUDAM_DEV_WRITES === "1";
  return {
    plugins: [react(), tailwindcss(), ...(dev ? [await devPlugin(writes)] : [])],
    define: {
      __CC_VERSION__: JSON.stringify(version),
      // "read" or "write" in the dev server, null in builds and tests.
      __CC_DEV__: JSON.stringify(dev ? (writes ? "write" : "read") : null),
    },
    build: {
      // Everything is a file under /assets/: no data: URIs for fonts or
      // scripts (11 §4.3), no inline module preload polyfill.
      assetsInlineLimit: 0,
      modulePreload: { polyfill: false },
      sourcemap: false,
    },
    test: {
      environment: "jsdom",
      include: ["src/**/*.test.{ts,tsx}", "dev/**/*.test.ts"],
      setupFiles: ["src/test-setup.ts"],
    },
  };
});
