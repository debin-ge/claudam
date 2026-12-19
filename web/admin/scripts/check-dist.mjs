// Checks the build output (06 M9 "没有外来的东西", 11 §4.2, §4.3):
// index.html and the CSS load nothing from another address, there is no
// inline script or style, and no script registers a Service Worker.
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
  if (name.endsWith(".js") && /serviceWorker\s*\.\s*register/.test(text)) {
    problems.push(`${name}: registers a Service Worker`);
  }
  // The dev server's mode (11 §8.1) and the fixtures never reach a build:
  // the dev banner's "make web-dev", the fixtures' untrusted-text marker.
  if (name.endsWith(".js") && /make web-dev|__pwned/.test(text)) {
    problems.push(`${name}: carries dev-server or fixture code`);
  }
}

if (problems.length > 0) {
  console.error("dist loads something from elsewhere:\n  " + problems.join("\n  "));
  process.exit(1);
}
console.log("dist: nothing from another address");
