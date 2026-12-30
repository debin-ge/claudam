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
  /** Keeps the key file to oneself; ssh insists on it except on Windows. */
  protect: string | null;
  trust: string;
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
  const identity = keyFile === null ? "" : ` -i ${keyFile}`;
  return {
    keyFile,
    protect: windows || keyFile === null ? null : `chmod 600 ${keyFile}`,
    trust: windows ? `Add-Content ${dir}known_hosts '${knownHost}'` : `echo '${knownHost}' >> ${dir}known_hosts`,
    connect: access.login.replace(/^ssh /, `ssh${identity} -o HostKeyAlias=${alias} `),
  };
}
