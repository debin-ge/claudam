# 03 协议与接口规格

> 2026-12-30 · [购买与续费](14-commerce.md)更新　用户和管理两侧已切换为产品和订单 API。申请和审批路径已退役。具体字段见两份 OpenAPI。

日期：2026-12-09（北京时间）
配套：《01-architecture.md》v0.4 第 7、8.4 节；资源和对象的结构见《02-resources.md》。
本文分两部分：控制面与 agent 之间的接口（第 1 到 3 节），claudam-control 对你的接口（第 4 节）。实现时各出一份 OpenAPI 文件（`api/agent/openapi.yaml`、`api/public/openapi.yaml`），以本文为准。

---

## 1. 控制面与 agent 之间：通用约定

### 1.1 传输与认证

| 项 | 规定 |
|---|---|
| 地址 | `https://<宿主机公网地址>:9443`，另监听 `127.0.0.1:9443` |
| TLS | 只接受 1.3；服务端证书由「agent CA」签发；握手时要求客户端证书，由「控制面 CA」签发 |
| 指纹固定 | agent 核对客户端证书公钥的 SHA-256 在 `/etc/claudam-agent/controller.json` 的指纹列表里；控制面核对服务端证书公钥的 SHA-256 等于数据库里这台宿主机的记录。任何一边对不上，握手后立即断开 |
| HTTP | 1.1 长连接即可 |
| 方向 | 只由控制面发起 |
| 出站代理 | 控制面可配置经 SOCKS5 或 HTTP CONNECT 代理去连 agent；防火墙事务的外部验证也走同一条出路 |
| 内容类型 | 请求和响应都是 `application/json; charset=utf-8`；程序文件上传是 `application/octet-stream` |
| 大小上限 | 资源 256 KiB；密钥 4 KiB；程序文件 64 MiB |

### 1.2 每个请求都带的头

| 头 | 值 | 用途 |
|---|---|---|
| `Claudam-Controller` | `<controllerId>;epoch=<N>` | agent 核对：实例标识必须是登记的；写请求的代际号不能小于见过的最大值。更大的代际号只能通过接管接口引入 |
| `Claudam-Request-Id` | 随机串 | 写进两边的日志，用来对上同一个请求 |

响应都带 `Claudam-Store: <storeId>;seq=<statusSeq>`，控制面每次都能发现库标识是否变了。

**改名前的写法（01 第 7.6 节，08 第 3.5 条）。** 每个头都还有改名前的名字：`Claudam-` 换成 `CC-`（`CC-Controller`、`CC-Request-Id`、`CC-Spec-Digest`、`CC-Store`）。两边发的时候两个名字一起发、值相同；收的时候先读新名字，没有再读旧名字。修订号 3 及以下的 agent 只认旧名字，所以控制面升级之后照样连得上、升得了它们。资源封套的 `apiVersion` 同理（02 第 1.1 节）：agent 两种都收；控制面每个连接在 `GET /v1/info` 的 `apiVersions` 里看到 `claudam/v1` 之后才发它，之前发 `cc/v1`。发布清单的 `schema` 跟着 `apiVersion` 选（第 3.4 节，02 第 6.3 节）。

### 1.3 错误模型

```json
{"error": {"code": "ImmutableFieldChanged", "message": "spec.slot 不可修改",
           "details": {"field": "spec.slot", "current": 7, "attempted": 8}}}
```

| HTTP 状态 | 用于 |
|---|---|
| 200 | 成功；重复的幂等请求 |
| 202 | 已收下，异步执行（动作、升级） |
| 400 | 结构不对：`SchemaUnknownField`、`SchemaMissingField`、`SchemaInvalidValue` |
| 403 | `StaleController`、`UnknownController`、`WrongHost` |
| 404 | 不存在 |
| 409 | `StaleGeneration`、`GenerationConflict`、`Tombstoned`、`UniquenessConflict`、`SecretVersionConflict`、`SecretInUse`、`ActionInProgress`、`TemplateInUse`、`StoreChanged` |
| 422 | `ImmutableFieldChanged`、`InvariantViolation`、`ActionNotAllowed`、`ReleaseRejected` |
| 503 | agent 正在启动或正在升级切换；带 `Retry-After` |

错误码的含义在《02-resources.md》第 7.4 节。`message` 和 `details` 里不出现密钥内容。

### 1.4 两类接口

| 类别 | 接口 | 兼容规则 |
|---|---|---|
| 稳定通道 | `/v1/info`、`/v1/agent/release*`、`/v1/artifacts*`、`/v1/pki/*`、`/v1/controller/takeover` | 结构永不做不兼容的修改。任何版本组合下都要能用它们完成升级、续期、接管 |
| 业务通道 | 其余全部 | 随 `schemaRevision` 演进；规则见 01 第 7.6 节 |

---

## 2. agent 的接口

### 2.1 信息与事实

| 接口 | 响应 |
|---|---|
| `GET /v1/info` | `{version, schemaRevision, apiVersions: ["claudam/v1", "cc/v1"], storeId, statusSeq, eventSeq, bootId, startedAt, state, node, hostNumber, layout, counts: {HostConfig, Template, Tenant, AccessPoint}}`。`state` 同 `HostConfig.status.agent.state`。`layout` 是 agent 按启动参数认出的布局（04 第 15.1 节）：`claudam-agent` 或改名之前的 `cc-agent`；2026-12-18（M11-06）加，之前的 agent 不报，控制面把不报当作不知道 |
| `GET /v1/facts` | `{collectedAt, pve: {version, kernel, packages}, cpu: {model, sockets, cores, threads, smt}（`threads` 是本机在线的逻辑 CPU 数，`smt` 是超线程开关的当前值）, memory: {totalMiB}, storage: [{name, type, totalBytes, usedBytes, content, active}]（`local`、`local-lvm` 和当前 `HostConfig` 声明的数据盘，存在的才列）, disks: [{byId, sizeBytes, model, wearPercent, health}], physicalDisks: [{device, model, serial, wearPercent, health}], network: {wanBridge, address, gateway, pendingChanges}, firewall: {enabled, backend}, rootSecondFactor, time: {synchronized}}` |
| `GET /v1/inventory` | PVE 上实际存在的、落在平台号段或命名规则内的对象：`{vms: [{vmid, name, node, status, lock, marker, owner, orphan}], vnets: [{name, alias, owner, orphan}]}` |
| `GET /v1/metrics/tenants/{name}/work?range=30m|1h|24h|3d|7d` | 2026-12-28（M14-19，08 第 5.26 条）加。这一组工作 VM 的历史数据，取自本机 PVE 的 `rrddata`（07 第 2.43 节）：`{vmid, range, stepSeconds, collectedAt, points: [{t, cpu, cpuMax, mem, netIn, netOut, diskRead, diskWrite, psiCpu, psiIo, psiMem}]}`。`range` 与 `timeframe` 的对应：`30m`、`1h` 取 `hour`，`24h` 取 `day`，`3d`、`7d` 取 `week`；`30m`、`3d` 只留落在范围内的点（`t` 晚于最后一个点往前 30 分钟或 3 天）。`t` 是桶的起点（Unix 秒）；`cpu`、`cpuMax` 是占分配核数的比例（`AVERAGE`、`MAX` 两次读）；`mem` 是字节；网络和磁盘是每秒字节数；`psi*` 是三种压力的 `some`（百分比）。缺的值为 `null`；PVE 回的字段按白名单取，数值不是有限的非负数也记 `null`。VMID 取自本地保存的这一组的 `spec.work.vmid`，不收调用方给的。这一组不存在、是 `Absent` 或阶段为 `Deleted` 时 404 `NotFound`；工作 VM 在 PVE 上不存在时 404 `NotFound`，`details.reason` 为 `NoWorkVM`；`range` 不认识 400 `SchemaInvalidValue`。只读：不进执行队列，对 PVE 的两次读各有 10 秒超时；同一组同一范围 15 秒内再要，回上一次的结果。不改状态序号，不记事件 |

### 2.2 资源

| 接口 | 请求 | 响应与规则 |
|---|---|---|
| `PUT /v1/resources/{kind}/{name}` | 头 `Claudam-Spec-Digest: sha256:…`；正文是完整的资源封套（`apiVersion`、`kind`、`metadata`、`spec`），其中 `spec` 的字节就是摘要所对的字节 | 200：`{generation, specDigest, observedGeneration, accepted: true|false}`。`accepted` 为假表示重复提交。agent 先核对正文里 `spec` 的字节摘要等于头里的值，不等返回 400 |
| `GET /v1/resources/{kind}/{name}` | — | `{metadata, specDigest, spec, status, statusSeq}`。`spec` 是保存的原始字节 |
| `GET /v1/resources?kind=` | — | 同上的数组，不分页（一台宿主机最多几百个） |
| `DELETE /v1/resources/{kind}/{name}` | — | 只允许阶段为 `Deleted`（Tenant、AccessPoint）或 `Retired`（Template）的；留下墓碑。别的阶段返回 409 |
| `GET /v1/manifest` | — | `{storeId, statusSeq, resources: [{kind, name, generation, specDigest, phase}], tombstones: [{kind, name, lastGeneration}], secrets: [{name, version, type, referenced}]}` |

`spec` 的字节怎么嵌进封套：封套本身是普通 JSON，`spec` 字段的值是规范化 JSON 对象。agent 解析时保留 `spec` 的原始字节段（Go 里用 `json.RawMessage`），对这段字节算摘要、原样入库，不经过「解析再序列化」。

### 2.3 状态与事件

| 接口 | 说明 |
|---|---|
| `GET /v1/status/changes?store={storeId}&since={seq}&wait={秒}` | 返回 `{storeId, seq, items: [{kind, name, generation, statusSeq, status}]}`，是所有 `statusSeq > since` 的资源的当前状态。没有变化时最多挂起 `wait` 秒（上限 60）后返回空数组。`store` 与本地库标识不同：立即返回 409 `StoreChanged` 和新的库标识 |
| `GET /v1/events?after={seq}&limit={n}` | 返回 `{items: [...], lastSeq, truncatedBefore}`。`truncatedBefore` 非空表示 `after` 之前的一部分已经过了保留期 |

### 2.4 密钥

| 接口 | 说明 |
|---|---|
| `PUT /v1/secrets/{name}/{version}` | 正文 `{type, data}`。200：`{stored: true|false}`（假表示内容相同的重复提交）。内容不同返回 409 |
| `GET /v1/secrets` | `[{name, version, type, referenced}]` |
| `DELETE /v1/secrets/{name}/{version}` | 被引用时 409 `SecretInUse` |

### 2.5 动作

| 接口 | 说明 |
|---|---|
| `POST /v1/actions` | 正文是《02-resources.md》第 6.2 节的动作。202：动作记录。同一个 `id` 重复提交返回 200 和已有记录，不再执行。前置条件不满足不是 HTTP 错误：返回 200 和一条状态为 `Rejected` 的记录 |
| `GET /v1/actions/{id}` | 动作记录 |
| `GET /v1/actions?state=&target=` | 列表 |

动作的状态变化也会让目标资源的状态序号加一（目标资源的 `status` 里有 `lastAction: {id, kind, state}`），所以控制面经长轮询就能知道动作结束了，不用轮询动作接口。控制面只用一台宿主机的 agent 报来的结果改发给这台宿主机的动作：`lastAction` 的动作号若是发给别的宿主机的，不理会；改动作状态时数据库里也按动作号加宿主机名找。这样一台 agent 出了问题（或被攻破），改不了别的宿主机上动作的结果。

### 2.6 防火墙事务

| 接口 | 说明 |
|---|---|
| `GET /v1/firewall/transaction` | 当前未决事务：`{id, state, nonce, canaryPort, rulesDigest, firstEnable, remainingSeconds}`；没有则 404。控制面必须用**新建的连接**调它，取回的 `nonce` 要和状态里公布的一致 |
| 探测端口 | 不是 HTTP 接口。agent 在 `canaryPort` 上监听 TCP，连上后立即发一行 `claudam-canary <node>\n` 并关闭。修订号 3 及以下的 agent 发 `cc-canary <node>\n`，控制面两种都认（08 第 3.5 条） |

发起和确认都是动作（`FirewallApply`、`FirewallConfirm`）。

### 2.7 程序与升级（稳定通道）

| 接口 | 说明 |
|---|---|
| `PUT /v1/artifacts/{sha256}` | 正文是程序文件。agent 边收边算摘要，不符返回 400 并删除。已存在返回 200 |
| `GET /v1/artifacts` | `[{sha256, sizeBytes, storedAt}]`。程序仓只保留正在用的、最后确认的、以及最近上传的一个 |
| `PUT /v1/agent/release` | 正文是 `AgentRelease`。202：`{state: "Staged"}`。校验不过返回 422 `ReleaseRejected` 和原因（`SignatureInvalid`、`ArtifactMissing`、`DigestMismatch`、`KnownBad`、`VersionReused`） |
| `GET /v1/agent/release` | `{running, lastConfirmed, target, state, trialRemainingSeconds, lastFailure}` |
| `POST /v1/agent/release/confirm` | 正文 `{version, sha256}`。只在 `Trial` 且版本对得上时有效：200 `{state: "Running"}`。其他情况 409 |

### 2.8 证书与控制面身份（稳定通道）

| 接口 | 说明 |
|---|---|
| `POST /v1/pki/csr` | agent 生成新的私钥（先不启用）和证书请求，返回 `{csr}`（PEM） |
| `PUT /v1/pki/certificate` | 正文 `{certificate}`（PEM）。agent 核对公钥与刚生成的私钥匹配、由 agent CA 签发；然后启用新的密钥和证书，新连接用新的，旧连接不断 |
| `PUT /v1/pki/controller-pins` | 正文 `{pins: ["sha256:…", "sha256:…"]}`，1 到 2 个。用来轮换控制面的客户端证书：先加入新指纹，控制面换证书，再去掉旧指纹。列表里必须包含当前这条连接所用的证书 |
| `POST /v1/controller/takeover` | 正文 `{controllerId, epoch, reason}`。`controllerId` 必须等于登记的；`epoch` 必须大于见过的最大值。agent 记下新的代际号，从此拒绝更小的。返回完整的 `manifest`。`epoch` 等于见过的最大值时视为重复调用：不改动、不记事件，照样返回清单（控制面重复执行接管时用；代际号带随机后缀，只有同一次接管会发出同一个值，第 3.7 节） |

更换控制面实例标识（密钥目录完全丢失后的重新接入）不走这里，只能经 SSH，见《09-operations.md》第 3 节。

---

## 3. 同步器的工作流程

### 3.1 连接建立后

1. `GET /v1/info`。库标识变了 → 走第 3.5 节的重新播种。`schemaRevision` 低于控制面要求 → 标记 `AgentTooOld`，只走稳定通道。
2. `GET /v1/manifest`，按 01 第 7.5 节对账。
3. 起两个循环：长轮询状态；每 15 秒拉一次事件。状态长轮询每次正常返回都记一次联系时间（`agents.last_contact_at`），没有变化的那次也记；宿主机的连接状态和调度看的「离线」都按它算（01 第 5.1 节）。原来只在有状态变化时记，宿主机上 10 分钟没有任何变化，调度就把它当成离线（R7，07 第 2.12 节）。
4. 起下发循环：数据库里待下发的资源、密钥、动作逐个发出。

控制面发给 agent 的每个请求都有硬性时限：一般请求 30 秒；上传制品 10 分钟；状态长轮询是 `wait` 加 30 秒。超时按连接失败处理：会话结束，记 `CP_HOST_OFFLINE`，按 2、4、8……最长 60 秒的间隔重连。一次会话连上（拿到 `/v1/info` 并核对过库标识）后持续了至少 60 秒，断开后间隔重新从 2 秒算；连上后不到 60 秒又断的不归零，免得反复连断时每 2 秒重连一次。计划内的重启会话（库标识或证书变了）不算断开，0.5 秒后重连，间隔也归零。控制面的数据库里不因此改任何资源或组的状态。

### 3.2 下发一组

```
PUT /v1/secrets/proxy-aB3xQ9/1
PUT /v1/secrets/workpw-aB3xQ9/1
PUT /v1/resources/Tenant/aB3xQ9      generation=1
  → 200 accepted                     控制面阶段 Scheduled → Declared
长轮询收到 observedGeneration=1       Declared → Converging
长轮询收到 phase=Ready                Converging → Ready
```

网络错误时原样重发：三个请求都是幂等的。收到 4xx 不重试，记事件，那一组在控制面侧标为 `Failed`，原因是 agent 给的错误码。

**带安装项的组。** `spec.work.software` 是修订号 3 才认识的字段（02 第 4.3 节），带它的 `Tenant` 的 `resources.min_schema_revision` 记 3，不带的仍记 1。调度时，修订号不到 3 的宿主机对带安装项的组不算可调度；一台都没有时这一组是 `Unschedulable`，原因 `AgentTooOld`，每分钟重新调度时自己过去。宿主机的 agent 升级还没确认（试用期内，`GET /v1/agent/release` 的 `running` 不等于 `lastConfirmed`）时，同样不算可调度，已经调度到这台而还没下发的带安装项的组也先不发，确认后再发：试用期里被回滚的话，旧版本会忽略安装项直接交付（04 第 13 节第 30 项）。「确认过」在两处各看一样东西：调度时看 `HostConfig` 状态里的 `agent`，`state` 为 `Running` 且 `version` 等于 `lastConfirmed`（没有这一段也算没确认；它最多晚一次重新收敛，每分钟的重新调度会补上）；下发前现问一次 `GET /v1/agent/release`，`state` 为 `Running` 且 `running` 等于 `lastConfirmed`，并且控制面自己没在升级这台。因为没确认而调度不了时，原因同样是 `AgentTooOld`：确认之前，控制面按上一个确认过的版本看待这台。几个原因同时有时取 `NoFreeProxy`、`InsufficientCapacity`（修订号够又确认过的宿主机放不下）、`AgentTooOld`、`NoSchedulableHost` 中靠前的那个。不带安装项的组不受影响。已经调度到一台旧 agent 上的组不能加安装项：`PATCH` 和 `reset-work` 返回 409（第 4.6 节）。安装项不按组选（08 第 5.24 条）：调度成功的那个事务里，把当时的全部安装项按次序（第 4.10 节）连同内容抄进声明（05 第 2.6 节），名字记进 `tenants.software`；之后改安装项或次序不影响已经有声明的组，直到 `PATCH` 带 `software` 或重装。还没调度的组没有自己的列表，等的时候加了、删了、改了、重排了，都以调度那一刻的为准。一项都没有时就是不带安装项的组。全部安装项合起来超出 02 第 4.3 节的上限，或者次序不合「要先装」时，调度不了，这一组是 `Unschedulable`，原因 `SoftwareInvalid`；存的时候已经挡住这两种情况（第 4.10 节），只有以前存下来的数据会这样，在安装项页改好，下一次重新调度就过去。

**开了服务端口的组**（M13，08 第 5.20 条）。`gateway.services` 是修订号 7 才认识的字段（02 第 4.4 节），带它的 `Tenant` 的 `resources.min_schema_revision` 记 7；同时带一般安装项的也是 7。带 `work.meridian` 或 `work.meridianPorts` 的组及 `MeridianKey` 需要修订号 8。即使关闭所有端口，只要保留了保护记录就仍需修订号 8。新建工作 VM 自动申请端口时，非内置脚本或验证命令导致 `SoftwareInvalid`。端口由你开时只能给交付过的组开。安装项要端口时（02 第 4.3 节，08 第 5.25 条）由控制面在调度的那个事务里开：在 20000 到 29999 里随机挑一个，`service_ports` 记一行（`http`，标成 Meridian），端口号写进第一份声明，脚本里的 `@SERVICE_PORT@` 换成它。端口从一开始就要密钥，网关不用交付后再改一次；没交付之前路由表里没有它。这样的组只调度到开得了端口的宿主机：没设服务域名是 `ServicesDisabled`；agent 修订号不到 7 或没确认是 `AgentTooOld`；缺省的网关模板早于配方 4 是 `GatewayTemplateTooOld`，在上面的次序里排在 `AgentTooOld` 后面。每分钟重新调度时自己过去。宿主机的 agent 升级还没确认时不收（第 4.6 节），已经改了声明而还没下发的先不发，「确认过」的判断和安装项同一套。

**清除。** 下发循环里，`spec.state` 为 `Absent`、状态镜像的版本对上、阶段是终态（`Tenant`、`AccessPoint` 的 `Deleted`，`Template` 的 `Retired`）的资源，同步器发 `DELETE /v1/resources/{kind}/{name}`；成功或 404 都记为已清除（`resources.deleted_at`），然后由控制面做清除后的收尾（01 第 5.6 节 `Deleted` → `Purged`）。

**密钥的清理。** 一个密钥版本不再被这台宿主机上任何未清除资源的当前 `spec` 引用，并且这台宿主机上的资源都已下发到当前版本时，同步器发 `DELETE /v1/secrets/{name}/{version}`；成功或 404 记 `purged_at`。agent 回 `SecretInUse` 就下次再试。还没发出去就已经不被引用的版本直接记 `purged_at`，不再发。记 `purged_at` 时在同一条语句里再核对一次引用：这期间它又被引用了（接入点的账号刚加回来，第 3.2a 节），就不记清除，改为待下发，下一轮重发。「都已下发」不算因 agent 修订号太旧而不发的资源（第 3.2a 节）。

**动作。** 下发循环按动作号逐个发出还是 `Pending` 的动作。只在 `expires_at` 之前发；过了的标为 `Expired`（原因 `not sent before it expired`），不再发。网络错误时下一轮原样重发同一个动作号，agent 收到已知的动作号返回已有记录（02 第 6.2 节）。有效期最长 15 分钟，agent 的动作记录结束 90 天后才清，所以同一个动作号不会被执行两次；从备份恢复出来的控制面里还是 `Pending` 的旧动作，也照样过期不发。

### 3.2a 下发平台接入点

和下发一组一样：先发它引用的密钥（每个账号的 `platkey-<编号>` 和 `aphost-<编号>`），再发 `PUT /v1/resources/AccessPoint/ap-<序号>`。agent 的 `schemaRevision` 不认识 `AccessPoint`（或模板角色 `Access`）时不发，宿主机照常工作，只是没有接入点；这是 `resources.min_schema_revision` 的用途（05 第 2.2 节）。`SSHPrivateKey` 类型的密钥同样只发给认识它的 agent。认识这三样的修订号是 2；`HostConfig`、`Template`（`Gateway`、`Work`）、`Tenant` 和另外两种密钥只要 1。改名之后（01 第 7.6 节）：新名字家族的 `HostConfig`（`sdn.zone` 不是 `cczone`）和配方版本 2 的 `Gateway`、`Access` 模板要 4；配方版本 3 的 `Gateway` 模板要 6（工作 VM 能 ping 外网，08 第 5.19 条），配方版本 4 的要 7（能开放服务端口，08 第 5.20 条，M13）；旧家族的 `HostConfig`、配方 1 的模板仍按上面的要求。调度只要求 agent 认识组用到的那些（修订号 1），不拿 agent 的修订号和控制面自己的比。因修订号不够而没发的资源列在宿主机详情的 `agent.tooOldFor` 里（第 4.3 节，即 01 第 7.6 节说的「宿主机显示 `AgentTooOld`」）。

控制面在下面几种时候重算账号列表，有变化就把接入点的版本加一下发：登记、撤销一组的公钥；一组（这一代）第一次 `Ready`、存下工作 VM 的主机公钥时；一组进入待删除或被声明为 `Absent`、撤销删除、重装工作 VM（代次加一）时。重算的规则：这台宿主机上没有清除、不在待删除、`spec.state` 为 `Present`、`ever_ready` 为真、登记了公钥、`work_host_key_inc` 等于当前工作 VM 代次、控制面存着平台私钥（接管导回的组没有，第 3.7 节）的组，每组一个账号；账号带这一组的平台私钥和主机私钥的引用（`tenants.ap_host_key_ct`，08 第 5.14 条）。改账号列表和引起它的那个改动在同一个数据库事务里（05 第 2.6 节）。重算先取这台宿主机的接入点锁（事务级的咨询锁，第一次设置、重建、删除接入点也取它）再读各组，两个同时进行的改动不会互相盖掉对方加的账号；锁总在锁住组的那一行之后取，不会互相等死。接入点是 `Absent` 时不重算。

两条密钥的版本：这一组这把私钥已有一个没清理、有内容的版本，就引用它；没有就取下一个版本号（第一次是 1）写一条，内容不变（私钥跟着组，不换）。账号被撤掉后这两条随之按第 3.2 节清理，以后再进账号列表时用新的版本号。

**存主机公钥。** 状态镜像收到一组 `phase=Ready`、`status.work.incarnation` 等于 `spec.work.incarnation`、`status.work.sshHostKeys` 里有 ed25519 的那把时，若 `tenants.work_host_key_inc` 不等于这一代，就存下这把和代次。只存不清：本地库重建后状态里是空的，控制面存的那份不动（04 第 7.4 节）。本期之前交付、主机公钥已经随本地库丢了的组（测试组）存不到，没有账号；要接入只能重装工作 VM。

**从外面测一次。** 控制面每 10 分钟（以及接入点的 `AccessPointForwarded` 刚做完、一个账号刚变成 `Active` 时）从你的电脑对每个 `Active` 账号连 `<宿主机公网地址>:<basePort + 号位>`，只做 SSH 的密钥交换，读到的主机公钥应当是这一组的那一把。这是唯一测得到公网端口那一段的地方（宿主机自己发出的连接不经过转发，04 第 14.6 节）。结果按账号记在接入点的视图里（`externalCheck`），某一组的端口由通过变成不通过时记 `CP_ACCESS_UNREACHABLE`（Warning，`details` 带编号和端口），恢复时记 `CP_ACCESS_REACHABLE`（Info）；不进 agent 的条件。你的电脑所在网络本身连不上外面时，结论是 `Inconclusive`，不记事件。

实现时定下的细节：端口取 agent 状态里这个账号的 `port`（它实际在听的那个）。每个端口新建连接，超时 10 秒，不通再试一次；几个端口同时测，至多 8 个。每一轮先从你的电脑连这台宿主机公网地址的 8006（防火墙事务的外部验证也连它，第 3.3 节）：连不上就当作你这边的网络问题，这一轮的账号都记 `Inconclusive`。连上了而某个端口不通是 `Unreachable`；读到的主机公钥不是这一组的那把是 `HostKeyMismatch`。「通过」「不通过」的比较对象是这个账号上一次不是 `Inconclusive` 的结论，只记在内存里（控制面启动后从 `hosts.ap_external_check` 读一次）；还没有结论的账号（刚变成 `Active`，或重启前最后一次是 `Inconclusive`）按「通过」算，所以第一次测就不通也记一条。只有控制面这一个写 `hosts.ap_external_check` 的地方，不是 `Active` 的账号在下一轮被去掉。

**外部确认关着时**（`CLAUDAM_EXTERNAL_CHECKS=off`，控制面装在宿主机上时就是这样，08 第 1.17 条）：上面这一段「从外面测一次」不跑。从宿主机自己发出的连接到不了端口转发（只认从 `vmbr0` 进来的，04 第 14.4 节），测出来全是 `Unreachable`，是误报。打开开关时（claudam-control 启动时读到 `off`）库里存着的上一次结果清掉，`status` 的 `externalCheck` 和接入点账号的探测结果都为空，界面显示「没测过」；不记 `CP_ACCESS_UNREACHABLE`。

### 3.3 防火墙事务

```
（首次启用）从外面连 canaryPort            记下通不通；不通说明你的网络到不了这个端口，后面的反向探测跳过并记录
POST /v1/actions  FirewallApply{rulesDigest, generation}
长轮询等到 firewall.state=PendingConfirm，读到 transaction.{id, nonce, canaryPort}
用新建的连接：
  GET /v1/firewall/transaction           nonce 必须一致
  连 8006，比对证书指纹
  用 SSH 密钥登录 22，执行一条空命令
  （首次启用，且之前是通的）连 canaryPort   必须不通
全部通过 → POST /v1/actions  FirewallConfirm{transactionId, nonce}
任一不过 → 不确认，等 agent 的定时器回退；记录是哪一项不过
长轮询等到 firewall.state=Confirmed 或 lastTransaction.result=Reverted
```

外部验证的每个探测都要是新建的 TCP 连接，不能复用连接池里的。超时 10 秒，各试 3 次。

确认被 agent 拒绝（动作记录为 `Rejected`）时，在定时器到点之前可以重新取事务信息再确认一次。事务被回退后，同步器自动再发起一次；再失败就停下，记严重事件，等你处理。

**外部确认关着时**（`CLAUDAM_EXTERNAL_CHECKS=off`，08 第 1.17 条）：流程照常走，探测照常做，但 claudam-control 在宿主机上，9443、8006、22 和金丝雀端口都是从本机连的，走回环网卡，不经过公网和防火墙。所以这时的「全部通过」只说明本机看得到，说明不了外面连得进来。第 5 步照常发 `FirewallConfirm`，但 `HOST_FIREWALL_CONFIRMED` 之外控制面另记一条 `CP_FIREWALL_CONFIRMED_LOCALLY`（Warning，`details` 带事务号和规则摘要），宿主机详情的 `firewallConfirm` 带 `confirmedBy: "local"`；外部确认开着时是 `"external"`。agent 确认前自己的核对照旧（规则摘要相等、内核里有 9443 和 8006 的放行，04 第 9.3 节），这时它和底线 1 是挡在前面的仅有的两层（01 第 11.6 节）。

这段流程的进度只在 claudam-control 的内存里。claudam-control 在流程中途重启，这次事务就不会被确认，由 agent 的定时器回退，也不自动再试；你重新调 `firewall-apply` 即可。同一台宿主机同时只跑一个流程，已有流程在跑时再调 `firewall-apply` 返回 409 `Conflict`；这台宿主机在跑接入、重装、试写探测或布局迁移时也返回 409（布局迁移要挪动回退脚本，04 第 15.5 节）。外部验证某一项不过记 `CP_FIREWALL_VERIFY_FAILED`，自动再试那一次也失败记 `CP_FIREWALL_GAVE_UP`。

### 3.4 agent 升级

```
PUT /v1/artifacts/{sha256}
PUT /v1/agent/release                    → Staged
（连接会断）按 2、4、8 秒重连，最长等到试用期结束
GET /v1/info                             version 等于目标、state=Trial
POST /v1/agent/release/confirm           → Running
```

重连后看到的还是旧版本、`lastFailure` 是这次的指纹：升级失败并已回滚，记事件，不自动重试。

控制面这一侧（实现时定下的细节）：`PUT /api/v1/hosts/{h}/agent-release` 先查程序库里有这个版本、宿主机已接入、这台没有正在进行的升级、没有在跑的接入、重装、试写探测、布局迁移（先占住升级再查这一项；布局迁移反过来先占住宿主机再查升级，两边同时开始时至少一边回 409）、`failed_releases` 里没有这台宿主机和这个指纹（`force` 为真时不查），通过后返回 202 `{version, sha256}`，升级在后台走完上面的步骤。agent 以 `ReleaseRejected` 拒收：原因 `KnownBad` 时补记失败名单；结果记事件。重连：每次新建连接，间隔 2、4、8 秒（之后都是 8 秒），最长等到试用期（600 秒）再加 60 秒。看到新版本且在 `Trial`：发确认；看到新版本且已是 `Running`：当作已确认。看到旧版本且 `lastFailure` 的指纹是这次的：失败，记进 `failed_releases`（原因 `RolledBack`）。等到最后仍没有结果：失败，原因 `NoAnswer`，不记失败名单（agent 那边的定时器会自己回滚，下次连上时 `lastFailure` 会说明）。成功记 `CP_AGENT_UPGRADED`，把新版本写进 `agents.version`，并让这台宿主机的会话重连（重新读 `/v1/info`；agent 重启时会话可能没断，不重连就一直记着旧版本）；失败记 `CP_AGENT_UPGRADE_FAILED`。

**外部确认关着时**：控制面在宿主机上，「重连看到新版本」用的是本机的连接（控制面经 `127.0.0.1:9443` 连 agent），新版本只坏了对外的监听也会被确认。照常确认，`CP_AGENT_UPGRADED` 的 `details` 带 `confirmedBy: "local"`（开着时是 `"external"`）。

### 3.5 重新播种

库标识变了，说明 agent 的本地库是新的。同步器：把这台宿主机上没有结果的动作标为 `Lost`；游标清零；按「密钥 → `HostConfig` → `Template` → `Tenant`」的顺序全部重发（平常的下发也是这个顺序，只有设为 `Absent` 的 `Template` 排在 `Tenant` 之后：组先换走模板，模板才能退役，否则 agent 以 `TemplateInUse` 拒收）。agent 采纳后按归属标记认领已有的对象（VM 备注里的编号和代次对得上就是自己的），不会重建。工作 VM 的标记带 `delivered` 且等于当前代次的，按交付过的认领，不再对它调用 Guest Agent（04 第 7.4 节）；它的 SSH 主机密钥、验收探测结果和模板名只在原来的本地库里，`status` 里这几项在下次重装之前是空的。防火墙的基线也没了：agent 把当前生效的规则与 `spec` 比较，相等就直接记为基线，不相等则是 `Drifted`，等你发起事务；新库启动时还没有 `HostConfig`，这一步在收到它之后做（04 第 9.5 节）。控制面这边：状态镜像的每一行记着来自哪个库，来自新库的状态一律覆盖旧库留下的，同一个库里才按状态序号比新旧（05 第 2 节 `resource_status`）。

### 3.6 证书续期

同步器每天检查一次各宿主机证书的剩余有效期，不足 30 天时：`POST /v1/pki/csr` → 签发 → `PUT /v1/pki/certificate` → 用新证书的指纹更新数据库 → 新建连接验证。控制面自己的客户端证书续期：签新证书 → 对每台宿主机 `PUT controller-pins`（旧、新）→ 切换 → 再 `PUT controller-pins`（新）。离线的宿主机留着旧指纹，等它上线再走完；旧证书在那之前不销毁。

实现时定下的细节：

| 项 | 做法 |
|---|---|
| 检查时机 | 每台宿主机的连接建立时和之后每 24 小时；控制面自己的客户端证书在启动时和之后每 24 小时。两种证书都是剩余有效期不足 30 天时续 |
| agent 证书中途崩溃 | 签好新证书后先把新指纹记进 `agents.next_cert_spki_fp`，再 `PUT /v1/pki/certificate`。连接时两个指纹都接受，所以装上之后、改库之前崩溃也连得上；新建连接验证通过后，新指纹写进 `cert_spki_fp`，清空 `next_cert_spki_fp`，记 `CP_CERT_RENEWED` |
| 控制面证书的状态 | 新证书签好后，旧的那对改名为密钥目录里的 `client-prev.crt`、`client-prev.key`，新的写成 `client.crt`、`client.key`（先写旧的副本，再换新的）。`agents.controller_pins` 记每台 agent 当前接受的指纹；连接时用这台接受的那张证书。某台宿主机的列表里没有新指纹：用旧证书 `PUT controller-pins`（旧、新），再用新证书 `PUT controller-pins`（新），每步之后改库。所有宿主机都只剩新指纹后删掉 `client-prev.*` |

### 3.7 接管

见 01 第 7.1 节。步骤：你调 `POST /api/v1/system/takeover` → 控制面换一个更大的代际号（取值见下表；先写密钥目录的文件，再提交数据库；接管可以重复执行）→ 对每台宿主机 `POST /v1/controller/takeover` → 拿返回的清单与数据库比 → agent 版本更高的资源，`GET` 回来把 `spec` 字节、摘要、版本原样写进数据库；数据库有而 agent 没有的，列出来等你决定（重发还是丢弃），在你决定之前标记为暂不下发，对账不会自动重发；agent 上的墓碑导入数据库 → 全部宿主机处理完后恢复写入。离线的宿主机保持只读，等它上线单独处理。

实现时定下的细节：

| 项 | 做法 |
|---|---|
| 代际号 | 第几次接管 n = max(密钥目录, 数据库, agent 报过的) 的接管次数 + 1，新值 = n × 2^32 + r，r 是这次随机取的 1 到 2^31−1。旧的小于 2^32 的值整个算作接管次数（比如 5 的下一次是 6 × 2^32 + r）。「agent 报过的」是 agent 以 `StaleController` 拒绝时在 `details.epoch` 里给的值，控制面记进 `instance.agent_epoch`，所以被另一个实例压过之后，再接管一次就够，不用连试几次；被拒时不会自动再接管，压不压过去由你决定。给人看的写法是「n-r 的 8 位十六进制」，比如 `6-1a2b3c4d`；小于 2^32 的旧值照原样写（`5`）；接口和事件里在 `epoch` 旁边带 `epochLabel`。先写密钥目录的 `instance.json`，再在一个事务里改数据库的代际号、把只读原因改成「接管进行中」、给每台已接入的宿主机挂上「接管待处理」的写入阻断 |
| 每台宿主机 | 拿到清单后先清墓碑：墓碑对应、数据库里还没记清除的资源记为已清除；所有已记清除、还没释放的组（包括只读期间同步会话按墓碑记下的）释放号位和代理。这一步可重复，做完再导入，所以备份之后删掉的组让出的号位，可以给备份之后开的组用。然后在一个事务里做完：agent 版本更高（或数据库没有，或版本相同摘要不同）的资源，`GET` 回来核对摘要后原样写入，记为已送达；版本相同摘要相同的记为已送达；数据库版本更高的照常重发；数据库有而 agent 没有、又没有墓碑的，标记暂不下发；`Tenant` 的墓碑名登记进编号表，以后不再发出；agent 有而数据库没有的密钥版本，在数据库里占住版本号（标为已清除，不含内容），以后新版本从更大的号开始。然后从状态序号 0 拉一遍全部状态，清掉这台的写入阻断 |
| 导回的 `Tenant` | 按 `spec` 补齐控制面的记录：编号登记、号位、`tenants` 行（没有的新建，阶段先记 `Declared`，原因 `ImportedByTakeover`，之后按状态推导）、代理（按 `spec` 里的地址和端口在代理池里找，改为 `Assigned` 给这一组；原来记在这一组名下、现在不用了的代理改为 `Suspect`，等你检查）。号位被数据库里另一组占着、或代理被另一组占着的，这一组不导入，列为冲突。即使代理标为故障或待复核，也要检查其他未清除组的引用。工作 VM 的密码明文和平台私钥不在 agent 上，导回的组没有这两样。开放的服务端口按 `spec` 里的列表补回 `tenants.service_ports`：库里已有同一个端口的那一项照旧；没有的按缺省补（`protocol` 为 `http`，`plainHttp` 为假，备注空），这三样不在 agent 上；`spec` 里没有的端口从列里去掉（M13） |
| 导回的 `AccessPoint` | `hosts.ap_next_seq` 推到它的序号之后，agent 上 `AccessPoint` 的墓碑也一样，名字不再用。各账号里的租户公钥和工作 VM 主机公钥（连同代次）补回 `tenants` 里为空或代次更旧的那几列，免得下一次重算把备份之后登记的账号撤掉；公钥的注释不在 agent 上，补不回。补回的租户公钥来源记 `registered`：agent 上没有私钥，库里这一列原来为空，也就没有存着的登录私钥 |
| 离线的宿主机 | 写入阻断「接管待处理」一直挂着，这台不下发；它连上时同步器先做这一步再对账 |
| 恢复写入 | 所有宿主机都试过一遍后清掉全局只读，离线的宿主机仍各自阻断 |
| 返回 | `{epoch, epochLabel, hosts: [{host, state: done|offline|error, error, agentEpoch, agentEpochLabel, imported: [{kind, name, generation}], held: [...], purged: [...], conflicts: [...], proxies: [{tenant, proxy, change}]}]}`；同样内容记一条 `CP_TAKEOVER_DONE` 事件 |
| 暂不下发的资源 | 列在 `GET /api/v1/status` 的 `held` 里。`POST /api/v1/hosts/{h}/resources/{kind}/{name}/held` 正文 `{decision: "resend"|"drop", confirm: "<name>"}`：`resend` 去掉标记，照常下发；`drop` 把它记为已清除（组的号位、代理随之释放） |

---

## 4. claudam-control 对你的接口

### 4.1 通用约定

| 项 | 规定 |
|---|---|
| 地址 | `http://127.0.0.1:7080`。你电脑上的 Compose 里端口映射写成 `127.0.0.1:7080:7080`；数据库端口不发布。装在宿主机上时 claudam-control 直接听 `127.0.0.1:7080`，外面连不到；你经 SSH 端口转发（`ssh -L 7080:127.0.0.1:7080`）用它，浏览器经 Caddy 在域名的 443 用界面（09 第 13 节） |
| 认证 | `Authorization: Bearer <管理令牌>`。令牌在密钥目录的 `admin.token` 里，首次启动时生成。M9 起也认会话令牌（`cls_` 开头，同样放在 `Authorization: Bearer` 里，第 4.9 节），只能调已对会话放开的接口。2026-12-18 起能改的会话用密码加一次性码换（08 第 8.11 条），只读的会话用管理令牌换。claudam-control 不读 cookie |
| `Host` 头 | 分两类（08 第 8.3 条）。**本机名字**（`CLAUDAM_LOCAL_HOSTS`，缺省 `127.0.0.1:7080,localhost:7080`）：只有本机或经 SSH 端口转发才发得出，管理令牌和会话都认。**公网名字**（`CLAUDAM_PUBLIC_HOSTS`，缺省为空）：界面的地址，宿主机上是域名，你电脑上的 Compose 是 `claudam.localhost:7088`；只认会话，出示管理令牌返回 401 `Unauthorized` 并记一条审计。两类都不是的返回 403，防止网页借浏览器访问本机端口。同一个名字不能两类都写，否则拒绝启动。公网的请求都经 Caddy，Caddy 只接受域名，别的名字返回 421（11 第 2.1 节），所以外面发 `Host: 127.0.0.1:7080` 到不了 claudam-control。`/internal/` 下的接口（M13，第 4.11 节）不要认证，只在本机名字上收，公网名字上返回 404。M14 起有第三类，**用户端的名字**（`CLAUDAM_USER_ORIGIN` 里的那一个）：只有 `/api/user/v1`（第 4.12 节），只认用户会话的 cookie；本机和公网名字上没有这一套。管理接口、`/internal/` 在用户端的名字上都是 404 |
| 跨域 | 不返回任何跨域许可头。管理界面和接口经 `web` 容器同源，不需要跨域许可（11 第 2.1 节） |
| 缓存 | 所有响应带 `Cache-Control: no-store` 和 `X-Content-Type-Options: nosniff`（M9 加；之前只有 `credentials` 有前一个） |
| 请求正文 | 从收到头算起 30 秒内到齐，不然断开；到齐以后处理多久不受它限。用户端的接口（第 4.12 节）同样。不设的话，一点一点地发正文就能一直占着请求 |
| 幂等 | `POST /api/v1/tenants` 必须带 `Idempotency-Key` 头；同一个键 24 小时内返回第一次的结果 |
| 确认 | 破坏性操作要在请求里带 `confirm`，值一般是对象的名字；例外写在各接口那一行（接管是 `takeover`，删备份上传的配置是 `backup-remote`，删接入点是宿主机名）。各接口要的值汇总在 11 第 6 节 |
| 只读模式 | 代际号对不上时，或 agent 以 `StaleController`、`UnknownController` 拒绝过这个控制面的任何请求（接管请求本身除外，它的结果在接管的返回里）时，所有修改类接口返回 503 `ReadOnly`；后一种记一条 `CP_EPOCH_MISMATCH`（Critical，`details` 带宿主机、错误码、agent 的代际号），一直只读到下一次接管做完。例外是 `POST /api/v1/system/takeover` 和 `POST /api/v1/system/backup`（备份不改动任何资源，接管之前先备一份）。某一台宿主机对账冲突时，只有涉及这台宿主机的修改返回 409 `HostWriteBlocked`。`details` 写明原因和处理办法 |
| 错误 | 同第 1.3 节的格式 |
| 时间 | RFC 3339，UTC |
| 分页 | 列表接口支持 `limit`、`after` |
| 审计 | 每个修改请求记一条：时间、接口、对象、请求摘要、结果。请求体里的 `rootPassword`、代理密码不记。M9 起另记 `actor`：`token`，或 `session:<会话标识>`；登录、退出也各记一条，登录那一条只记固定的摘要（第 4.9 节）。2026-12-18 起另记 `source`：请求的来源地址（第 4.9 节「来源地址」），经本机名字来的记 `local`。M14 起 `actor` 另有 `user:<用户标识>`，以及 `system`：控制面自己做的，现在只有交接完成（05 第 2.8 节）；邮箱、密码、链接里的令牌、验证码、授权码都不进摘要 |

### 4.2 总览与系统

| 接口 | 说明 |
|---|---|
| `GET /api/v1/status` | `{controller: {id, epoch, epochLabel, readOnly, version}, hosts: [{name, phase, connection, cordoned, schedulable, agentVersion, firewall, accessPoint: {phase, externalCheck: {result, failed: [编号…]}|null, accounts: {active, pending, failed, inactive}}|null}], tenants: {byPhase: {...}, attention: [{id, phase, reason}]}（`attention` 另列出 `status.waiting.overdue` 为真的组，`reason` 是 `waiting.message`）, proxies: {byState: {...}, available, reusable}, events: {criticalSince: […最近的严重事件]}, backup: {lastAt, lastResult, remote: {configured, lastAt, lastResult, lastObject}}, held: [{host, kind, name, generation, reason}]}` |
| `GET /api/v1/events?after=&level=&host=&resource=` | 事件，含控制面自己的。按编号从小到大，`after` 是上一页的 `lastId`：编号是控制面收到的顺序，用来取「新到的」。M9 加按时间倒着翻页和几个筛选参数，见第 4.9 节 |
| `GET /api/v1/actions/{id}` | 动作记录（控制面的副本，含 `Lost`） |
| `POST /api/v1/system/backup` | 立即备份；返回文件路径、校验值、大小，加 `remote`：这一份的上传结果 `{object, result}`，没配置上传时为 `null` |
| `GET /api/v1/system/backup-remote` | 备份上传到兼容 S3 的存储的配置：`{endpoint, region, bucket, prefix, pathStyle, accessKeyId, secretSet, version, updatedAt}`；不返回秘密访问密钥。没配置时为 `null`（08 第 2.16 条） |
| `PUT /api/v1/system/backup-remote` | 正文 `{endpoint, region, bucket, prefix, pathStyle, accessKeyId, secretAccessKey}`：`endpoint` 收 `https://` 或 `http://` 开头（2026-12-20 起收 http：连的时候按协议决定加不加 TLS；经 http 时库用流式签名，每块内容的 sha256 进签名）、只写主机和端口、不带路径的地址；`region` 缺省 `us-east-1`；`prefix` 缺省 `claudam/`，空串或以 `/` 结尾；`secretAccessKey` 第一次必填，以后不给就沿用原来的。保存后在后台把本地最新一份成功的备份传上去。改了不用重启 |
| `DELETE /api/v1/system/backup-remote?confirm=backup-remote` | 关掉上传，删掉配置（含密文）。存储桶里已有的对象不动 |
| `POST /api/v1/system/backup-remote/test` | 测试连接（2026-12-19 加）：正文和 `PUT` 一样，同一套校验和缺省值；`secretAccessKey` 不给时用存着的那把（没配置过又不给是 400 `SchemaMissingField`）。按正文往 `<prefix>claudam-connection-test` 写一个固定内容的小对象（单个 `PUT`、带 `Content-MD5`），再 `HEAD` 读回大小，和备份上传同一段代码；每次覆盖同一个名字，不删。**不保存任何东西**：不改配置、不记事件。返回 200 `{result, object}`，`result` 的写法和备份记录的上传结果相同（`ok`，或 HTTP 状态加 S3 错误码、错误的第一行，不含秘密访问密钥）。最多等 30 秒，库的重试 1 次。同一时间只跑一个：另一个在跑时 409 `Conflict`（`details.reason` 为 `TestRunning`）。只读时 503 `ReadOnly` |
| `POST /api/v1/system/takeover` | 正文 `{confirm: "takeover", reason}`。见第 3.7 节 |
| `POST /api/v1/hosts/{h}/resources/{kind}/{name}/held` | 接管后暂不下发的资源由你决定：`{decision: "resend"|"drop", confirm: "<name>"}`。见第 3.7 节 |
| `GET /api/v1/system/ssh-public-key` | 控制面的 SSH 公钥（一行）。重新接入时要你手动加到宿主机上 |
| `GET /api/v1/openapi.json` | 接口描述 |

`accessPoint` 在这台宿主机没有未清除的接入点时为 `null`；`phase` 取 agent 报的阶段（还没有状态时为空）。`externalCheck` 汇总第 3.2a 节最近一次的结果：`failed` 是结论为 `Unreachable`、`HostKeyMismatch` 的编号；`result` 有一个不通过的就是 `Failed`，否则有 `Inconclusive` 的就是 `Inconclusive`，否则 `Pass`；还没测过时整个为 `null`。`accounts` 按 agent 状态里账号的 `state` 计数。

`connection` 是 `Online`、`Stale`、`Offline`，按 `agents.last_contact_at` 算（01 第 5.1 节）；宿主机列表和详情（第 4.3 节）里的同名字段一样。调度判断「离线」用的是同一个算法，`Offline` 的宿主机不可调度。

`events.criticalSince` 是最近 24 小时里的严重事件，从新到旧，最多 20 条。新旧按事件的时间排（agent 的事件用 agent 记下的时间），不按编号：控制面断开一阵后会一次导入一批旧事件，它们的编号比之后控制面自己记的事件大。

M9 要给 `status` 加的字段、`attention` 的改动和状态栏用的轻接口，见第 4.9 节第一批。

### 4.3 宿主机

| 接口 | 请求 | 说明 |
|---|---|---|
| `POST /api/v1/hosts` | `{name: "pve01", address, sshPort: 22, hostNumber: 1, sshHostKeyFingerprints: ["SHA256:…"], pveCertFingerprint: "52:D7:…", wanBridge: "vmbr0"}` | `name` 是 PVE 的节点名（`agent.yaml` 的 `node`，接入时预检核对）；`wanBridge` 可省，默认 `vmbr0`。控制面连过去比对。两个指纹都是你从 PVE 网页上读到的（读取用的只读命令见《09-operations.md》第 1 节）。对不上返回 409 和它实际看到的值，不继续 |
| `POST /api/v1/hosts/{h}/enroll` | `{rootPassword}`，或 `{reenroll: true}` | 开始接入。密码只在这次请求的内存里。这台宿主机已有接入、重装 agent 或预检试写在跑时返回 409，阶段不变；接口先占住这台宿主机，再把阶段改成 `Enrolling`、在后台开始，中间不会被别的流程抢走。返回 202，进度看宿主机的 `enrollment` 字段；接入途中 claudam-control 重启的，下次启动时这台宿主机变成 `EnrollFailed`（01 第 5.1 节），重新调这个接口即可。`reenroll` 用于密钥目录丢失后的重新接入：这时宿主机已经不收密码，要你先在节点 Shell 里手动把新的控制面公钥加进授权密钥文件；接入器用密钥登录，换掉控制面 CA、`controller.json`、发布签名公钥，重签 agent 证书，保留 agent 的本地库（《09-operations.md》第 3.3 节）。宿主机还是改名之前的布局（有 `/etc/cc-agent/`）时，接入和重新接入在登录之后、上传之前失败，不写任何东西（04 第 15.1 节） |
| `GET /api/v1/hosts`、`GET /api/v1/hosts/{h}` | — | `{name, address, hostNumber, phase, connection, cordoned, schedulable, unschedulableReasons, enrollment: {step, error}, config: {generation, spec, status}, facts, capacity: {cpu, memory, storage, slotsFree, tenantsFit}, agent}`。`agent.tooOldFor` 列出因 agent 的修订号不够而暂不下发的资源 `[{kind, name, minSchemaRevision}]`（第 3.2a 节），平时为空；它不影响调度。`capacity` 是调度器看到的容量，agent 还没报容量时为空；`cpu`、`memory` 和 `storage` 的每一项都是 `{limit, used, pending}`（核、MiB、GiB；`used` 是已有的 VM，`pending` 是已声明还没建的） |
| `PATCH /api/v1/hosts/{h}/config` | JSON Merge Patch，作用在 `HostConfig.spec` 上 | 控制面校验后版本加一下发。改了防火墙规则不会自动生效，要再调 `firewall-apply`。宿主机还没有 `HostConfig` 时（接入后第一次），以《02》第 2.3 节的初始值为底合并，生成第 1 版；正文可以是 `{}`。要求宿主机已接入。返回 `{generation, spec, firewallApplyNeeded}`。M9 起收 `If-Match` 头（第 4.9 节）。名字的家族不经这里换：把 `sdn.zone` 等换成另一个家族返回 422 `ImmutableFieldChanged`（`details.field` 为 `sdn.zone`），从旧家族迁到新家族用下一行 |
| `POST /api/v1/hosts/{h}/migrate-objects` | `{confirm: "<宿主机名>"}` | 把这台宿主机 PVE 上的对象从旧家族迁到新家族（02 第 2.1 节，04 第 15.4 节，方案 `proposals/rename-claudam.md` 第 5.4 节）。第三档（11 第 6 节）。控制面给它发下一代 `HostConfig`：现在的 `spec` 换成新家族（`sdn.zone` 换成 `claudam`，`sdn.vnets.ccplat` 原样换成 `sdn.vnets.plat`，`pools` 里旧家族的三个换成新家族的三个），其余一字不差；之后 agent 照常收敛，不另发动作。返回 200 `{generation, spec, firewallApplyNeeded: true}`，带 `ETag`。进度看 `HostConfig` 的条件 `SDNReady`、`PoolsReady`、`ObjectsMigrated`；都为真之后调一次 `firewall-apply`，把宿主机防火墙规则的备注换成新前缀（04 第 15.4.5 节）。不发声明、返回 409 `Conflict` 的情形，`details.reason` 分别是：`NoConfig`（还没有 `HostConfig`）、`AlreadyMigrated`（已经是新家族）、`AgentTooOld`（agent 报的结构修订号不到 5，或升级还没确认，`details` 带 `schemaRevision`、`agentState`）、`NotConverged`（`HostConfig` 的 `observedGeneration` 不等于 `generation`，或有步骤条件不为真，`details.conditions` 列出不为真的）、`ResourcesInTransit`（这台宿主机上有组、接入点在开通、更新、删除，模板在建，或者声明还没下发、还没收敛，`details.resources` 列出 `[{kind, name, phase}]`）、`HostBusy`（这台宿主机在跑接入、重装、试写探测、布局迁移；控制面在写下一代之前占住这台宿主机，写完放开）。`confirm` 不对 400 `ConfirmationRequired`；宿主机不存在 404；不可写时同其他写接口 |
| `POST /api/v1/hosts/{h}/actions/firewall-apply` | — | 走第 3.3 节的完整流程；返回动作号 |
| `POST …/actions/reboot`、`upgrade-packages` | `{confirm: "<宿主机名>"}` | |
| `POST …/actions/run-checks`、`retry`、`resume` | `retry` 带 `{scope}` | |
| `POST …/actions/pause` | `{durationSeconds, note}` | |
| `POST …/actions/allow-bulk-delete` | `{count, validSeconds, confirm}` | |
| `POST …/actions/cordon`、`uncordon` | — | 只改控制面的标志，不下发 |
| `POST …/actions/reinstall-agent` | `{confirm, renewCertificate: false, resetStore: false, bundledVersion: false}` | 经 SSH 重装 agent，不走试用期（04 第 10.4 节）；本地库和密钥保留。默认装 agent 现在的版本（控制面最后一次从 `/v1/info` 读到的），这个版本不在程序库里或还没读到过时回 409 `Conflict`，不动宿主机；这台宿主机的接入、重装、试写探测正在跑时也回 409（返回之前就占住，返回 202 时 `enrollment.running` 已经为真）；`bundledVersion` 为真时装控制面自己带的版本（现在的版本本身坏了时用）。202 的返回带要装的 `version`，事件 `CP_AGENT_REINSTALLED` 的 `details` 也带。`renewCertificate` 为真时顺带重新签发 agent 的证书（证书过期后 9443 连不上时用）；`resetStore` 为真时把本地库改名留底，agent 用新库启动。宿主机还是改名之前的布局时按旧布局的路径和单元重装；这时 `renewCertificate` 为真的在登录之后、停服务之前失败（`CP_HOST_ENROLL_FAILED`），不动宿主机（04 第 15.1 节） |
| `POST …/actions/probe-trial` | `{confirm: "<宿主机名>"}` | 经 SSH 在宿主机上跑一次预检试写（04 第 10.3 节）：会建再删一张临时 VNet 和一台临时 VM，并应用两次 SDN。要求宿主机已接入，且没有正在进行的接入、重装或试写；返回 202，没有动作号。进度在 `enrollment.step`（`ProbeTrial/…`），结果看事件 `CP_PROBE_TRIAL_DONE`、`CP_PROBE_TRIAL_FAILED`，`details` 带试写报告。控制面配置了录制目录时，写接口的响应脱敏后取回到 `<目录>/<宿主机>/<时间>-trial/` |
| `POST /api/v1/hosts/{h}/migrate-layout` | `{confirm: "<宿主机名>"}` | 把改名之前的布局（`/etc/cc-agent`、`cc-agent.service` 等，04 第 15.1 节）迁到新布局，再删掉旧的 PVE 用户和角色（方案 `proposals/rename-claudam.md` 第 5.3 节，04 第 15.5 节）。控制面用自己的 SSH 密钥经 SSH 做，中间停 agent 一会儿，宿主机上的 VM 照常跑。先查，不满足回 409 `Conflict`、不动宿主机：已接入；agent 最后报的 `schemaRevision` 不低于 4；这台宿主机没有在跑的接入、重装、试写探测、布局迁移、agent 升级、防火墙确认流程；对象迁移没有在收敛（`HostConfig` 已经是新家族，而 agent 还没收敛到它的 `generation` 或 `ObjectsMigrated` 不为真）。返回 202 `{name, migrateLayout: "started"}`，没有动作号（返回之前就占住这台宿主机，返回时 `enrollment.running` 已经为真）。进度在 `enrollment.step`（`MigrateLayout/…`），结果看事件 `CP_HOST_LAYOUT_MIGRATED`、`CP_HOST_LAYOUT_MIGRATION_FAILED`。宿主机上的前置检查（不在试用期、没有未决的防火墙事务、没有在跑的升级单元、没有待应用的网络改动）不过的，停在 `Preconditions`，什么都不动。第 3 到 7 步失败的，控制面把能退的退回去、起旧 agent，事件里写明。每一步先看现状，所以失败之后（包括退回也没做完的）再调一次就从断的地方往前做完；已经是新布局的宿主机调了什么也不改。新令牌的秘密只在宿主机上写进文件，不经控制面 |
| `PUT /api/v1/hosts/{h}/agent-release` | `{version, force: false}` | 版本必须已在控制面的程序库里（随 claudam-control 的发布带进来）；走第 3.4 节。`force` 为真时忽略失败名单。返回 202，结果看事件 `CP_AGENT_UPGRADED`、`CP_AGENT_UPGRADE_FAILED` |
| `DELETE /api/v1/hosts/{h}?confirm=` | — | **还没实现**，有第二台宿主机时再做：下线要经 SSH 卸载 agent，合并前先要有故障注入测试。设计：要求已封存且没有组；控制面删除指纹固定并卸载 agent，阶段改为 `Removed`（01 第 5.1 节）。`api/public/openapi.yaml` 里没有这一条 |

### 4.4 模板

| 接口 | 请求 | 说明 |
|---|---|---|
| `GET /api/v1/templates` | — | 各宿主机上的模板与阶段。M9 加 `usedBy`（第 4.9 节） |
| `POST /api/v1/templates` | `{host, role, image: {url, checksum}, singBox?: {url, checksum}}`；`role` 为 `Gateway`、`Work`、`Access` | 控制面分配名字、VMID、临时地址，生成 `Template` 下发。Ubuntu 镜像的校验值不填时，控制面从同目录的校验文件里取一次并固定。名字在所有宿主机之间唯一（序号按角色和月份递增）；临时地址取 .2 到 .9 里没被未就绪模板占着的最小一个，都占着时 409；`.img` 下载时改名为 `.qcow2`；规格按 04 第 5.3 节（工作模板的磁盘记 4 GiB，即镜像自带大小）；`Access` 模板 1 核、512 MiB、4 GiB（04 第 14.8 节）。返回 201：`{host, name, generation, spec}` |
| `POST /api/v1/templates/{名字}/actions/retry` | `{scope: "Steps"}` | 名字全局唯一，`?host=` 可选，给了就核对 |
| `DELETE /api/v1/templates/{名字}?host=` | — | 还有组引用（声明是 `Present` 的组，含待删除的），或没清除、不是 `Absent` 的接入点引用时 409 `TemplateInUse`，`details` 带其中一组的编号或接入点的名字；是这台宿主机的默认模板时 409 `Conflict`。列表的 `usedBy`、`default` 按同样的规则算 |
| `PUT /api/v1/hosts/{h}/default-templates` | `{gateway, work}` | 新开通的组用哪两个模板。两个都必须是这台宿主机上 `Present`、角色对得上的模板，不要求已经 `Ready` |

### 4.5 代理

| 接口 | 请求 | 说明 |
|---|---|---|
| `POST /api/v1/proxies/import` | `text/csv`：每行 `地址,端口,账号,密码`；或 JSON 数组 | 地址必须是公网 IPv4。是域名的，解析一次并固定，原域名记在备注里。账号、密码必须是合法的 UTF-8（经 JSON 送到网关，不合法的字节会被悄悄换掉），不是的跳过。账号含空字符（NUL）的行、重复的（地址加端口）行也跳过。JSON 必须是单个数组。返回 `{imported, skipped: [{line, reason}]}` |
| `GET /api/v1/proxies?state=` | — | 不返回密码。`inUse` 表示已分配或仍被未清除的组引用，`tenantId` 也可指上一次分配。总览的 `byState` 保留各状态总数，`available` 和 `reusable` 分别统计无人占用的 `Free` 和 `Used` |
| `PATCH /api/v1/proxies/{id}` | `{address?, port?, username?, password?, note?, state?}` | 地址、端口和凭据按导入规则校验，更换地址或端口须重新提供密码，其他编辑省略密码则保留。可停用，或将待复核、故障、出口重复的代理放回空闲。对停用的代理提交 `Free` 表示重新启用，停用前是 `Used` 的恢复为 `Used`，其他恢复为 `Free`。占用中只能改备注。重复地址端口和占用冲突返回 409 |
| `POST /api/v1/proxies/{id}/test` | — | 控制面连接已保存的公网地址，测 SOCKS5 握手、认证和耗时 |
| `POST /api/v1/proxies/{id}/quality` | — | 先测连接，再通过该代理分别请求网关自检用的两个固定 HTTPS 出口查询地址。给出成功数、各次耗时、出口 IPv4 和一致性。两种检测均返回 200 和检测结论，不改分配、自检或熔断状态 |
| `DELETE /api/v1/proxies/{id}?confirm={id}` | — | 确认编号后删除代理及状态历史，保留操作审计。成功返回 204，占用时返回 409 |
| `POST /api/v1/hosts/{h}/actions/resume-proxy-swap` | — | 解除熔断 |

开组及换代理都按 01 第 8.3 节轮换。有空闲时不能指定已用代理，空闲耗尽后可以指定下一轮的代理。

### 4.6 一组

| 接口 | 请求 | 说明 |
|---|---|---|
| `POST /api/v1/tenants` | 头 `Idempotency-Key`；`{count: 3, host?: "pve01", note?}` | 逐个调度。201：`{tenants: [{id, phase}], unschedulable: n}`。装什么不在请求里：每一组都装全部安装项（第 3.2、4.10 节）；带 `software` 的 400（不认识的字段）。全部安装项合起来超出上限或次序不对时返回 400 `SchemaInvalidValue`，`details.field` 为 `software`，一组也不开。调度上的每一组同时生成登录密钥（08 第 5.18 条，01 第 8.2 节），响应里**不带**私钥：这个响应原样存进 `idempotency_keys`（05 第 2.3 节）；私钥只经下面的 `credentials/access-key` 取。`note` 和改备注（第 4.9 节）是同一个规则：最多 200 个字符，不能有控制字符，否则 400 `SchemaInvalidValue`，`details.field` 为 `note` |
| `GET /api/v1/tenants?phase=&host=` | — | 列表：`{id, host, slot, phase, reason, egressIP, deliveredAt, attention}`；M9 加 `note`、`createdAt`、`accessState`（组详情里 `access.state` 的值）、`generation`、`observedGeneration`。`attention` 在阶段为 `Failed`、`Blocked`、`Degraded`、`Unschedulable` 时为真，在阶段为 `Deleting` 而原因以 `Delete/` 开头（agent 报删除用完重试次数或被删除额度挡住，01 第 5.6 节）时为真，在 agent 报的 `status.waiting.overdue` 为真时也为真，这时 `reason` 是 `waiting.message`。删除失败那条错误的第一行在组详情的 `status.failed.message`（02 第 4.2 节）。`reason` 平时是阶段原因；`Degraded` 时是第一个为假的健康条件，写成 `<条件>/<原因>`，如 `ProxyHealthy/ProxyUnreachable`（01 第 5.6 节）。`GET /api/v1/status` 的 `attention` 同样（现在那里漏了 `Unschedulable`，M9 补上，第 4.9 节） |
| `GET /api/v1/tenants/{id}` | — | `{id, host, slot, phase, proxySwaps, deleteAfter, software, spec, status, proxy: {id, address, port, state}, access, history: [{at, from, to, reason}]}`。不含任何密码。`access` 见下。`software` 是抄进这一组声明的安装项的名字（`tenants.software`），还没调度的组是空的。`spec.work.software` 的每一项不带 `script`，换成 `scriptSha256`（脚本内容经 `GET /api/v1/software/{name}` 看当前的那一版）；`status.work.software` 和 `WorkSoftwareInstalled` 条件的 `details`（含 `logTail`）照给。M13 加 `services`，见下。M9 起 `history` 只带最近 20 条（第 4.9 节） |
| `PATCH /api/v1/tenants/{id}` | `{proxy: {id}|"auto", work: {power}, diskLimits: {...}, limits: {...}, software: [名字…]}`，各项可选 | 版本加一下发。`software` 只用来补救装不上的一组（08 第 5.24 条）：替换这一组的列表，并按各项当前的内容重抄进声明；列表和原来一样也重抄（改了脚本之后用它让一组用上新内容）；空列表表示不装。有不存在的名字、重名、超过 02 第 4.3 节的上限、缺了「要先装」的项或次序不对时返回 400 `SchemaInvalidValue`（第 4.10 节），不存在的名字列在 `details.unknown`。它在 agent 那边是「仅创建时」的字段：只对还没做完安装那一步的组起作用；交付过的组不会因此被装东西，下一次重装又是全部安装项。组所在宿主机的 agent 修订号不到 3 而列表不空时返回 409 `Conflict`，`details.reason` 为 `AgentTooOld`。还没调度的组和别的字段一样是 409：它到调度时才取安装项 |
| `GET …/{id}/metrics/work?range=1h` | — | 2026-12-28（M14-19，08 第 5.26 条）加。工作 VM 的监控：找到这一组所在的宿主机，转发到 agent 的 `GET /v1/metrics/tenants/{name}/work`（第 2.1 节）。agent 的回答原样返回，只做一处改动：去掉起点（`t`）早于这一组建立时刻（`tenants.created_at`）的时间桶，并加 `since`（就是这个时刻，RFC 3339）。号位复用时 PVE 还留着上一台同编号 VM 的历史（07 第 2.43 节），不截就会画进新组的图里；跨过建立时刻的那个桶整个去掉（30 分钟一桶时最多少画半小时），不拿可能混着上一台的数据。接管导入的组，建立时刻是导入的时刻，之前的历史同样不显示。`range` 取 `30m`、`1h`、`24h`、`3d`、`7d`，缺省 `1h`，别的 400 `SchemaInvalidValue`。还没调度或已清除 404 `NotFound`，`details.reason` 为 `NoWorkVM`；agent 回的 404 原样转回。宿主机没连上或 agent 不应答 503 `Unavailable`，`details.reason` 为 `HostDisconnected`；agent 不认识这个接口（M14-19 之前的版本：路由不存在，回的 404 或 405 不带错误正文）409 `Conflict`，`details.reason` 为 `AgentTooOld`；agent 回了别的错误（读 PVE 失败、正在启动）503 `Unavailable`，`details.reason` 为 `MetricsUnavailable`，原因只进日志。只读会话可用，只读时照常可用，不记审计 |
| `POST …/{id}/actions/verify` | `{includeWork: false}` | |
| `POST …/{id}/actions/restart-gateway-services` | — | |
| `POST …/{id}/actions/retry` | `{scope}`：`Steps`（默认）、`Flapping`、`DeleteQuota` | |
| `POST …/{id}/actions/rebuild-gateway` | `{template?: 名字}` | 网关代次加一；可同时换模板版本。这一组有开放的服务端口、而选的模板是配方 4 以前的，返回 409 `Conflict`，`details.reason` 为 `GatewayTemplateTooOld`（M13）：先关掉端口，或者选新模板 |
| `POST …/{id}/actions/reset-work` | `{confirm: "<编号>", template?}` | 工作 VM 代次加一，生成新密码；计入删除额度。安装项换成当时的全部，按次序、按各项当前的内容重抄进声明，这一组以前用 `PATCH` 改过的列表不沿用（08 第 5.24 条）。全部安装项超出上限或次序不对时返回 400，代次不加。有安装项要端口时：已经有 Meridian 端口的沿用，网址不变；没有的随机挑一个开上，开不了返回 409（02 第 7.4 节），代次不加。agent 修订号的检查同 `PATCH` |
| `GET …/{id}/credentials?confirm=<编号>` | — | 返回工作 VM 的 root 密码明文（只在 PVE 控制台上应急登录时有用）。每次调用都记审计。平台私钥、这一组在接入点上的主机私钥都没有取用接口：它们只下发给 agent、写进接入点（04 第 14.7 节）。平台替租户生成的登录私钥另有下一行的接口 |
| `GET …/{id}/credentials/access-key?confirm=<编号>` | — | 2026-12-18 加（08 第 5.18 条）。返回平台替这一组生成的登录私钥：`{id, fingerprint, fileName, privateKey}`。`privateKey` 是 OpenSSH 格式（`-----BEGIN OPENSSH PRIVATE KEY-----`）、不带口令，注释 `claudam-<编号>`；`fingerprint` 是对应公钥的 SHA256 指纹；`fileName` 是建议的文件名 `claudam-<编号>`。`confirm` 缺或不对 400 `ConfirmationRequired`；组不存在 404 `NotFound`；没有存着的私钥（公钥是你登记的、私钥已删掉、组已清除）404 `NotFound`，`details.reason` 为 `NoStoredKey`。可以反复取。每次调用都记审计，摘要是固定的 `{"credentials":"accessKey","fingerprint":…}`，不经通用的脱敏；`read` 范围的会话 403。只读时照常可用（它是读接口，同 `credentials`） |
| `DELETE …/{id}/credentials/access-key?confirm=<编号>` | — | 2026-12-18 加。删掉存着的登录私钥，登记的公钥和接入不受影响；之后上一行返回 404。没有存着的也返回 204。`confirm` 同上。返回 204 |
| `POST …/{id}/actions/generate-access-key` | `{confirm: "<编号>"}` | 2026-12-18 加。平台替这一组生成一对新的登录密钥：公钥替换登记的那把（和 `PUT access-key` 是同一段：规范化、补生成主机私钥、重算账号列表），私钥加密存，替换存着的旧私钥。返回 `{access}`，**不返回私钥**，看私钥用 `credentials/access-key`。旧私钥从此登不进新连接，已经建立的会话不断（04 第 14.8 节）；怀疑泄露时先 `DELETE access-key` 断开会话再生成。已开好、没有平台生成的密钥的组也用它生成第一把。组已清除、在待删除或正在删除时 409 `Conflict`；还没调度的组只记下。审计只记类型和新公钥的指纹 |
| `PUT …/{id}/access-key` | `{publicKey: "ssh-ed25519 AAAA… alice@laptop"}` | 登记这一组租户的 SSH 公钥，替换已有的那把（本期每组一把）。这一组还没有接入点主机私钥时（08 第 5.14 条之前开通的组）在同一个事务里补生成。一行 OpenSSH 公钥：不带选项；类型限 02 第 10.1 节那六种，不收 RSA（返回 400 `SchemaInvalidValue`，`details` 提示用 `ssh-keygen -t ed25519`）；内容按 base64 解开后里面写的类型要和开头一致；注释可选，最长 100 个字符，不能有控制字符，只存在控制面。同一把公钥可以登记给几组（用户名区分）。和已登记的相同（类型和内容）就不动账号列表，只有注释不同时改注释。登记之后来源是 `registered`，存着的登录私钥在同一个事务里删掉（和已登记的相同时也删：你登记它就表示租户自己保管）。组已清除、在待删除或正在删除时 409 `Conflict`。还没调度的组只记下公钥，主机私钥照常在调度时生成。返回 `{access}`；审计只记类型和公钥指纹 |
| `DELETE …/{id}/access-key` | — | 撤销。接入点上这一组的账号被撤掉，正在进行的会话立即断开；存着的登录私钥一起删掉。没登记过也返回 204 |
| `PUT …/{id}/services` | `{ports: [{port: 3456, protocol?: "http", plainHttp?: false, note?: "meridian"}]}` | M13 加。整份替换这一组开放的服务端口（02 第 4.4 节，08 第 5.20 条）；空列表就是全关。端口不合 02 第 4.4 节的范围、重复、超过 8 个，`protocol` 不认识，`note` 太长（100 个字符）或有控制字符：400 `SchemaInvalidValue`；有不认识的字段、缺 `port`，照别的接口回 `SchemaUnknownField`、`SchemaMissingField`；都在 `details.field` 写明是哪一项（如 `ports[1].port`）。列表不用排好序。现在开不了的返回 409 `Conflict`，`details.reason` 按 02 第 7.4 节的表。端口的集合变了，声明的版本加一下发；新工作 VM 增加 Meridian 保护端口也加版本。只改 `protocol`、`plainHttp`、`note` 不加版本，马上生效；什么都没变返回 200、什么也不改。返回 `{generation, services}`，还没调度的组 `generation` 为空，`services` 的写法见下。审计照记正文（里面没有密钥）。M14 起每一项另有两个可选的：`meridian: true` 把它标成 Meridian，要 `protocol` 是 `http`、不收明文，一组至多一个，否则 400；标了的不能改回去，给 `false` 是 409（`MeridianPort`），新建工作 VM 上同代关闭后也不能当普通服务重开。`held: false` 放开恢复之后停着的端口（13 第 5 节），标成 Meridian 的同时放开。两个都不给就保持原样。标了的端口不在新列表里，就是关掉它，这一组的密钥全部作废 |
| `PUT …/{id}/meridian/frozen` | `{frozen}` | M14 加。停掉或恢复这一组的 Meridian 入口，马上生效，不动密钥，不加版本，宿主机停止写入时也能做。没有标成 Meridian 的端口时 409（`NoMeridianPort`）。返回 `{services}` |
| `DELETE /api/v1/tenants/{id}?confirm=<编号>&grace=<秒>` | — | 默认保留 86400 秒；`grace=0` 立即删除 |
| `POST …/{id}/actions/undelete` | — | 保留期内撤销；工作 VM 的电源恢复为之前的设置 |

`access`：

```
{key: {type, fingerprint, comment, setAt, source, privateKeyStored} | null,
 state: "Active" | "Pending" | "Failed" | "Inactive" | "NoKey" | "NoAccessPoint",
 reason,
 port: 20007,
 login: "ssh -p 20007 aB3xQ9@203.0.113.121",
 knownHosts: "[203.0.113.121]:20007 ssh-ed25519 AAAA…",
 externalCheck: {result, at} | null}
```

`key.source` 是 `generated`（平台替租户生成，08 第 5.18 条）或 `registered`（经 `PUT access-key` 登记的，含接管时从 agent 导回的）；`key.privateKeyStored` 为真表示控制面还存着这把的私钥，`credentials/access-key` 取得到。`state` 前四种取自接入点状态里这一组的账号（02 第 10.2 节），`reason` 同；没登记公钥是 `NoKey`；这台宿主机没有接入点（或接入点是 `Absent`，或这一组还没调度）是 `NoAccessPoint`；登记了而控制面还没把它放进账号列表是 `Inactive`，`reason` 写控制面这一侧的原因：`PendingDeletion`、`Deleting`、`NotDelivered`（还没交付过）、`WaitingForHostKey`（这一代工作 VM 的主机公钥还没存到）、`NoPlatformKey`（接管导回的组）。已在账号列表里而 agent 的状态里还没有它是 `Pending`，`reason` 为空；接入点因 agent 修订号不够没发是 `Pending`，`reason` 为 `AgentTooOld`。判断按上面的顺序，先中先停。`port` 是 `basePort` 加这一组的号位；`knownHosts` 里是这一组自己的主机公钥（每组一把，08 第 5.14 条）。`login` 和 `knownHosts` 是发给租户的内容（09 第 9.3 节），接入点设置好了就有，和 `state` 无关。`externalCheck` 是第 3.2a 节对这一组端口的最近一次结果，账号不是 `Active` 时为空。

`services`（M13）：

```
{ports: [{port: 3456, protocol: "http", plainHttp: false, note: "meridian",
          url: "https://ab3xq93456.claudam.example", live: true,
          meridian: true}],
 blocked: null | {reason: "GatewayTemplateTooOld", template: "gw-…"},
 plainHttpAvailable: false,
 meridianKeys: null | {count: 2, lastUsedAt: "2026-12-26T09:12:00Z"}}
```

每个端口另有三个只在为真时才给的字段（M14）：`meridian`，平台核对密钥；`frozen`，你停掉了它的入口；`held`，恢复或接管之后还没核对，停着。`frozen` 和 `held` 的端口从外面都是 404。`meridianKeys` 在有 Meridian 端口时给：几把密钥、最近一次使用（没用过是空的），不给名称和内容。

`ports` 按端口从小到大。`url` 总是 `https://` 的；没设 `CLAUDAM_SERVICE_DOMAIN` 时为空。`live` 为真表示这个端口已经在网关上生效：agent 采纳到的就是当前版本，`GatewayFirewalled`、`GatewayConfigured` 都为真、条件自己的版本号也等于当前版本。它不说明 VM 里有没有服务在听，平台不去测。`blocked` 是现在为什么开不了新端口，和 `PUT` 会回的 `details` 一样，能开时为空，界面据此灰掉按钮并写原因；组已清除、在待删除或正在删除时也为空，按 `phase` 看。`plainHttpAvailable` 是 `plainHttp` 现在能不能选：这台宿主机的 `HostConfig` 里 `firewall.extraRules` 有一条 `iface` 为对外网桥、tcp、`dport` 含 80、不限来源的，`FirewallConfirmed` 为真、`firewall.pendingChange` 为假，agent 采纳到的和条件自己的版本号都是当前版本。

`PUT …/services` 的几条规则：

- **关端口不受 409 的限制。** 新列表里的端口都是已经开着的（含空列表）时，不看功能打没打开、模板和修订号。`PlainHttpUnavailable` 只对这次把 `plainHttp` 从假改成真的、和新开就带着它的端口判断：80 后来又关掉的，原来的设置留着，只是从外面连不到。
- 只对和 claudam-control 同一台宿主机上的组有用：Caddy 从本机的 `gwout` 地址连网关。现在只有一台宿主机，不另外判断；接第二台之前要先定怎么办。
- 组进入待删除，网址当即回 404，`service_ports` 留着，撤销删除后照旧；清除（`Purged`）时置成空列表。重建网关、重装工作 VM 不动它。

### 4.7 对你隐藏的东西

接口从不返回：代理密码、密钥目录里的任何内容、SSH 私钥、各组的平台私钥、各组在平台接入点上的主机私钥、宿主机的 root 密码。工作 VM 的密码只有 `credentials` 这一个接口返回；平台替租户生成的登录私钥只有 `credentials/access-key` 这一个接口返回（08 第 8.5 条的管理端例外）。管理端不可读取用户的 Meridian 密钥。

### 4.8 平台接入点

| 接口 | 请求 | 说明 |
|---|---|---|
| `GET /api/v1/hosts/{h}/access-point` | — | `{name, generation, spec, status, endpoint: {address, ports: "20001:20240"}, externalCheck: {at, accounts: [{tenant, port, result}]}}`。`spec.accounts` 只给数量和编号列表，不给公钥内容；`endpoint` 是宿主机的公网地址和对外端口段；各组的主机公钥在组详情的 `access` 里；`externalCheck` 见第 3.2a 节，`result` 为 `Pass`、`Unreachable`、`HostKeyMismatch`、`Inconclusive`。没有接入点时 404 |
| `PATCH /api/v1/hosts/{h}/access-point` | JSON Merge Patch，作用在 `{template, sizes, exposure: {basePort}}` 上 | 第一次（没有未清除的接入点时）必须给出 `template`；`exposure.basePort` 缺省 20000（08 第 5.14 条）。控制面填上 VMID、地址、`storage: local`、`incarnation: 1`、`sizes`（缺省 2 核、2048 MiB、4 GiB）和账号列表，取下一个序号作名字，生成第 1 版。主机私钥按组，在调度时生成（01 第 8.2 节），这里不生成。之后能改 `exposure.basePort`（`AccessPointForwarded` 重做，旧端口段上的规则被换掉；各组的 sshd 换到新端口，已经建立的会话不受影响；发给租户的 `login`、`knownHosts` 都变了，要重新发）和 `template`、`sizes`（下次重建才用）。整段 `basePort + 1` 到 `basePort + 240` 要在 1024 到 32767 之间，段内不能有 22、111、2222、3128、8006、9443，也不能有 `HostConfig` 的 `firewall.extraRules` 里放行的端口（那样宿主机自己的服务就到不了）。要求宿主机已接入、已有 `HostConfig`。`template` 必须是这台宿主机上 `Present`、角色 `Access` 的模板（不要求已经 `Ready`）；`sizes` 每项不超过 `HostConfig` 的 `capacity.platformReserve`，`diskGiB` 等于模板的磁盘（02 第 10.1 节）。不合格返回 400 `SchemaInvalidValue`，`details.field` 指出是哪一项。现有的接入点是 `Absent`（还在删）时 409 `Conflict`。返回 `{name, generation, spec, endpoint}`，`spec.accounts` 和 `GET` 一样只给数量和编号列表 |
| `POST …/access-point/actions/rebuild` | `{template?}` | 代次加一；可同时换模板。正在进行的会话全部断开；各组的主机私钥不变，端口转发不动 |
| `POST …/access-point/actions/retry` | `{scope}` | 同一组的 `retry` |
| `DELETE /api/v1/hosts/{h}/access-point?confirm=<宿主机名>` | — | `state` 改为 `Absent`：先删端口转发，再删接入点，所有会话断开，租户都进不来。不计删除额度。已经是 `Absent` 的再删一次照样返回。返回 `{name, generation}`。以后再 `PATCH` 会建一份新的（新序号），各组的主机私钥沿用；`basePort` 不变时租户那边不用改 |

主机私钥每组一把，在调度时生成（08 第 5.14 条），跟着这一组：换接入点、重建接入点都沿用。要换某一组的（比如怀疑泄露了）不在本期：没有接口。

### 4.9 会话和管理界面用的接口

管理界面的设计在《11-web-admin.md》。本节是 M9 加的：会话、第一批（M9-01、M9-02）和第二批（M9-09）都已实现，已写进 `api/public/openapi.yaml`。

**会话。** 2026-12-18 按 08 第 8.11 条改（方案 `proposals/web-admin-public.md`）：能改的会话（`operate`）用密码加一次性码换，只读的会话（`read`，开发环境用）用管理令牌换。改之前用管理令牌换来的 `operate` 会话在新版本上一律失效，要重新登录。

| 接口 | 请求 | 说明 |
|---|---|---|
| `POST /api/v1/session` | `{password, code?, label?}` | 登录，发一个 `operate` 会话。2026-12-20 起一次性码可以关（08 第 8.11 条，`admin-credential/otp`）：关着时只比密码，`code` 可以不给，给了也不看；开着时不给 `code` 和给错一样（401）。不要求认证；**只在公网名字上收**，本机名字上返回 403 `Forbidden`，`details.reason` 为 `PublicHostOnly`。只收 `Content-Type: application/json`，别的返回 400 `SchemaInvalidValue`，`details.field` 为 `Content-Type`；正文最多 4 KiB。`password` 是你设的密码，`code` 是验证器上的 6 位一次性码，两样一次提交、都对才发会话；对不上只说「密码或一次性码不对」（401 `Unauthorized`），不说是哪一样。还没设过密码时同样是 401。正文带 `token` 或 `scope`（改之前的写法）返回 400 `SchemaInvalidValue`。限速见下面「限速」：被限速时 429 `RateLimited`，带 `Retry-After`，这时连比较都不做。成功返回 200 `{sessionToken, session}`，`session` 是 `{id, actor, scope, auth, label, createdAt, expiresAt, idleExpiresAt, reauthUntil}`，`auth` 为 `password`，`reauthUntil` 是登录时刻加 5 分钟。请求头里带着一个有效的会话令牌时，那个旧会话撤掉。只读时照常可用。审计只记固定的摘要 `{result, label}`：`result` 是 `ok`、`wrongCredential`、`invalid`、`limited`（被限速，不比较）、`busy`（密码计算排不上，下面「密码计算的并发」）或 `error` |
| `POST /api/v1/session/read` | `{label?}` | 用管理令牌换一个 `read` 会话（开发环境用，11 第 8.1 节）。**只认管理令牌，只在本机名字上收**（公网名字上出示管理令牌本来就是 401）。`auth` 为 `token`，有效期按 `CLAUDAM_READ_SESSION_IDLE`、`CLAUDAM_READ_SESSION_MAX`。返回同上。审计摘要 `{result, label}` |
| `GET /api/v1/session/login-options` | — | 2026-12-20 加。不要求认证，登录页用：`{otpRequired}`，登录要不要一次性码。还没设过账号时为真。不记审计 |
| `POST /api/v1/session/reauth` | `{code}` | 重新验证：只认 `auth` 为 `password` 的会话（别的返回 403 `Forbidden`，`details.reason` 为 `SessionOnly`）。一次性码关着时返回 409 `Conflict`（关着时不要求重新验证，下面第 4 步）。码对了把这个会话的 `reauthUntil` 改成现在加 5 分钟，返回 200 `{session}`；不对返回 401 `Unauthorized`，**不撤销会话**。和登录共用限速和失败计数。正文的要求和登录一样（只收 `application/json`，最多 4 KiB；实现时定）。只读时照常可用。审计摘要 `{result}`：`ok`、`wrongCode`、`invalid`、`limited`、`error` |
| `GET /api/v1/session` | — | 当前是谁：`{via: "token"|"session", session}`，经管理令牌时 `session` 为空。没认证返回 401 |
| `DELETE /api/v1/session` | — | 退出：撤销当前会话，204，带 `Clear-Site-Data: "cache", "storage"`。只读时照常可用。经管理令牌调它什么也不做，也是 204，不带 `Clear-Site-Data` |
| `GET /api/v1/system/admin-credential` | — | `{set, updatedAt, pending, otpRequired}`：设没设过密码和验证器、最后改的时间、有没有设了还没确认的、登录要不要一次性码。2026-12-20 起对会话放开（读接口，系统页「登录」一节用），并加 `otpRequired` |
| `PUT /api/v1/system/admin-credential` | `{password}` | 只认管理令牌（所以只能经 SSH 转发调）。设或换密码，同时生成新的验证器密钥（20 字节随机数）。密码至少 12 个字符、最多 1024 字节，不设别的规则。返回 200 `{otpauthUri}`：`otpauth://totp/claudam:admin?secret=<base32>&issuer=claudam&algorithm=SHA1&digits=6&period=30`，只这一次。这时还没生效，存成「待确认」；再调一次就换掉上一份待确认的。确认之前旧的密码和验证器照常能用。`otpauthUri` 是密钥：不进日志、审计、事件和错误信息；审计摘要只有 `{result}`。密码不合要求返回 400 `SchemaInvalidValue`，`details.field` 为 `password`。这条和下一条只读时照常可用（实现时定：改的是控制面自己的账号，不动资源；从备份恢复、接管之前也要能设） |
| `POST /api/v1/system/admin-credential/confirm` | `{code}` | 只认管理令牌。`code` 是验证器按待确认的密钥显示的码：对了才生效（待确认的换成正式的，记下这个码的时间片，同一个码不能再用来登录），同时**作废全部现有会话**（含只读的），返回 200 `{set: true, updatedAt}`。没有待确认的返回 409 `Conflict`；码不对返回 400 `SchemaInvalidValue`，`details.field` 为 `code`，待确认的留着。审计摘要 `{result}` |
| `PUT /api/v1/system/admin-credential/otp` | `{required, confirm: "otp"}` | 2026-12-20 加（08 第 8.11 条）。登录要不要一次性码。对会话放开，第三档（开着时因此要重新验证；关着时没有重新验证可做）；管理令牌也能调（部署器 `credential --otp`）。`confirm` 不是 `otp` 返回 400 `ConfirmationRequired`。还没设过账号返回 409 `Conflict`。和现在一样时什么也不改，返回 200。改了的：写 `admin_credential.otp_required`，**作废除发请求的这个会话以外的全部会话**（含只读的；经管理令牌调时全部作废），记 `CP_LOGIN_OTP_CHANGED`（Warning，`details` 带 `required`、`source`）。关掉时验证器密钥留着，再打开沿用。只读时照常可用（和设账号一样）。返回 200 `{otpRequired, revokedSessions}`。审计摘要 `{result, required}` |
| `GET /api/v1/system/admin-credential/otpauth` | — | 2026-12-20 加。正在用的验证器的 `otpauth://` 链接（写法同 `PUT`），给换手机、加一台设备用：`{otpauthUri}`。对会话放开，第二档，要重新验证（和看 root 密码一样）。一次性码关着、还没设过账号时返回 409 `Conflict`。链接是密钥：不进日志、事件和错误信息。是读接口，单独记一条审计，摘要 `{otpauth: "read"}`，不含链接 |

会话令牌是 `cls_` 加 32 字节随机数的 base64url；库里只存它的 SHA-256（05 第 2.5 节）。有效期和 cookie 的写法在 11 第 3.2 节：cookie 由页面自己写、自己读，claudam-control 不设也不读。

**密码和一次性码。** 密码按 argon2id 存（内存 64 MiB、迭代 3 次、并行 1，PHC 格式的字符串，带盐）。一次性码按 RFC 6238：HMAC-SHA1、6 位、30 秒一个时间片，容许前后各差一个时间片；用过的时间片记在库里（`totp_last_step`），不大于它的码一律不认，所以同一个码不能用两次。验证器密钥用 `master.key` 加密存（和别的密钥列一样）。比较时不论还没设密码、密码错、码错，都做一次 argon2 和一次码的计算，耗时相近。

**会话令牌的认证。** `/api/v1` 下的接口都这样认（登录除外）：

1. `Authorization: Bearer <x>`：`x` 和管理令牌定长时间比较，相等就是管理令牌。`Host` 是公网名字时管理令牌不认，返回 401 `Unauthorized`，审计记一条（摘要 `{result: "adminTokenOnPublicHost"}`）。
2. 否则 `x` 以 `cls_` 开头时按 SHA-256 查会话表。查不到、已撤销、空闲期限或最长期限已到，都返回 401 `Unauthorized`。另按 `auth` 核：`password` 的会话只要求是 `operate`；`token` 的会话只认 `read`（改之前用管理令牌换来的 `operate` 会话在这里失效），并且签发时的管理令牌指纹要等于现在的（换过管理令牌，08 第 8.9 条）。每个请求都查库，不缓存。
3. 会话有效时看放行表，依次：接口不在表里，返回 403 `Forbidden`，`details.reason` 为 `NotOpenToSessions`；`read` 范围的会话调读接口和会话接口以外的（改动接口、`credentials`），返回 403 `Forbidden`，`details.reason` 为 `ReadScope`，不管那一档放没放开；那一档还没对会话放开，返回 403 `Forbidden`，`details.reason` 为 `NotOpenToSessions`。
4. **重新验证。** 放行表里标了「要重新验证」的接口（看 root 密码 `credentials`、看登录私钥 `credentials/access-key`、备份上传的 `PUT`、`DELETE` 和 `test`、第三档的全部接口，11 第 6 节），会话的 `reauthUntil` 已过时返回 403 `Forbidden`，`details.reason` 为 `ReauthRequired`。界面收到后弹框问一次性码，调 `session/reauth`，再重发原请求。管理令牌不受这一条约束。一次性码关着时（`admin_credential.otp_required` 为假，2026-12-20 起）这一步跳过；读不出开关时按开着算。`reauthUntil` 按墙上时间存库，进程活着时另按单调时钟记（11 第 3.5 节）。

放行表是 `internal/control/api` 里的一张数据表，和 11 第 6 节一一对应：每条路由（含按正文分档的 `PATCH /api/v1/tenants/{id}`、各处 `retry` 的 `scope`）都有一行，写明档或「只认管理令牌」，以及要不要重新验证；读接口放开，`credentials` 在第二档。路由不在表里时测试不过。

检查的顺序：`Host` 头 → 认证 → 放行表 → 重新验证 → 只读 → 读正文 → 接口自己的校验。按正文分档的路由，放行表那一步就要读正文：只在这条路由最低的一档已对会话放开时才读（上限照旧 8 MiB，读过的交给接口，不读第二次），没放开就不读、直接 403；正文解析不了时按高的一档算。经管理令牌的请求不看放行表，照旧在只读之后读正文。

**来源地址。** claudam-control 只听本机，公网的请求都经 Caddy。`Host` 是公网名字、并且请求来自回环地址（`127.0.0.1` 或 `::1`）时，来源取 `X-Forwarded-For` 的最后一项（Caddy 用真实的对端地址写它，不信外面传进来的，11 第 2.1 节）；`Host` 是公网名字、请求不是来自回环地址时（你电脑上的 Compose，请求来自 `web` 容器），来源是对端地址；`Host` 是本机名字时来源记 `local`。IPv6 的来源按 /64 算一个。来源只用于限速和审计，不用于认证。

**限速**（11 第 3.6 节）。计入的是登录和重新验证的失败（含被限速挡掉之外的全部失败）。

| 计数 | 规则 |
|---|---|
| 按来源 | 一个来源连续错 5 次后，60 秒内这个来源的登录和重新验证一律 429；之后每再错一次，时长翻倍，最长 15 分钟；成功一次清零。第一次被锁时记 `CP_LOGIN_FAILED`（Warning，`details` 带 `source`、`consecutiveFailures`、`lockSeconds`） |
| 全局 | 最近一小时内全部来源合计错满 50 次，全部来源的登录和重新验证暂停 15 分钟（你出示对的也一样），记 `CP_LOGIN_PAUSED`（Critical，`details` 带最近一小时的失败次数和暂停的时长）。这时走应急入口（09 第 13.3 节） |

限速期间不做比较，直接 429，带 `Retry-After`。计数在内存里，按单调时钟；claudam-control 重启后清零。

**密码计算的并发**（M14-03，2026-12-25 实现）。一次 argon2id 占 64 MiB，claudam-control 的内存上限是 512 MiB（`MemoryMax`），而限速只数已经算完的失败，挡不住同时来的一批。所以管理端的密码计算同时最多 2 个，另外最多排 8 个、等 5 秒；登录、设密码、没设过密码时的那次假计算都算在内。排不上的返回 503 `Unavailable`，带 `Retry-After`，不算登录失败，审计摘要的 `result` 为 `busy`。用户端另有自己的一份同样大小的额度（12 第 5 节），两份都占满是 256 MiB。

**第一批**，界面的骨架和只读页面要用：

| 接口 | 改动 |
|---|---|
| 全部接口 | 响应带 `Cache-Control: no-store` 和 `X-Content-Type-Options: nosniff`（第 4.1 节）。先查 `Host` 和认证，再读正文：现在先读正文（最多 8 MiB），没认证的请求也会被读完 |
| `CLAUDAM_ALLOWED_HOSTS` | 每项去掉首尾的空白（第 5 节）；现在 `a, b` 里的 ` b` 永远匹配不上 |
| `GET /api/v1/meta` | 新加。02 里的几张表，从 `internal/resources` 给出，界面不另抄一份：`{resources: {<种类>: {phases, conditions: [{type, class, reasons}], blockedReasons}}, genericStepReasons, events: {<代码>: <级别>}, proxyStates}`。四种资源各一项；`phases` 是这种资源 `status.phase` 的全部阶段（02 第 7 节、01 第 4.3 节）；`Tenant`、`HostConfig` 另给 `controlPhases`：组列表、宿主机列表里的 `phase` 是控制面的阶段（组的 `Requested` 到 `Purged`，第 4.6 节；宿主机的 `Registered`、`Enrolling`、`EnrollFailed` 加上 `HostConfig` 的阶段，第 4.3 节），和 `status.phase` 不是同一套；`conditions` 按 02 第 7 节的顺序，`class` 标明是步骤条件还是健康条件。只读，内容随程序版本固定 |
| `GET /api/v1/status` | `attention` 加上阶段为 `Unschedulable` 的组，和组列表一致；另给 `attentionTotal`（`attention` 按组号列，最多 100 组）。`hosts` 每一项加 `tenants`（这台宿主机上没清除的组数）、`capacity: {slotsFree, tenantsFit}`、`writeBlocked`（第 4.1 节「只读模式」那一行的原因，没有时为空）、`proxySwap: {suspended, failStreak}`。`backup` 加 `lastOkAt`：最近一次成功的备份的时间（`lastAt` 照旧是最近一次，含失败的）。`backup` 里的时间一律是 UTC |
| `GET /api/v1/status/brief` | 新加。状态栏用的轻接口，每 15 秒取一次：`{controller: {id, epoch, epochLabel, readOnly, version}, backup: {lastOkAt}}`。M14 加 `portal: {enabled, outstanding, issues, suspended, ending}`，侧边栏的待批数用它 |
| `GET /api/v1/hosts`、`GET /api/v1/hosts/{h}` | 加 `writeBlocked`、`proxySwap: {suspended, failStreak}`、`firewallConfirm: {running, attempt}`（第 3.3 节的确认流程在不在跑，只在控制面的内存里，重启后为空）、`agentUpgrade: {running, version}`（第 3.4 节，同样只在内存里）。详情的 `facts` 改为带 `?facts=1` 才向 agent 现取，平时为空：现在每次取详情都要等 agent，最长 10 秒 |
| `PATCH /api/v1/hosts/{h}/config` | 收 `If-Match: "<generation>"`：和现在的版本号不同时不改，返回 412 `PreconditionFailed`，`details.generation` 是现在的版本号。合并之前比一次，在事务里锁住那一行后再比一次。写法只认带双引号的十进制数，别的返回 400 `SchemaInvalidValue`，`details.field` 为 `If-Match`。还没有 `HostConfig` 时版本号算 0。不带这个头照旧（脚本不受影响）。响应带 `ETag: "<generation>"`，`GET /api/v1/hosts/{h}` 也带，没有 `HostConfig` 时是 `"0"`（08 第 7.21 条） |
| `GET /api/v1/events` | 加 `order=desc`：按事件的时间从新到旧，时间相同按编号；返回 `{items, nextCursor}`，翻页用 `nextCursor` 作下一页的 `cursor`（不透明的字符串），不用 `after`；这一页不满 `limit` 条时 `nextCursor` 为空。缺省照旧按编号从小到大，返回的样子不变。`order` 不是 `asc`、`desc`，正序带 `cursor`，倒序带 `after`，`cursor` 解不开，都返回 400。另加两个筛选参数，两种顺序都能用：`code`（事件代码）、`since`（RFC 3339，只要事件的时间在这之后的） |
| `GET /api/v1/tenants` | 每一行加 `note`、`createdAt`、`accessState`、`generation`、`observedGeneration`（第 4.6 节） |
| `GET /api/v1/tenants/{id}` | `history` 只带最近 20 条（从旧到新，和以前的顺序一样），另给 `historyTotal`；每一条加 `id`。往前翻用 `GET /api/v1/tenants/{id}/history?before=&limit=`（新加，返回 `{items, total}`，从新到旧；`before` 是一条历史的 `id`，只要比它早的；`limit` 缺省 50，最多 200）。这一组在接入点上的主机公钥另存一列，不再每次解开私钥算（05 第 2.3 节） |
| `GET /api/v1/templates` | 每一项加 `usedBy: {tenants, accessPoint}`。`tenants` 是这台宿主机上引用这个模板（作网关或工作 VM 的模板）的组数，只算声明是 `Present` 的，含待删除的；`accessPoint` 是引用它的接入点的名字，接入点已清除或是 `Absent` 时为空。和删除模板时的检查是同一个规则（第 4.4 节）：`tenants` 为 0、`accessPoint` 为空、`default` 为假，才删得掉 |

**第二批**（M9-09）。翻页一律从新到旧，`limit` 缺省 50、最多 200，`before` 是上一页最后一项的标识，只要比它早的；返回 `{items, nextBefore}`，这一页不满 `limit` 时 `nextBefore` 为空。时间一律 UTC：

| 接口 | 说明 |
|---|---|
| `GET /api/v1/audit?before=&limit=&target=&actor=` | 审计日志，按编号从新到旧。每一项 `{id, at, actor, source, method, path, target: {kind, name}, status, errorCode, summary, digest}`：`actor` 是 `token`、`session:<会话标识>`，或 M14 起的 `user:<用户标识>`、`system`（第 4.1 节）；`source` 是来源地址或 `local`（第 4.1 节，2026-12-18 加；之前的行为空串）；没有对象时 `target` 为空；`summary` 是记下来的正文摘要（已去掉密钥，第 4.1 节；不是 JSON 的正文只记字节数），`digest` 是这份摘要的 SHA-256（`sha256:` 加十六进制，和 05 第 2.5 节的 `request_digest` 同一个值），没有正文时为空串。`target` 筛对象的名字（组编号、宿主机名等），`actor` 筛整串相等。`before` 是审计的编号 |
| `GET /api/v1/system/backups?before=&limit=` | 备份记录，按编号从新到旧：`{id, at, file, sizeBytes, sha256, result, epoch, remote}`，`file` 是文件名，不带目录；加 `remote: {at, result}`，是这一份上传到兼容 S3 的存储的时间和结果（`result` 是 `ok` 或错误的第一行，和 `status` 的 `backup.remote.lastResult` 同一种写法），取自 `backups.remote_at`、`remote_result`（05 第 2.5 节）。没上传过的为空。只传最新一份成功的备份（08 第 2.16 条）：备份本身失败的不传；没配置上传或只读时做的，等到能传时如果已经不是最新的一份，就一直不传。上传失败后每小时补传最新一份，更新的是同一行。存储桶里的对象名不逐行记，最近一次的在 `status` 的 `backup.remote.lastObject` |
| `GET /api/v1/artifacts?host=` | M9-08 加（第三档的升级 agent 要用）。读接口。返回 `{installVersion, items, failed}`。`items` 是 `artifacts` 表里登记的 agent 版本，从新到旧（按登记时间，同时登记的按版本号倒序）：`{version, sha256, sizeBytes, schemaRevision, minControllerVersion, addedAt}`，不给签名和文件路径；`schemaRevision`、`minControllerVersion` 表里没填时为空。`installVersion` 是接入和重装（带 `bundledVersion`）时会装的版本，和 `ForInstall` 同一个规则：这个 claudam-control 自己带的版本登记了就是它，否则是最新登记的；一个都没有时为空。`failed` 是 `failed_releases` 表，从新到旧：`{host, version, sha256, reason, at}`；带 `host` 时只给这台宿主机的。升级 agent 时界面列 `items` 供挑选，标出在这台宿主机上失败过的（要勾 `force` 才发，第 4.3 节） |
| `GET /api/v1/actions?host=&target=&kind=&state=&before=&limit=` | 动作记录，按发出的先后从新到旧（动作号是 ULID，按它排）。每一项和 `GET /api/v1/actions/{id}` 一样，另加 `issuedAt`、`finishedAt`（没结束时为空）。`target` 筛对象的名字；`before` 是动作号 |
| `GET /api/v1/proxies/{id}/history?before=&limit=` | 一个代理的状态历史，按编号从新到旧：`{id, at, from, to, tenant, reason, details}`。`from` 在导入那一条为空；`tenant` 是当时分给的组；`details` 是判定的依据（代理的地址、结论、版本号等），不含密码。代理不存在返回 404 |
| `PATCH /api/v1/tenants/{id}` 收 `note` | 备注只在控制面，改它不加版本、不下发；第一档。最多 200 个字符，不能有控制字符，否则 400 `SchemaInvalidValue`，`details.field` 为 `note`；空串就是清掉。`proxy: null` 当作没给。和别的字段一起发时，备注和别的字段在同一个事务里改：别的被拒，备注也不改。返回 `{generation, note}`：只改备注时 `generation` 是现在的版本号（还没调度的组为空）。已清除的组返回 409。检查的先后：组不存在回 404，再查正文（400），再按改的内容查组和宿主机（只改备注时不看宿主机是否停止写入；带别的字段时停止写入回 409 `HostWriteBlocked`）|
| `POST /api/v1/events/ack`；`GET /api/v1/events` 加 `acknowledged=false` | 正文 `{ids: [...]}`，一次 1 到 200 条，标为已看；第一档。已经标过的不改时间，不存在的编号略过。返回 `{acknowledged: n, at}`，`n` 是这一次新标的条数，`at` 是写给它们的时间（UTC），界面拿它就地更新列出的那几条。用 `events.acknowledged_at`（05 第 2.5 节）。`GET /api/v1/events` 的每一条加 `acknowledgedAt`（没标时为空）；带 `acknowledged=false` 只列没标的，带 `acknowledged=true` 只列标过的，两种顺序都能用 |
| `GET /api/v1/sessions`、`DELETE /api/v1/sessions/{id}` | 列出没失效的会话（没撤销、没到空闲期限和最长期限；2026-12-18 起：密码登录的 `operate` 会话，和签发时的管理令牌就是现在的 `read` 会话，空闲期限按各自的那一种算），按建立时间从新到旧：`{id, scope, label, actor, createdAt, lastUsedAt, expiresAt, idleExpiresAt, userAgent, current}`，`current` 标出发请求的这个会话。不返回会话令牌，也不返回它的 SHA-256。`DELETE` 撤销别的会话，第一档，返回 204；只读时也能撤销（和退出一样）；对自己用会返回 409，退出用 `DELETE /api/v1/session`；已经失效或不存在的返回 404，两个请求同时撤销同一个会话时后到的也是 404。要一次撤销全部时换管理令牌（09 第 11 节） |

---

### 4.10 安装项

开通时在工作 VM 里装的东西（08 第 5.16 条；字段和上限在 02 第 4.3 节，表在 05 第 2.3 节）。M10 加，已实现（M10-06），已写进 `api/public/openapi.yaml`。

| 接口 | 请求 | 说明 |
|---|---|---|
| `GET /api/v1/software` | — | 列表，按安装的次序排：`{name, revision, description, requires, verify, timeoutSeconds, scriptSha256, scriptBytes, usedBy, updatedAt}`。不带脚本内容。`usedBy` 是声明里有这一项、还没清除的组数 |
| `GET /api/v1/software/{name}` | — | 上面各项加 `script`。不存在返回 404 |
| `PUT /api/v1/software/{name}` | `{description?, requires?, script, verify, timeoutSeconds?}` | 新建或整份替换。`requires` 是「要先装」的安装项的名字，不给就是没有，见下。`timeoutSeconds` 缺省 600；`description` 最长 200 字节，可以是中文，要是合法的 UTF-8、不能有控制字符，只存在控制面。新建时 `revision` 为 1；`script`、`verify`、`timeoutSeconds` 有一样变了就加一；只改说明或 `requires` 不加；内容全没变返回 200、什么也不改；新建返回 201，其余 200。`script` 里有 `@SERVICE_PORT@` 而别的安装项已经有了，或者写在 `verify` 里：400 `SchemaInvalidValue`，`details.field` 写明是哪一个。名字删掉后再建，修订号从删之前的接着加，不回到 1：VM 里的状态文件按名字和修订号认（04 第 7.3a 节）。返回这一项（不带 `script`）。新建的排在最后。这一次改动让全部安装项合起来超出 02 第 4.3 节的上限（16 项、脚本合计、时限合计）时 400，见下 |
| `PUT /api/v1/software` | `{order: [名字…]}` | 排安装的次序（2026-12-28 加，08 第 5.24 条）。要正好是现有的全部安装项，各一次。返回和 `GET` 一样的列表。次序没变也是 200。不动修订号，不影响已经有声明的组 |
| `DELETE /api/v1/software/{name}?confirm=<名字>` | — | 删除。已经抄进各组声明的不受影响；声明里有它的组，下次用同样的列表 `PATCH` 重抄时报这一项不存在，重装时不再装它。别的安装项还「要先装」它时不删，409 `Conflict`，`details.reason` 为 `RequiredByOthers`，`details.requiredBy` 列出那几项：先改掉它们。返回 204；不存在也返回 204 |

**校验。** 字段不合 02 第 4.3 节的返回 400 `SchemaInvalidValue`，`details.field` 写明是哪个。

**要先装（`requires`）**（2026-12-27 加，08 第 5.23 条）。一项的脚本要用到别的安装项装的东西时，写上它们的名字，如 `meridian` 写 `["nodejs"]`。

- 存的时候核：名字合规、不重复、至多 15 个、不是它自己、都是现有的安装项（不存在的列在 `details.unknown`）、都排在它前面（排在后面的列在 `details.behind`：先调次序再存）。不对的 400 `SchemaInvalidValue`，`details.field` 为 `requires`。要先装的总在前面，所以绕不回自己，不另外查。`requires` 自己的次序没有含义，存的时候按给的存。
- 排次序和用的时候核：排次序（`PUT /api/v1/software`）、`PATCH` 一组的 `software`、开通、重装、付款开组，列表里每一项「要先装」的都要在列表里、排在它前面。不对的 400 `SchemaInvalidValue`，`details.field` 为 `software`（排次序时为 `order`），`details.item` 是哪一项，`details.requires` 列出它缺的或者排在它后面的。控制面不补、不改次序。
- 改 `requires` 不影响已经有声明的组：它不在声明里，不动任何组，那一组下次改安装项时才按新的核。

**次序和合计**（2026-12-28 加，08 第 5.24 条）。每一组都装全部安装项，所以次序和上限管的是整张表：

- 排次序：`order` 里有不存在的、漏了的、重复的，都是 400 `SchemaInvalidValue`，`details.field` 为 `order`，`details.unknown`、`details.missing` 列出名字（多半是别人刚加了或删了一项：刷新再排）。
- 新建、修改：存了之后的项数、脚本合计、时限合计超出 02 第 4.3 节的上限，而且比存之前多了，就是 400，`details.field` 分别为 `name`、`script`、`timeoutSeconds`。已经超了的只许往下改。


**密钥写法的检查。** `script` 和 `verify` 里出现下面几种写法时拒收，返回 400 `SchemaInvalidValue`，`details.field` 为 `script` 或 `verify`，`details.pattern` 写命中的是哪一种，不回显内容：PEM 私钥的头（`-----BEGIN … PRIVATE KEY-----`，`PEMPrivateKey`）；`sk-ant-` 开头的串（`AnthropicKey`）；`ghp_`、`github_pat_` 开头的串（`GitHubToken`）；`AKIA` 加 16 位大写字母数字（`AWSAccessKeyID`）；`xoxb-`、`xoxp-`、`xoxa-`、`xoxs-` 开头的串（`SlackToken`）。「开头」指前面不是字母、数字或下划线，后面至少还有一个字母、数字、连字符或下划线（`AKIA` 那种要正好 16 位）。安装项里不能放密钥（脚本在声明、历史、备份里都是明文），这个检查只是提醒，挡不住所有写法。

**审计。** 记名字、修订号、`requires`、`scriptSha256`，不记脚本内容。审计按请求体记摘要的时候（不经这两条接口自己的摘要），名为 `script` 的字段一律换成 `[redacted]`（按字段名整个比较，`description` 不受影响）。`PATCH` 的审计里 `software` 照记，排次序的记 `order`（都只是名字）。

**仓库里带的两项。** `nodejs`、`meridian`（09 第 12 节），在加这张表的迁移里各插入一次。之后改、删都由你定，以后的版本不会改回去，也不会再插入。加 `requires` 的迁移 18 另给 `meridian` 写上 `["nodejs"]`（两项都还在的话），只此一次，别的内容和修订号都不动。

**会话。** 两条读接口对会话放开，包括只读的会话。`PUT`、`DELETE` 在第二档（11 第 6 节）：改安装项等于决定以后每台新开的工作 VM 里以 root 执行什么。排次序在第一档：执行的还是那几段脚本，排错了能排回来。

### 4.11 服务网址

M13（08 第 5.20 条；方案 `proposals/work-service-access.md`）。从外面访问工作 VM 里的服务时，宿主机的 Caddy 每个请求先问 claudam-control 该转到哪，再自己转。请求和响应的内容不经过 claudam-control。

**内部接口** `GET /internal/service-route`。只给本机的 Caddy 用：不要认证，只在本机名字上收（第 4.1 节），不进 `api/public/openapi.yaml`，不记审计。只读时照常可用。

| | 头 | 内容 |
|---|---|---|
| 请求 | `X-Claudam-Service-Host` | 客户端要的名字，可以带端口号（去掉再看），不分大小写 |
| 请求 | `X-Claudam-Service-Scheme` | `https` 或 `http`；别的、缺了，按 404 |
| 请求 | `X-Forwarded-Uri` | 原来的路径和查询，跳转时用 |
| 200 | `X-Claudam-Upstream` | `<网关的出口地址>:<端口>`，如 `10.200.1.17:3456` |
| 200 | `X-Claudam-Proto` | `http`、`h2c`、`https` |
| 200 | `X-Claudam-Auth` | 只有 Meridian 端口带，值是 `meridian`：转发之前要核对密钥 |
| 308 | `Location` | 端口只收 HTTPS 而来的是 `http`：`https://<编号的小写><端口>.<服务域名>` 加原来的路径和查询。名字按解析出来的编号和端口重新拼，不照抄请求里的；路径不以一个 `/` 开头的（比如 `//` 开头、整个网址）换成 `/` |
| 404 | — | 下面的 `not_found` |

Caddy 总是用 `GET` 问，不带正文。这一问里客户端的头它一个都不带过来，所以租户的凭据不经过 claudam-control；它也不记这些请求的日志。

答案取自内存里的一张表（编号的小写 → 网关的出口地址和各端口的设置），不查库。启动时从库里读出来，读好之前回 503；第一次交付（安装项要的端口从这时起能用）、改服务端口、删除和撤销删除、清除、接管的事务提交之后更新；另外每分钟整个重读一遍兜底。提交之后重读这一组没读成的，先把它从表里去掉（刚关的端口不能还通着），等下一次整个重读补回来。表里只有交付过、没清除、不在待删除、声明为 `Present`、至少开了一个端口的组。端口刚加上、网关还没改完时照样回 200，这时 Caddy 连不上网关，客户端得到 `upstream_unreachable`。

**Meridian 端口**（M14，08 第 8.16 条，13 第 3 节）。这种端口的 200 另带 `X-Claudam-Auth: meridian`，Caddy 看到它就再问一次。路径不在 13 第 3 节的清单里的，第一次就回 404 `path_not_open`。停用了的用户、你停掉的入口、恢复之后还没核对的端口，不在表里，回 404 `not_found`。各组密钥的摘要和路由读在同一张表里，用同一条 SQL 读。

**受管实例**。第一问另回 `X-Claudam-Origin`（租户、目标、工作 VM 代次与凭据版本的非秘密标识）。Caddy 第二问只发往 `/run/claudam-route/origin.sock` 的 `GET /internal/origin`，带上该标识、服务主机名、原始方法、请求路径和用户认证头。两次都校验方法和路径，第二次校验标识与密钥，成功才用回答的 `Authorization` 覆盖原头，同时移除 `X-Api-Key` 和 Cookie。普通 HTTP 监听器不提供这个接口。受管转发和订阅读取均校验专用 CA 和当前实例的证书名称。

**旧实例内部接口** `GET /internal/service-key`。规矩同上一个，只对旧 Meridian 端口问：

| | 头 | 内容 |
|---|---|---|
| 请求 | `X-Claudam-Service-Host` | 同上 |
| 请求 | `X-Api-Key`、`Authorization` | 客户端带来的，原样。后者只认 `Bearer` |
| 200 | — | 对。Caddy 去掉客户端的这两个头再转给 Meridian |
| 401 | — | 没带或不对，见下面的 `invalid_key` |
| 404 | — | 这时已经不是开着的 Meridian 端口，`not_found` |

普通端口不问这一次，所以普通服务的凭据照旧不经过 claudam-control。密钥不进日志，出错时 Caddy 记的那一行也不带请求头。

**平台自己回的错误。** 服务网址上的错误要让调用方分得清是平台回的还是服务回的。平台回的带头 `X-Claudam-Error: <代码>`，正文是 `application/json`：

```
{"error": {"type": "claudam", "code": "not_found", "message": "No service at this address."}}
```

| 代码 | 状态码 | 何时 | 谁回的 |
|---|---|---|---|
| `not_found` | 404 | 名字不合格式；没有这一组；端口没开；组在删除 | claudam-control，Caddy 原样转给客户端 |
| `path_not_open` | 404 | Meridian 端口上，路径不在 13 第 3 节的清单里 | claudam-control，Caddy 原样转 |
| `invalid_key` | 401 | Meridian 端口上，没带密钥或密钥不对 | 同上。正文例外，用 Anthropic 接口的格式：`{"type": "error", "error": {"type": "authentication_error", "message": "invalid x-api-key"}}` |
| `upstream_unreachable` | 503 | 连不上：VM 关着，服务没起或只听了 `127.0.0.1`，到 VM 的协议选错了，网关在改配置或在重建，这一组的并发连接或新建速率到了上限（04 第 6.1 节） | Caddy |
| `route_unavailable` | 503 | claudam-control 没有回答，或者回了 5xx（启动没读好的 503 在内）。它的 5xx 不转给调用方 | Caddy |

`not_found` 的几种情况回得一模一样，不让人借它探哪些组存在。`message` 是固定的英文，不带上游地址。服务自己写的 `X-Claudam-` 开头的响应头由 Caddy 去掉。用 503 不用 502，是因为 Cloudflare 会把源站的 502、504 换成它自己的页面（07 第 2.36 节，08 第 5.22 条）；服务自己回的 502、504 照旧会被换掉。gRPC 的调用方看到的是 503 对应的 `Unavailable`、404 对应的 `Unimplemented`。Cloudflare 自己回的错误（524、52x）不带这个头。

<a id="meridian-api"></a>

### 4.12 用户端的接口

M14（08 第 8.13 条，《12-user-portal.md》）。下面的都有了；开关机、重装、改服务端口前期不开放，只有拒绝。以 `api/user/openapi.yaml` 里有的为准。只在 `CLAUDAM_USER_ORIGIN` 的名字上收，前缀 `/api/user/v1`，另写一份 `api/user/openapi.yaml`。

| 项 | 规定 |
|---|---|
| 认证 | cookie `__Host-claudam_user`（12 第 3.5 节）。不认 `Authorization` 头 |
| 改动请求 | 正文只收 `application/json`，最多 64 KiB；`Origin` 要正好等于 `CLAUDAM_USER_ORIGIN`，不等或没带返回 403（`OriginMismatch`） |
| 检查的顺序 | `Host` → 来源限速 → 写请求的 `Origin` 和内容类型 → 认证、会话限速和账号状态 → 条款版本 → 归属 → 功能开放 → 重新验证 → 只读 → 读正文、参数及事务内复核。公开入口按下表豁免相应步骤。|
| 归属 | 别人的组、已失去归属、已清除和不存在的一律 404 `NotFound`，密钥也一样。改动和返回敏感值时，在同一个事务里再核一次归属、账号状态和会话 |
| 只读 | 修改和取明文（包括登录私钥和 Meridian 密钥）返回 503 `ReadOnly`。登录已有账号、退出、撤销会话、重新验证、普通只读查询保留 |
| 错误 | 第 1.3 节的格式，`details.reason` 在 02 第 7.4 节 |

通用例外和优先级：

- **审计**：写请求记一条，`actor` 是 `user:<用户标识>`，没登录成的为空。摘要只有固定的结果词和标识，不含填的邮箱、正文。`Origin` 不对或正文类型不对的（不是用户自己做的）和被限速的 429 不记：这两样谁都能无限地发，记了只会把审计撑大。
- 条款过期仍可取 `options`、`GET …/me`、`PUT …/me/terms` 和退出，公开法律页可读。其他受保护接口返回 403 `TermsNotAccepted`。只读时不得更新条款。登录结果带已接受版本，页面对比 `options.termsVersion`。
- `canManage=false` 只挡开关机、重装、改服务端口，返回 403 `ViewOnly`，不先弹验证。Meridian 的密钥不受它限制。写操作包含有副作用的 POST、PUT、PATCH、DELETE。无业务正文的写请求发 JSON `{}`。所有用户接口响应均 `Cache-Control: no-store`，禁止记录敏感请求和响应正文。
- `registrationOpen=false` 时只有 09 第 16.3 节的受限演练能建新账号。注册起点和最终建账号事务均核对开放范围及条款版本，拒绝仅因之前已发链接就越过暂停。Google 已有账号登录与已验证绑定不依赖新账号开关。

公开入口（`purpose=link` 及完成绑定仍需原登录用户授权）：

| 接口 | 说明 |
|---|---|
| `GET …/options` | `{registrationOpen, pilotEnabled, emailEnabled, googleEnabled, termsVersion, contact}`，页面据此决定显示什么。`contact` 是联系邮箱（`CLAUDAM_USER_CONTACT`），没设时为 null |
| `POST …/registrations` | `{email, termsVersion}`。开放或演练时统一 202，演练名单外不发注册信；完全关闭时 409（`RegistrationClosed`），没配置 SMTP 时 409（`NotAvailable`） |
| `POST …/registrations/complete` | `{token, password}`。建账号并登录，201。令牌不对、过期、用过都是 400 `SchemaInvalidValue`，`details.field` 为 `token` |
| `POST …/session` | `{email, password}`。登录，种 cookie，200 `{user}`。不对返回 401 `Unauthorized` |
| `POST …/password-resets`、`POST …/password-resets/complete` | `{email}`，一律 202，没配置 SMTP 时 409（`NotAvailable`）；`{token, password}`，204，不自动登录。令牌不对时同上一行；账号已停用的 403（`AccountDisabled`） |
| `POST …/google/start` | `{purpose: login|link}`，返回 `{url}`；`link` 要登录着并验证过，已经绑着一个的 409（`IdentityInUse`）。没配置 Google 时 409（`NotAvailable`） |
| `GET …/google/pending` | 回调之后还差一步时，页面据此显示：`{step, email, passwordAvailable, codeAvailable}`。`step` 是 12 第 3.4 节那张表里的 `terms`、`code`、`prove`、`confirm`；后两项说能用哪种办法证明。靠待办 cookie，没有待办 404 |
| `GET …/google/callback` | Google 跳回来的地址。不看 `Origin`，靠 `state` 和 cookie。总是 303 跳回自己的页面，结果写在 `#google=` 后面，只取 12 第 3.4 节那张表里的值，不带 Google 给的文字 |
| `POST …/google/complete` | `{termsVersion?, password?, code?}`。12 第 3.4 节表里要多一步的几种：同意条款、验证码、证明已有账号是自己的。`{sendCode: true}` 是发验证码。由 12 第 3.4 节的短期待办 cookie 关联，成功或取消即清除。登录着绑定时正文是 `{}`，要登录着、10 分钟内验证过。成功 200 `{user}`，除绑定外同时种会话 cookie；`sendCode` 一律 202；取消用 `{cancel: true}`，返回 204。验证码不对 400 `SchemaInvalidValue`（`details.field` 为 `code`）；密码不对 401 `Unauthorized`；待办没有、过期、用过或情况已变 400 `SchemaInvalidValue`（`details.field` 为 `pending`），页面请他重新开始；`RegistrationClosed`、`AccountDisabled`、`IdentityInUse` 按 02 第 7.4 节 |

要登录的：

| 接口 | 说明 |
|---|---|
| `GET …/me`、`DELETE …/me` | `{id, email, hasPassword, googleLinked, termsVersion, tenantLimit, verifiedUntil}`；注销账号（重新验证，正文 `confirm` 为自己的邮箱） |
| `DELETE …/session`；`GET …/sessions`、`DELETE …/sessions/{id}` | 退出；登录中的设备、撤销 |
| `POST …/reauth/code`、`POST …/reauth` | 发验证码，202，只给没有密码的账号，有密码的和没配置 SMTP 时 409（`NotAvailable`）；`{password}` 或 `{code}`，只给一样，对了从现在起 10 分钟有效 |
| `PUT …/me/password`、`DELETE …/me/google`、`PUT …/me/terms` | 设或改密码（`{password}`，200 返回和 `GET …/me` 一样的）、解绑 Google（200，返回同上；没绑过 404）（都要重新验证）；同意新版条款 |
| `GET …/software` | 会装好的安装项，按安装的次序：`{items:[{name, description}]}`。只给看，不能选（08 第 5.24 条） |
| `GET …/products`、`POST …/orders`、`GET …/orders`、`GET …/orders/{id}` | 公开目录、幂等购买和本人订单。可继续付款、撤单或回查，详见[用户 OpenAPI](../api/user/openapi.yaml) |
| `GET …/environments`、`GET …/environments/{id}` | 自己的组。环境对象字段见下表。排队、准备、已交付、删除中的可用信息分别显示 |
| `GET …/environments/{id}/meridian` | `{state, baseUrl, maxKeys}`，见下文。没有标记过端口也返回 |
| `GET …/environments/{id}/subscriptions` | `{observedAt, items}`，见下文。没有能用的入口，或者连不上、读不成，都是 503 `Unavailable`（`MeridianUnavailable`）；确认没有订阅才返回空列表 |
| `GET …/environments/{id}/api-keys` | `{items}`，新的在前，不含内容 |
| `POST …/environments/{id}/api-keys` | 创建，`{name}`，201 返回 `{key, value}`。重新验证。名称不合 13 第 4 节的 400，`details.field` 为 `name`；满 10 把 409（`KeyLimitReached`）；没有能用的入口 409（`NotAvailable`） |
| `POST …/environments/{id}/api-keys/{keyId}/rotate` | 换一个值，200 返回 `{key, value}`，旧值当即无效。重新验证。没有能用的入口 409（`NotAvailable`） |
| `POST …/environments/{id}/api-keys/{keyId}/reveal` | 再看一次，200 返回 `{key, value}`。重新验证，先写审计再给 |
| `DELETE …/environments/{id}/api-keys/{keyId}` | 删除，204，当即无效。重新验证。入口停着时也能删 |
| `PUT`、`DELETE …/environments/{id}/access-key` | 登记自己的公钥（`{publicKey}`，200 返回 `{access}`）、撤销（204，没有也算成功）。重新验证。公钥不合规矩 400，`details.field` 为 `publicKey`。组在删除中、所在宿主机停止写入时 409（`NotAvailable`），下一行也一样 |
| `POST …/environments/{id}/actions/generate-access-key`；`POST …/environments/{id}/credentials/access-key/reveal`；`DELETE …/environments/{id}/credentials/access-key` | 重新生成（200 返回 `{access}`，不含私钥）；看存着的私钥；删掉它（204，没有也算成功）。都要重新验证。看私钥先写审计再给，返回 `{fingerprint, privateKey}`，没有存着的 404（`NoStoredKey`）。用 `POST` 而不是管理端的 `GET`：租户的网页和用户端同站，`GET` 不核 `Origin`，它们能替登录着的用户触发，私钥虽读不到，审计会被写乱 |
| `POST …/environments/{id}/actions/start`、`stop` | 开机、关机，202。开机的做法在 12 第 7 节 |
| `POST …/environments/{id}/actions/reset` | 重装。正文 `{confirm: <编号>, software?}`，重新验证。次数到了 429（`ResetLimit`） |
| `PUT …/environments/{id}/services` | 同第 4.6 节的整表替换。有新开的端口、或改成收明文时要重新验证。被 02 第 7.4 节那张表挡住的返回 409（`NotAvailable`） |
| `GET …/activity`、`GET …/announcements` | 自己的操作记录，新的在前，最近 100 条，来自审计；公告 |

**环境字段**（M14-04 固化到用户 OpenAPI，M14-09 生成前端类型）。时间为 UTC 的 RFC 3339，`?` 表示响应允许省略，`null` 表示字段存在但值未知或不适用。原型中的手写类型随后同步。

| 项 | 用户端返回 |
|---|---|
| 基本 | `id, state, power, egressIP, resources:{cores,memoryMiB,diskGiB}, software, deliveredAt, deleteAfter?`。状态取 12 第 6 节。未分配时电源、出口、规格或交付时间可为 null。安装项只给名称数组：没交付时是声明里的（还没调度的是空的），交付后是这台工作 VM 里真装成的，管理员后来改了、还没重装的不算 |
| 连接 | `access:{state,login,knownHosts,keyFingerprint,keySource,privateKeyStored}`。状态为 `Connectable`、`Preparing`、`Unavailable`。没有连接资料时 login、knownHosts 为 null，没交付的也是。来源为 `generated`、`own` 或 null，撤销后指纹为 null、私钥标记为假 |
| 服务 | `services:[{port,protocol,plainHttp,note,url,live}]`、`canManage,canOpenPorts,plainHttpAvailable`。未开端口为空数组。没设 `CLAUDAM_SERVICE_DOMAIN` 时 `url` 为 null。首期前两个开关为假。停着的端口 `live` 为假，标成 Meridian 的另有 `meridian: true` |
| 后续 | 开放重装后才给 `resetsLeft,resetAvailableAt?`，未返回不能解释为次数耗尽 |

`access.state` 和 `power` 怎么从现有状态换算，见 12 第 7 节的表。

**其余对象**，和已确认的原型一致：

| 对象 | 字段 |
|---|---|
| 登录中的设备 | `{id, client, address, lastUsedAt, current}`。`client` 由控制面从 `User-Agent` 归成「浏览器 · 系统」，认不出的写「未知设备」 |
| 订单 | 产品快照、付款状态、交付进度、本人环境编号、服务起止。环境另有可选 `term` 字段 |
| 公告 | `{id, title, body, publishedAt}`。`publishedAt` 是开始时间；没到开始时间、过了结束时间的不给 |
| 操作记录 | `{id, at, text, address}`。`text` 由控制面从审计的接口和结果换成固定的一句话，不带请求摘要；没有对应句子的不给，没做成的也不给，只有验证身份时填错的例外（可能是别人在试）。`id` 不是审计的编号：那是全平台连着数的，会让人看出别处有多忙 |

**Meridian 字段**（13 第 2～6 节）：

| 对象 | 字段与含义 |
|---|---|
| 入口 | `{state, baseUrl, maxKeys}`。`state`：`NotSet`，没有标成 Meridian 的端口；`Preparing`，端口刚开，网关还没改完；`Ready`；`Closed`，入口停着（你停掉的、恢复后没核对的、环境在删除的，不告诉用户是哪一种）。`baseUrl` 是 HTTPS 根地址，`Preparing` 和 `Ready` 时给，其余为 null。`maxKeys` 是 10。平台不查 VM 里的 Meridian 起没起来 |
| 密钥 | `{id, name, suffix, createdAt, rotatedAt, lastUsedAt}`。`suffix` 是当前值的最后 4 个字符。后两个可空，轮换之后 `lastUsedAt` 清空 |
| 订阅 | `{id, name, current, plan, account, connected, fiveHour, sevenDay}`。`id` 只在这一次回答里用来区分，不是账号标识。`plan`、`account`（遮住的邮箱）可空。窗口为 null，或 `{utilization, resetsAt}`，两个值都可空，比例 0 到 1，超过 1 按 1 给 |

`observedAt` 取各订阅真正取数的时刻里最早的一个；一个都没有时是这次读的时刻。改动都是当场做完的，没有「处理中」；请求发出后没收到回答的，页面重新取列表看结果。

### 4.13 管用户端的接口

M14。在 `/api/v1` 下，规矩同第 4.1、4.9 节，档在 11 第 6 节。用户端关着时这些照常能用。管理写路由仍受第 4.1 节只读与重新验证规则约束。

| 接口 | 说明 |
|---|---|
| `GET /api/v1/users?state=&q=&before=&limit=`、`GET /api/v1/users/{id}` | 用户，新的在前：`{id, email, hasPassword, googleLinked, disabledAt, tenantLimit, tenants:[{id, phase, ownershipState}], createdAt, lastLoginAt}`。`state` 是 `Active` 或 `Disabled`；`q` 是邮箱的一段，或完整的标识；`before` 是上一页最后一个的标识。`tenants` 是归在他名下、没删掉的，交接中的也列 |
| `PATCH /api/v1/users/{id}` | `{disabled?, tenantLimit?}`。停用在同一个事务里作废全部会话和他名下各组的 Meridian 密钥，这些组的 Meridian 入口停着。恢复账号不恢复旧密钥。组数上限 0 到 20 |
| `DELETE /api/v1/users/{id}?confirm=<用户标识>` | 删除账号，规则同用户自己注销 |
| `/api/v1/products`、`/api/v1/orders`、`/api/v1/payments` | 产品维护、查单和异常处理、付款设置。详见[管理 OpenAPI](../api/public/openapi.yaml) |
| `GET /api/v1/payments/stripe`；`PUT`、`DELETE /api/v1/payments/stripe/{mode}` | Stripe 的密钥，`mode` 是 `test` 或 `live`。`PUT` 正文 `{apiKey?, webhookSecret?}`，只写不读，不给的沿用。带 `apiKey` 时先向 Stripe 核对再保存，连不上回 503。`GET` 返回两套各自设了什么、要登记的回调地址、事件和接口版本。`DELETE` 要 `?confirm=stripe-test` 或 `stripe-live`。被挡的原因见 02 第 7.4 节 |
| `PUT /api/v1/tenants/{id}/owner` | `{user: <用户标识>或 null}`。手动指派不受组数上限限制，不能给停用用户。相同归属幂等。现在没有归属的直接生效，200。跨用户转交或解除进入交接，202；重复提交相同目标返回进度，换目标 409 `OwnershipPending`；完成后再提交是 200。交接中只能把目标改成 `null`。`user` 必须给，不给的 400。返回 `{owner, ownership}`，同组详情。待删除、正在删除、已清除的组 409。这一组的内容怎么处理见 05 第 2.8 节 |
| 组的 Meridian 入口 | 在第 4.6 节：`PUT …/services` 里标记，`PUT …/meridian/frozen` 停掉和恢复，`services.meridianKeys` 看有几把。没有管理员创建、查看、删除用户密钥的接口 |
| `GET`、`PUT`、`DELETE /api/v1/system/mail`；`POST /api/v1/system/mail/test` | SMTP 的配置：`{host, port, security, username, password, from, fromName?}`。密码只写不读，返回里是 `passwordSet`；没配置时 `GET` 返回 `null`。修改时不给密码就沿用；换了服务器（`host`）或用户名必须重给密码，否则 400 `SchemaMissingField`。`DELETE` 要 `?confirm=mail`。测试：同样的正文加 `to`，发一封到这个地址，不保存配置，返回 `{result, code?}` |
| `GET`、`PUT`、`DELETE /api/v1/system/google-login` | Google 的客户端标识和密钥：`{clientId, clientSecret}`。密钥只写不读，标识没变时可以不给，沿用原来的。返回 `{clientId, secretSet, redirectUri}`：没配置时 `clientId` 是 `null`；`redirectUri` 是要在 Google 那边登记的回调地址，没设 `CLAUDAM_USER_ORIGIN` 时是 `null`。`DELETE` 要 `?confirm=google-login` |
| `GET`、`PUT /api/v1/system/registration` | `PUT` 正文 `{open}`，`GET` 返回 `{open,pilotEnabled}`。默认关闭。演练期间拒绝设为公开（409 `NotAvailable`）。只挡新账号，不影响已有的 |
| `GET`、`POST /api/v1/announcements`；`PATCH`、`DELETE /api/v1/announcements/{id}` | 公告：`{id, title, body, startsAt, endsAt, createdAt, updatedAt}`。`GET` 返回 `{items, recipients}`，`recipients` 是现在勾发邮件会发给几个人（没停用的用户）。新建给 `{title, body, startsAt?, endsAt?, sendMail?}`，开始时间不给就是现在，201。修改给要改的，`endsAt` 给 `null` 是去掉结束时间。标题 1 到 100 个字符、一行；正文 1 到 5000 个字符，纯文本。邮件只在新建时勾，到开始时间才发；发出之前改了公告，发改过的，删掉或已经结束的不发 |

**邮件的结果**：测试的 `result` 和 `CP_MAIL_FAILED` 的 `details.class` 取同一组值：`ok`（只有测试有）、`Unreachable`（连不上）、`Timeout`（30 秒内没做完）、`TLSFailed`（证书不对或握手失败）、`NoStartTLS`（服务器不给 `STARTTLS`）、`AuthFailed`（不认用户名和密码，或没有能用的认证方式）、`Refused`（服务器拒收发件人、收件人或正文）、`ProtocolError`（回的不是 SMTP，或中途断开）。事件另有 `Internal`（控制面自己的问题，例如解不开存着的密码，原因在日志里）。`code` 是服务器回的三位数字，没有就不给。服务器回的文字不给，也不记

另外：`GET /api/v1/status` 和 `status/brief` 加 `portal: {enabled, outstanding, issues, suspended, ending}`；组列表和详情加 `owner: {id, email}|null`，列表可按 `owner` 筛。组详情还给 `ownership: {state, version, startedAt, nextOwner: {id, email}|null, cleanup: {ssh, services, data}|null}`（05 第 2.8 节）。`cleanup` 只在交接中有，三项各是 `Done` 或 `Pending`。管理端路由权限见 11 第 6 节。

### 4.14 控制面读 Meridian

读哪三个路径、怎么连、怎么整理，在 13 第 6 节。这是 claudam-control 自己发出去的请求，不是给别人调的接口。连的是本组网关的服务端口（07 第 2.35 节），所以控制面要在宿主机上；在你电脑上跑的那一份读不到，回 `MeridianUnavailable`。

---

## 5. 控制面的配置

环境变量。你电脑上在 Compose 里给出；装在宿主机上时写在 `/etc/claudam/control.env`，由 systemd 单元读（09 第 13 节）。

| 项 | 默认 | 说明 |
|---|---|---|
| `CLAUDAM_ORIGIN_SOCKET` | 空 | 宿主机上的控制面单元设为 `/run/claudam-route/origin.sock`，只为受管 Meridian 提供第二次鉴权。为空时不启动该接口，受管转发不可用。 |
| `CLAUDAM_LISTEN` | `0.0.0.0:7080`（容器内） | 宿主机一侧由端口映射限制到 127.0.0.1 |
| `CLAUDAM_DATABASE_URL` | `postgres://claudam:…@db:5432/claudam` | 也可以用 `CLAUDAM_DATABASE_URL_FILE` 指向一个文件（Compose 的 secrets），两者都给时以前者为准 |
| `CLAUDAM_KEYS_DIR` | `/keys` | 挂载你电脑上的密钥目录 |
| `CLAUDAM_BACKUP_DIR` | `/backups` | 挂载你电脑上的备份目录 |
| `CLAUDAM_BACKUP_SCHEDULE` | `24h,14` | 格式是「间隔,保留份数」：间隔用 Go 的时长写法（`24h`、`12h`），间隔为 `0` 时不做定时备份。启动时和之后每小时看一次：最近一次成功的备份早于一个间隔就做一次。备份文件用密钥目录里的 `backup.pub` 加密；对应的恢复密钥不在这台电脑上。格式是 age 的 X25519 接收方：`backup.pub` 是接收方公钥，恢复密钥是对应的身份串，用标准的 `age` 工具就能解开，不需要 claudam-control |
| `CLAUDAM_AGENT_PROXY` | 空 | 例如 `socks5://host.docker.internal:7890` |
| `CLAUDAM_DELETE_GRACE_SECONDS` | 86400 | |
| `CLAUDAM_PROXY_MAX_SWAPS` | 3 | |
| `CLAUDAM_PROXY_BREAKER` | 4 | 连续多少个代理失败后熔断 |
| `CLAUDAM_RECONCILE_INTERVAL` | 600 秒 | |
| `CLAUDAM_ARTIFACTS_DIR` | `/opt/claudam/agents` | 镜像里带的 agent 程序，布局是 `<版本>/claudam-agent` |
| `CLAUDAM_RECORDINGS_DIR` | 空（不录制） | 接入时预检录制的 PVE 响应存到这里（《04》第 10.1 节第 9 步）。Compose 里给 `/recordings`，挂载你电脑上的目录 |
| `CLAUDAM_LOCAL_HOSTS` | `127.0.0.1:7080,localhost:7080` | 2026-12-18 加。第 4.1 节的本机名字：管理令牌和会话都认。逗号分隔，每项去掉首尾的空白 |
| `CLAUDAM_PUBLIC_HOSTS` | 空 | 2026-12-18 加。第 4.1 节的公网名字：只认会话，登录只在这里收。宿主机上是域名；你电脑上的 Compose 是 `claudam.localhost:7088`。和上一项不能有重复 |
| `CLAUDAM_SERVICE_DOMAIN` | 空 | M13 加。服务网址用的域名（第 4.11 节），只写域名本身，如 `claudam.example`：不带通配、端口和协议，小写；写错了拒绝启动。空着就是整个功能关着。宿主机上 `claudam-web` 也读它。和 `CLAUDAM_PUBLIC_HOSTS` 互不相干：界面没搬到 `admin.` 之前两者是同一个域名 |
| `CLAUDAM_MAIN_DOMAIN`、`CLAUDAM_MAIN_SITE` | 空 | M14 加，只有宿主机上的 `claudam-web` 读，claudam-control 不看。界面有自己的名字时，主域名是哪个、现在给什么（`closed` 是「还没开放」的页面，`portal` 是用户端），由部署器写（11 第 2.4 节） |
| `CLAUDAM_USER_ORIGIN` | 空 | M14 加。用户端的地址，协议加名字加可有的端口，如 `https://claudam.example`，不带路径（第 4.12 节）。空着就是用户端整个关着。`http://` 只许名字是 `localhost` 或以 `.localhost` 结尾；和 `CLAUDAM_LOCAL_HOSTS`、`CLAUDAM_PUBLIC_HOSTS` 有重复时拒绝启动 |
| `CLAUDAM_USER_CONTACT` | 空 | M14 加。用户端页面上「联系我们」用的邮箱，任何人都看得到，所以不要填你平时用的那个。只写一个地址，写错了拒绝启动；空着时页面不显示这个按钮，只写「联系管理员」 |
| `CLAUDAM_USER_PILOT_EMAILS_FILE` | 空 | 09 第 16.3 节。受限演练允许的已核验邮箱，来自本地只读文件，不进仓库、构建产物、响应或日志。文件读不了、有一行不是地址、一个地址都没有时，控制面照常启动，但谁也注册不了，原因（不带内容）在日志里。设了它就不能打开公开注册 |
| `CLAUDAM_USER_SESSION_IDLE`、`CLAUDAM_USER_SESSION_MAX` | `168h`、`720h` | M14 加。用户会话的空闲期限、最长期限 |
| `CLAUDAM_ALLOWED_HOSTS` | — | 2026-12-18 起不再读：设了它 claudam-control 拒绝启动，提示改成上面两项（它原来的值都是本机名字，界面的那个要挪到 `CLAUDAM_PUBLIC_HOSTS`） |
| `CLAUDAM_SESSION_IDLE` | `30m` | 能改的会话（密码登录的）空闲多久失效，Go 的时长写法。M9 时缺省 `168h`，2026-12-18 改（08 第 8.11 条） |
| `CLAUDAM_SESSION_MAX` | `12h` | 能改的会话从建立起最长多久。M9 时缺省 `720h`，2026-12-18 改 |
| `CLAUDAM_READ_SESSION_IDLE` | `168h` | 2026-12-18 加。只读的会话（管理令牌换的）空闲多久失效 |
| `CLAUDAM_READ_SESSION_MAX` | `720h` | 2026-12-18 加。只读的会话最长多久 |
| `CLAUDAM_EXTERNAL_CHECKS` | `on` | 2026-12-18 加。`off` 时防火墙事务和 agent 升级只在本机确认、结果标明，接入点各组端口的探测不跑（第 3.2a、3.3、3.4 节，08 第 1.17 条）。装在宿主机上时是 `off`。只收 `on`、`off`。代码里留 `TODO(owner)`：以后做外部确认时改回 `on` |

备份上传到兼容 S3 的存储的配置不用环境变量：存在数据库里（05 第 2.5 节），经第 4.2 节的 `system/backup-remote` 改，改了不用重启。只读时不上传，也不能改（08 第 2.16 条）。M14 的 SMTP 和 Google 登录的配置同样在数据库里（第 4.13 节）。

密钥目录的内容：`master.key`（数据库里密钥列的加密密钥）、`ca-agents.key`、`ca-agents.crt`、`ca-control.key`、`ca-control.crt`、`client.key`、`client.crt`、`ssh/id_ed25519`、`release-signing.key`、`admin.token`、`instance.json`（实例标识与代际号）、`backup.pub`（备份加密用的公钥）；客户端证书续期没走完时还有 `client-prev.crt`、`client-prev.key`（第 3.6 节，可选）。首次启动时如果目录是空的就全部生成；目录非空而缺文件则拒绝启动。首次生成时，备份的恢复密钥（`backup.pub` 对应的私钥）在启动日志里显示一次，由你抄走另存，之后不留在这台电脑上。

**agent 程序的登记与签名。** claudam-control 的镜像里带着各版本的 agent 程序（linux/amd64）。每次启动时扫描这个目录：还没登记的版本，算 sha256，用密钥目录里的 `release-signing.key` 签名，写入 `artifacts` 表；已登记的不重签；版本号相同而文件指纹不同的，不覆盖已有记录，拒绝登记并写日志。签名不在构建镜像时做，因为签名私钥是首次启动时才在你的电脑上生成的。

---

## 变更记录

2026-12-09：首版，随 v0.4 设计包。

2026-12-09：开工前补细节（10 第 7 节）。第 5 节写明备份的加密格式（age），以及 agent 程序在 cc-control 启动时登记并签名。

2026-12-09：实现 M1 时补：第 2.8 节写明接管接口在代际号等于已见最大值时的行为（重复调用，返回清单）。

2026-12-09：实现 M1 时补：第 5 节加 `CC_DATABASE_URL_FILE`、`CC_ARTIFACTS_DIR`、`CC_ALLOWED_HOSTS` 三项。

2026-12-09：实现 M2 时补：`POST /api/v1/hosts` 加 `name`（节点名）和可省的 `wanBridge`。原请求里没有节点名，而宿主机以节点名为主键、`agent.yaml` 要写它；控制面在登记时无法不登录就读到它。

2026-12-09：实现 M2 时补：第 5 节加 `CC_RECORDINGS_DIR`。

2026-12-08：实现 M3 时补：第 3.3 节写明流程进度只在内存里（cc-control 中途重启时由 agent 回退、不自动再试）、同一宿主机只跑一个流程，以及两个事件代码。

2026-12-08：实现 M3 时补：第 4.3 节写明 `PATCH …/config` 在没有 `HostConfig` 时以初始值为底生成第 1 版（接入不自动下发），以及它的返回值。

2026-12-08：实现 M4 时补：第 3.5 节写明设为 `Absent` 的 `Template` 排在 `Tenant` 之后下发。

2026-12-08：实现 M4 时补：第 4.4 节写明名字与临时地址的分配规则、返回值、`retry` 的 `host` 参数、默认模板不能删、设默认模板的前提。

2026-12-08：实现 M5 时补：第 3.2 节写明清除（终态资源的 `DELETE`）与密钥清理的条件。

2026-12-08：实现 M6 时补：第 3.1 节写明控制面发给 agent 的请求的硬性时限和超时后的处理（环境类故障「控制面每个请求都超时」）。

2026-12-08：实现 M7 时补：第 5 节写明 `CC_BACKUP_SCHEDULE` 的格式和定时规则。
2026-12-08：实现 M7 时补：第 4.1 节写明只读时备份接口照常可用。
2026-12-08：实现 M7 时补：第 3.7 节写明接管的细节（代际号取值、每台宿主机一个事务、导回的组怎么补齐、暂不下发的资源怎么决定、返回格式）；第 4.2 节加 `held` 和决定接口。
2026-12-08：实现 M7 时补：第 3.4 节写明控制面一侧的升级流程（前置检查、重连节奏、成功与失败的判定、事件）。
2026-12-08：实现 M7 时补：第 3.6 节写明续期的检查时机、中途崩溃的处理、控制面证书轮换的状态放在哪；第 5 节密钥目录加可选的 `client-prev.*`。

2026-12-08：负责人定：第 3.6 节两种证书都在剩余有效期不足 30 天时续期（原为不足一半）。

2026-12-09：R1 后补：`GET /v1/facts` 加 `physicalDisks`，列出隔着 RAID 卡读到的物理盘（`device` 形如 `megaraid,0`）；`disks` 里的虚拟盘读不到健康数据时 `health` 为 `unknown`（04 第 4.7 节）。

2026-12-09：负责人同意：第 4.3 节加 `POST …/actions/probe-trial`，由控制面经 SSH 启动预检试写，取代在宿主机上手动运行 `cc-agent probe --trial`（R2 用）。

2026-12-09：R3 后补：`GET /v1/facts` 的 `storage` 写明列哪些存储：`local`、`local-lvm` 和当前声明的数据盘（原实现漏了数据盘）。

2026-12-09：R3 后补：`GET /v1/facts` 的 `cpu.threads` 写明是本机在线的逻辑 CPU 数（PVE 节点状态的值按进程缓存，07 第 2.7 节）。

2026-12-09：第 3.4 节控制面一侧补：升级成功后记下新版本并让会话重连。R3 后升级到 6a97454 时会话没断，控制面一直显示旧版本。

2026-12-09：`POST /api/v1/proxies/import` 跳过账号或密码不是合法 UTF-8 的行。

2026-12-10：第 3.1 节第 3 步写明状态长轮询每次正常返回都记联系时间，没有变化的也记。原来只在有变化时记，空闲的宿主机 10 分钟后在调度里成了离线（07 第 2.12 节）。

2026-12-13：第 3.7 节「每台宿主机」改为先清墓碑、释放号位和代理，再导入。原来在同一个事务里先导入、提交后才释放，备份后删一组再开一组（新组拿同一个号位）时导入必然冲突（R12 第 3 步）。返回的 `purged` 也列出只读期间已记清除、这次才释放的组。

2026-12-13：第 3.1 节写明重连间隔何时归零：会话连上后持续了至少 60 秒就归零。原来的实现只在计划内重启会话时归零，正常会话断开后不归零，累计断过几次后每次重连都等满上限；上限也停在 64 秒而不是 60 秒（R12 第 8 步，重装 agent 后约 64 秒才重连）。

2026-12-13：第 4.3 节 `reinstall-agent` 默认装 agent 现在的版本，加 `bundledVersion` 选项装控制面带的版本。原来总是装控制面带的版本，等于绕过试用期升级（R12 第 8 步把 agent 从 `0e1dec8` 换成了 `6704450`；负责人定）。

2026-12-13：第 3.7 节代际号带随机后缀，算新值时也看 agent 拒绝时报的代际号，返回带 `epochLabel`、`agentEpoch`；第 4.1 节被 agent 拒绝的任何请求都让控制面转为只读；第 4.2 节 `status` 带 `epochLabel`（R12 第 4、5 步；负责人定）。

2026-12-13：第 4.6 节组列表带 `reason`，`attention` 也看 `status.waiting.overdue`；第 4.2 节 `status` 的 `attention` 同样（02 第 4.2 节；负责人定）。

2026-12-14：第 3.5 节写明重新播种时交付过的工作 VM 按标记里的 `delivered` 认领，以及补不回来的几项。

2026-12-14：第 3.5 节补两处：新库的防火墙基线在收到 `HostConfig` 后认领；状态镜像按库区分，新库的状态覆盖旧库的（演练发现：新库的状态序号从 0 起，被旧行的大序号挡住，控制面一直显示换库前的状态）。

2026-12-14：第 4.6 节组列表的 `reason`：`Degraded` 时是第一个为假的健康条件（`<条件>/<原因>`），`/status` 的 `attention` 同样（负责人定）。

2026-12-14：加平台接入点（08 第 5.11 到 5.13 条）。第 2.1 节 `counts` 加 `AccessPoint`；第 2.2、3.2 节清除认 `AccessPoint` 的 `Deleted`；加第 3.2a 节（下发接入点、账号列表的重算、存工作 VM 的主机公钥）；第 4.2 节宿主机总览加 `accessPoint`；第 4.4 节模板加角色 `Access`；第 4.6 节加 `access-key` 的登记和撤销、组详情加 `access`、平台私钥不提供取用；第 4.7 节；加第 4.8 节。

2026-12-14：负责人把外面怎么连到接入点改选甲（08 第 5.12 条）：第 3.2a 节去掉隧道私钥、加控制面从外面测公网端口；第 4.2 节 `accessPoint` 改带 `externalCheck`；第 4.6 节 `login`、`knownHosts` 用宿主机的公网地址；第 4.8 节接口改为设置对外端口，去掉隧道参数；加事件 `CP_ACCESS_UNREACHABLE`、`CP_ACCESS_REACHABLE`（02 第 8 节）。

2026-12-14：每组一个对外端口、每组一把主机密钥（08 第 5.14 条）：第 3.2a 节下发每组的 `aphost-<编号>`、从外面按账号测各组的端口；第 4.2 节 `accessPoint.externalCheck` 改为汇总；第 4.6 节 `access` 加 `port`、`externalCheck`，登记公钥时补生成主机私钥；第 4.7 节；第 4.8 节 `exposure.port` 改为 `exposure.basePort`（缺省 20000），不再生成宿主机级的主机私钥。

2026-12-14：实现 M8-06 时补：第 3.2a 节写明哪些声明和密钥要修订号 2、调度只看修订号 1、没发的列在宿主机详情的 `agent.tooOldFor`（第 4.3 节）；重算账号列表加「`spec.state` 为 `Present`」「控制面存着平台私钥」两条，先取宿主机的接入点锁再读各组；两条私钥密钥的版本号（原先没写，固定用 1 时被清理过的版本加不回来）；从外面测的端口来源、重试、并发、`Inconclusive` 的判法（先连 8006）和事件比较的对象。第 3.2 节密钥清理记 `purged_at` 时再核对引用，修订号不够而没发的资源不挡清理。第 3.7 节加导回的 `AccessPoint`。第 4.4 节模板被接入点引用时也不能删。第 4.6 节 `access` 的 `Inactive` 原因的取值和判断顺序、`Pending` 的两种情形、还没调度的组登记公钥、注释的字符限制、审计只记类型和指纹。第 4.8 节 `PATCH` 的模板和规格校验、错误码、`Absent` 时 409、`DELETE` 的返回，`PATCH` 返回的 `spec.accounts` 和 `GET` 一样不带公钥；末尾「主机私钥每台宿主机一把」是 08 第 5.14 条之前的旧说法，改为每组一把。

2026-12-14：实现 M8-06 时补：第 4.2 节写明 `accessPoint` 的 `externalCheck.result` 取值和为空的情形；第 3.2a 节没有结论的账号按「通过」算（原写法下新账号第一次就不通不记事件）。

2026-12-15：加管理界面（08 第 1.9、2.15、8.6 条，《11-web-admin.md》）：第 4.1 节认证加会话 cookie、`Host` 头和跨域两行加注、加「缓存」一行、审计加 `actor`；第 4.2 节写明 `criticalSince` 的取法；第 4.6 节组列表加三项；加第 4.9 节（会话、用 cookie 的请求、第一批和第二批接口）；第 5 节加 `CC_PUBLIC_ORIGIN`、`CC_SESSION_IDLE`、`CC_SESSION_MAX`。都还没实现，`api/public/openapi.yaml` 等实现时改。

2026-12-16：第 4.2 节加 `system/backup-remote` 的三个接口，`status` 的 `backup` 和 `system/backup` 的返回加 `remote`；第 5 节写明上传的配置在数据库里（08 第 2.16 条）。

2026-12-16：第 3.1 节写明连接状态按联系时间算；第 3.2 节加「动作」一段（只在有效期内发、过期不发，所以 agent 清掉 90 天前的动作记录后同一个动作号不会再执行）；第 4.2 节写明 `connection` 的取值是 `Online`、`Stale`、`Offline`（代码原来给 `Connected`、`Disconnected`、`NeverConnected`），`criticalSince` 按事件的时间排；第 4.3 节 `DELETE /api/v1/hosts/{h}` 标为还没实现，OpenAPI 里删掉这一条；第 4.9 节第一批去掉 `criticalSince` 一行（已单独修了）。依据：方案 `docs/proposals/web-admin.md` 第 12 节第 1 到 3 条，负责人定按建议做。

2026-12-16：第 4.6 节组列表的 `attention` 也看 `Deleting` 而原因以 `Delete/` 开头的组；删除失败的错误在组详情的 `status.failed`（02 第 4.2 节；负责人定）。第 4.2 节总览接口的 `attention` 同样。

2026-12-16：管理界面的认证改为请求头带会话令牌（08 第 8.6 条；负责人定）：第 4.1 节认证一行改写；第 4.9 节会话一段重写，去掉 cookie 认证和同源检查，加 `scope`、`label`、会话令牌的认证顺序和放行表（08 第 8.8 条），换管理令牌后会话失效（08 第 8.9 条）；第 5 节去掉 `CC_PUBLIC_ORIGIN`。按审查的推荐：第一批加 `status` 的几个字段和 `Unschedulable`、`status/brief`、宿主机的几项内存状态、`facts` 改为按需取、`PATCH config` 收 `If-Match`（08 第 7.21 条）、事件按时间倒着翻页用游标、组列表加两个版本号、组历史分页、先认证再读正文、`CC_ALLOWED_HOSTS` 去空白；第二批的确认改为一次多条，动作和审计的列表加筛选；第 4.1 节「确认」一行写明例外，「缓存」一行加 `nosniff`；第 4.2 节写明事件按编号是到达的顺序。

2026-12-16：第 4.9 节第一批加模板列表的 `usedBy`（被几组、哪个接入点用着），第二批的备份记录加每一份的上传结果 `remote`；第 4.4 节删除模板一行写明在用的规则和默认模板返回 `Conflict`（照代码核对）。

2026-12-16：实现 M9-02 时补：第 4.9 节 `meta` 写明 `phases` 是 `status.phase` 的阶段，`Tenant`、`HostConfig` 另给控制面的阶段 `controlPhases`（组列表、宿主机列表的 `phase` 是控制面的那一套）。

2026-12-16：M9-01、M9-02 实现后补：第 4.9 节开头改为会话和第一批已实现；放行表三种拒绝的先后（`ReadScope` 先于档）；按正文分档的路由只在最低一档已放开时读正文，解析不了按高的一档；登录审计 `result` 的四个值；经管理令牌退出不带 `Clear-Site-Data`；`If-Match` 的写法、两次比较、没有 `HostConfig` 时算 0；事件倒序返回 `{items, nextCursor}` 和几种 400；组历史 `{items, total}`、`before` 是历史的 `id`、`limit` 缺省 50，详情里的 20 条从旧到新；`attention` 按组号列；`backup` 的时间是 UTC。

2026-12-17：M9-05 补：宿主机的 `capacity` 写明 `cpu`、`memory`、`storage` 各项的字段和单位（原来就这样返回，OpenAPI 里补上 `CapacityUsage`）；代理列表在 OpenAPI 里补全原来就返回的 `username`、`originalHost`、`stateReason`、`lastCheckedAt`（代理池页要显示状态的原因）。

2026-12-17：加开通时给工作 VM 装环境（08 第 5.16 条，M10）：第 3.2 节写明带安装项的组要 agent 修订号 3、调度和抄进声明的时机；第 4.6 节 `POST /api/v1/tenants`、`PATCH`、`reset-work` 收 `software`，组详情里脚本换成 `scriptSha256`；加第 4.10 节安装项的四条接口、密钥写法的检查、审计、会话的放行。还没实现。

2026-12-17：第 3.2 节「带安装项的组」加一条：宿主机的 agent 升级确认之前，带安装项的组不调度到这台、已调度的先不发（04 第 13 节第 30 项的结论）。

2026-12-17：M9-08 补第 4.9 节 `GET /api/v1/artifacts` 的细节：返回 `{installVersion, items, failed}`，可按 `host` 筛失败名单；不给签名和文件路径。

2026-12-17：M10-06 写代码前补第 3.2 节「带安装项的组」：「确认过」在调度时看 `HostConfig` 状态里的 `agent`，下发前现问 `GET /v1/agent/release` 并看控制面自己有没有在升级；因为没确认而调度不了时原因也是 `AgentTooOld`；几个原因同时有时的先后。

2026-12-17：M10-06 写代码时补第 3.2 节：还没调度的组选的项在等的时候被删或超出上限，这一组是 `Unschedulable`（`SoftwareInvalid`），不跳过那一项。原来的设计没写这种情况；负责人可以改。

2026-12-17：M10-06 写代码时补第 4.10 节：`description` 要是合法的 UTF-8、不能有控制字符；密钥写法的 `details.pattern` 取哪几个值，「开头」怎么算。

2026-12-17：M10-06 写代码时补第 4.10 节：`PUT` 新建返回 201；审计按请求体记摘要时，名为 `script` 的字段也去掉。

2026-12-17：M9-08 审查时补第 4.3 节 `reinstall-agent`：别的接入、重装、试写探测在跑时回 409，在返回 202 之前占住。原来先查一次再到后台去占，两个请求挨得近时都回 202，后一个其实没跑；`probe-trial` 同样改了。

2026-12-17：M9-09 补第 4.9 节第二批的细节：统一的翻页（`before`、`limit`、`nextBefore`），审计、备份记录、动作、代理历史各项的字段，改备注的上限和返回，标为已看的返回和 `acknowledgedAt`、`acknowledged=true`，会话列表的字段和撤销的规则（不能撤销自己，只读时也能撤销）。

2026-12-17：M9-09 审查后改第 4.6、4.9 节：开通时的 `note` 和改备注同一个上限；改备注和别的字段在同一个事务里，`proxy: null` 当作没给，写明检查的先后；标为已看的返回加 `at`；同时撤销同一个会话时后到的回 404。

2026-12-18：更新过时的状态：第 4.9 节开头改为第二批也已实现（M9-09）；第 4.10 节开头改为安装项的接口已实现（M10-06）。都已在 OpenAPI 里。

2026-12-17：负责人定第 3.2 节：还没调度的组选的安装项被删了，调度时跳过它照常开通，从这一组的列表里去掉，记 `CP_TENANT_SOFTWARE_SKIPPED`；`SoftwareInvalid` 只剩超出上限一种。

2026-12-18：开组时由平台生成租户的登录密钥（08 第 5.18 条，方案 `docs/proposals/generated-access-key.md`）：第 4.6 节开通写明响应不带私钥；加 `credentials/access-key` 的 `GET`、`DELETE` 和 `generate-access-key`；`PUT`、`DELETE access-key` 删掉存着的私钥；`access.key` 加 `source`、`privateKeyStored`；第 4.7 节写明例外；第 3.7 节接管补回的公钥来源记 `registered`。还没实现，OpenAPI 随代码改（M10-10）。

2026-12-18：第 1 节 `PUT /v1/agent/release` 的拒收原因加 `VersionReused`（04 第 11 节）。

2026-12-18：第 4.3 节 `POST /api/v1/hosts/{h}/enroll` 写明已有流程在跑时 409、阶段不变，先占住宿主机再改阶段；接入途中 cc-control 重启后宿主机变成 `EnrollFailed`（01 第 5.1 节）。原来的实现先改阶段、后台再去占，中间被重装 agent 或预检试写抢走时阶段停在 `Enrolling`。

2026-12-18：第 2.5 节动作一段加：控制面只用一台宿主机的 agent 报来的结果改发给这台宿主机的动作（`lastAction` 是别的宿主机的动作号时不理会，数据库按动作号加宿主机名更新）。审查发现同步器原来只按动作号找，一台 agent 可以改别的宿主机上动作的结果。

2026-12-18：第 4 节 `PUT /api/v1/system/backup-remote` 的 `prefix` 缺省值随项目改名从 `cc-platform/` 改成 `claudam/`。只影响以后第一次保存且不给 `prefix` 的配置；已经存进库里的前缀不变。

2026-12-18：全部改名为 claudam（08 第 3.5 条）：正文里的名字换新（变更记录不改）。第 1.2 节加改名前的头名字和 `apiVersion` 的选法：两套头一起发、两种都收，控制面在 `/v1/info` 里看到 `claudam/v1` 之后才发新的信封版本和发布清单；`/v1/info` 的 `apiVersions` 报两个；第 3.2a 节加要修订号 4 的声明。

2026-12-18：第 4.3 节 `enroll`、`reinstall-agent` 补改名之前的布局：接入、重新接入失败，不写东西；重装按旧布局做，`renewCertificate` 失败（04 第 15.1 节）。

2026-12-18：审查后补：第 2.6 节探测端口的问候行，控制面 `claudam-canary` 和改名之前的 `cc-canary` 都认。原来只认新的，修订号 3 的 agent 首次启用防火墙时反向探测会被当成连不上而跳过。

2026-12-18：控制面搬到宿主机并对公网（08 第 1.16 到 1.18、8.11 条）：第 4.9 节会话改为密码加一次性码登录，加 `session/read`、`session/reauth`、`system/admin-credential` 三个接口，重新验证、来源地址、按来源加全局的限速；第 4.1 节 `Host` 分本机名字和公网名字、审计加来源；第 3.2a、3.3、3.4 节写明外部确认关着时怎么做（加事件 `CP_FIREWALL_CONFIRMED_LOCALLY`、`CP_LOGIN_PAUSED`）；第 5 节加 `CLAUDAM_LOCAL_HOSTS`、`CLAUDAM_PUBLIC_HOSTS`、`CLAUDAM_READ_SESSION_*`、`CLAUDAM_EXTERNAL_CHECKS`，`CLAUDAM_ALLOWED_HOSTS` 不再读，会话的缺省有效期改短。

2026-12-18：实现 M12-03 时补：第 4.9 节 `session/reauth` 的正文要求同登录、审计摘要的取值、只读时可用；`system/admin-credential` 的两条改动只读时可用、密码不合要求的错误；会话列表按两种会话各自的规则算；审计列表每一项加 `source`。

2026-12-18：M11-07，第 4.3 节加 `POST /api/v1/hosts/{h}/migrate-objects`（04 第 15.4 节）；`PATCH …/config` 一行写明换家族返回 `ImmutableFieldChanged`。

2026-12-18：布局的迁移（方案 `proposals/rename-claudam.md` 第 5.3 节，M11-06）：第 4.3 节加 `POST /api/v1/hosts/{h}/migrate-layout`；第 2.1 节 `/v1/info` 加 `layout`（加字段，稳定通道的结构兼容），迁完用它核布局。`agent-release`（第 3.4 节）和 `firewall-apply`（第 3.3 节）在这台宿主机跑着接入、重装、试写探测、布局迁移时回 409。

2026-12-18：审查后补：第 4.3 节 `migrate-objects` 在这台宿主机跑着接入、重装、试写探测、布局迁移时回 409（`details.reason` 为 `HostBusy`）；`migrate-layout` 在对象迁移收敛之前回 409。`firewall-apply` 在开始事务之前占住这台宿主机，和布局迁移不会同时起。

2026-12-19：第 4.2 节加 `POST /api/v1/system/backup-remote/test`；第 4.9 节重新验证的范围加上备份上传的三个接口（它们从只认管理令牌改为第二档，11 第 6 节；方案 `proposals/backup-remote-ui.md`）。

2026-12-20：第 4.2 节备份上传的 `endpoint` 也收 `http://`（08 第 2.16 条）。

2026-12-20：第 4.9 节一次性码可以关（08 第 8.11 条，方案 `proposals/login-otp-optional.md`）：登录的 `code` 关着时不要；加 `session/login-options`、`system/admin-credential/otp`、`system/admin-credential/otpauth`；`GET system/admin-credential` 对会话放开、加 `otpRequired`；关着时不检查重新验证，`session/reauth` 返回 409。

2026-12-20：第 3.2a 节：配方 3 的网关模板要修订号 6（08 第 5.19 条）。

2026-12-21：从外面用工作 VM 里的服务（08 第 5.20 条，M13）：第 3.2、3.2a 节写明带服务端口的组、配方 4 的网关模板要修订号 7；第 3.7 节接管时补回端口；第 4.1 节 `/internal/` 只在本机名字上收；第 4.6 节加 `PUT …/{id}/services`，组详情加 `services`，`rebuild-gateway` 换旧模板的限制；新加第 4.11 节内部接口和平台错误的格式；第 5 节加 `CLAUDAM_SERVICE_DOMAIN`。还没实现。

2026-12-22：第 4.11 节按沙箱核对补（07 第 2.35 节）：claudam-control 的任何 5xx 都算 `route_unavailable`；`upstream_unreachable` 加协议选错和到了上限；写明 Caddy 用 `GET` 问；gRPC 调用方看到的状态。

2026-12-22：M13-06 做了（第 3.7、4.6、4.11、5 节）。第 4.6 节 `PUT …/services` 按实现写准：不认识的、缺的字段照别的接口用 `SchemaUnknownField`、`SchemaMissingField`；还没调度的组 `generation` 为空；`plainHttpAvailable` 也要版本号对得上。第 4.11 节写明提交之后重读失败时先从表里去掉。

2026-12-24：用户端（M14，08 第 8.12 到 8.15 条）：第 4.1 节 `Host` 加第三类、审计加 `user:`；加第 4.12 节（用户端的接口）、第 4.13 节（管用户端的接口）；第 5 节加 `CLAUDAM_USER_ORIGIN` 等三项。还没实现。

2026-12-24：第 4.12 节 `canManage` 改了意思：只管开关机、重装、改服务端口，连接方式和登录密钥前期就开放（08 第 1.20 条）。

2026-12-25：第 4.12 节补充按环境查询订阅摘要的接口设计，尚未实现。

2026-12-25：第 4.12 节加 Meridian 访问密钥拟定接口，尚未实现。

2026-12-25：第 4.12～4.14、5 节统一用户端校验、环境字段、Meridian 配对、异步密钥操作、管理权限和演练范围。均为待实现的协议。

2026-12-25：第二轮审查（M14）。第 4.9 节补密码计算的并发（M14-03 的依据，原来没有写）；第 4.11、4.14 节受管入口改为并进内存路由表，不逐个请求查库；第 4.12 节写明 Google 完成接口的返回、看登录私钥改用 `POST`、补四种对象的字段；第 4.13 节交接状态从 Meridian 摘要挪到组详情。

2026-12-25：M14-03、M14-04 实现。第 4.9 节 `session` 的审计结果加 `busy`；第 4.12 节写明实现到哪、只读时另放行撤销会话和重新验证、审计记什么不记什么。

2026-12-25：M14-05 实现。第 4.12 节写明没配置 SMTP 时的回答、`reauth/code` 只给没有密码的账号、`me/password` 的正文；第 4.13 节写明 `system/mail` 的字段和邮件结果的固定取值。

2026-12-25：M14-06 实现。第 4.12 节加 `google/pending`（已确认的原型在这几步显示邮箱，而网址里不能带），写明 `google/start` 和解绑的回答；第 4.13 节写明 `system/google-login` 的字段。

2026-12-25：M14-07 实现。第 4.12 节写明安装项、申请的返回和用途的长度；第 4.13 节写明用户、申请、公告的字段和排序，批准时安装项已删掉的怎么答，改归属的返回和拒收，公告的邮件什么时候发；`ownership` 加 `startedAt`。

2026-12-25：M14-08 实现。第 4.12 节写明登录密钥各接口的返回和拒收、没交付的组不给登录命令、`software` 在交付前后各是什么、`url` 什么时候为 null、操作记录的 `id` 和没做成的怎么处理。

2026-12-25：第 5 节加 `CLAUDAM_MAIN_DOMAIN`、`CLAUDAM_MAIN_SITE`（M14-12）。

2026-12-25：第 4.12 节 `options` 加 `contact`，第 5 节加 `CLAUDAM_USER_CONTACT`（M14-09）：页面要显示联系邮箱，而仓库是公开的，不能写死在页面里。

2026-12-25：M14-11 实现。`status/brief` 也给 `portal`：侧边栏每一页都显示待批数，不为它取整个 `/status`（第 4.9、4.13 节）。

2026-12-25：第 4.1 节加请求正文到齐的期限：用户端谁都能发请求（M14）。

2026-12-25：第 4.11 节 `upstream_unreachable`、`route_unavailable` 从 502 改成 503（08 第 5.22 条）；第 4.14 节标明待重写。

2026-12-26：Meridian 按 13 的新做法改（08 第 8.16 条）：第 4.6 节 `PUT …/services` 加 `meridian`、`held`，加 `PUT …/meridian/frozen`；第 4.11 节加第二次问的 `GET /internal/service-key` 和 `path_not_open`、`invalid_key`；第 4.12 节的密钥接口改成当场做完，去掉配对、绑定和操作核对；第 4.13 节 `cleanup` 去掉 `meridian`；第 4.14 节的管理协议作废。

2026-12-27：安装项加「要先装」（`requires`，08 第 5.23 条）：第 4.10 节的读写、校验和删除时的 409，第 3.2、4.6、4.12、4.13 节里收列表的地方跟着核。第一次开通停在 `meridian` 前面没装 `nodejs`（07 第 2.41 节）之后加的。

2026-12-28：安装项改为每一组全部装，次序在控制面排（08 第 5.24 条）：第 4.10 节加排次序的 `PUT /api/v1/software` 和合计的检查，去掉 `details.cycle`、加 `details.behind`；第 4.6 节开通和重装去掉 `software`，`PATCH` 的留作补救；第 4.12 节用户提交申请、第 4.13 节付款开组去掉 `software`；第 3.2 节跟着改。

2026-12-28：安装项要端口时自动挑、自动开（08 第 5.25 条）：第 3.2 节、`reset-work`、第 4.10 节的 `PUT`。用户端的接口里，安装项和端口备注的文字把 Meridian 换成「AI服务」（08 第 1.29 条）。

2026-12-28：第 2.1 节加 agent 的 `GET /v1/metrics/tenants/{name}/work`，第 4.6 节加 `GET /api/v1/tenants/{id}/metrics/work`（M14-19，08 第 5.26 条）。

2026-12-28：第 4.6 节 `metrics/work`：去掉组建立之前的时间桶，回答加 `since`（08 第 5.26 条）。

2026-12-29：受管 Meridian 的入口附带目标标识，第二次核对经受限 Unix 套接字。新建工作 VM 上已标记端口关闭后同代重开为普通端口仍报 409 MeridianPort。

2026-12-29 · 受管端口使用带身份验证的 TLS，保护记录变动同步到 agent。

2026-12-29：第 4.5 节补轮换、编辑、删除、连接测试和质量检测。

2026-12-29 · 明确代理导入校验、重新启用的状态和接管时的占用检查。

2026-12-31：第 4.13 节加 Stripe 密钥的接口（14 第 5 节）。
