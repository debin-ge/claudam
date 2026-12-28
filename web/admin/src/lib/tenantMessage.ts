// The text sent to a tenant once their access works (09 §9.3), word for
// word. The login is case sensitive and goes out as it is.
import type { TenantServicePort } from "../api/types";

export interface TenantAccessLines {
  knownHosts?: string | null;
  login?: string | null;
  key?: { source?: string } | null;
}

/** The file name a generated login key is saved as (03 §4.6 fileName). */
export const loginKeyFile = (id: string) => `claudam-${id}`;

/** The addresses of the open ports and what the tenant has to know about them (08 rule 5.20). To a tenant the Meridian is the AI service (08 rule 1.29). */
function services(ports: TenantServicePort[]): string[] {
  const open = ports.filter((p) => p.url && !p.held);
  const meridian = open.some((p) => p.meridian);
  const others = open.some((p) => !p.meridian);
  if (open.length === 0) return [];
  return [
    "",
    "Services on your VM can be reached from the internet at:",
    ...open.flatMap((p) => [
      p.meridian ? `   ${p.url}   -> AI service on port ${p.port} of your VM, API key required` : `   ${p.url}   -> port ${p.port} on your VM`,
      ...(p.plainHttp ? [`   ${p.url!.replace(/^https:/, "http:")}   -> port ${p.port} on your VM, unencrypted`] : []),
    ]),
    "",
    ...(others
      ? [
          `- ${meridian ? "The other" : "These"} addresses are open to the whole internet. We do not add any login in`,
          "  front of them: your service must require its own password or key.",
        ]
      : []),
    ...(meridian
      ? [
          "- The AI service is already running on your VM. Log in to your own Claude",
          "  account once, in the VM's terminal: claude auth login",
          "- Its address only takes requests with an API key. Create one on the",
          '  "API 密钥" page of your account.',
        ]
      : []),
    ...(others ? ["- The service must listen on 0.0.0.0, not only on 127.0.0.1."] : []),
    "- Always write https://. Over http:// everything, including keys, is sent",
    "  unencrypted.",
    "- Traffic passes through Cloudflare and is decrypted there.",
    "- A request that sends nothing back for 125 seconds is cut off: use streaming",
    "  for long calls. Uploads are limited to 100 MB per request. Long connections",
    "  may be dropped from time to time, so clients should reconnect.",
    "- If your service sets login cookies, give them names starting with __Host-.",
    "- To open another port or close one, ask us.",
  ];
}

const noTunnels = [
  "",
  "Running tunnels or similar tools on the VM (cloudflared, ngrok, frp, etc.) is",
  "not allowed. If you need a service to be reachable from outside, ask us to",
  "open a port.",
  "",
];

/**
 * The filled text, or null while the access point has not given both
 * lines. With a key the platform generated (08 rule 5.18) and the tenant
 * id, the version that saves the private key and logs in with -i; the
 * private key itself is never in it (it goes separately). With ports open,
 * their addresses follow (09 §9.3); the rule on tunnels always does.
 */
export function tenantMessage(a: TenantAccessLines | null | undefined, id?: string, ports: TenantServicePort[] = []): string | null {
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
      ...services(ports),
      ...noTunnels,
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
    ...services(ports),
    ...noTunnels,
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
