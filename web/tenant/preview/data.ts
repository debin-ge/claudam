// Made-up data for the preview. Addresses are the documentation ranges, and
// nothing here is a real key.
import type {
  Activity,
  Announcement,
  ApiKey,
  Environment,
  Order,
  Catalog,
  Me,
  Meridian,
  Options,
  ServicePort,
  Session,
  SoftwareItem,
  Subscription,
} from "../src/api/types";
import { TERMS_VERSION } from "../src/lib/terms";

export const origin = "https://claudam.example";
export const contact = "support@claudam.example";

export const options: Options = { registrationOpen: true, pilotEnabled: false, emailEnabled: true, googleEnabled: true, termsVersion: TERMS_VERSION, contact };
export const me: Me = {
  id: "usr_1",
  email: "alex@example.com",
  hasPassword: true,
  googleLinked: true,
  termsVersion: TERMS_VERSION,
  tenantLimit: 1,
  verifiedUntil: "2026-12-24T14:12:00Z",
};

export const software: SoftwareItem[] = [
  { name: "nodejs", description: "Node.js 和 npm，最新版" },
  { name: "AI服务", description: "AI服务 和 Claude Code，最新版" },
];

export const environment: Environment = {
  id: "aB3xQ9",
  state: "Ready",
  power: "Running",
  egressIP: "1.2.3.161",
  resources: { cores: 2, memoryMiB: 4096, diskGiB: 40 },
  software: ["nodejs", "AI服务"],
  deliveredAt: "2026-12-24T11:52:00Z",
  canManage: false,
  access: {
    state: "Connectable",
    login: "ssh -p 20007 aB3xQ9@192.0.2.10",
    knownHosts: "[192.0.2.10]:20007 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIsampleSampleSampleSampleSampleSampleSampleSam",
    keyFingerprint: "SHA256:sampleFingerprintSampleFingerprintSample0",
    keySource: "generated",
    privateKeyStored: true,
  },
  services: [
    { port: 4000, protocol: "http", plainHttp: false, note: "网站预览", url: "https://ab3xq94000.claudam.example", live: true },
    { port: 8080, protocol: "http", plainHttp: false, note: "文档预览", url: "https://ab3xq98080.claudam.example", live: true },
  ],
  canOpenPorts: true,
  plainHttpAvailable: true,
  resetsLeft: 2,
};

export const privateKey = "（样子：真的页面上，这里是私钥的全文）";

export const catalog: Catalog = {
  sales: true,
  payments: true,
  test: false,
  simulation: true,
  items: [1, 3].map((months, i) => ({
    id: "prd_" + months,
    version: 1,
    months,
    name: i ? "季度环境" : "月度环境",
    description: "独立 Linux 虚拟机与专属出口 IP",
    amount: i ? 3900 : 1500,
    currency: "USD",
    published: true,
    allowNew: true,
    allowRenew: true,
    position: i,
  })),
};
export const order: Order = {
  id: "ord_1",
  kind: "New",
  product: catalog.items[0]!,
  state: "PendingPayment",
  progress: "Waiting",
  createdAt: "2026-12-24T10:12:00Z",
  expiresAt: "2026-12-24T11:12:00Z",
};

export const announcements: Announcement[] = [
  {
    id: "2",
    title: "12 月 28 日 10:00 维护",
    body: "要更新服务器。每个环境会重启一次，中间有一段时间连不上。请在那之前保存好手头的工作，磁盘上的东西不受影响。",
    publishedAt: "2026-12-23T08:00:00Z",
  },
  { id: "1", title: "用户端上线", body: "登录后可以看自己环境的状态、连接方式和服务网址，也能换登录密钥。", publishedAt: "2026-12-20T08:00:00Z" },
];

export const sessions: Session[] = [
  { id: "s1", client: "Chrome · macOS", address: "198.51.100.20", lastUsedAt: "2026-12-24T14:02:00Z", current: true },
  { id: "s2", client: "Safari · iPhone", address: "203.0.113.20", lastUsedAt: "2026-12-23T12:40:00Z", current: false },
];

export const activity: Activity[] = [
  { id: "5", at: "2026-12-24T14:02:00Z", text: "让 Safari · iPhone 退出", address: "198.51.100.20" },
  { id: "6", at: "2026-12-24T13:40:00Z", text: "看登录私钥", address: "198.51.100.20" },
  { id: "4", at: "2026-12-24T13:15:00Z", text: "改密码", address: "198.51.100.20" },
  { id: "3", at: "2026-12-24T13:14:00Z", text: "用 Google 登录", address: "198.51.100.20" },
  { id: "2", at: "2026-12-24T10:12:00Z", text: "提交订单", address: "198.51.100.20" },
  { id: "1", at: "2026-12-24T10:05:00Z", text: "注册账号", address: "198.51.100.20" },
];

export const secondEnvironment: Environment = {
  ...environment,
  id: "Kp7mN2",
  egressIP: "1.2.3.162",
  power: "Stopped",
  services: [],
  access: { ...environment.access, state: "Unavailable", login: null, knownHosts: null, keySource: null, keyFingerprint: null, privateKeyStored: false },
};

export const maxPlan: Subscription = {
  id: "s1",
  name: "work",
  current: true,
  plan: "Claude Max",
  account: "a***@example.com",
  connected: true,
  fiveHour: { utilization: 0.32, resetsAt: "2026-12-25T05:00:00Z" },
  sevenDay: { utilization: 0.64, resetsAt: "2026-12-29T02:00:00Z" },
};

export const proPlan: Subscription = {
  id: "s2",
  name: "personal",
  current: false,
  plan: "Claude Pro",
  account: "m***@example.org",
  connected: true,
  fiveHour: { utilization: 1, resetsAt: "2026-12-25T04:00:00Z" },
  sevenDay: { utilization: 0, resetsAt: "2026-12-30T04:00:00Z" },
};

export const meridian: Meridian = { state: "Ready", baseUrl: "https://ab3xq93456.claudam.example", maxKeys: 10 };

export const meridianPort: ServicePort = { port: 3456, protocol: "http", plainHttp: false, note: "", url: meridian.baseUrl, live: true, meridian: true };

export const apiKeys: ApiKey[] = [
  { id: "mk_2", name: "项目测试", suffix: "B9F4", createdAt: "2026-12-24T13:00:00Z", rotatedAt: "2026-12-25T01:35:00Z", lastUsedAt: null },
  { id: "mk_1", name: "开发电脑", suffix: "A7D2", createdAt: "2026-12-24T12:20:00Z", rotatedAt: null, lastUsedAt: "2026-12-25T02:10:00Z" },
];
