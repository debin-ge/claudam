import { expect, test } from "vitest";
import { ApiError } from "../api/client";
import { attempt, explain, waitText } from "./errors";

const refused = (status: number, code: string, about = {}) => new ApiError(status, code, "english", about);

test("the reason first, then the field, then the code", () => {
  expect(explain(refused(409, "Conflict", { reason: "RequestPending" }))).toBe("已经有一份申请在等批准。");
  expect(explain(refused(400, "SchemaInvalidValue", { field: "email" }))).toBe("邮箱写得不对，检查一下。");
  expect(explain(refused(404, "NotFound"))).toBe("这个已经没有了，刷新页面看看。");
  expect(explain(refused(401, "Unauthorized"), { Unauthorized: "邮箱或密码不对。" })).toBe("邮箱或密码不对。");
});

test("what has no words of its own never shows the English message", () => {
  for (const err of [refused(500, "Internal"), refused(502, "HTTP 502"), refused(400, "SomethingNew", { reason: "Unknown", field: "x" }), new TypeError("english")]) {
    expect(explain(err)).not.toMatch(/english/i);
    expect(explain(err)).toMatch(/[。]$/);
  }
});

test("how long to wait", () => {
  expect(waitText(60)).toBe("60 秒");
  expect(waitText(0)).toBe("1 秒");
  expect(waitText(840)).toBe("14 分钟");
  expect(explain(refused(429, "RateLimited", { retryAfter: 30 }))).toBe("太频繁了，30 秒后再试。");
  expect(explain(refused(429, "RateLimited"))).toBe("太频繁了，过一会儿再试。");
});

test("a change that went through says nothing", async () => {
  expect(await attempt(() => Promise.resolve(1))).toBeNull();
  expect(await attempt(() => Promise.reject(refused(0, "Network")))).toBe("连不上服务器。检查一下网络，再试一次。");
});
