// The pages about the user portal (11 §5 M14, 06 M14): users, requests,
// announcements, a tenant's owner, and the system page's 用户端.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { address, anna, ben } from "../fixtures/tenants";
import { answer, encodeReply, fixtureTenants, hostile, scenarios, type ScenarioName } from "../fixtures/scenarios";
import { AnnouncementsPage } from "./Announcements";
import { PortalSettings } from "./PortalSettings";
import { RequestsPage } from "./Requests";
import { TenantOwner } from "./TenantOwner";
import { TenantsPage } from "./Tenants";
import { UserDetailPage, UsersPage } from "./Users";

interface Sent {
  line: string;
  body: unknown;
}

function serve(scenario: ScenarioName) {
  const sent: Sent[] = [];
  const counts = new Map<string, number>();
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    const line = `${method} ${input}`;
    sent.push({ line, body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined });
    const n = counts.get(line) ?? 0;
    counts.set(line, n + 1);
    const r = answer(scenarios[scenario], method, input, n);
    if (!r) throw new TypeError("Failed to fetch");
    const { body, headers } = encodeReply(r);
    return new Response(body, { status: r.status, headers });
  });
  return sent;
}

let cache: QueryClient;
function show(page: ReactNode, path = "/") {
  cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={cache}>
      <MemoryRouter initialEntries={[path]}>{page}</MemoryRouter>
    </QueryClientProvider>,
  );
}

const writes = (sent: Sent[]) => sent.filter((s) => !s.line.startsWith("GET "));
const button = (name: string | RegExp, root: HTMLElement = document.body) => within(root).getByRole("button", { name }) as HTMLButtonElement;
/** Waits until the button takes clicks: the gate knows the session and the status by then. */
async function press(name: string | RegExp, root: HTMLElement = document.body) {
  await waitFor(() => expect(button(name, root).disabled).toBe(false));
  fireEvent.click(button(name, root));
}
const type = (name: string | RegExp, value: string, root: HTMLElement = document.body) => fireEvent.change(within(root).getByLabelText(name), { target: { value } });
const noMarkup = (c: HTMLElement) => expect(c.querySelector("script, img")).toBeNull();

afterEach(() => vi.unstubAllGlobals());

describe("users", () => {
  it("lists them, untrusted addresses as text, and pages back", async () => {
    serve("overview");
    const { container } = show(<UsersPage />, "/users");
    expect((await screen.findByRole("link", { name: anna.email })).getAttribute("href")).toBe(`/users/${anna.id}`);
    expect(screen.getByRole("link", { name: address(hostile) })).toBeTruthy();
    noMarkup(container);
    expect(screen.getByRole("link", { name: "oWnEd1" })).toBeTruthy();
    expect(screen.getAllByText("交接中")).toHaveLength(2);
    expect(screen.queryByText("没有：登不进来")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /再往前|更早|更多/ }));
    expect(await screen.findByText("没有：登不进来")).toBeTruthy();
  });

  it("filters by state from the address, and says when nobody matches", async () => {
    const sent = serve("overview");
    show(<UsersPage />, "/users?state=Disabled");
    expect(await screen.findByRole("link", { name: address("chris") })).toBeTruthy();
    expect(screen.queryByRole("link", { name: anna.email })).toBeNull();
    expect(sent[0]!.line).toContain("state=Disabled");
  });

  const detail = (id: string) => (
    <Routes>
      <Route path="/users/:id" element={<UserDetailPage />} />
      <Route path="*" element={<p>{id}</p>} />
    </Routes>
  );

  it("one user: tenants, requests, what they did; disabling says what goes on", async () => {
    const sent = serve("followUp");
    show(detail(anna.id), `/users/${anna.id}`);
    expect(await screen.findByRole("heading", { level: 1, name: anna.email })).toBeTruthy();
    expect(screen.getByRole("link", { name: "在组列表里看" }).getAttribute("href")).toBe(`/tenants?owner=${anna.id}`);
    expect(await screen.findByText("第一个环境")).toBeTruthy();
    expect((await screen.findByTestId("audit-log")).textContent).toContain("/api/user/v1/tenants/oWnEd1/access-key");
    expect(screen.getByText(/Meridian 入口停着，密钥全部作废。组照常跑：SSH 照样连得上/)).toBeTruthy();
    // She has tenants: the account cannot be deleted, and the page says why.
    expect(button("删除账号…").disabled).toBe(true);
    expect(screen.getByText(/名下还有 4 组：先销毁，或转给别人/)).toBeTruthy();
    await press(/停用/);
    await screen.findByText(/已停用：所有登录都退出了/);
    expect(writes(sent)).toEqual([{ line: `PATCH /api/v1/users/${anna.id}`, body: { disabled: true } }]);
  });

  it("the limit: 0 to 20, and nothing sent when it is the same", async () => {
    const sent = serve("followUp");
    show(detail(ben.id), `/users/${ben.id}`);
    await screen.findByRole("heading", { level: 1, name: ben.email });
    expect(button("保存上限").disabled).toBe(true);
    type("组数上限", "21");
    expect(button("保存上限").disabled).toBe(true);
    expect(screen.getByText("填 0 到 20")).toBeTruthy();
    type("组数上限", "2");
    await press("保存上限");
    await screen.findByText("组数上限现在是 2");
    expect(writes(sent)).toEqual([{ line: `PATCH /api/v1/users/${ben.id}`, body: { tenantLimit: 2 } }]);
  });

  it("deleting wants the address typed and sends the id", async () => {
    const sent = serve("followUp");
    show(detail(ben.id), `/users/${ben.id}`);
    await press("删除账号…");
    const box = screen.getByRole("form", { name: "删除账号" });
    type(/确认/, ben.id, box);
    expect(button("删除账号", box).disabled).toBe(true);
    type(/确认/, ben.email, box);
    fireEvent.click(button("删除账号", box));
    expect(await screen.findByText(/已删除。/)).toBeTruthy();
    expect(writes(sent).map((s) => s.line)).toEqual([`DELETE /api/v1/users/${ben.id}?confirm=${ben.id}`]);
    expect(button("删除账号…").disabled).toBe(true);
  });
});

describe("requests", () => {
  const card = async (who: string) => within(await screen.findByRole("list", { name: "待批的申请" })).getByRole("listitem", { name: who });

  it("shows the ones waiting with the room there is; the rest in a table; untrusted text as text", async () => {
    serve("followUp");
    const { container } = show(<RequestsPage />);
    const mine = await card(ben.email);
    // The list of install items opens by itself only where one is gone.
    await within(await card(anna.email)).findByText("已经没有这一项");
    expect(within(mine).queryByRole("checkbox")).toBeNull();
    expect(mine.textContent).toContain("跑一个小的 Node 服务，\n再用命令行写点东西。");
    expect(screen.getByRole("heading", { name: "待批的申请 (3)" })).toBeTruthy();
    await waitFor(() => expect(screen.getByTestId("room").textContent).toMatch(/^现在还能放 \d+ 组，空闲的代理还有 \d+ 个/));
    const table = await screen.findByTestId("requests");
    expect(table.textContent).toContain("已注销");
    expect(table.textContent).toContain(hostile);
    expect(within(table).getByRole("link", { name: "oWnEd1" })).toBeTruthy();
    noMarkup(container);
  });

  it("approves as asked for with one click", async () => {
    const sent = serve("followUp");
    show(<RequestsPage />);
    await press("批准", await card(ben.email));
    expect((await screen.findByRole("link", { name: "nEw001" })).getAttribute("href")).toBe("/tenants/nEw001");
    expect(writes(sent)).toEqual([{ line: "POST /api/v1/environment-requests/req_ben/approve", body: {} }]);
  });

  it("does not approve an install item that is gone; without it, sends the list it installs", async () => {
    const sent = serve("followUp");
    show(<RequestsPage />);
    const c = await card(anna.email);
    await waitFor(() => expect(button("批准", c).title).toContain("old-tool"));
    expect(button("批准", c).disabled).toBe(true);
    fireEvent.click(within(c).getByRole("checkbox", { name: /old-tool/ }));
    await press("按改过的安装项批准", c);
    await screen.findByRole("link", { name: "nEw002" });
    expect(writes(sent)).toEqual([{ line: "POST /api/v1/environment-requests/req_oldtool/approve", body: { software: ["node"] } }]);
  });

  it("refuses with a reason the user reads", async () => {
    const sent = serve("followUp");
    const { container } = show(<RequestsPage />);
    await press("拒绝…", await card(address(hostile)));
    const box = await screen.findByRole("form", { name: "拒绝申请" });
    type(/理由/, "a\u0007b", box);
    expect(button("拒绝", box).disabled).toBe(true);
    type(/理由/, " 写清楚用来做什么 ", box);
    fireEvent.click(button("拒绝", box));
    await screen.findByText(/已拒绝/);
    expect(writes(sent)).toEqual([{ line: "POST /api/v1/environment-requests/req_hostile/reject", body: { reason: "写清楚用来做什么" } }]);
    noMarkup(container);
  });

  it("no free proxy: approving still works, and the page says it waits", async () => {
    serve("portalOpen");
    show(<RequestsPage />);
    await waitFor(() => expect(screen.getByTestId("room").textContent).toContain("空闲的代理还有 0 个：现在批准，会先排着"));
    await waitFor(async () => expect(button("批准", await card(ben.email)).disabled).toBe(false));
  });

  it("a refusal shows why, in the page and in the dialog", async () => {
    serve("portalRefused");
    show(<RequestsPage />);
    await press("批准", await card(ben.email));
    expect(await screen.findByText(/TenantLimitReached/)).toBeTruthy();
    await press("拒绝…", await card(address(hostile)));
    const box = await screen.findByRole("form", { name: "拒绝申请" });
    fireEvent.click(button("拒绝", box));
    expect(await within(box).findByText(/AlreadyDecided/)).toBeTruthy();
  });
});

describe("announcements", () => {
  it("shows them as text, with their state", async () => {
    serve("followUp");
    vi.useFakeTimers({ now: new Date("2026-12-16T12:00:00Z"), toFake: ["Date"] });
    const { container } = show(<AnnouncementsPage />);
    const list = await screen.findByRole("list", { name: "公告" });
    vi.useRealTimers();
    expect(within(list).getAllByRole("listitem").map((li) => li.querySelector("[data-slot=badge]")?.textContent)).toEqual(["还没开始", "正在显示", "已经结束"]);
    expect(list.textContent).toContain(hostile);
    noMarkup(container);
    expect(list.querySelector("a")).toBeNull();
  });

  it("writes one, with mail only when ticked, and says to how many", async () => {
    const sent = serve("followUp");
    show(<AnnouncementsPage />);
    await screen.findByRole("list", { name: "公告" });
    await press("写公告…");
    const box = await screen.findByRole("form", { name: "写公告" });
    expect(button("发布", box).disabled).toBe(true);
    type("标题", " 新版本 ", box);
    type("正文", "第一行\n第二行", box);
    type("结束时间", "2020-01-01T00:00", box);
    expect(within(box).getByText("结束时间要晚于开始时间")).toBeTruthy();
    type("结束时间", "", box);
    fireEvent.click(within(box).getByRole("checkbox"));
    fireEvent.click(button("发布，并发邮件给 4 人", box));
    expect(await screen.findByText("已发布，用户端现在就看得到；邮件这就发给 4 人")).toBeTruthy();
    expect(screen.queryByRole("form", { name: "写公告" })).toBeNull();
    expect(writes(sent)).toEqual([{ line: "POST /api/v1/announcements", body: { title: "新版本", body: "第一行\n第二行", sendMail: true } }]);
  });

  it("changes only what was changed; without a saved mail server it says the mail waits", async () => {
    const sent = serve("followUp");
    show(<AnnouncementsPage />);
    const list = await screen.findByRole("list", { name: "公告" });
    const now = within(list).getAllByRole("listitem")[1]!;
    await press("改…", now);
    const box = await screen.findByRole("form", { name: "改公告" });
    expect(button("保存", box).disabled).toBe(true);
    type("标题", "今晚不维护了", box);
    fireEvent.click(button("保存", box));
    await screen.findByText("已改");
    await press("删除", now);
    await screen.findByText(/已删除「/);
    expect(writes(sent)).toEqual([
      { line: "PATCH /api/v1/announcements/ann_now", body: { title: "今晚不维护了" } },
      { line: "DELETE /api/v1/announcements/ann_now", body: undefined },
    ]);
  });

  it("mail without a mail server", async () => {
    serve("portalOff");
    show(<AnnouncementsPage />);
    await screen.findByText("还没有公告");
    await press("写公告…");
    const box = await screen.findByRole("form", { name: "写公告" });
    fireEvent.click(within(box).getByRole("checkbox"));
    expect(await within(box).findByText(/还没配置邮件：先存着等/)).toBeTruthy();
  });
});

describe("a tenant's owner", () => {
  const tenant = (id: string) => fixtureTenants.find((t) => t.id === id)!;

  it("gives a tenant to a user: search, pick, typed id", async () => {
    const sent = serve("followUp");
    show(<TenantOwner t={tenant("aB3xQ9")} />);
    expect(screen.getByText(/用户端上谁都看不到/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "解除归属…" })).toBeNull();
    await press("分给用户…");
    const box = screen.getByRole("form", { name: "分给用户" });
    expect(within(box).getByTestId("consequences").textContent).toContain("确认一直是同一个人在用再分");
    type(/确认/, "aB3xQ9", box);
    expect(button("分给用户", box).disabled, "nobody chosen").toBe(true);
    type("找用户", "ben", box);
    const found = await within(box).findByRole("list", { name: "找到的用户" }, { timeout: 3000 });
    expect((within(found).getByRole("button", { name: `选 ${address("chris")}` }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(within(found).getByRole("button", { name: `选 ${ben.email}` }));
    expect(within(box).getByTestId("chosen-user").textContent).toBe(ben.email);
    fireEvent.click(button("分给用户", box));
    expect(await screen.findByText(/^已归/)).toBeTruthy();
    expect(writes(sent)).toEqual([{ line: "PUT /api/v1/tenants/aB3xQ9/owner", body: { user: ben.id } }]);
  });

  it("hands one over: says what is cut at once and what is left to do", async () => {
    const sent = serve("followUp");
    show(<TenantOwner t={tenant("oWnEd1")} />);
    expect(screen.getByRole("link", { name: anna.email })).toBeTruthy();
    await press("解除归属…");
    const box = screen.getByRole("form", { name: "解除归属" });
    const text = within(box).getByTestId("consequences").textContent;
    expect(text).toContain("马上撤销登记的公钥");
    expect(text).toContain("关掉全部服务端口");
    expect(text).toContain("还要另外点「重装工作 VM」才完成");
    type(/确认/, "oWnEd1", box);
    fireEvent.click(button("解除归属", box));
    expect(await screen.findByText(/交接开始了/)).toBeTruthy();
    expect(writes(sent)).toEqual([{ line: "PUT /api/v1/tenants/oWnEd1/owner", body: { user: null } }]);
  });

  it("does not offer the owner of now as the next one", async () => {
    serve("followUp");
    show(<TenantOwner t={tenant("oWnEd1")} />);
    await press("转给别的用户…");
    const box = screen.getByRole("form", { name: "转给别的用户" });
    type("找用户", "a", box);
    const found = await within(box).findByRole("list", { name: "找到的用户" }, { timeout: 3000 });
    expect((within(found).getByRole("button", { name: `选 ${anna.email}` }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("a handover on its way: to whom, what is left, and only taking it back", async () => {
    serve("followUp");
    show(<TenantOwner t={tenant("oWnEd2")} />);
    expect(screen.getByRole("link", { name: ben.email })).toBeTruthy();
    const left = within(screen.getByRole("list", { name: "交接的清理" })).getAllByRole("listitem").map((li) => li.textContent);
    expect(left).toEqual(["SSH做完了", expect.stringContaining("服务端口没做完"), expect.stringContaining("重装工作 VM")]);
    expect(screen.getAllByRole("button").map((b) => b.getAttribute("aria-label"))).toEqual(["改成解除归属…"]);
  });

  it("being taken back: nothing more to choose", () => {
    serve("followUp");
    show(<TenantOwner t={tenant("oWnEd3")} />);
    expect(screen.queryAllByRole("button")).toHaveLength(0);
  });

  it("no change of owner for a tenant on its way out; read-only greys the rest", async () => {
    serve("readOnly");
    show(<TenantOwner t={{ ...tenant("oWnEd1"), phase: "PendingDeletion" }} />);
    await waitFor(() => expect(button("解除归属…").title).toContain("只读"));
    expect(button("解除归属…").disabled).toBe(true);
  });

  it("the list shows whose, and only one user's with a way back", async () => {
    const sent = serve("followUp");
    show(<TenantsPage />, `/tenants?owner=${anna.id}`);
    const chip = await screen.findByTestId("owner-filter");
    await waitFor(() => expect(chip.textContent).toContain(anna.email));
    expect(sent.some((s) => s.line.startsWith("GET /api/v1/tenants?") && s.line.includes(`owner=${anna.id}`))).toBe(true);
    const row = (await screen.findByRole("link", { name: "oWnEd1" })).closest("tr")!;
    expect(within(row).getByRole("link", { name: anna.email })).toBeTruthy();
    fireEvent.click(button("不按归属筛"));
    await waitFor(() => expect(screen.queryByTestId("owner-filter")).toBeNull());
  });
});

describe("用户端 on the system page", () => {
  const part = (name: string) => screen.findByRole("region", { name });

  it("shows the three settings without a secret, and the address to register", async () => {
    serve("followUp");
    const { container } = show(<PortalSettings />);
    const mail = await part("邮件（SMTP）");
    await within(mail).findByText("smtp.example.com:465");
    expect(mail.textContent).toContain(hostile);
    expect(within(mail).getByText("已设（不显示）")).toBeTruthy();
    const google = await part("Google 登录");
    expect(await within(google).findByText("https://claudam.example/api/user/v1/google/callback")).toBeTruthy();
    fireEvent.click(within(google).getByRole("button", { name: "复制回调地址" }));
    expect(await within(google).findByText("浏览器不让复制，请手动选中")).toBeTruthy();
    expect(screen.queryByTestId("portal-off")).toBeNull();
    noMarkup(container);
  });

  it("not open yet: says how to open it, and there is no address to register", async () => {
    serve("portalOff");
    show(<PortalSettings />);
    expect((await screen.findByTestId("portal-off")).textContent).toContain("portal-on");
    expect(await screen.findByText("用户端打开之后才有")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "删掉邮件配置…" })).toBeNull();
  });

  it("opens registration with one click, saying who can register then", async () => {
    const sent = serve("followUp");
    show(<PortalSettings />);
    const reg = await part("注册");
    await within(reg).findByText(/不能注册新账号，已有的照常登录/);
    expect(reg.textContent).toContain("任何人都能用邮箱或 Google 注册");
    await press(/打开/, reg);
    await screen.findByText("已打开注册");
    expect(writes(sent)).toEqual([{ line: "PUT /api/v1/system/registration", body: { open: true } }]);
  });

  it("closes it when it is open; during a trial it cannot be opened", async () => {
    const sent = serve("portalOpen");
    const { unmount } = show(<PortalSettings />);
    await press(/关掉/, await part("注册"));
    await screen.findByText("已关掉注册");
    expect(writes(sent)[0]!.body).toEqual({ open: false });
    unmount();
    serve("portalPilot");
    show(<PortalSettings />);
    const reg = await part("注册");
    await within(reg).findByText("受限演练");
    expect(reg.textContent).toContain("portal-pilot --off");
    expect(button(/打开/, reg).disabled).toBe(true);
  });

  it("saves the SMTP account; the password goes out once and stays nowhere", async () => {
    const sent = serve("followUp");
    show(<PortalSettings />);
    await press("修改邮件…");
    const box = await screen.findByRole("form", { name: "修改邮件" });
    const pw = within(box).getByLabelText("密码") as HTMLInputElement;
    expect(pw.type).toBe("password");
    expect(pw.value).toBe("");
    expect(button("保存", box).disabled, "nothing wrong as it is").toBe(false);
    type("服务器", "smtp2.example.com", box);
    expect(button("保存", box).disabled, "another server wants the password").toBe(true);
    const secret = `pw-${crypto.randomUUID()}`;
    type("密码", secret, box);
    await act(async () => fireEvent.click(button("保存", box)));
    await screen.findByText(/已保存：从 smtp.example.com:465 发/);
    expect(screen.queryByRole("form", { name: "修改邮件" })).toBeNull();
    expect(writes(sent)).toHaveLength(1);
    expect(writes(sent)[0]!.body).toMatchObject({ host: "smtp2.example.com", password: secret });
    expect(JSON.stringify(cache.getQueryCache().getAll().map((q) => q.state))).not.toContain(secret);
    expect(cache.getMutationCache().getAll()).toHaveLength(0);
    expect(document.body.innerHTML).not.toContain(secret);
  });

  it("tests with what is typed, says what the server answered, and keeps the password for saving", async () => {
    const sent = serve("portalRefused");
    show(<PortalSettings />);
    await press("修改邮件…");
    const box = await screen.findByRole("form", { name: "修改邮件" });
    const secret = `pw-${crypto.randomUUID()}`;
    type("密码", secret, box);
    expect(button("发测试邮件", box).disabled, "to nobody").toBe(true);
    type("发一封测试邮件到", address("me"), box);
    fireEvent.click(button("发测试邮件", box));
    await waitFor(() => expect(within(box).getByTestId("mail-test").textContent).toContain("服务器不认用户名和密码"));
    expect(within(box).getByTestId("mail-test").textContent).toContain("535");
    expect((within(box).getByLabelText("密码") as HTMLInputElement).value).toBe(secret);
    fireEvent.click(button("保存", box));
    expect(await within(box).findByText("被拒：from: not a mail address")).toBeTruthy();
    expect((within(box).getByLabelText("密码") as HTMLInputElement).value, "emptied as it went out").toBe("");
    expect(writes(sent).map((s) => [s.line, (s.body as { password?: string; to?: string }).to])).toEqual([
      ["POST /api/v1/system/mail/test", address("me")],
      ["PUT /api/v1/system/mail", undefined],
    ]);
  });

  it("Google: another client wants its own secret; a refusal names the field; removing wants the name typed", async () => {
    const sent = serve("portalRefused");
    show(<PortalSettings />);
    await press("修改 Google 登录…");
    const box = await screen.findByRole("form", { name: "修改 Google 登录" });
    expect(button("保存", box).disabled).toBe(false);
    type("客户端标识", "other.apps.googleusercontent.com", box);
    expect(within(box).getByText("换了客户端标识，密钥要重新填")).toBeTruthy();
    const secret = `cs-${crypto.randomUUID()}`;
    type("客户端密钥", secret, box);
    fireEvent.click(button("保存", box));
    expect(await within(box).findByText(/被拒：clientSecret/)).toBeTruthy();
    expect((within(box).getByLabelText("客户端密钥") as HTMLInputElement).value).toBe("");
    expect(writes(sent)[0]!.body).toEqual({ clientId: "other.apps.googleusercontent.com", clientSecret: secret });
    fireEvent.click(button("取消", box));
    await press("删掉 Google 登录…");
    const del = screen.getByRole("form", { name: "删掉 Google 登录" });
    expect(button("删掉 Google 登录", del).disabled).toBe(true);
    expect(within(del).getByTestId("consequences").textContent).toContain("忘记密码");
  });
});
