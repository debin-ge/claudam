// What the user reads for each state (12 §6). No reason codes here.
import type { Environment, EnvironmentState } from "../api/types";

export type Tone = "success" | "progress" | "warning" | "danger" | "neutral";

const states: Record<EnvironmentState, { text: string; tone: Tone }> = {
  Queued: { text: "等空位", tone: "progress" },
  Preparing: { text: "准备中", tone: "progress" },
  Ready: { text: "可以用", tone: "success" },
  Updating: { text: "更新中", tone: "progress" },
  Problem: { text: "有问题", tone: "danger" },
  Closing: { text: "将删除", tone: "warning" },
  Deleting: { text: "正在删除", tone: "warning" },
};

/** A machine shut down on purpose is "已关机", not "可以用". */
export function stateLabel(env: Pick<Environment, "state" | "power">): { text: string; tone: Tone } {
  if (env.state === "Ready" && env.power === "Stopped") return { text: "已关机", tone: "neutral" };
  return states[env.state];
}

export function sizeText(r: Environment["resources"]): string {
  if (r === null) return "还没定";
  return `${r.cores} 核 · ${r.memoryMiB / 1024} GB 内存 · ${r.diskGiB} GB 磁盘`;
}
