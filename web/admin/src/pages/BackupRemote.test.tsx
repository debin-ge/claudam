// The system page's 备份上传 (06 M12 rows 备份上传的界面 and 测试连接,
// proposals/backup-remote-ui.md §4, §5): checked on the page before
// anything is sent, refusals under their field, nothing saved or turned off
// until backup-remote is typed, the secret write-only and kept nowhere, the
// test's answers, the reauthentication, and read-only.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { setReauthHandler } from "../api/client";
import { ReauthDialog, createReauthPrompt } from "../components/ReauthDialog";
import { answer, encodeReply, hostile, scenarios, type Reply, type Scenario } from "../fixtures/scenarios";
import { backupRemote } from "../fixtures/system";
import { BackupRemoteSection } from "./BackupRemote";

// AWS's documented example key pair, never in src/fixtures/.
const KEY_ID = "AKIAIOSFODNN7EXAMPLE";
const SECRET = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY";

interface Sent {
  line: string;
  body?: Record<string, unknown>;
}

function serve(s: Scenario, extra: Record<string, Reply | Reply[]> = {}) {
  const sent: Sent[] = [];
  const counts = new Map<string, number>();
  const routes: Scenario = { ...s, routes: { ...s.routes, ...extra } };
  vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    sent.push({ line: `${method} ${input}`, body: typeof init?.body === "string" ? (JSON.parse(init.body) as Record<string, unknown>) : undefined });
    const k = `${method} ${input}`;
    const n = counts.get(k) ?? 0;
    counts.set(k, n + 1);
    const r = answer(routes, method, input, n);
    if (!r) throw new TypeError("Failed to fetch");
    const { body, headers } = encodeReply(r);
    return new Response(body, { status: r.status, headers });
  });
  return sent;
}

function page() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const prompt = createReauthPrompt();
  setReauthHandler(() => prompt.ask());
  render(
    <QueryClientProvider client={qc}>
      <BackupRemoteSection />
      <ReauthDialog prompt={prompt} />
    </QueryClientProvider>,
  );
  return qc;
}

const writes = (sent: Sent[]) => sent.filter((s) => !s.line.startsWith("GET "));
const box = (name: string) => screen.getByRole("form", { name });
const button = (b: HTMLElement, name: string) => within(b).getByRole("button", { name }) as HTMLButtonElement;
const field = (b: HTMLElement, name: string) => within(b).getByLabelText(name) as HTMLInputElement;
const type = (b: HTMLElement, name: string, value: string) => fireEvent.change(field(b, name), { target: { value } });
const confirmField = (b: HTMLElement) => within(b).getByRole("textbox", { name: /确认/ });
/** The help line under a field: the Field the input sits in. */
const under = (b: HTMLElement, name: string) => field(b, name).closest("[data-slot=field]")!.textContent ?? "";

/** Opens 配置… on the unconfigured scenario and fills a good first configuration. */
async function openNew(sent: Sent[]) {
  fireEvent.click(await screen.findByRole("button", { name: "配置…" }));
  const b = box("配置备份上传");
  type(b, "地址", "https://minio.example.com:9000");
  type(b, "存储桶", "claudam-backups");
  type(b, "访问密钥 ID", KEY_ID);
  type(b, "秘密访问密钥", SECRET);
  fireEvent.click(within(b).getByRole("checkbox"));
  expect(writes(sent)).toEqual([]);
  return b;
}

afterEach(() => {
  vi.unstubAllGlobals();
  setReauthHandler(null);
});

describe("BackupRemoteSection", () => {
  it("says when nothing is configured and offers 配置…; the form starts from the defaults with the secret required", async () => {
    serve(scenarios.backupRemoteOff);
    page();
    expect(await screen.findByText("没配置：备份只在宿主机上")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "关掉上传…" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "配置…" }));
    const b = box("配置备份上传");
    expect(field(b, "区域").value).toBe("us-east-1");
    expect(field(b, "前缀").value).toBe("claudam/");
    expect(field(b, "地址").value).toBe("");
    expect(b.textContent).toContain("MinIO 一般要勾");
    const secret = field(b, "秘密访问密钥");
    expect(secret.type).toBe("password");
    expect(secret.getAttribute("autocomplete")).toBe("new-password");
    expect(secret.value).toBe("");
    expect(within(b).queryByRole("button", { name: /显示/ })).toBeNull();

    // Everything but the secret: still not sendable.
    type(b, "地址", "https://minio.example.com:9000");
    type(b, "存储桶", "claudam-backups");
    type(b, "访问密钥 ID", KEY_ID);
    fireEvent.change(confirmField(b), { target: { value: "backup-remote" } });
    expect(b.textContent).toContain("第一次配置要填秘密访问密钥");
    expect(button(b, "保存").disabled).toBe(true);
    expect(button(b, "测试连接").disabled).toBe(true);
  });

  it("checks the fields on the page and sends nothing while one is wrong", async () => {
    const sent = serve(scenarios.backupRemoteOff);
    page();
    const b = await openNew(sent);
    fireEvent.change(confirmField(b), { target: { value: "backup-remote" } });
    for (const bad of ["ftp://minio.example.com", "https://minio.example.com/bucket", "https://minio.example.com?x=1", "https://user@example.com", "minio.example.com", "https:minio.example.com"]) {
      type(b, "地址", bad);
      expect(under(b, "地址"), bad).toContain("要以 https:// 或 http:// 开头");
      expect(button(b, "保存").disabled, bad).toBe(true);
      expect(button(b, "测试连接").disabled, bad).toBe(true);
      fireEvent.submit(b);
    }
    type(b, "地址", "https://minio.example.com:9000/");
    expect(under(b, "地址")).not.toContain("要以 https:// 或 http:// 开头");
    for (const bad of ["claudam", "/claudam/", "a//", "a/../"]) {
      type(b, "前缀", bad);
      expect(under(b, "前缀"), bad).toContain("以 / 结尾的几段");
      expect(button(b, "保存").disabled, bad).toBe(true);
      fireEvent.submit(b);
    }
    type(b, "前缀", "");
    expect(button(b, "保存").disabled).toBe(false);
    type(b, "前缀", "backups/claudam/");
    type(b, "存储桶", "");
    expect(b.textContent).toContain("存储桶要填");
    expect(button(b, "保存").disabled).toBe(true);
    type(b, "存储桶", "claudam-backups");
    type(b, "访问密钥 ID", "");
    expect(b.textContent).toContain("访问密钥 ID 要填");
    expect(button(b, "保存").disabled).toBe(true);
    fireEvent.click(button(b, "测试连接"));
    fireEvent.submit(b);
    expect(writes(sent)).toEqual([]);
  });

  it("takes an http:// address and says what going in the clear means, in the form, the box and the section", async () => {
    const sent = serve(scenarios.backupRemoteOff);
    page();
    const b = await openNew(sent);
    expect(within(b).queryByTestId("plain-http-risk")).toBeNull();
    expect(b.textContent).not.toContain("明文 http：");
    type(b, "地址", "http://minio.example.com:9000");
    expect(under(b, "地址")).not.toContain("要以 https:// 或 http:// 开头");
    expect(within(b).getByTestId("plain-http-risk").textContent).toContain("能改包的中间人可以假装上传成功");
    expect(b.textContent).toContain("秘密访问密钥不上线路");
    fireEvent.change(confirmField(b), { target: { value: "backup-remote" } });
    expect(button(b, "保存").disabled).toBe(false);
    expect(button(b, "测试连接").disabled).toBe(false);
    fireEvent.click(button(b, "测试连接"));
    await waitFor(() => expect(writes(sent).map((w) => w.line)).toEqual(["POST /api/v1/system/backup-remote/test"]));
    expect(writes(sent)[0]!.body).toMatchObject({ endpoint: "http://minio.example.com:9000" });
  });

  it("marks a stored http:// address in the section", async () => {
    serve(scenarios.followUp, { "GET /api/v1/system/backup-remote": { status: 200, body: { ...backupRemote, endpoint: "http://minio.example.com:9000" } } });
    page();
    expect((await screen.findByTestId("plain-http-risk")).textContent).toContain("明文 http");
  });

  it("tests with the values as typed: a refusal says nothing was saved, then ok names the object; the secret stays", async () => {
    const sent = serve(scenarios.backupRemoteOff);
    page();
    const b = await openNew(sent);
    // No typed name needed for a test.
    expect(confirmField(b)).toHaveProperty("value", "");
    fireEvent.click(button(b, "测试连接"));
    const failed = await within(b).findByText(/测试没通过/);
    expect(failed.textContent).toContain("403 AccessDenied");
    expect(failed.textContent).toContain(hostile);
    expect(b.querySelector("script, img")).toBeNull();
    expect(b.textContent).toContain("没保存，可以改了再试");
    expect(field(b, "秘密访问密钥").value).toBe(SECRET);

    fireEvent.click(button(b, "测试连接"));
    const okLine = await within(b).findByText(/连接正常/);
    expect(okLine.textContent).toBe("连接正常：写入并读回了 claudam/claudam-connection-test");
    expect(field(b, "秘密访问密钥").value).toBe(SECRET);
    const tests = writes(sent);
    expect(tests.map((s) => s.line)).toEqual(["POST /api/v1/system/backup-remote/test", "POST /api/v1/system/backup-remote/test"]);
    expect(tests[0]!.body).toEqual({
      endpoint: "https://minio.example.com:9000",
      region: "us-east-1",
      bucket: "claudam-backups",
      prefix: "claudam/",
      pathStyle: true,
      accessKeyId: KEY_ID,
      secretAccessKey: SECRET,
    });
  });

  it("saves only once backup-remote is typed; ReauthRequired asks for the code and sends it again; the secret is emptied and cached nowhere", async () => {
    const sent = serve(scenarios.backupRemoteOff);
    const qc = page();
    const b = await openNew(sent);
    expect(confirmField(b)).toHaveProperty("value", "");
    expect(button(b, "保存").disabled).toBe(true);
    fireEvent.change(confirmField(b), { target: { value: "Backup-Remote" } });
    expect(button(b, "保存").disabled).toBe(true);
    fireEvent.submit(b);
    expect(writes(sent)).toEqual([]);
    fireEvent.change(confirmField(b), { target: { value: "backup-remote" } });
    fireEvent.click(button(b, "保存"));

    // Emptied as soon as it went out.
    expect(field(b, "秘密访问密钥").value).toBe("");
    const reauth = await screen.findByRole("form", { name: "重新验证" });
    fireEvent.change(screen.getByLabelText("一次性码"), { target: { value: "123456" } });
    fireEvent.submit(reauth);

    expect(await screen.findByText("已保存，正在后台上传最新一份")).toBeTruthy();
    expect(screen.queryByRole("form", { name: "配置备份上传" })).toBeNull();
    const w = writes(sent);
    expect(w.map((s) => s.line)).toEqual(["PUT /api/v1/system/backup-remote", "POST /api/v1/session/reauth", "PUT /api/v1/system/backup-remote"]);
    expect(w[0]!.body).toEqual(w[2]!.body);
    expect(w[2]!.body).toMatchObject({ endpoint: "https://minio.example.com:9000", pathStyle: true, secretAccessKey: SECRET });
    // The section is fetched again for 最近一次上传.
    await waitFor(() => expect(sent.filter((s) => s.line === "GET /api/v1/system/backup-remote").length).toBeGreaterThan(1));

    const cached = JSON.stringify([qc.getQueryCache().getAll().map((q) => q.state), qc.getMutationCache().getAll().map((m) => m.state)]);
    expect(cached).not.toContain(SECRET);
    expect(window.location.href).not.toContain(SECRET);
    expect(document.body.innerHTML).not.toContain(SECRET);
  });

  it("changes a stored configuration: the six fields prefilled, the secret not, left out when empty", async () => {
    const sent = serve(scenarios.followUp);
    page();
    fireEvent.click(await screen.findByRole("button", { name: "修改…" }));
    const b = box("修改备份上传");
    expect(field(b, "地址").value).toBe("https://s3.example.com");
    expect(field(b, "区域").value).toBe("us-east-1");
    expect(field(b, "存储桶").value).toBe("claudam-backups");
    expect(field(b, "前缀").value).toBe("claudam/");
    expect(within(b).getByRole("checkbox").getAttribute("aria-checked")).toBe("false");
    expect(field(b, "访问密钥 ID").value).toBe("EXAMPLE-ACCESS-KEY-ID");
    const secret = field(b, "秘密访问密钥");
    expect(secret.value).toBe("");
    expect(secret.placeholder).toBe("留空：沿用原来的");
    type(b, "存储桶", "claudam-backups-2");

    fireEvent.click(button(b, "测试连接"));
    await within(b).findByText(/连接正常/);
    fireEvent.change(confirmField(b), { target: { value: "backup-remote" } });
    fireEvent.click(button(b, "保存"));
    await screen.findByText("已保存，正在后台上传最新一份");
    const w = writes(sent);
    expect(w.map((s) => s.line)).toEqual(["POST /api/v1/system/backup-remote/test", "PUT /api/v1/system/backup-remote"]);
    for (const s of w) {
      expect(s.body).toEqual({
        endpoint: "https://s3.example.com",
        region: "us-east-1",
        bucket: "claudam-backups-2",
        prefix: "claudam/",
        pathStyle: false,
        accessKeyId: "EXAMPLE-ACCESS-KEY-ID",
      });
    }
  });

  it("shows a refusal under the field it names, keeps the dialog, and empties the secret after the failed save", async () => {
    const sent = serve(scenarios.refused);
    page();
    fireEvent.click(await screen.findByRole("button", { name: "修改…" }));
    const b = box("修改备份上传");
    type(b, "存储桶", "Claudam_Backups");
    type(b, "秘密访问密钥", SECRET);
    fireEvent.change(confirmField(b), { target: { value: "backup-remote" } });
    fireEvent.click(button(b, "保存"));
    await waitFor(() => expect(under(b, "存储桶")).toContain("被拒：bucket: Bucket name contains invalid characters（SchemaInvalidValue）"));
    expect(b.textContent).toContain("「存储桶」不对");
    expect(field(b, "秘密访问密钥").value).toBe("");
    // Changing that field takes the refusal away.
    type(b, "存储桶", "claudam-backups");
    expect(under(b, "存储桶")).not.toContain("被拒");
    expect(writes(sent).map((s) => s.line)).toEqual(["PUT /api/v1/system/backup-remote"]);
  });

  it("drops the whole form, the secret with it, when the dialog closes", async () => {
    const sent = serve(scenarios.followUp);
    page();
    fireEvent.click(await screen.findByRole("button", { name: "修改…" }));
    let b = box("修改备份上传");
    type(b, "秘密访问密钥", SECRET);
    type(b, "存储桶", "other-bucket");
    fireEvent.click(button(b, "取消"));
    await waitFor(() => expect(screen.queryByRole("form", { name: "修改备份上传" })).toBeNull());
    expect(document.body.innerHTML).not.toContain(SECRET);
    fireEvent.click(screen.getByRole("button", { name: "修改…" }));
    b = box("修改备份上传");
    expect(field(b, "秘密访问密钥").value).toBe("");
    expect(field(b, "存储桶").value).toBe("claudam-backups");
    expect(writes(sent)).toEqual([]);
  });

  it("turns uploads off only once backup-remote is typed, saying the bucket is left alone", async () => {
    const sent = serve(scenarios.followUp);
    page();
    fireEvent.click(await screen.findByRole("button", { name: "关掉上传…" }));
    const b = box("关掉上传");
    expect(within(b).getByTestId("consequences").textContent).toContain("之后备份只在宿主机上，桶里已有的不动");
    expect(button(b, "关掉上传").disabled).toBe(true);
    fireEvent.change(confirmField(b), { target: { value: "backup" } });
    fireEvent.submit(b);
    expect(writes(sent)).toEqual([]);
    fireEvent.change(confirmField(b), { target: { value: "backup-remote" } });
    fireEvent.click(button(b, "关掉上传"));
    await screen.findByText(/已关掉上传/);
    expect(writes(sent).map((s) => s.line)).toEqual(["DELETE /api/v1/system/backup-remote?confirm=backup-remote"]);
  });

  it("greys every button with the reason while the control plane is read-only", async () => {
    serve(scenarios.readOnly);
    page();
    const change = (await screen.findByRole("button", { name: "修改…" })) as HTMLButtonElement;
    await waitFor(() => expect(change.disabled).toBe(true));
    expect((screen.getByRole("button", { name: "关掉上传…" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByTestId("gate").textContent).toContain("控制面只读");
    expect(change.title).toContain("控制面只读");
  });

  it("greys 配置… for a read session", async () => {
    serve(scenarios.overview, { "GET /api/v1/system/backup-remote": { status: 200, body: null } });
    page();
    const configure = (await screen.findByRole("button", { name: "配置…" })) as HTMLButtonElement;
    await waitFor(() => expect(configure.disabled).toBe(true));
    expect(screen.getByTestId("gate").textContent).toContain("只能看");
  });
});
