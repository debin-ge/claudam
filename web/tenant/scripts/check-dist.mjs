// Checks the build output like the web admin's scripts/check-dist.mjs
// (06 M9 "没有外来的东西", 12 §2.1): index.html and the CSS load nothing from
// another address, there is no inline script or style, no script registers a
// Service Worker, and nothing of the preview or its made-up data is in it.
import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";

const dist = "dist";
const problems = [];
const external = (u) => /^(?:[a-z][a-z0-9+.-]*:)?\/\//i.test(u) && !u.startsWith("data:");

const html = readFileSync(join(dist, "index.html"), "utf8");
for (const [, attr, value] of html.matchAll(/\s(src|href)\s*=\s*["']([^"']*)["']/gi)) {
  if (external(value)) problems.push(`index.html: ${attr}=${value}`);
}
for (const [tag] of html.matchAll(/<script\b[^>]*>/gi)) {
  if (!/\ssrc\s*=/.test(tag)) problems.push(`index.html: inline ${tag}`);
}
if (/<style\b/i.test(html)) problems.push("index.html: inline <style>");
if (/\sstyle\s*=/i.test(html)) problems.push("index.html: style attribute");

const assets = join(dist, "assets");
for (const name of readdirSync(assets)) {
  const text = readFileSync(join(assets, name), "utf8");
  if (name.endsWith(".css")) {
    for (const [, u] of text.matchAll(/url\(\s*["']?([^"')]*)/gi)) {
      if (external(u)) problems.push(`${name}: url(${u})`);
    }
    for (const [imp] of text.matchAll(/@import\s+[^;]*/gi)) problems.push(`${name}: ${imp}`);
  }
  if (name.endsWith(".js") && /serviceWorker\s*\.\s*register/.test(text)) problems.push(`${name}: registers a Service Worker`);
  if (name.endsWith(".js") && /样子预览|DEMO-ONLY|data-scenes/.test(text)) problems.push(`${name}: carries the preview`);
}

if (problems.length > 0) {
  console.error("dist is not what it should be:\n  " + problems.join("\n  "));
  process.exit(1);
}
console.log("dist: nothing from another address, nothing of the preview");
