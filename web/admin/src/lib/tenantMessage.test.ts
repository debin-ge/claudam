import { describe, expect, it } from "vitest";
import { tenantMessage, tenantMessages } from "./tenantMessage";

describe("tenantMessage", () => {
  it("fills 09 §9.3 word for word, the login as it is", () => {
    const text = tenantMessage({ knownHosts: "[192.0.2.10]:20007 ssh-ed25519 AAAAexample", login: "ssh -p 20007 aB3xQ9@192.0.2.10" });
    expect(text).toBe(
      [
        "Your environment is ready.",
        "",
        "1. Add this line to ~/.ssh/known_hosts (it lets ssh verify the server the first time):",
        "   [192.0.2.10]:20007 ssh-ed25519 AAAAexample",
        "",
        "2. Connect with:",
        "   ssh -p 20007 aB3xQ9@192.0.2.10",
        "",
        "You are root on your own VM. This connection gives you a terminal only:",
        "running a remote command, scp/sftp and port forwarding are not available.",
        "Use git or curl inside the VM to fetch files.",
        "",
        "Running tunnels or similar tools on the VM (cloudflared, ngrok, frp, etc.) is",
        "not allowed. If you need a service to be reachable from outside, ask us to",
        "open a port.",
        "",
      ].join("\n"),
    );
  });

  it("with a generated key, saves the private key and logs in with -i, without the key itself (08 rule 5.18)", () => {
    const a = { knownHosts: "[192.0.2.10]:20007 ssh-ed25519 AAAAexample", login: "ssh -p 20007 aB3xQ9@192.0.2.10", key: { source: "generated" } };
    expect(tenantMessage(a, "aB3xQ9")).toBe(
      [
        "Your environment is ready.",
        "",
        "1. Save the private key I sent you separately as ~/.ssh/claudam-aB3xQ9 and run:",
        "   chmod 600 ~/.ssh/claudam-aB3xQ9",
        "",
        "2. Add this line to ~/.ssh/known_hosts (it lets ssh verify the server the first time):",
        "   [192.0.2.10]:20007 ssh-ed25519 AAAAexample",
        "",
        "3. Connect with:",
        "   ssh -i ~/.ssh/claudam-aB3xQ9 -p 20007 aB3xQ9@192.0.2.10",
        "",
        "You are root on your own VM. This connection gives you a terminal only:",
        "running a remote command, scp/sftp and port forwarding are not available.",
        "Use git or curl inside the VM to fetch files.",
        "",
        "Running tunnels or similar tools on the VM (cloudflared, ngrok, frp, etc.) is",
        "not allowed. If you need a service to be reachable from outside, ask us to",
        "open a port.",
        "",
      ].join("\n"),
    );
    // A registered key, or no id: the plain text.
    expect(tenantMessage({ ...a, key: { source: "registered" } }, "aB3xQ9")).not.toContain("-i ");
    expect(tenantMessage(a)).not.toContain("-i ");
  });

  it("with ports open, adds their addresses and what to know about them (09 §9.3)", () => {
    const a = { knownHosts: "[192.0.2.10]:20007 ssh-ed25519 AAAAexample", login: "ssh -p 20007 aB3xQ9@192.0.2.10" };
    const text = tenantMessage(a, "aB3xQ9", [
      { port: 3456, url: "https://ab3xq93456.claudam.example", plainHttp: false },
      { port: 9000, url: "https://ab3xq99000.claudam.example", plainHttp: true },
      { port: 9001, url: "" },
    ])!;
    expect(text).toContain(
      [
        "Use git or curl inside the VM to fetch files.",
        "",
        "Services on your VM can be reached from the internet at:",
        "   https://ab3xq93456.claudam.example   -> port 3456 on your VM",
        "   https://ab3xq99000.claudam.example   -> port 9000 on your VM",
        "   http://ab3xq99000.claudam.example   -> port 9000 on your VM, unencrypted",
        "",
        "- These addresses are open to the whole internet. We do not add any login in",
        "  front of them: your service must require its own password or key.",
        "- The service must listen on 0.0.0.0, not only on 127.0.0.1.",
      ].join("\n"),
    );
    expect(text).toContain("- To open another port or close one, ask us.\n\nRunning tunnels");
    expect(text).not.toContain("9001");
    expect(text.endsWith("open a port.\n")).toBe(true);
    const withMeridian = tenantMessage(a, "aB3xQ9", [
      { port: 3456, url: "https://ab3xq93456.claudam.example", meridian: true },
      { port: 9000, url: "https://ab3xq99000.claudam.example" },
      { port: 9002, url: "https://ab3xq99002.claudam.example", held: true },
    ])!;
    expect(withMeridian).toContain("   https://ab3xq93456.claudam.example   -> AI service on port 3456 of your VM, API key required\n");
    expect(withMeridian).toContain("- The other addresses are open to the whole internet.");
    expect(withMeridian).toContain('claude auth login\n- Its address only takes requests with an API key. Create one on the\n  "API 密钥" page of your account.\n- The service must listen');
    expect(withMeridian).not.toMatch(/meridian/i);
    expect(withMeridian).not.toContain("9002");
    const alone = tenantMessage(a, "aB3xQ9", [{ port: 3456, url: "https://ab3xq93456.claudam.example", meridian: true }]);
    expect(alone).not.toContain("whole internet");
    expect(alone).not.toContain("must listen");
    // None open, or none with an address: nothing about services.
    for (const ports of [[], [{ port: 9001, url: "" }]]) expect(tenantMessage(a, "aB3xQ9", ports)).toBe(tenantMessage(a, "aB3xQ9"));
    expect(tenantMessage(a, "aB3xQ9")).not.toContain("Services on your VM");
  });

  it("has nothing to send without both lines", () => {
    expect(tenantMessage({ knownHosts: "x", login: "" })).toBeNull();
    expect(tenantMessage({ login: "ssh x" })).toBeNull();
    expect(tenantMessage(null)).toBeNull();
  });

  it("puts several under their ids, with why one is missing", () => {
    const out = tenantMessages([
      { tenant: "aB3xQ9", text: "T\n" },
      { tenant: "dG7kLm", text: null, why: "access is Pending" },
    ]);
    expect(out).toBe("===== aB3xQ9 =====\nT\n\n===== dG7kLm =====\n(not ready: access is Pending)\n");
  });
});
