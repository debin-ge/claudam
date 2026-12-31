// Chinese explanations shown next to the codes of 02 (11 §5 item 5). The
// codes themselves always show in English so they can be searched in the
// docs; a code not in these tables shows as it is, with no explanation.
// Which codes exist comes from GET /api/v1/meta, not from here: a test
// checks that every code in meta.json has an entry.
import type { ErrorCode } from "../api/types";

/** Phases of every kind, agent and control plane (02 §7, 10.4; 01 §5.6). */
export const phaseLabels: Record<string, string> = {
  // agent phases
  Pending: "依赖还没就绪",
  Provisioning: "正在开通",
  Ready: "正常",
  Degraded: "有健康检查不过",
  Updating: "正在按新版本改",
  Blocked: "被挡住，要处理",
  Failed: "用完重试次数",
  Deleting: "正在删除",
  Deleted: "已删除",
  // control-plane tenant phases
  Requested: "已申请，还没调度",
  Scheduled: "已选好宿主机",
  Unschedulable: "调度不上",
  Declared: "已下发，agent 还没报状态",
  Converging: "正在收敛",
  ProxySwapping: "正在换代理",
  PendingDeletion: "等删除",
  Purged: "已清除",
  // HostConfig
  Maintenance: "维护中",
  Paused: "暂停开关生效",
  Registered: "已登记，还没装 agent",
  Enrolling: "正在装 agent",
  EnrollFailed: "装 agent 失败",
  // Template
  Downloading: "正在下载镜像",
  Building: "正在建构建用的 VM",
  Installing: "正在安装",
  Sealing: "正在转成模板",
  Retired: "已退役",
};

/** Condition types (02 §7.1 to 7.3, 10.4). */
export const conditionLabels: Record<string, string> = {
  // HostConfig
  SSHHardened: "SSH 加固",
  KernelConfigured: "内核参数",
  ServicesConfigured: "系统服务",
  LocalStorageReady: "本地存储",
  DataDiskReady: "数据盘",
  FirewallConfirmed: "防火墙已确认",
  SDNReady: "SDN",
  PoolsReady: "资源池",
  ObjectsMigrated: "PVE 对象迁到新名字",
  PVEHealthy: "PVE 正常",
  FirewallEnforced: "防火墙在生效",
  HostSettingsInSync: "宿主机设置没被改",
  TimeSynced: "时间同步",
  DisksHealthy: "磁盘健康",
  StorageSpaceOK: "存储空间够",
  CertificateValid: "证书有效",
  RootLoginProtected: "root 登录有第二因子",
  NoOrphans: "没有孤儿对象",
  PVEVersionSupported: "PVE 版本在测试范围",
  // Tenant
  Admitted: "准入",
  NetworkReady: "网络",
  GatewayCreated: "建网关 VM",
  GatewayFirewalled: "网关防火墙",
  GatewayConfigured: "配置网关",
  ProxyVerified: "验代理",
  WorkCreated: "建工作 VM",
  WorkBooted: "工作 VM 开机",
  WorkVerified: "验工作 VM 出口",
  WorkSoftwareInstalled: "装环境",
  GatewayRunning: "网关在运行",
  GatewayHealthy: "网关正常",
  ProxyHealthy: "代理正常",
  WorkPower: "工作 VM 电源",
  ConfigInSync: "配置没被改",
  // Template
  ImageDownloaded: "下载镜像",
  BuildVMCreated: "建构建用的 VM",
  Installed: "安装",
  Sealed: "转成模板",
  // AccessPoint
  AccessPointCreated: "建接入点 VM",
  AccessPointFirewalled: "接入点防火墙",
  AccessPointConfigured: "配置接入点",
  AccessPointForwarded: "端口转发",
  AccessPointRunning: "接入点在运行",
  AccessPointHealthy: "接入点正常",
  PortForwardInSync: "端口转发没被改",
  SSHReachable: "SSH 连得上",
  AccountsInSync: "账号已写入",
};

/** Reasons: conditions, blocked, failed, control-plane phase reasons, access. */
export const reasonLabels: Record<string, string> = {
  // fixed
  Done: "做完了",
  Healthy: "正常",
  NotEvaluated: "还没轮到",
  InProgress: "进行中",
  // generic step reasons
  RetryBudgetExhausted: "用完重试次数",
  Paused: "暂停开关生效",
  WaitingForHost: "等宿主机配置就绪",
  // HostConfig
  NoAuthorizedKey: "没有登记的公钥",
  DropInNotIncluded: "sshd 没读到我们的配置片段",
  SyntaxCheckFailed: "sshd 配置语法检查不过",
  PasswordStillAccepted: "还能用密码登录",
  PasswordAuthAllowed: "sshd 允许密码登录",
  SMTControlUnavailable: "关不了超线程",
  SysctlFailed: "内核参数写不进去",
  StorageMissing: "存储不在",
  DiskNotFound: "找不到数据盘",
  DiskSizeMismatch: "数据盘大小对不上",
  DiskNotBlank: "数据盘不是空的",
  DiskIsSystemDisk: "指定的是系统盘",
  WrongDeviceMounted: "挂上的不是指定的盘",
  NotApplied: "还没发起防火墙事务",
  TransactionPending: "防火墙事务等确认",
  Reverted: "防火墙事务被回退",
  Drifted: "防火墙规则被改",
  Disabled: "防火墙关着",
  PendingNetworkChanges: "有待应用的网络改动",
  ForeignPendingSDNChanges: "有别人待应用的 SDN 改动",
  ApplyFailed: "应用失败",
  BridgeMissing: "网桥不在",
  BridgeNotRemoved: "删掉的网桥还留在内核里，上面挂着网卡",
  UplinkChanged: "vmbr0 的地址或默认路由变了",
  LegacyZoneUnsupported: "旧的 SDN 区域有迁不了的设置",
  LegacyPoolNotEmpty: "旧资源池里还有 VM 以外的东西",
  APIUnreachable: "PVE 接口连不上",
  ConfigFSReadOnly: "PVE 配置文件系统只读",
  FirewallServiceDown: "防火墙服务没在跑",
  TokenInvalid: "PVE 令牌无效",
  DisabledExternally: "防火墙被别人关掉",
  Flapping: "反复被改，已停止自动纠正",
  SMTEnabled: "超线程开着",
  PasswordAuthEnabled: "密码登录开着",
  RpcbindRunning: "rpcbind 在跑",
  SysctlDrifted: "内核参数被改",
  NotSynchronized: "时间没同步",
  WearHigh: "磨损高",
  SmartFailing: "SMART 报故障",
  Unreadable: "读不到磁盘信息",
  LowSpace: "空间不足",
  ExpiringSoon: "快到期",
  Expired: "已过期",
  NoSecondFactor: "root 登录没有第二因子",
  OrphansFound: "发现孤儿对象",
  Untested: "版本不在测试范围",
  // Tenant
  InsufficientCPU: "CPU 不够",
  InsufficientMemory: "内存不够",
  InsufficientDisk: "磁盘不够",
  OwnershipConflict: "VM 号被别的东西占着",
  TemplateNotReady: "模板没就绪",
  CloneFailed: "克隆失败",
  Rebuilding: "正在重建",
  WaitingForSecret: "等密钥下发",
  GuestAgentTimeout: "Guest Agent 超时",
  ApplyRejected: "配置被拒",
  ServiceFailed: "服务起不来",
  LocalFault: "本机故障",
  HostNetworkFault: "宿主机网络故障",
  Inconclusive: "测不出结论",
  ProxyUnreachable: "代理连不上",
  RoundReset: "新一轮",
  ProxyAuthFailed: "代理认证失败",
  ProxyNoUDP: "代理不支持 UDP",
  ProxyDNSFailed: "经代理解析域名失败",
  EgressDuplicate: "出口 IP 和别的组重复",
  StartFailed: "开机失败",
  ProbeFailed: "探测不过",
  ProbeTimeout: "探测超时",
  EgressMismatch: "出口 IP 对不上",
  InstallTimeout: "安装超时",
  PostInstallCheckFailed: "装完后的核对不过",
  Stopped: "停着",
  Missing: "不在",
  ServiceDown: "服务没在跑",
  ConfigDrifted: "配置被改",
  FilesModified: "文件被改",
  ShouldBeRunning: "应该开着",
  ShouldBeStopped: "应该关着",
  SizesChanged: "规格被改",
  FirewallRulesChanged: "防火墙规则被改",
  DiskLimitsDiffer: "磁盘限速被改",
  MarkerMissing: "标记不在",
  // blocked and failed
  ProxyCheckFailed: "代理验收不过",
  InsufficientCapacity: "容量不够",
  DeleteQuotaExceeded: "超过删除额度",
  NICsAttached: "还有网卡接在这一组的 VNet 上",
  DeleteFailed: "删除失败",
  // Template
  ChecksumMismatch: "校验和对不上",
  DownloadFailed: "下载失败",
  ImportFailed: "导入失败",
  InstallFailed: "安装失败",
  ArtifactChecksumMismatch: "程序包校验和对不上",
  SelfTestFailed: "自检不过",
  ConvertFailed: "转成模板失败",
  RecipeRetired: "配方已退役，不再建",
  // AccessPoint
  ForwardingDisabled: "转发开关没开",
  Modified: "被改",
  Unreachable: "连不上",
  HostKeyMismatch: "主机公钥不是这一组的",
  // control-plane tenant reasons (01 §5.6)
  NoSchedulableHost: "没有能调度的宿主机",
  NoFreeProxy: "没有空闲代理",
  ProxySwapLimit: "换代理次数用完",
  ProxySwapSuspended: "这台宿主机的换代理已熔断",
  WaitingForDelete: "等删除",
  ImportedByTakeover: "接管时导入",
  SoftwareInvalid: "请检查安装项的大小和次序。自动开放 Meridian 端口需要原版受管脚本和验证命令",
  RequiredByOthers: "别的安装项要先装它",
  // access (03 §4.6)
  PendingDeletion: "等删除",
  Deleting: "正在删除",
  NotDelivered: "还没交付",
  WaitingForHostKey: "等工作 VM 的主机公钥",
  NoPlatformKey: "接入点还没有平台公钥",
  AgentTooOld: "agent 太旧",
  // the user portal (03 §4.13)
  AlreadyDecided: "状态已改变，请刷新",
  OrderHeld: "付款还没核对一致，或有退款、争议没处理完，不能解除",
  AdjustmentPending: "退款或争议还没有结果，等支付渠道处理完",
  CheckoutOpen: "收银台可能还能付款，等它关闭或下单满 24 小时",
  NothingToSettle: "这笔订单没有要结案的异常，请刷新",
  UnknownSession: "支付渠道查不到这笔订单的收银台，请在渠道核实后人工结案",
  PaymentUnavailable: "连不上支付渠道，稍后自动再试",
  OperatorStopped: "管理员停了机，先在组详情解除停机限制",
  OwnerChanged: "环境已经不归下单的用户",
  EnvironmentClosing: "环境正在删除或还没调度",
  Internal: "控制面内部错误，看控制面日志",
  RecoveryActive: "接管保护中，先核对订单再结束保护",
  KeyRejected: "Stripe 不认这个接口密钥",
  PermissionDenied: "接口密钥缺权限",
  OtherAccount: "这个密钥看不到未结的订单，不是同一个 Stripe 账户",
  ProviderInUse: "正在用这一套收款，先关掉收款或换另一套",
  OrdersOpen: "还有订单没结，要靠这一套密钥核对",
  WebhookMissing: "先填正式环境的通知签名密钥",
  UserDisabled: "这位用户停用了",
  TenantLimitReached: "这位用户的组数到了上限",
  OwnsTenants: "名下还有组、没完成的交接或未完成的订单",
  OwnershipPending: "这一组正在交接",
  NotAvailable: "现在不能用",
  // work VM services (02 §7.4)
  ServicesDisabled: "服务端口的功能没打开",
  GatewayTemplateTooOld: "网关的模板太旧",
  ServicePortsFull: "端口已经开满，安装项还要一个：先关掉一个",
  PlainHttpUnavailable: "宿主机没放行 80",
  MeridianPort: "Meridian 端口受保护。同一台工作 VM 只能重开原受管端口，不能改成普通端口、移除或替换受管安装项",
  NoMeridianPort: "这一组没有标成 Meridian 的端口",
};

/** States that are not phases: proxies, access, firewall, actions, checks. */
/** Template roles (02 §5). */
export const roleLabels: Record<string, string> = { Gateway: "网关", Work: "工作 VM", Access: "接入点" };

export const stateLabels: Record<string, string> = {
  // proxies (05)
  Free: "空闲",
  Assigned: "已分配",
  Used: "本轮已用",
  Bad: "坏的",
  Suspect: "可疑",
  Duplicate: "出口重复",
  Disabled: "停用",
  // access (03 §4.6)
  Active: "生效",
  Pending: "待生效",
  Failed: "失败",
  Inactive: "未生效",
  NoKey: "没登记公钥",
  NoAccessPoint: "没有接入点",
  // external checks
  Pass: "通过",
  Unreachable: "连不上",
  HostKeyMismatch: "主机公钥对不上",
  Inconclusive: "测不出结论",
  // connection
  Online: "在线",
  Stale: "一阵没联系",
  Offline: "离线",
  // firewall
  Armed: "已布置",
  PendingConfirm: "等确认",
  Confirmed: "已确认",
  Drifted: "被改",
  Reverted: "已回退",
  Aborted: "已放弃",
  // actions (02 §6.2)
  Accepted: "已接受",
  Running: "在跑",
  Succeeded: "成功",
  Rejected: "被拒",
  Expired: "过期",
  Lost: "丢了",
  // templates
  Present: "在",
  Absent: "删掉",
};

/** Event codes (02 §8). */
/** Why the deletion of expired tenants turned itself off (14 §3). */
export const cleanupOffLabels: Record<string, string> = {
  ScanGap: "到期扫描中断超过十分钟",
  ClockBack: "系统时钟往回跳了",
  BulkExpiry: "同一台宿主机上要销毁的环境太多",
};

/** Why the payment provider did not answer (02 §7.4). */
export const paymentFaultLabels: Record<string, string> = {
  Unreachable: "连不上 Stripe",
  KeyRejected: "Stripe 不认接口密钥",
  PermissionDenied: "接口密钥缺权限",
  RateLimited: "请求太频繁",
  ProviderError: "Stripe 自己出错",
  RequestRefused: "Stripe 拒绝了请求",
  SessionNotFound: "Stripe 没有这个收银台",
  UntrustedAddress: "收银台地址不是 Stripe 的",
};

export const eventLabels: Record<string, string> = {
  HOST_STEP_DONE: "宿主机配置的一段做完",
  HOST_STEP_FAILED: "宿主机配置的一段失败",
  HOST_DRIFT_CORRECTED: "纠正了一项宿主机设置",
  HOST_FIREWALL_TX_STARTED: "防火墙事务开始",
  HOST_FIREWALL_CONFIRMED: "防火墙事务已确认",
  HOST_FIREWALL_REVERTED: "防火墙事务被回退",
  HOST_FIREWALL_DISABLED_EXTERNALLY: "防火墙被关掉",
  HOST_FIREWALL_REENABLED: "防火墙已重新启用",
  HOST_FIREWALL_DRIFTED: "防火墙规则被改",
  HOST_PVE_UNREACHABLE: "本机 PVE 接口连不上",
  HOST_PVE_RECOVERED: "本机 PVE 接口恢复",
  HOST_REBOOTED: "宿主机已重启",
  HOST_PACKAGES_UPGRADED: "宿主机软件包已升级",
  HOST_PVE_VERSION_UNTESTED: "PVE 版本不在测试范围",
  HOST_ROOT_NO_SECOND_FACTOR: "root 登录没有第二因子",
  HOST_DISK_WEAR_HIGH: "磁盘磨损高",
  HOST_STORAGE_LOW: "存储空间不足",
  HOST_TIME_UNSYNCED: "时间没同步",
  HOST_CERT_EXPIRING: "证书快到期",
  HOST_PENDING_NETWORK_CHANGES: "应用 SDN 前发现待应用的网络改动",
  HOST_UPLINK_CHANGED: "vmbr0 的地址或默认路由变了，agent 停止改动",
  HOST_PAUSED: "暂停开关生效",
  HOST_RESUMED: "暂停开关解除",
  TEMPLATE_READY: "模板就绪",
  TEMPLATE_FAILED: "模板失败",
  TENANT_STEP_DONE: "一组的一步做完",
  TENANT_STEP_FAILED: "一组进入 Failed",
  TENANT_READY: "一组就绪",
  TENANT_DELETED: "一组已删除",
  TENANT_BLOCKED: "一组被挡住",
  TENANT_PROXY_CHECK_FAILED: "代理验收不过",
  TENANT_PROXY_UNHEALTHY: "代理巡检不过",
  TENANT_PROXY_RECOVERED: "代理恢复",
  TENANT_GATEWAY_RESTARTED: "网关 VM 停了，已启动",
  TENANT_GATEWAY_RECREATED: "网关 VM 已重建",
  TENANT_GATEWAY_RECONFIGURED: "网关已重新配置",
  TENANT_WORK_MISSING: "工作 VM 不在",
  TENANT_GATEWAY_DIRECT_NOT_BLOCKED: "网关不经代理也能直连外网",
  TENANT_CONFIG_DRIFT: "一组的配置被改",
  TENANT_VM_BUSY: "在等别人的任务或锁满 5 分钟",
  TENANT_VM_BUSY_CLEARED: "不再等别人的任务",
  ACCESS_POINT_READY: "接入点就绪",
  ACCESS_POINT_FAILED: "接入点用完重试次数",
  ACCESS_POINT_RESTARTED: "接入点 VM 停了，已启动",
  ACCESS_POINT_RECREATED: "接入点 VM 已重建",
  ACCESS_POINT_RECONFIGURED: "接入点已重新配置",
  ACCESS_FORWARD_RESTORED: "接入点的端口转发已写回",
  ACCESS_UNREACHABLE: "从宿主机连不上接入点上的组",
  ACCESS_REACHABLE: "从宿主机连得上接入点上的组",
  ACCESS_ACCOUNT_APPLIED: "接入点账号已写入",
  ACCESS_ACCOUNT_REMOVED: "接入点账号已撤掉",
  ACCESS_RELAY_CHECK_FAILED: "账号的中转核对不过",
  DRIFT_FLAPPING: "反复被改，停止自动纠正",
  DRIFT_FLAPPING_CLEARED: "不再反复被改",
  ORPHAN_VM_FOUND: "发现孤儿 VM",
  ORPHAN_VNET_FOUND: "发现孤儿 VNet",
  DELETE_QUOTA_EXCEEDED: "超过删除额度",
  DELETE_QUOTA_GRANTED: "放行了超额的删除",
  ACTION_ACCEPTED: "动作已接受",
  ACTION_SUCCEEDED: "动作成功",
  ACTION_FAILED: "动作失败",
  ACTION_REJECTED: "动作被拒",
  ACTION_EXPIRED: "动作过期",
  AGENT_STARTED: "agent 启动",
  AGENT_UPGRADE_STAGED: "agent 新版本已就位",
  AGENT_UPGRADE_CONFIRMED: "agent 升级已确认",
  AGENT_UPGRADE_ROLLED_BACK: "agent 升级已回滚",
  AGENT_STORE_CREATED: "agent 的本地库是新建的",
  CONTROLLER_STALE_REJECTED: "拒绝了代际号过低的控制面",
  CONTROLLER_UNKNOWN_REJECTED: "拒绝了没登记的控制面",
  CONTROLLER_TAKEOVER: "接管",
  RESOURCE_REJECTED: "下发被拒",
  INVARIANT_VIOLATION: "有声明或动作违反底线",
  CP_HOST_OFFLINE: "宿主机离线",
  CP_HOST_ONLINE: "宿主机在线",
  CP_RECONCILE_CONFLICT: "对账冲突",
  CP_PROXY_MARKED_BAD: "代理标为坏的",
  CP_PROXY_SWAP_SUSPENDED: "换代理熔断",
  CP_TENANT_UNSCHEDULABLE: "一组调度不上",
  CP_TENANT_SOFTWARE_SKIPPED: "调度时跳过了已删的安装项",
  CP_BACKUP_DONE: "备份完成",
  CP_BACKUP_FAILED: "备份失败",
  CP_BACKUP_UPLOADED: "备份已上传",
  CP_BACKUP_UPLOAD_FAILED: "备份上传失败",
  CP_EPOCH_MISMATCH: "代际号对不上",
  CP_AGENT_STORE_CHANGED: "agent 的库标识变了",
  CP_CERT_RENEWED: "证书已续期",
  CP_HOST_ENROLLED: "宿主机已装好 agent",
  CP_HOST_ENROLL_FAILED: "宿主机装 agent 失败",
  CP_AGENT_REINSTALLED: "agent 已重装",
  CP_HOST_LAYOUT_MIGRATED: "宿主机已迁到新布局",
  CP_HOST_LAYOUT_MIGRATION_FAILED: "宿主机布局迁移失败",
  CP_FIREWALL_VERIFY_FAILED: "防火墙事务的外部验证不过",
  CP_FIREWALL_GAVE_UP: "防火墙事务再试也没成，等你处理",
  CP_TAKEOVER_DONE: "接管做完",
  CP_HOST_TAKEN_OVER: "宿主机补做完接管",
  CP_AGENT_UPGRADED: "agent 升级成功",
  CP_AGENT_UPGRADE_FAILED: "agent 升级失败",
  CP_PROBE_TRIAL_DONE: "预检试写跑完",
  CP_PROBE_TRIAL_FAILED: "预检试写失败",
  CP_ACCESS_UNREACHABLE: "从外面连不上接入点上的组",
  CP_ACCESS_REACHABLE: "从外面连得上接入点上的组",
  CP_LOGIN_FAILED: "管理界面登录连续失败，限速生效",
  CP_LOGIN_PAUSED: "登录失败太多，全部暂停 15 分钟",
  CP_LOGIN_OTP_CHANGED: "登录要不要一次性码改了",
  CP_ENVIRONMENT_REQUESTED: "有用户申请环境",
  CP_MAIL_FAILED: "给用户的邮件发不出去",
  CP_MAIL_LIMIT_REACHED: "当天发给用户的邮件到了上限",
  CP_CLEANUP_DISARMED: "到期自动销毁自己关掉了",
  CP_PAYMENT_UNMATCHED: "有一笔付款对不上任何订单",
  CP_FIREWALL_CONFIRMED_LOCALLY: "防火墙事务只在本机确认，没从外面验证",
};

/** The error codes of 02 §7.4; the type makes the table whole. */
export const errorLabels: Record<ErrorCode, string> = {
  ReadOnly: "控制面只读，改动都不收",
  HostWriteBlocked: "这台宿主机现在不接受改动",
  IdempotencyKeyReused: "同一个幂等键带了不同的内容",
  Unauthorized: "会话不在了",
  Forbidden: "没有权限",
  NotFound: "没有这个对象",
  ConfirmationRequired: "要确认",
  Conflict: "和现在的状态冲突",
  Internal: "控制面内部出错",
  SchemaUnknownField: "有不认识的字段",
  SchemaMissingField: "缺字段",
  SchemaInvalidValue: "值不对",
  ImmutableFieldChanged: "改了不能改的字段",
  InvariantViolation: "违反底线",
  UniquenessConflict: "重复了",
  ActionNotAllowed: "现在不能做这个操作",
  TemplateInUse: "模板还在用",
  Unavailable: "暂时不可用",
  RateLimited: "太频繁，稍后再试",
  PreconditionFailed: "已被改过",
};

export const errorLabel = (code: string) => lookup(errorLabels, code);

function lookup(table: Record<string, string>, code: string): string | undefined {
  return Object.hasOwn(table, code) ? table[code] : undefined;
}

export const phaseLabel = (code: string) => lookup(phaseLabels, code);
export const conditionLabel = (code: string) => lookup(conditionLabels, code);
export const stateLabel = (code: string) => lookup(stateLabels, code);
export const eventLabel = (code: string) => lookup(eventLabels, code);

/**
 * A reason as the API gives it. Besides the plain codes there are the
 * compound ones of the tenant list and /status: "<type>/<reason>" for
 * Degraded (ProxyHealthy/ProxyUnreachable), "Delete/<reason>" for a stuck
 * delete, and "Rejected:<code>" for a declaration the agent refused. The
 * explanation is of the last part; the code still shows whole.
 */
export function reasonLabel(code: string): string | undefined {
  const plain = lookup(reasonLabels, code);
  if (plain !== undefined) return plain;
  if (code.startsWith("Rejected:")) return "下发被拒";
  const slash = code.lastIndexOf("/");
  if (slash > 0 && slash < code.length - 1) {
    const head = code.slice(0, slash);
    const tail = lookup(reasonLabels, code.slice(slash + 1));
    if (tail === undefined) return undefined;
    const what = head === "Delete" ? "删除" : lookup(conditionLabels, head);
    return what === undefined ? tail : `${what}：${tail}`;
  }
  return undefined;
}
