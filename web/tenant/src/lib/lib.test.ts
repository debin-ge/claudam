import { describe, expect, it } from "vitest";
import { commands, type Way } from "./connect";
import { stateLabel } from "./labels";
import { portProblem } from "./ports";

const access: Way = {
  login: "ssh -p 20007 Kp7mN2@192.0.2.10",
  knownHosts: "[192.0.2.10]:20007 ssh-ed25519 AAAAsample",
  keySource: "generated",
};

describe("commands", () => {
  const target = "-o StrictHostKeyChecking=yes -o HostKeyAlias=claudam-kp7mn2 -p 20007 Kp7mN2@192.0.2.10";
  const record = "claudam-kp7mn2 ssh-ed25519 AAAAsample";

  it("protects the saved private key, checks for the alias, then connects in one shell line", () => {
    const mac = commands("mac", "Kp7mN2", access);
    expect(commands("linux", "Kp7mN2", access)).toEqual(mac);
    expect(mac.keyFile).toBe("~/.ssh/claudam-Kp7mN2");
    expect(mac.connect).toBe(
      `chmod 600 ${mac.keyFile} && (ssh-keygen -F claudam-kp7mn2 -f ~/.ssh/known_hosts >/dev/null 2>&1 || ` +
        `printf '\\n%s\\n' '${record}' >> ~/.ssh/known_hosts) && ssh -i ${mac.keyFile} ${target}`,
    );
  });

  it("scopes PowerShell changes and stops on write errors before calling ssh", () => {
    const { keyFile, connect } = commands("windows", "Kp7mN2", access);
    expect(keyFile).toBe("$HOME\\.ssh\\claudam-Kp7mN2");
    expect(connect).toContain("& { $ErrorActionPreference='Stop'");
    expect(connect).toContain("!(ssh-keygen -F claudam-kp7mn2 -f $f)");
    expect(connect).toContain(`Add-Content -LiteralPath $f -Encoding ascii -Value '', '${record}' }; ssh -i "${keyFile}" ${target} }`);
    expect(connect).not.toMatch(/&&|chmod/);
  });

  it.each(["mac", "linux", "windows"] as const)("keeps the alias with the user's own key on %s", (os) => {
    const own = commands(os, "Kp7mN2", { ...access, keySource: "own" });
    expect(own.keyFile).toBeNull();
    expect(own.connect).not.toMatch(/[\r\n]|chmod|ssh -i/);
    expect(own.connect).toContain(os === "windows" ? "CreateDirectory" : "mkdir -p ~/.ssh");
    expect(own.connect).toContain(record);
    expect(own.connect).toContain(`ssh ${target}`);
  });

  it("isolates a new environment reusing the same address and port", () => {
    const next = commands("linux", "aB3xQ9", {
      login: "ssh -p 20007 aB3xQ9@192.0.2.10",
      knownHosts: "[192.0.2.10]:20007 ssh-ed25519 AAAAother",
      keySource: "own",
    });
    expect(next.connect).toContain("ssh-keygen -F claudam-ab3xq9");
    expect(next.connect).toContain("'claudam-ab3xq9 ssh-ed25519 AAAAother'");
    expect(next.connect).toContain("-o HostKeyAlias=claudam-ab3xq9 -p 20007 aB3xQ9@192.0.2.10");
    expect(next.connect).not.toContain("[192.0.2.10]:20007");
  });
});

describe("portProblem", () => {
  it.each([
    ["3000", null],
    [" 65535 ", null],
    ["", "端口号是一个数字"],
    ["80a", "端口号是一个数字"],
    ["80", "端口号要在 1024 到 65535 之间"],
    ["65536", "端口号要在 1024 到 65535 之间"],
    ["7890", "7890 平台自己要用，换一个"],
    ["8080", "8080 已经开着"],
  ])("%j", (text, want) => {
    expect(portProblem(text, [8080])).toBe(want);
  });
});

describe("stateLabel", () => {
  it("says when the machine is off", () => {
    expect(stateLabel({ state: "Ready", power: "Running" }).text).toBe("可以用");
    expect(stateLabel({ state: "Ready", power: "Stopped" }).text).toBe("已关机");
    expect(stateLabel({ state: "Closing", power: "Stopped" }).text).toBe("将删除");
  });
});
