// The user portal's SSH commands (12 §8).
import type { Access } from "../api/types";

export type OS = "mac" | "linux" | "windows";

export const systems: { value: OS; label: string; shell: string }[] = [
  { value: "mac", label: "macOS", shell: "「终端」" },
  { value: "linux", label: "Linux", shell: "终端" },
  { value: "windows", label: "Windows", shell: " PowerShell " },
];

/** The official installer; it leaves root's PATH alone, so that is added (07 §2.22). */
export const installClaude = `curl -fsSL https://claude.ai/install.sh | bash && echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.bashrc && . ~/.bashrc`;

export function keyFileName(id: string): string {
  return `claudam-${id}`;
}

export interface Commands {
  /** Where to save the copied private key; null with one's own key. */
  keyFile: string | null;
  /** One paste, both for first use and for subsequent logins. */
  connect: string;
}

/** What the commands are made of; there is none before the delivery. */
export interface Way {
  login: string;
  knownHosts: string;
  keySource: Access["keySource"];
}

export function commands(os: OS, id: string, access: Way): Commands {
  const windows = os === "windows";
  const dir = windows ? "$HOME\\.ssh\\" : "~/.ssh/";
  const keyFile = access.keySource === "own" ? null : dir + keyFileName(id);

  // A port can be reassigned. OpenSSH looks up HostKeyAlias verbatim,
  // without a port. IDs are unique even when folded to lowercase.
  const alias = `claudam-${id.toLowerCase()}`;
  const knownHost = access.knownHosts.replace(/^\S+/, alias);
  const identity = keyFile === null ? "" : windows ? ` -i "${keyFile}"` : ` -i ${keyFile}`;
  const ssh = access.login.replace(/^ssh /, `ssh${identity} -o StrictHostKeyChecking=yes -o HostKeyAlias=${alias} `);

  // Look up the alias (including hashed entries), not the full line. Never
  // append a second key for a known host. Start a fresh line even if the
  // user's last entry has no trailing newline.
  if (windows) {
    // Scope variables and stop on write errors, including on PowerShell 5.1.
    const setup = [
      "$ErrorActionPreference='Stop'",
      '$f="$HOME/.ssh/known_hosts"',
      '[void][IO.Directory]::CreateDirectory("$HOME/.ssh")',
      `if (!(Test-Path -LiteralPath $f) -or !(ssh-keygen -F ${alias} -f $f)) { Add-Content -LiteralPath $f -Encoding ascii -Value '', '${knownHost}' }`,
      ssh,
    ];
    return { keyFile, connect: `& { ${setup.join("; ")} }` };
  }

  const prepare = keyFile === null ? "mkdir -p ~/.ssh" : `chmod 600 ${keyFile}`;
  const lookup = `ssh-keygen -F ${alias} -f ~/.ssh/known_hosts >/dev/null 2>&1`;
  const remember = `printf '\\n%s\\n' '${knownHost}' >> ~/.ssh/known_hosts`;
  return { keyFile, connect: `${prepare} && (${lookup} || ${remember}) && ${ssh}` };
}
