// Install items (M10-07): the scripts, the full items and the list.
import type { SoftwareItem, SoftwareItemFull } from "../api/types";
import { ago, fakeSha, softwareCatalog } from "./build";
import { hostile } from "./common";

const scripts: Record<string, string> = {
  node: [
    "#!/bin/sh",
    "set -eu",
    "# Node.js and npm from the official tarballs, the latest release.",
    "base=https://nodejs.org/dist/latest",
    'file=$(curl -fsSL "$base/SHASUMS256.txt" | grep -o "node-v[0-9.]*-linux-x64.tar.xz" | head -n 1)',
    'curl -fsSLO "$base/$file"',
    'curl -fsSL "$base/SHASUMS256.txt" | grep " $file" | sha256sum -c -',
    'tar -xJf "$file" -C /usr/local --strip-components=1',
    "",
  ].join("\n"),
  meridian: [
    "#!/bin/sh",
    "set -eu",
    "npm install -g @rynfar/meridian @anthropic-ai/claude-code --allow-scripts=@rynfar/meridian,@anthropic-ai/claude-code",
    "",
  ].join("\n"),
  ripgrep: ["#!/bin/sh", "set -eu", "apt-get update", "apt-get install -y ripgrep", ""].join("\n"),
};

function softwareItem(name: string, revision: number, description: string, usedBy: number, updatedAt: string, requires: string[] = []): SoftwareItemFull {
  const script = scripts[name]!;
  return { name, revision, description, requires, ...softwareCatalog[name]!, scriptSha256: fakeSha(name, revision), scriptBytes: script.length, usedBy, updatedAt, script };
}

/** In the install order: node at revision 3; meridian requires it, and its description is untrusted text (11 §4.1); ripgrep goes anywhere. */
export const softwareFull: SoftwareItemFull[] = [
  softwareItem("node", 3, "Node.js 和 npm，官方压缩包的最新版", 3, ago(3 * 60)),
  softwareItem("meridian", 1, `Meridian 和 Claude Code ${hostile}`, 3, ago(2 * 24 * 60), ["node"]),
  softwareItem("ripgrep", 1, "rg 命令", 0, ago(60)),
];
export const withoutScript = (f: SoftwareItemFull): SoftwareItem => ({
  name: f.name,
  revision: f.revision,
  description: f.description,
  requires: f.requires,
  verify: f.verify,
  timeoutSeconds: f.timeoutSeconds,
  scriptSha256: f.scriptSha256,
  scriptBytes: f.scriptBytes,
  usedBy: f.usedBy,
  updatedAt: f.updatedAt,
});
export const softwareList = { items: softwareFull.map(withoutScript) };
/** The answer to the order ripgrep, node, meridian. */
export const orderedSoftware = [2, 0, 1].map((i) => softwareList.items[i]!);
