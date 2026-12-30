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
  it("uses the same alias for the host key and login, keeping the case of the user and key file", () => {
    expect(commands("mac", "Kp7mN2", access)).toEqual({
      keyFile: "~/.ssh/claudam-Kp7mN2",
      protect: "chmod 600 ~/.ssh/claudam-Kp7mN2",
      trust: "echo 'claudam-kp7mn2 ssh-ed25519 AAAAsample' >> ~/.ssh/known_hosts",
      connect: "ssh -i ~/.ssh/claudam-Kp7mN2 -o HostKeyAlias=claudam-kp7mn2 -p 20007 Kp7mN2@192.0.2.10",
    });
    expect(commands("linux", "Kp7mN2", access)).toEqual(commands("mac", "Kp7mN2", access));
    expect(commands("windows", "Kp7mN2", access)).toEqual({
      keyFile: "$HOME\\.ssh\\claudam-Kp7mN2",
      protect: null,
      trust: "Add-Content $HOME\\.ssh\\known_hosts 'claudam-kp7mn2 ssh-ed25519 AAAAsample'",
      connect: "ssh -i $HOME\\.ssh\\claudam-Kp7mN2 -o HostKeyAlias=claudam-kp7mn2 -p 20007 Kp7mN2@192.0.2.10",
    });
  });
  it.each(["mac", "linux", "windows"] as const)("keeps the alias with the user's own key on %s", (os) => {
    const own = commands(os, "Kp7mN2", { ...access, keySource: "own" });
    expect(own.keyFile).toBeNull();
    expect(own.protect).toBeNull();
    expect(own.trust).toBe(commands(os, "Kp7mN2", access).trust);
    expect(own.connect).toBe("ssh -o HostKeyAlias=claudam-kp7mn2 -p 20007 Kp7mN2@192.0.2.10");
  });
  it("isolates a new environment reusing the same address and port", () => {
    const first = commands("linux", "Kp7mN2", access);
    const next = commands("linux", "aB3xQ9", {
      login: "ssh -p 20007 aB3xQ9@192.0.2.10",
      knownHosts: "[192.0.2.10]:20007 ssh-ed25519 AAAAother",
      keySource: "own",
    });
    expect(next.trust).toBe("echo 'claudam-ab3xq9 ssh-ed25519 AAAAother' >> ~/.ssh/known_hosts");
    expect(next.connect).toBe("ssh -o HostKeyAlias=claudam-ab3xq9 -p 20007 aB3xQ9@192.0.2.10");
    expect(first.trust).not.toContain("claudam-ab3xq9");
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
