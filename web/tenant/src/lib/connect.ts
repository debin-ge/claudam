// The commands that connect to an environment, the same steps as the text
// sent to tenants by hand (09 §9.3).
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
  const key = keyFileName(id);
  const own = access.keySource === "own";
  if (os === "windows")
    return {
      keyFile: own ? null : `$HOME\\.ssh\\${key}`,
      protect: null,
      trust: `Add-Content $HOME\\.ssh\\known_hosts '${access.knownHosts}'`,
      connect: own ? access.login : access.login.replace(/^ssh /, `ssh -i $HOME\\.ssh\\${key} `),
    };
  return {
    keyFile: own ? null : `~/.ssh/${key}`,
    protect: own ? null : `chmod 600 ~/.ssh/${key}`,
    trust: `echo '${access.knownHosts}' >> ~/.ssh/known_hosts`,
    connect: own ? access.login : access.login.replace(/^ssh /, `ssh -i ~/.ssh/${key} `),
  };
}
