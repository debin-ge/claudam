// What the callback says after #google= (12 §3.4).

/** One more step is left before the session. */
export const googleSteps = new Set(["terms", "code", "prove"]);

export const googleWords: Record<string, string> = {
  closed: "现在不接受新注册。已经有账号的，用注册时的方式登录。",
  disabled: "这个账号停用了。有疑问请联系我们。",
  inUse: "这个 Google 账号绑不了：它已经绑给别的账号，或者你的账号已经绑了另一个。",
  unverified: "Google 没有给出确认过的邮箱。请用邮箱注册，或者换一个 Google 账号。",
  noMail: "要先发验证码确认邮箱，而现在发不出邮件。过一会儿再试。",
  cancelled: "你在 Google 那边取消了。",
  expired: "这次 Google 登录过期了，请重新开始。",
  failed: "和 Google 对接时出错了，过一会儿再试。",
};
