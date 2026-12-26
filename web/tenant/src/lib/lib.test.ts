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
  it("uses the saved key", () => {
    expect(commands("mac", "Kp7mN2", access)).toEqual({
      keyFile: "~/.ssh/claudam-Kp7mN2",
      protect: "chmod 600 ~/.ssh/claudam-Kp7mN2",
      trust: "echo '[192.0.2.10]:20007 ssh-ed25519 AAAAsample' >> ~/.ssh/known_hosts",
      connect: "ssh -i ~/.ssh/claudam-Kp7mN2 -p 20007 Kp7mN2@192.0.2.10",
    });
    expect(commands("linux", "Kp7mN2", access)).toEqual(commands("mac", "Kp7mN2", access));
    expect(commands("windows", "Kp7mN2", access).connect).toBe("ssh -i $HOME\\.ssh\\claudam-Kp7mN2 -p 20007 Kp7mN2@192.0.2.10");
  });
  it("leaves one's own key to ssh", () => {
    const own = commands("mac", "Kp7mN2", { ...access, keySource: "own" });
    expect(own.keyFile).toBeNull();
    expect(own.protect).toBeNull();
    expect(own.connect).toBe(access.login);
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
