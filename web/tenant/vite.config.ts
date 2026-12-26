/// <reference types="vitest/config" />
import { defineConfig, type Plugin } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

/**
 * Puts the script and the style into the page, so that the preview is one
 * file that opens with a double click: a browser loads no module from
 * another file:// address. Only for the preview; the real pages keep
 * script-src and style-src 'self' (12 §2.1).
 */
function oneFile(): Plugin {
  return {
    name: "claudam-one-file",
    enforce: "post",
    generateBundle: {
      order: "post",
      handler(_options, bundle) {
        const page = bundle["preview.html"];
        if (page?.type !== "asset") throw new Error("no preview.html in the bundle");
        let html = String(page.source);
        for (const [name, file] of Object.entries(bundle)) {
          if (file.type === "chunk") {
            const code = file.code.replace(/<\/script/gi, "<\\/script");
            html = html.replace(/<script\b[^>]*\ssrc="[^"]*"[^>]*><\/script>/, () => `<script type="module">${code}</script>`);
            delete bundle[name];
          } else if (name.endsWith(".css")) {
            const css = String(file.source);
            html = html.replace(/<link\b[^>]*rel="stylesheet"[^>]*>/, () => `<style>${css}</style>`);
            delete bundle[name];
          }
        }
        if (/<script\b[^>]*\ssrc=|<link\b[^>]*stylesheet/.test(html)) throw new Error("the preview still loads another file");
        delete bundle["preview.html"];
        this.emitFile({ type: "asset", fileName: "index.html", source: html });
      },
    },
  };
}

// `vite build` is the real portal in dist/, for the web image and the release
// package; `vite build --mode preview` the pages with made-up data (12 §8).
export default defineConfig(({ mode }) => {
  const preview = mode === "preview";
  return {
    plugins: [react(), tailwindcss(), ...(preview ? [oneFile()] : [])],
    build: preview
      ? { outDir: "dist-preview", rollupOptions: { input: "preview.html" }, modulePreload: { polyfill: false }, chunkSizeWarningLimit: 2000, sourcemap: false }
      : {
          // Everything is a file under /assets/: no data: URIs for fonts or
          // scripts (11 §4.3), no inline module preload polyfill.
          assetsInlineLimit: 0,
          modulePreload: { polyfill: false },
          sourcemap: false,
        },
    test: {
      environment: "jsdom",
      include: ["src/**/*.test.{ts,tsx}"],
      setupFiles: ["src/test-setup.ts"],
    },
  };
});
