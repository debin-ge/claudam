// The text sent to a tenant once their access works (09 §9.3), word for
// word. The login is case sensitive and goes out as it is.

export interface TenantAccessLines {
  knownHosts?: string | null;
  login?: string | null;
  key?: { source?: string } | null;
}

/** The file name a generated login key is saved as (03 §4.6 fileName). */
export const loginKeyFile = (id: string) => `claudam-${id}`;

/**
 * The filled text, or null while the access point has not given both
 * lines. With a key the platform generated (08 rule 5.18) and the tenant
 * id, the version that saves the private key and logs in with -i; the
 * private key itself is never in it (it goes separately).
 */
export function tenantMessage(a: TenantAccessLines | null | undefined, id?: string): string | null {
  const knownHosts = a?.knownHosts?.trim();
  const login = a?.login?.trim();
  if (!knownHosts || !login) return null;
  if (a?.key?.source === "generated" && id && login.startsWith("ssh ")) {
    const file = `~/.ssh/${loginKeyFile(id)}`;
    return [
      "Your environment is ready.",
      "",
      `1. Save the private key I sent you separately as ${file} and run:`,
      `   chmod 600 ${file}`,
      "",
      "2. Add this line to ~/.ssh/known_hosts (it lets ssh verify the server the first time):",
      `   ${knownHosts}`,
      "",
      "3. Connect with:",
      `   ssh -i ${file} ${login.slice("ssh ".length)}`,
      "",
      "You are root on your own VM. This connection gives you a terminal only:",
      "running a remote command, scp/sftp and port forwarding are not available.",
      "Use git or curl inside the VM to fetch files.",
      "",
    ].join("\n");
  }
  return [
    "Your environment is ready.",
    "",
    "1. Add this line to ~/.ssh/known_hosts (it lets ssh verify the server the first time):",
    `   ${knownHosts}`,
    "",
    "2. Connect with:",
    `   ${login}`,
    "",
    "You are root on your own VM. This connection gives you a terminal only:",
    "running a remote command, scp/sftp and port forwarding are not available.",
    "Use git or curl inside the VM to fetch files.",
    "",
  ].join("\n");
}

/** Several tenants' texts in one file, each under its id. */
export function tenantMessages(items: { tenant: string; text: string | null; why?: string }[]): string {
  return items
    .map(({ tenant, text, why }) => `===== ${tenant} =====\n${text ?? `(not ready: ${why ?? "no login yet"})\n`}`)
    .join("\n");
}

/** Saves text as a file through the browser (no server round trip). */
export function downloadText(name: string, text: string): void {
  const url = URL.createObjectURL(new Blob([text], { type: "text/plain;charset=utf-8" }));
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  document.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}
