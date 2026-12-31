# 05 数据模型

> 2026-12-30 · [购买与续费](14-commerce.md)更新　迁移 22 新增产品、订单、支付、事件、退款争议、服务期限、发放记录、提醒去重和运营开关。迁移 23 加 `orders.reason`（回查或交付没成的原因码）和 `commerce_settings.cleanup_off`（自动销毁自己关掉的原因码）。迁移 24 加 `stripe_keys`（第 2.7 节）、`commerce_settings` 的 `provider`（新订单用哪个渠道）和 `failure`、`failure_code`、`failed_at`（最近一次渠道故障）、`payment_events.intent_id`（争议通知的交易号，此时 `session_id` 是空串）。历史申请仅保留用于查询和注销清理。未完成新购占用配额。

日期：2026-12-09（北京时间）
配套：《01-architecture.md》v0.4、《02-resources.md》、《03-protocol-and-api.md》。
本文给出两边的表结构。控制面是 PostgreSQL，agent 是 SQLite。类型写的是意图，具体写法以迁移文件为准。

---

## 1. 通用规则

| 规则 | 说明 |
|---|---|
| 迁移 | 两边都用带编号的迁移文件，只向前。启动时自动执行到最新 |
| 先加后删 | 表结构的不兼容变化分两个版本做：第一个版本只加新的、两种都认；第二个版本才删旧的。agent 回滚到上一个版本后必须还能读库 |
| 时间 | 一律存 UTC，用于显示和保留期清理。安全相关的超时（防火墙事务、升级试用期、动作有效期）只用单调时钟的时长。只有两处在重启后不得不靠墙上时间：暂停的到期时间、删除额度的窗口，都按保守方向处理（时钟可疑时继续暂停、多算已用额度）。控制面的登录会话是第三处（M9，08 第 8.7 条）：到期时间按墙上时间存，进程活着时另按单调时钟记一个时限，两个都没到才有效（11 第 3.5 节） |
| 密文 | AES-256-GCM；每条记录自己的随机数；密文列旁边存密钥编号，方便以后轮换 |
| 只追加的表 | 事件、审计、历史。不更新不删除；有保留期的只按保留期整批清理，没写保留期的不清。控制面清事件；审计、`resource_history`、`proxy_history` 不清。唯一的例外是控制面 `events` 的 `acknowledged_at`：标为已看时写这一列（M9，第 2.5 节），事件本身的内容不改 |
| JSON 列 | 控制面用 `jsonb` 存解析后的内容，另用 `bytea` 存规范化字节；两者不能互相替代，摘要永远对字节算 |

---

## 2. 控制面（PostgreSQL）

### 2.1 实例与宿主机

**`instance`**（恰好一行）

| 列 | 类型 | 说明 |
|---|---|---|
| `singleton` | bool，主键，恒为 true | 用约束保证只有一行 |
| `controller_id` | text | 首次初始化时生成 |
| `epoch` | bigint | 与密钥目录 `instance.json` 里的一致才允许写入。取值见 03 第 3.7 节（高位接管次数，低位随机后缀） |
| `agent_epoch` | bigint，默认 0 | agent 拒绝这个控制面时报的代际号里最大的；下次接管从它之上算（03 第 3.7 节） |
| `read_only_reason` | text，可空 | 非空时所有修改接口返回 `ReadOnly`。备份导出的 `db.sql` 末尾把它设为「从备份恢复」，接管成功后清空（09 第 8 节） |
| `schema_version` | int | |

**`hosts`**

| 列 | 类型 | 说明 |
|---|---|---|
| `name` | text，主键 | 节点名 |
| `host_number` | int，唯一 | 机器号，1 到 99 |
| `address`、`ssh_port` | inet、int | |
| `wan_bridge` | text | 对外网桥，默认 `vmbr0`；写进 `agent.yaml` |
| `ssh_host_key_fps` | text[] | 你提交并核对过的 |
| `pve_cert_fp` | text | 8006 的证书指纹，防火墙事务的外部验证要用 |
| `phase` | text | `Registered`、`Enrolling`、`EnrollFailed`、`Converging`、`Ready`、`Degraded`、`Maintenance`、`Paused`、`Removed` |
| `cordoned` | bool | |
| `enroll_step`、`enroll_error` | text | 接入进度 |
| `default_gateway_template`、`default_work_template` | text，可空 | |
| `ap_external_check` | jsonb，可空 | 控制面最近一次从外面按账号测接入点各端口的结果 `{at, accounts: {<编号>: result}}`，`result` 同 03 第 4.8 节（03 第 3.2a 节） |
| `ap_next_seq` | int，默认 1 | 下一个接入点资源名 `ap-<序号>` 的序号，只增 |
| `proxy_swap_suspended` | bool | 熔断 |
| `proxy_fail_streak` | int | 连续被判为代理一侧故障的个数；有一组通过就清零 |
| `created_at`、`updated_at` | timestamptz | |

**`agents`**（每台宿主机一行）

| 列 | 类型 | 说明 |
|---|---|---|
| `host` | text，主键，外键 | |
| `cert_spki_fp` | text | 固定的 agent 证书公钥指纹 |
| `cert_not_after` | timestamptz | |
| `next_cert_spki_fp` | text | 续期时新证书的指纹：装上之前先记下，连接时与 `cert_spki_fp` 都接受；续期完成后清空（《03》第 3.6 节） |
| `controller_pins` | text[] | 这台 agent 当前接受的控制面客户端证书指纹（最后一次设置的）；空表示接入时的那一个 |
| `version`、`schema_revision` | text、int | 上次 `GET /v1/info` 的结果 |
| `store_id` | text | 游标所属的库标识 |
| `status_seq`、`event_seq` | bigint | 游标 |
| `last_contact_at` | timestamptz | 算连接状态用 |
| `last_reconcile_at`、`last_reconcile_result` | timestamptz、text | |
| `boot_id` | text | 发 `Reboot` 时做前置条件 |
| `write_blocked_reason` | text，可空 | 对账冲突后停止对这台的写入；接管时挂上「接管待处理」（前缀 `takeover pending`），这台接管完才清掉 |

### 2.2 期望与状态

**`resources`**（期望，唯一来源）

| 列 | 类型 | 说明 |
|---|---|---|
| `host`、`kind`、`name` | text | 联合主键 |
| `generation` | bigint | |
| `spec` | jsonb | 便于查询 |
| `spec_bytes` | bytea | 规范化字节，下发的就是它 |
| `spec_digest` | text | |
| `min_schema_revision` | int | 这份 `spec` 需要 agent 至少认识到哪个修订号 |
| `delivered_generation` | bigint | agent 已确认收下的版本；小于 `generation` 表示待下发 |
| `deleted_at` | timestamptz，可空 | 已清除（对应 agent 上的墓碑）。行不删，防止同名复用 |
| `held_reason` | text，可空 | 接管时发现数据库有而 agent 没有：暂不下发，对账也不重发，等你决定（《03》第 3.7 节） |
| `updated_at` | timestamptz | |

**`resource_status`**（agent 回报的镜像）

| 列 | 类型 | 说明 |
|---|---|---|
| `host`、`kind`、`name` | text | 联合主键 |
| `observed_generation` | bigint | |
| `phase` | text | |
| `status` | jsonb | 完整的 `status` |
| `status_seq` | bigint | agent 上这条状态的序号 |
| `store_id` | text | 这条状态来自 agent 的哪个库（迁移 7 加的，之前的行为空串）。写入时库不同一律覆盖，库相同才要求序号更大（《03》第 3.5 节） |
| `received_at` | timestamptz | |

**`resource_history`**（只追加；`resources` 每次变更留一份）

`host`、`kind`、`name`、`generation`、`spec_bytes`、`spec_digest`、`changed_at`、`changed_by_request`（审计记录的编号）。用于回看「哪次请求把它改成了这样」。

**`secrets`**

| 列 | 类型 | 说明 |
|---|---|---|
| `host`、`name`、`version` | text、text、int | 联合主键 |
| `type` | text | `ProxyCredentials`、`PasswordHash`、`SSHPrivateKey` |
| `ciphertext`、`nonce`、`key_id` | bytea、bytea、text | 发给 agent 的那份 `data`，用主密钥加密 |
| `delivered` | bool | |
| `purged_at` | timestamptz，可空 | 已从 agent 删除 |

**`actions`**

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | text，主键 | ULID |
| `host`、`kind`、`target_kind`、`target_name` | text | |
| `body` | jsonb | 发给 agent 的完整内容 |
| `state` | text | `Pending`（还没发出）、`Accepted`、`Running`、`Succeeded`、`Failed`、`Rejected`、`Expired`、`Lost` |
| `reason`、`result` | text、jsonb | |
| `issued_at`、`expires_at`、`finished_at` | timestamptz | `expires_at` 之后不再尝试发出 |
| `request_id` | bigint | 发起它的审计记录 |

### 2.3 租户与调度

**`tenants`**（控制面视角）

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | text，主键 | 编号，保留大小写 |
| `host` | text，外键，可空 | `Unschedulable` 的组还没有宿主机，为空 |
| `slot` | int，可空 | 同上 |
| `phase` | text | 01 第 5.6 节的阶段 |
| `phase_reason` | text | |
| `proxy_id` | bigint，外键，可空 | 当前的代理 |
| `proxy_swaps` | int | 开通时换过几次 |
| `ever_ready` | bool | |
| `delivered_at` | timestamptz，可空 | 第一次 `Ready` |
| `delete_after` | timestamptz，可空 | 待删除的到期时间 |
| `power_before_delete`、`phase_before_delete` | text，可空 | 撤销删除时恢复工作 VM 的电源设置和之前的阶段 |
| `work_password_ct`、`work_password_nonce`、`key_id` | bytea、bytea、text | root 密码明文的密文；agent 只拿到哈希 |
| `platform_key_ct`、`platform_key_nonce` | bytea | 本组平台私钥的密文；以密钥 `platkey-<编号>` 版本 1 下发给 agent（03 第 3.2a 节） |
| `ap_host_key_ct`、`ap_host_key_nonce` | bytea，可空 | 本组在接入点上的 SSH 主机私钥的密文（用主密钥加密，同平台私钥）；以密钥 `aphost-<编号>` 下发给 agent（08 第 5.14 条；版本号见 03 第 3.2a 节）。调度时生成，跟着这一组，换接入点、重建接入点都沿用；这一列加上之前已有的组在登记公钥时补生成。清除（`Purged`）时和平台私钥一起置空 |
| `ap_host_pub` | text，可空 | M9 加。上一行私钥对应的公钥（一行 OpenSSH 格式），和私钥在同一个事务里写、一起置空；组详情的 `knownHosts` 读它，不再每次解开私钥（03 第 4.9 节）。迁移 10 只加这一列；已有私钥的行由控制面启动时补上（要用主密钥解开私钥，SQL 的迁移里做不了）。读时这一列为空，就解开私钥现算 |
| `access_key` | text，可空 | 登记的租户公钥，规范化成「类型 内容」两段 |
| `access_key_comment`、`access_key_set_at` | text、timestamptz，可空 | 注释只存这里，不下发 |
| `access_key_source` | text，可空 | M10-10 加（08 第 5.18 条）。`generated`：`access_key` 是平台替租户生成的；`registered` 或空：经 `PUT access-key` 登记的（含接管导回的）。迁移只加列，旧行为空，不回填 |
| `access_key_priv_ct`、`access_key_priv_nonce` | bytea，可空 | M10-10 加。平台生成的登录私钥（OpenSSH 格式）的密文，用主密钥加密，绑定表名、编号和列名 `access_key_priv`，加密钥的标识沿用这一行的 `key_id`。不下发给 agent，只有 `credentials/access-key` 解开返回（03 第 4.6 节）。不为空时 `access_key_source` 必为 `generated`、`access_key` 必是它对应的公钥。登记（`PUT access-key`）、撤销公钥、`DELETE credentials/access-key` 时置空；重新生成时换掉；清除（`Purged`）时和平台私钥一起置空 |
| `work_host_key`、`work_host_key_inc` | text、int，可空 | 工作 VM 的 ed25519 主机公钥和它属于的代次；交付时从状态镜像里存下，只存不清（03 第 3.2a 节） |
| `idempotency_key` | text，可空 | |
| `note` | text | |
| `software` | jsonb，默认 `[]` | M10 加。抄进这一组声明的安装项的名字，按安装的次序；调度、`PATCH`、重装时写（03 第 3.2、4.6 节）。还没调度的组是空的：不按组选（08 第 5.24 条） |
| `service_ports` | jsonb，默认 `[]` | M13 加。这一组开放的服务端口（08 第 5.20 条，02 第 4.4 节），按端口从小到大。每项 `{"port", "protocol", "plainHttp", "note"}`，四个键都写；M14 起另有三个只在为真时才写的：`meridian`（平台核对密钥）、`frozen`（你停掉了入口）、`held`（恢复或接管之后还没核对，停着）。只有端口号写进 `spec`（`gateway.services.ports`），其余只在这里。进入待删除时留着，撤销删除后照旧生效；清除时置成 `[]` |
| `owner_user_id` | text，可空 | M14 加。归哪位用户（`users.id`，删用户时置空）。空的只有你看得到 |
| `power_release` | boolean，默认假 | M14 加。用户点了「开机」，等开起来之后把 `work.power` 改回 `Unmanaged`（12 第 7 节） |
| `purged_at` | timestamptz，可空 | 已清除（`Deleted` 之后从 agent 删掉）；「未清除的行」指它为空 |
| `created_at`、`updated_at` | timestamptz | |

约束：`(host, slot)` 在未清除的行里唯一。`host`、`slot` 从调度成功起就不再变；编号在开通请求里就生成（`Unschedulable` 的组也有编号，可以按编号销毁），见 01 第 5.6 节。

`idempotency_key` 记的是开通请求的幂等键：同一个键的请求中途崩溃时，重试按已经带这个键的组数补齐，不会多开。

**`software_items`**（M10 加，安装项，02 第 4.3 节，03 第 4.10 节）

| 列 | 类型 | 说明 |
|---|---|---|
| `name` | text，主键 | |
| `revision` | int | `script`、`verify`、`timeout_seconds` 有一样变了就加一 |
| `description` | text | 给人看的，不下发 |
| `requires` | jsonb，默认 `[]` | 迁移 18 加。「要先装」的安装项的名字（03 第 4.10 节）。不下发，改它不加修订号 |
| `position` | int，默认 0 | 迁移 19 加。安装的次序，小的先装，一样的按名字排（08 第 5.24 条）。新建的取最大的加一，排次序时整张表从 1 重写；删了留下的空当不补 |
| `script` | text | 明文。安装项里不放密钥 |
| `verify` | text | |
| `timeout_seconds` | int | |
| `created_at`、`updated_at` | timestamptz | |

删除就是删行；谁在什么时候改了哪一项看审计。**`software_revisions`**：`name`（主键）、`last_revision`，只增不删，记每个名字用到过的最大修订号；删掉再建同名的一项时从它接着加。

加这两张表和 `tenants.software` 的是同一个迁移，只加表、加列；`nodejs`、`meridian` 两行在这个迁移里插入，以后的迁移不再改它们的内容。迁移 18 加 `requires` 这一列，两行都还在时给 `meridian` 填上 `["nodejs"]`。迁移 19 加 `position`：已有的各项，被要着的排在前面，其余按名字，从 1 排起；别的内容和 `updated_at` 不动。还没调度的组（`Unschedulable`）以前选的列表清空。

新建、修改、删除、排次序都先取同一把事务级的锁，一次一个：「要先装」的项存不存在、排没排在前面、合计超没超、删的这一项有没有被要着，要看着整张表才能定。

**`tenant_history`**（只追加）：`tenant_id`、`at`、`from_phase`、`to_phase`、`reason`、`generation`。按 `(tenant_id, id)` 建索引（迁移 10），组历史分页用（03 第 4.9 节）。

**`id_registry`**

| 列 | 类型 | 说明 |
|---|---|---|
| `id_lower` | text，主键 | 编号的小写形式；唯一约束实现「查重不分大小写」 |
| `id` | text | 原样 |
| `issued_at` | timestamptz | |

永不删除。

**`slots`**

| 列 | 类型 | 说明 |
|---|---|---|
| `host`、`slot` | text、int | 联合主键 |
| `tenant_id` | text，可空 | 空表示空闲 |
| `released_at` | timestamptz，可空 | |

每台宿主机接入时预先插入 240 行。调度时用 `SELECT … FOR UPDATE SKIP LOCKED` 取最小的空闲号位。

**`template_vmids`**：`host`、`vmid`、`template_name`、`assigned_at`。模板号段的分配记录，不复用。

**`idempotency_keys`**：`key`（主键）、`request_hash`、`response`（jsonb）、`created_at`。24 小时后清理。同一个键而请求内容不同返回 422。

### 2.4 代理池

**`proxies`**

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | bigserial，主键 | |
| `address`、`port` | inet、int | 联合唯一 |
| `username` | text | |
| `password_ct`、`password_nonce`、`key_id` | bytea、bytea、text | |
| `original_host` | text，可空 | 导入时是域名的，记下原域名 |
| `state` | text | `Free`、`Assigned`、`Used`、`Bad`、`Suspect`、`Duplicate`、`Disabled` |
| `state_reason` | text | 自检给出的错误类别等 |
| `egress_ip` | inet，可空 | 自检通过后记下 |
| `tenant_id` | text，可空 | 当前或最后一次分给谁 |
| `last_checked_at` | timestamptz，可空 | |
| `note` | text | |

约束：`state = 'Assigned'` 的行里 `egress_ip` 唯一（部分唯一索引）。两个组同时上报相同的出口 IP 时，唯一索引冲突按出口重复处理，外层事务仍可继续换代理。

`last_checked_at` 在每次分配时清空，在控制面第一次看到这次分配的自检通过时写上（同时写 `egress_ip`）。「第一次看到」就是熔断计数里说的「有一组通过」（01 第 8.3 节）；已经 `Ready` 的组反复回报的状态不算。

`hosts.proxy_fail_streak` 是这台宿主机上连续被判为代理一侧问题的代理个数，有一组通过时清零；`hosts.proxy_swap_suspended` 是熔断标志，`resume-proxy-swap` 清掉它并把计数清零。

轮换只改 `Used`，在分配事务里一次重置，重置历史记为 `RoundReset`。重新启用时按最后一条停用历史的 `from_state` 恢复本轮已用标记。分配时清除旧自检。编辑连接参数也清除旧自检。修改连接参数、改状态或删除前锁住代理行，并检查未清除组的 `proxy_id`。已清除组的旧引用只作历史。若旧组引用的代理已经分配给其他组，旧组详情不再展示它，旧组的状态上报、换代理、清除或接管也不能更改它。删除代理时同一事务先删该代理的状态历史，审计记录保留。

**`proxy_history`**（代理存续期间只追加）：`proxy_id`、`at`、`from_state`、`to_state`、`tenant_id`、`reason`、`details`（jsonb，自检结果）。

### 2.5 程序、事件、审计

**`artifacts`**：`version`（主键）、`sha256`、`size_bytes`、`signature`、`min_controller_version`、`schema_revision`、`path`、`added_at`。agent 的各个版本。程序文件本身放在随 claudam-control 发布的目录里。claudam-control 每次启动时扫描这个目录，登记并签名还没登记的版本（03 第 5 节）。

**`failed_releases`**：`host`、`sha256`、`version`、`reason`、`at`。升级失败过的组合，不自动重试。

**`events`**

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | bigserial，主键 | |
| `host` | text，可空 | 控制面自己的事件为空 |
| `agent_seq` | bigint，可空 | agent 上的事件编号；`(host, store_id, agent_seq)` 唯一，防重复导入 |
| `store_id` | text，可空 | |
| `time`、`level`、`code` | timestamptz、text、text | |
| `resource_kind`、`resource_name` | text | |
| `message`、`details` | text、jsonb | |
| `acknowledged_at` | timestamptz，可空 | 标为已看的时间（M9，03 第 4.9 节第二批）。这一列可以更新，见第 1 节「只追加的表」 |

保留 180 天：每分钟的周期任务删掉 `time` 早于 180 天前的行，每次最多 1 万行，删满了下一轮接着删。按 `time` 删，用 `events_time_idx`。

**`audit_log`**（只追加）

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | bigserial，主键 | |
| `at` | timestamptz | |
| `method`、`path` | text | |
| `target_kind`、`target_name` | text | |
| `request_digest` | text | 请求体（去掉密码字段后）的摘要 |
| `request_summary` | jsonb | 去掉密码字段后的请求体 |
| `result_status` | int | |
| `error_code` | text，可空 | |
| `actor` | text，默认空 | M9 加（迁移 10）。`token`（经管理令牌）或 `session:<会话标识>`（`sessions.id`）；M14 起另有 `user:<用户标识>`（`users.id`）和 `system`（控制面自己做的）；之前的行为空 |
| `source` | text，默认空 | 2026-12-18 加（迁移 13）。请求的来源地址，或 `local`（经本机名字来的，03 第 4.9 节「来源地址」）；之前的行为空 |

**`backups`**：`id`、`at`、`path`、`sha256`、`size_bytes`、`result`、`epoch`、`remote_at`、`remote_result`（迁移 9 加的：这一份上传到兼容 S3 的存储的时间和结果，`ok` 或错误的第一行；没上传过为空）。

**`backup_remote`**（迁移 9，至多一行；08 第 2.16 条）：`singleton`、`endpoint`、`region`、`bucket`、`prefix`、`path_style`、`access_key_id`、`secret_ct`、`secret_nonce`、`key_id`（秘密访问密钥用主密钥加密，绑定表名、`version` 和列名）、`version`（每次改动加一）、`updated_at`、`last_at`、`last_result`、`last_object`（最近一次上传）。关掉上传就删这一行。

**`sessions`**（M9 加，迁移 10，管理界面的登录会话，11 第 3 节）

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | text，主键 | 公开的短标识（随机），给列表、撤销、审计用；不是会话令牌 |
| `token_sha256` | bytea，唯一 | 会话令牌的 SHA-256。会话令牌本身不落库 |
| `admin_token_fp` | bytea | `auth` 为 `password` 的会话写空，不核。签发这个会话时管理令牌的指纹：以管理令牌为密钥、对固定字符串 `claudam-session-v1` 算的 HMAC-SHA256。和现在的管理令牌算出来的不同，会话就失效（08 第 8.9 条）。不用管理令牌的 SHA-256：库里有了它，拿到库的人可以离线核对猜出的令牌 |
| `scope` | text | `operate` 或 `read`（11 第 3.1 节），表上有约束只许这两个值 |
| `auth` | text，默认 `token` | 2026-12-18 加（迁移 13）。怎么换来的：`password`（密码加一次性码，只发 `operate`）或 `token`（管理令牌，只发 `read`），表上有约束只许这两个值。之前的行都是 `token`：其中 `operate` 的在新版本上失效（03 第 4.9 节第 2 步），到期由清理任务删 |
| `reauth_at` | timestamptz，可空 | 2026-12-18 加（迁移 13）。最近一次输一次性码的时间（登录或重新验证）；`token` 的会话为空。重新验证的窗口从它算起（03 第 4.9 节第 4 步） |
| `label` | text | 登录时给的名字，可空串。只用于显示，当作不可信内容 |
| `actor` | text | 是谁。现在只有 `admin` |
| `created_at` | timestamptz | |
| `last_used_at` | timestamptz | 至多每分钟写一次。空闲期限从它算起 |
| `expires_at` | timestamptz | 建立时间加最长期限 |
| `revoked_at` | timestamptz，可空 | 退出或被撤销 |
| `user_agent` | text | 登录时的浏览器标识，截到 200 个字符。只用于显示，当作不可信内容 |
| `host` | text，默认空 | M14 加（迁移 16）。密码登录时用的公网名字，小写；`token` 的会话为空。claudam-control 每次启动时，撤销 `auth` 为 `password`、名字不在 `CLAUDAM_PUBLIC_HOSTS` 里的会话（11 第 2.4 节）；之前的行为空，所以也一起撤销 |

撤销满 30 天、最长期限过了满 30 天、空闲期限过了满 30 天的行整批清理，和事件的保留期清理在同一轮定时任务里跑。管理令牌指纹对不上的行不另算：换令牌之后这些会话不会再被用到，到空闲期限过了满 30 天时一样清掉。接管时整张表清空（03 第 3.7 节）。备份的导出不带这张表的数据（`pg_dump --exclude-table-data=sessions`），从备份恢复出来表在、行不在，要重新登录（09 第 8 节；11 第 9 节第 5 项已核）。到期时间用墙上时间，见第 1 节「时间」。

**`admin_credential`**（2026-12-18 加，迁移 13，界面登录用的账号，08 第 8.11 条，03 第 4.9 节）。只有一行（`singleton` 主键，和 `instance` 一样），还没设过时没有这一行。

| 列 | 类型 | 说明 |
|---|---|---|
| `singleton` | boolean，主键，恒为真 | |
| `password_hash` | text，可空 | argon2id 的结果，PHC 格式的字符串（`$argon2id$v=19$m=65536,t=3,p=1$<盐>$<结果>`）。确认之前为空 |
| `totp_secret_ct`、`totp_secret_nonce` | bytea，可空 | 验证器密钥（20 字节）的密文，用主密钥加密，写法和别的密文列一样（第 1 节「密文」）。确认之前为空 |
| `key_id` | text，可空 | 上一行密文用的主密钥编号（第 1 节「密文」）。实现时加（2026-12-18） |
| `totp_last_step` | bigint，默认 0 | 最近一次用过的时间片编号（Unix 时间除以 30）。不大于它的码不认 |
| `pending_password_hash`、`pending_totp_secret_ct`、`pending_totp_secret_nonce`、`pending_key_id` | text、bytea、bytea、text，可空 | `PUT /api/v1/system/admin-credential` 存的待确认的那一份；确认时搬到上面几列并清空，再 `PUT` 一次就换掉。两份密文加密时绑定的是同一个名字（表、行、`totp_secret`），所以搬过去照样解得开 |
| `pending_at` | timestamptz，可空 | 待确认的那一份是什么时候存的 |
| `updated_at` | timestamptz，可空 | 最近一次确认的时间 |
| `otp_required` | boolean，默认真 | 2026-12-20 加（迁移 14）。登录要不要一次性码（08 第 8.11 条）；为假时登录只看密码、不再重新验证。只经 `PUT /api/v1/system/admin-credential/otp` 改，关掉时验证器密钥留着，再打开沿用（03 第 4.9 节） |

这张表进备份：密钥本身用 `master.key` 加密，备份文件整体再用恢复密钥加密。从备份恢复出来不用重新设（09 第 8 节）。接管时不清。

### 2.6 事务边界

| 操作 | 一个事务里做完 |
|---|---|
| 开通一组 | 取号位、取代理并改为 `Assigned`、登记编号、生成工作 VM 的 root 密码、本组的平台密钥对和接入点主机密钥对、插入 `tenants`（含这三样的密文；还没登记租户公钥的，另生成登录密钥对，写 `access_key`、`access_key_source = generated` 和私钥的密文，08 第 5.18 条）、插入 `resources` 和两条 `secrets`（接入点的两条在进账号列表时补）、写 `tenant_history`、写幂等键。有安装项时，在同一个事务里把 `software_items` 的全部按 `position` 抄进 `spec`，名字写进 `tenants.software`，`resources.min_schema_revision` 记 3 |
| 换代理 | 旧代理改状态并写历史、取新代理、新的 `secrets` 版本、`resources` 版本加一、`tenants.proxy_swaps` 加一 |
| 改任何资源 | `resources` 版本加一、写 `resource_history`、写 `audit_log` |
| 改备份上传的配置 | 改或删 `backup_remote` 这一行、写 `audit_log` |
| 登录、退出（M9） | 插入或撤销 `sessions` 的一行（登录时请求头里带着的旧会话一并撤销）、写 `audit_log` |
| 登记、撤销一组的公钥 | 改 `tenants.access_key`（M10-10 起：同时把 `access_key_source` 记为 `registered`，存着的登录私钥置空）、重算接入点的账号列表（有变化时接入点的 `resources` 版本加一、写 `resource_history`；新进账号列表的组补 `platkey-<编号>`、`aphost-<编号>` 两条 `secrets`；还没有主机私钥的组先生成并写进 `tenants`）、写 `audit_log` |
| 重新生成登录密钥（`generate-access-key`） | 生成新的一对，`access_key`、`access_key_source`、私钥的密文一起换掉，其余同上一行（重算账号列表、写 `audit_log`，审计只记新公钥的指纹） |
| 删掉存着的登录私钥 | 私钥的两列置空、写 `audit_log`。不动 `access_key`，不重算账号列表 |
| 组进入待删除、撤销删除、重装工作 VM | 原有的改动，加上重算接入点的账号列表（同上）。重装时另把 `software_items` 的全部按 `position` 重抄进 `spec`、重写 `tenants.software`；有安装项要端口而这一组没有 Meridian 端口时，挑一个写进 `tenants.service_ports` 和 `spec` |
| 改一组的安装项（`PATCH` 带 `software`） | 改 `tenants.software`；按当前内容重抄进 `spec`、`resources` 版本加一、`min_schema_revision` 按列表空不空记 1 或 3（开着服务端口的记 7，见下一行）、写 `resource_history`；写 `audit_log` |
| 改一组的服务端口（`PUT …/services`，M13） | 先锁住这一组的 `tenants` 行，再核 02 第 7.4 节的那张表。改 `tenants.service_ports`；端口的集合变了的，另把端口号写进 `spec`（空的就去掉整个字段）、`resources` 版本加一、`min_schema_revision` 重算（有端口记 7，没有就按安装项记 1 或 3）、写 `resource_history`；写 `audit_log`。只改 `protocol`、`plainHttp`、`note` 的不动 `resources`。提交之后更新内存里的路由表（03 第 4.11 节） |
| 新建、修改、删除安装项，排次序 | 改 `software_items` 的一行（排次序改全部行的 `position`）、更新 `software_revisions`（排次序不动它）、写 `audit_log`。不动任何组的 `spec` |
| 第一次设置接入点 | `ap_next_seq` 加一、插入接入点的 `resources` 和它引用的各条 `secrets`（各组的平台私钥、主机私钥都取自 `tenants`，这里不生成密钥） |
| 重算账号列表（上面几行里的「重算」） | 先取这台宿主机的接入点锁（`pg_advisory_xact_lock`，键由宿主机名算出；第一次设置、重建、删除接入点也取它），再读这台宿主机的各组，两个同时提交的改动不会互相盖掉对方的账号。锁总在锁住组的那一行之后取，取了它之后不再锁组；接入点的 `min_schema_revision` 记 2（03 第 3.2a 节） |
| 处理一批状态回报 | 更新 `resource_status`、推进 `tenants.phase` 并写历史、存工作 VM 的主机公钥并重算接入点的账号列表（03 第 3.2a 节）、更新 `agents.status_seq`。游标和状态一起提交，崩溃后不会漏也不会重复 |
| 接管 | `instance.epoch` 加一与密钥目录文件的写入不在同一个事务里：先写文件再提交数据库。中途崩溃会留下两边不一致，启动时按不一致处理（只读），重新执行一次接管即可；接管把两边都设为较大者的下一个值（03 第 3.7 节），可以重复执行 |

### 2.7 用户端

M14（《12-user-portal.md》），迁移 16 起，只加表、加列。迁移 16 和账号、会话的读写在 M14-04 实现，`portal_settings` 和 `mail_outbox` 在 M14-05、M14-06，申请、归属、公告在 M14-07；`tenant_resets` 和 `power_release` 等开放重装、开关机时再用。 注册和找回的链接、验证码、进行中的 Google 登录只在内存里，不落库（12 第 3.2 节）。

| 表 | 列 |
|---|---|
| **`users`** | `id`（主键，`usr_` 加随机串）、`email`、`email_key`（转成小写，唯一）、`password_hash`（可空，PHC 格式）、`disabled_at`、`tenant_limit`（默认 1）、`terms_version`、`terms_at`、`created_at`、`last_login_at` |
| **`user_identities`** | `provider`（只许 `google`）、`subject`（联合主键）、`user_id`、`created_at`。一个用户至多一个 Google |
| **`user_sessions`** | `id`（公开的短标识）、`token_sha256`（唯一）、`user_id`、`created_at`、`last_used_at`、`expires_at`、`verified_at`（最近一次验证）、`revoked_at`、`user_agent`（截到 200 个字符，不可信）、`source`。清理同 `sessions` |
| **`environment_requests`** | `id`、`user_id`、`purpose`（注销时清空，`reason` 同时清空）、`software`（2026-12-28 起不读不写，总是默认的 `[]`，以前的留着；下一个版本再删这一列）、`state`（`Pending`、`Approved`、`Rejected`、`Withdrawn`）、`reason`、`tenant_id`、`created_at`、`decided_at`、`decided_by`。每个用户至多一行 `Pending`（部分唯一索引） |
| **`tenant_resets`** | `id`、`tenant_id`、`host`、`user_id`、`at`。只追加，用来数用户的重装次数；满 7 天清 |
| **`announcements`** | `id`、`title`、`body`、`starts_at`、`ends_at`、`created_at`、`updated_at` |
| **`portal_settings`** | 只有一行。`registration_open`（默认假）；`smtp_host`、`smtp_port`、`smtp_security`、`smtp_username`、`smtp_password_ct`、`smtp_password_nonce`、`smtp_from`、`smtp_from_name`；`smtp_key_id`；`google_client_id`、`google_secret_ct`、`google_secret_nonce`、`google_key_id`；`version`、`updated_at`。两份密文分两次写，各记各的主密钥编号；加密时绑住表名和列名。`version` 每次改动加一，三样设置共用 |
| **`stripe_keys`** | 每套环境一行，`mode`（主键，`test` 或 `live`）；`api_ct`、`api_nonce`；`restricted`（是不是受限密钥）；`hook_ct`、`hook_nonce`（通知的签名密钥，可空）；`old_hook_ct`、`old_hook_nonce`、`old_hook_until`（换下来的那把再认到什么时候）；`key_id`（一行里的密文一起重新加密，共用一个主密钥编号）；`updated_at` |
| **`mail_outbox`** | 等着发的通知：`id`、`user_id`、`kind`、`data`（jsonb，不含链接、验证码、密钥）、`attempts`、`next_at`、`created_at`。发出或放弃后删掉这一行；删用户时一起删 |

`user_sessions`、`mail_outbox` 的内容不进备份（`pg_dump` 的 `--exclude-table-data`，和 `sessions` 一样）：恢复出来不该让撤销过的会话复活，也不该把旧通知再发一遍。本节其余表进备份，密文列用主密钥加密。Meridian 的用户密钥也不进备份，见第 2.8 节。

| 操作 | 一个事务里做完 |
|---|---|
| 建账号 | 插入 `users`、`user_identities`（Google 的）、`user_sessions`，写 `audit_log`。邮箱或 `subject` 已被占时整个回退 |
| 提交申请 | 先锁用户，检查启用、配额、当前名下有效组数和待批数，插入申请。管理员手动指派和改上限也锁目标用户 |
| 批准申请 | 按用户、申请的顺序加锁，复读状态。已批准返回原组，不重发通知。其余非待批拒绝。核启用且有效组数加本申请不超过当前上限，按第 2.6 节开组、写归属、改申请、写通知和审计。同一申请只开一组，冲突时不分配资源并保持待批 |
| 用户重装 | 同时删掉这一组的 Meridian 密钥。先取这台宿主机的重装锁（`pg_advisory_xact_lock`），数 `tenant_resets`；加一行，再做第 2.6 节「重装工作 VM」的那些 |
| 用户开机 | `work.power` 改成 `Running`（`resources` 版本加一）、`power_release` 记为真、写 `audit_log` |
| 开起来之后 | 处理状态回报的事务里：版本号对得上、`WorkPower` 为真时，改回 `Unmanaged`、清掉标记。组第一次 `Ready` 时，同一个事务里写交付通知的 `mail_outbox` |
| 停用 | 锁用户，写停用、作废会话、删掉他名下各组的 Meridian 密钥、写审计。提交后更新这些组的路由表，停用期间 Meridian 入口不在表里。恢复账号后密钥要重新签发 |
| 注销 | 锁用户，复核有效组、待批申请、未结束交接。删除登录方式、会话、待发通知和用户。历史申请清空用途及理由，申请与重装历史的 `user_id` 为可空外键，删除时置空。审计保留不可复用的用户标识。提交后清内存待办 |
| 改密码 | 改凭据，作废其他会话并审计。找回密码作废全部会话 |

<a id="meridian-storage"></a>

### 2.8 归属与 Meridian 密钥（M14）

迁移 16 加第 2.7 节的表和归属字段，迁移 17 加 `meridian_keys`。迁移 18 不是用户端的表：`software_items` 加 `requires`（第 2.3 节）。迁移 19 也不是：它加 `position`。迁移 20 不改表：`meridian` 这一项的脚本和核对命令还和当初带的一字不差时，换成做成服务的新脚本，修订号加一；你改过的不动（08 第 5.25 条）。

| 控制面记录 | 数据与约束 |
|---|---|
| `tenants` 归属 | `owner_version`（递增）、`ownership_state`（`Unassigned / Assigned / Transferring`）、可空 `next_owner_user_id`、`transfer_started_at`、`transfer_work_incarnation`。现归属见第 2.3 节。交接中只保留原归属供清理和保守计数，用户查询仅认 Assigned |
| `meridian_keys` | `id`（`mk_` 加随机串，主键）、`tenant_id`（外键，有索引）、`name`、`suffix`（当前值的最后 4 个字符）、`digest`（当前值的 SHA-256，唯一）、`key_ct`、`key_nonce`、`key_id`（用主密钥加密的原文，加密时绑住表名、行和列名）、`created_at`、`rotated_at`、`last_used_at` |

标记和停掉入口记在 `tenants.service_ports` 里（第 2.3 节），端口关掉就跟着没了，不另设字段。订阅不存库，内存里最多留 10 秒（13 第 6 节）。

**归属和交接**（M14-07）：

| 步骤 | 做什么 |
|---|---|
| 第一次分配（`Unassigned`） | 一个事务里写归属、归属版本加一、审计。磁盘、登记的公钥、存着的登录私钥、服务端口都不动，随组归这位用户。程序判断不了盘上是谁的东西，由你在确认框里确认是同一个人在用；不是的先重装、换登录密钥 |
| 开始交接（已有归属，换人或解除） | 一个事务里记目标和现在的工作 VM 代次（还没排上宿主机的组没有 VM，记 0）、归属版本加一、状态改 `Transferring`；同时撤销登记的公钥、删掉存着的登录私钥、清空服务端口（都用现有的那几段）、删掉这一组的 Meridian 密钥、写审计。提交后刷新路由表。原用户在用户端当即看不到这一组。交接中不能登记或生成登录密钥、不能开服务端口（409 `OwnershipPending`），调度时也不给它生成密钥 |
| 清理 | 你在管理端点「重装工作 VM」，照原来的确认和删除额度。不自动重装 |
| 完成 | 处理状态回报时、每分钟重算时、改成解除时，锁行复核下面「怎么算清理完」的三项都是 `Done`，目标用户仍启用，状态是当前版本的。都成立才改归属、状态改 `Assigned`（解除的是 `Unassigned`）、写审计（`actor` 是 `system`，方法和路径写发起交接的那个接口）。新用户没有登录密钥，自己在用户端生成 |
| 怎么算清理完 | **SSH**：库里没有公钥和私钥，接入点按它当前那一版声明核过账号（`AccountsInSync` 的版本号对得上），写不进去的名单里没有这一组；没有接入点的算完。**服务端口**：表和声明里都空了，或者只剩这次重装按安装项新开的 Meridian 端口（08 第 5.25 条；开始交接时端口已全部清空，交接中只有重装能开，这时还没有任何密钥），网关按当前这一版配好了。**数据**：工作 VM 的代次大于记下的那个，并且 agent 在这一代报过 `Ready`（`work_host_key_inc` 等于当前代次） |
| 目标用户在途中停用或不要了 | 不放行；可以把目标改为解除，清理完成后组没有归属 |
| 交接中销毁这一组 | 照常销毁。清除时交接结束，清掉目标，归属留在原用户名下，只供查账；`Deleted`、`Purged` 的组不算在他的组数里，也不挡他注销 |

**密钥的改动，各在一个事务里做完**：

| 操作 | 做什么 |
|---|---|
| 创建、轮换、查看、删除（用户） | 先锁用户，再锁组；核账号启用、会话还在、组归他且不在交接中；核入口能用（查看、删除不核）；创建时数一下满没满 10 把。写审计。提交后更新路由表，再返回 |
| 全部作废 | 删掉这一组的所有行。触发的时候：开始交接、重装工作 VM、关掉标成 Meridian 的端口、清除；停用用户时是他名下的每一组；接管时是全部 |
| 记最近使用 | 核对时只在内存里记下时间，每分钟写一次库；重启时丢掉还没写的那一分钟。只读时不写 |

并发的改动统一先锁用户（多个时按标识排序），再锁申请或组。交接没完成时，原用户和要接收的用户都不能注销。

**备份和恢复**。`meridian_keys` 的内容不进备份（和会话一样用 `--exclude-table-data`）。备份里 `db.sql` 的末尾除了把实例标成只读，另把每个没标成 Meridian 的服务端口写上 `held`；接管的事务里再做一次，并删掉全部用户密钥。受管实例的 `secrets` 密文、`meridian_ca` 的公有证书和加密私钥、`meridian_ports` 保护记录都随数据库备份。接管会从 `work.meridianPorts` 恢复本代保护记录。凭据与实例身份不一致时入口保持关闭。见 13 第 5、7 节。

---

## 3. agent（SQLite）

文件 `/var/lib/claudam-agent/agent.db`。打开时设置：`journal_mode=WAL`、`synchronous=FULL`、`foreign_keys=ON`、`busy_timeout=5000`。只有 agent 一个进程读写；两个回退脚本不碰数据库，它们只读写事务目录里的文件。

### 3.1 元数据

**`meta`**（键值）

| 键 | 说明 |
|---|---|
| `store_id` | 建库时生成 |
| `status_seq`、`event_seq` | 两个只增的序号 |
| `schema_version` | |
| `data_key_id` | 数据密钥的编号（密钥文件内容的摘要前 8 位），用来发现密钥文件被换过 |
| `sdn_lock_token` | 自己当前持有的 SDN 锁令牌，没有则空 |
| `sdn_tx` | SDN 事务走到哪一步，JSON：`phase`（`locking`、`locked`、`applying`）、`at`（发取锁请求之前的毫秒时间戳）、`since`（发应用请求之前的秒级时间戳）；没有进行中的事务则空。用法见《04》第 4.2 节 |
| `maintenance_action` | 让宿主机处于维护中的动作号，没有则空 |
| `upgrade_failed_reported` | `failed.json` 里已经记过 `AGENT_UPGRADE_ROLLED_BACK` 的行数（02 第 8 节）；文件比它短（被人删过或清过）时从第一行重新记 |

控制面的实例标识、代际号、证书指纹不在库里，在 `/etc/claudam-agent/controller.json`：库被重建时它们不能跟着丢。

### 3.2 期望与状态

**`resources`**

| 列 | 类型 | 说明 |
|---|---|---|
| `kind`、`name` | text | 联合主键 |
| `generation` | integer | |
| `spec_bytes` | blob | 控制面发来的原始字节 |
| `spec_digest` | text | 控制面给的摘要，收下时核对过 |
| `accepted_at` | text | |

**`status`**

| 列 | 类型 | 说明 |
|---|---|---|
| `kind`、`name` | text | 联合主键 |
| `observed_generation` | integer | |
| `phase` | text | |
| `body` | text（JSON） | 完整的 `status` |
| `status_seq` | integer | 这条状态最后一次实质变化时的序号；有索引 |

写 `status` 的规则：先生成新的 `body`，与旧的逐字节比较，相同就不写；不同才写并把 `meta.status_seq` 加一，两处在同一个事务里。

**`step_state`**（步骤条件的内部记录）

| 列 | 类型 | 说明 |
|---|---|---|
| `kind`、`name`、`step` | text | 联合主键 |
| `inputs_digest` | text | 上次做完时的输入摘要；与当前算出的不同就要重做 |
| `done` | integer | 0 或 1 |
| `fail_streak` | integer | 连续失败次数 |
| `next_attempt_at_mono` | integer | 下次重试的时刻，单调时钟（重启后清零，重启即可立即重试一次） |
| `last_error_class`、`last_error` | text | |
| `last_details` | text（JSON），默认空 | 上次失败带的 `details`（02 第 7.2 节），和 `last_error` 一起写、一起清。M10 加 |

**`health_state`**（健康条件与防抖）

| 列 | 类型 | 说明 |
|---|---|---|
| `kind`、`name`、`item` | text | 联合主键 |
| `ok` | integer | |
| `bad_streak` | integer | 连续几次巡检不过 |
| `corrections` | text（JSON 数组） | 最近一小时内每次自动纠正的时刻 |
| `flapping_since` | text，可空 | |
| `last_drift_at` | text，可空 | |

**`work_install`**（M10 加，工作 VM 里各安装项的进度，04 第 7.3a 节）

| 列 | 类型 | 说明 |
|---|---|---|
| `tenant`、`item`、`revision` | text、text、integer | 联合主键 |
| `incarnation` | integer | 属于工作 VM 的哪一代。代次变了，这一组的行全部删掉重来 |
| `script_sha256` | text | 发进 VM 的那份脚本的摘要，日志里也只记它 |
| `state` | text | `Pending`、`Running`、`Done`、`Failed` |
| `seconds` | integer，可空 | VM 里报的用时 |
| `fail_streak` | integer，默认 0 | 这一项连续失败几次；到 3 就停（02 第 7.2 节）。`Retry`（`Steps`）和收到新版本的声明时清零 |
| `position` | integer | 这一项在声明里的次序，写这一行时记下。`status.work.software` 按它排；交付后声明里的列表再改，状态里的次序也不变 |

`item` 为空、`revision` 为 0 的那一行是装完后的验收：只用它的 `state`（`Done` 表示这一代验过；有哪一项不是 `Done` 时回到 `Pending`，比如还没交付时声明里加了一项）和 `fail_streak`（连续几次 `PostInstallCheckFailed`，到 3 就停）。「这一代全部装完并且再验过」就是这一行为 `Done`，`WorkSoftwareInstalled` 的观察看它。agent 自己的那个兜底时限只在内存里（单调时钟），重启后重新计。组清除时这些行一起删。只加表，旧版本的 agent 不读它（04 第 11 节）。

**`tombstones`**：`kind`、`name`（联合主键）、`last_generation`、`purged_at`。永久保留。

### 3.3 崩溃安全用的表

**`intents`**（意图记录）

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | integer，主键 | |
| `owner_kind`、`owner_name` | text | 哪个资源 |
| `op` | text | 操作名，与《04-dataplane.md》第 4 节的一致，如 `tenant.gw.clone` |
| `object_type` | text | `vm`、`vnet`、`storage`、`volume`、`pool` |
| `object_id` | text | VMID、VNet 名等 |
| `incarnation` | integer，可空 | |
| `state` | text | `Pending`（已落盘，还没确认结果）、`Committed`（对象已观察到）、`Aborted`（确认没有产生对象） |
| `created_at`、`resolved_at` | text | |

`(object_type, object_id)` 上有索引。归属判断：对象上有标记，或者有一条 `Pending` 或 `Committed` 的意图记录指向它，都算自己的。

**`pve_tasks`**

| 列 | 类型 | 说明 |
|---|---|---|
| `upid` | text，主键 | PVE 的任务号 |
| `intent_id` | integer，外键 | |
| `started_at` | text | |
| `state` | text | `Running`、`OK`、`Failed`、`Unknown`（任务记录在 PVE 里已经查不到） |
| `exit_status` | text | |

重启后：所有 `Running` 的任务重新查询状态，接着等。

**`actions`**

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | text，主键 | |
| `kind`、`target_kind`、`target_name` | text | |
| `body` | text（JSON） | |
| `state` | text | `Accepted`、`Running`、`Succeeded`、`Failed`、`Rejected`、`Expired` |
| `checkpoint` | text（JSON） | 执行到哪了；例如 `Reboot` 记下发出重启命令时的开机标识，`UpgradePackages` 记下临时单元的名字 |
| `accepted_at_mono`、`ttl_seconds` | integer | 有效期按单调时钟算；重启后还处于 `Accepted` 的一律 `Expired` |
| `reason`、`result` | text | |
| `accepted_at`、`finished_at` | text | 保留期按 `finished_at` 算：结束满 90 天的行清掉；没结束的不清（02 第 6.2 节） |

**`delete_guard`**：`at_mono`、`at`、`run`、`tenant`、`kind`（`Delete`、`ResetWork`）。滚动一小时内的行数就是已用额度。另有 `delete_grants`：`granted_at_mono`、`granted_at`、`run`、`valid_seconds`、`remaining`、`tenant`（空表示整台宿主机，来自 `AllowBulkDelete`；`Retry` 的 `DeleteQuota` 给的那一次只给动作目标那一组）。重启会让单调时钟归零，所以这两张表同时存墙上时间，重启后按墙上时间保守地重建窗口（宁可多算，不可少算）：已用额度只要任一时钟认为在窗口内就算；许可要两个时钟都认为还有效才算，所以 agent 重启后之前的许可作废，需要时重新发。`run` 是写这一行的 agent 进程的单调时钟标识（每次启动随机生成）：单调时间只和同一个 `run` 的比，别的 `run` 的行（含 `run` 为空的旧行）单调时间不算数，已用额度只看墙上时间，许可一律无效。两个时钟都认为出了窗口、且墙上时间早于两小时以前的 `delete_guard` 行在记额度时删掉。

**`firewall`**（恰好一行）

| 列 | 说明 |
|---|---|
| `state` | `Disabled`、`Armed`、`PendingConfirm`、`Confirmed`、`Drifted` |
| `baseline_digest`、`baseline_rules` | 最后确认的规则 |
| `tx_id`、`tx_nonce`、`tx_rules_digest`、`tx_prev_state` | 未决事务；`tx_prev_state` 是回退后要回到的状态 |
| `last_tx_id`、`last_tx_result`、`last_tx_reason` | |

事务是否未决的最终依据是 `/var/lib/claudam-agent/fw-tx/pending` 这个链接在不在（回退脚本只认它）。agent 启动时把表和文件对一遍，不一致以文件为准。

### 3.4 密钥、事件、日志

**`secrets`**：`name`、`version`（联合主键）、`type`、`ciphertext`、`nonce`、`key_id`、`stored_at`。

**`events`**：`seq`（主键，取自 `meta.event_seq`）、`time`、`level`、`code`、`resource_kind`、`resource_name`、`message`、`details`。保留 30 天。

**`journal`**（执行日志）：`id`、`time`、`owner_kind`、`owner_name`、`op`、`phase`（`start`、`end`）、`ok`、`duration_ms`、`upid`、`summary`（脱敏）。保留 90 天。只用于排查，任何恢复逻辑都不读它。

**清理的时机**：agent 启动时清一次，之后每 24 小时一次（按单调时钟计间隔），每次在一个事务里把 `events`（30 天）、`journal`（90 天）、`actions`（结束满 90 天）按墙上时间整批删掉。墙上时间被拨快只会让旧行早清掉，不影响任何安全判断：宿主机动作的最小间隔记在 `meta` 里，不读 `actions`。控制面还没拉走就被清掉的事件，`GET /v1/events` 用 `truncatedBefore` 告诉控制面（03 第 2.3 节）

**`checks`**：`item`、`resource_kind`、`resource_name`、`time`、`ok`、`details`。每项巡检保留最近 50 次。

**`facts`**：`collected_at`、`body`。只留最新一份。

平台接入点没有自己的表（实现 M8-05 时定，04 第 14.7 节）：慢巡检读到的（`claudam-ap status` 的账号和摘要、从宿主机连各组 sshd 的结果、中转核对的结果）记在 `meta` 的 `ap_patrol:<名字>`；`everReady`、模板名、最近一次对上的 `configDigest`、已报过 `ACCESS_POINT_READY` 的代次记在 `meta` 的 `ap_info:<名字>`。接入点上实际有哪些账号以 `claudam-ap status` 为准；账号写失败的退避只在内存里，agent 重启后立即再试。这两项丢了只会让下一轮重新核对一遍。

**`orphans`**：`object_type`、`object_id`（联合主键）、`first_seen_at`、`last_seen_at`、`reported`。用来保证每个孤儿只在首次发现和消失时各记一次事件。

### 3.5 本地库丢失或损坏时

agent 启动时发现库文件不存在或打不开：把坏文件改名留存，建新库（新的 `store_id`），记 `AGENT_STORE_CREATED`，进入「等待播种」：不做任何改动，只观察，直到控制面重新下发 `HostConfig`。之后按归属标记认领 PVE 上已有的对象。没有意图记录时，归属只认对象上的标记；标记缺失的对象成为孤儿，只报告。`work_install` 丢了不要紧：交付过的组，安装这一步直接算完成；没交付的组重做时，逐项问 VM 里的状态文件，装好的读到 `done`（04 第 7.4 节）。

数据密钥文件丢失或被换：`meta.data_key_id` 对不上，所有本地密钥密文作废并删除，引用它们的组在需要用到密钥的步骤上停在 `WaitingForSecret`，等控制面重发。已经配置好的网关不受影响。

---

## 变更记录

2026-12-09：首版，随 v0.4 设计包。

2026-12-09：开工前补细节（10 第 7 节）。第 2.5 节写明 `artifacts` 表由启动时的扫描登记；第 2.6 节「开通一组」的事务里加上生成密码和平台密钥。

2026-12-09：实现 M1 时补：`instance` 加 `singleton` 列以约束只有一行；`tenants` 加 `purged_at` 列，给「`(host, slot)` 在未清除的行里唯一」一个可判断的依据。

2026-12-09：实现 M2 时补：`hosts.wan_bridge`（迁移 2）。登记接口加了 `wanBridge`，接入器写 `agent.yaml` 要用。

2026-12-08：实现 M3 时补：本地库元数据加 `sdn_tx`，记 SDN 事务的进度，供崩溃恢复用。

2026-12-08：实现 M5 时补：`tenants.host`、`tenants.slot` 改为可空（迁移 3，只放宽约束），`Unschedulable` 的组还没有宿主机和号位；写明编号在开通请求里生成、幂等键补齐的办法、`proxies.last_checked_at` 与熔断计数的含义。

2026-12-08：实现 M6 时补：`delete_grants` 加 `tenant` 列（第 2 号迁移），`Retry` 的放行只给目标那一组；写明许可在 agent 重启后作废（按「两个时钟都认为有效」判断）。原设计只说了按墙上时间保守重建，没说许可怎么算才算保守。

2026-12-08：实现 M7 时补：`instance.read_only_reason` 写明备份导出里的只读标记和接管后清空。
2026-12-08：实现 M7 时补：`resources.held_reason`（接管后暂不下发）；`agents.write_blocked_reason` 写明接管待处理的用法。
2026-12-08：实现 M7 时补：`agents.next_cert_spki_fp`、`agents.controller_pins`（证书续期）。

2026-12-11：`delete_guard`、`delete_grants` 加 `run`：单调时间只和同一个进程的比，旧行按墙上时间；过期行清理。原来新进程拿自己的单调时间和旧进程记的比，旧行会在某次重启后重新落进窗口（R8 第 4 步额度多算一次）；重启前的许可也可能重新生效。

2026-12-13：`instance` 加 `agent_epoch`；代际号的取值改为「接管次数加随机后缀」（03 第 3.7 节；迁移 6）。

2026-12-14：`resource_status` 加 `store_id`（迁移 7）：换库后新库的状态序号从 0 起，原来只比序号，会被旧行挡住。

2026-12-14：平台接入点（08 第 5.11 到 5.13 条）：`hosts` 加接入点两把私钥的密文和资源名的序号；`tenants` 加租户公钥和工作 VM 的主机公钥；`secrets.type` 加 `SSHPrivateKey`；agent 加 `ap_accounts`；第 2.6 节加相关的事务边界。迁移只加列和表，可空或带缺省值。

2026-12-14：负责人把外面怎么连到接入点改选甲（08 第 5.12 条）：`hosts` 去掉隧道私钥的两列，加 `ap_external_check`。

2026-12-14：每组一个对外端口、每组一把主机密钥（08 第 5.14 条）：`hosts` 去掉接入点主机私钥的三列（还没建过），`ap_external_check` 改为按账号；`tenants` 加 `ap_host_key_ct`、`ap_host_key_nonce`；第 2.6 节开通、登记公钥、第一次设置接入点三行跟着改。

2026-12-14：实现 M8-06 时补：第 3.4 节去掉 agent 的 `ap_accounts`，改写成 M8-05 实际的做法（`meta` 的 `ap_patrol:<名字>`、`ap_info:<名字>` 和内存里的退避，04 第 14.7 节）；`tenants.ap_host_key_ct` 的密钥版本不再写死为 1（03 第 3.2a 节）；第 2.6 节加重算账号列表的加锁顺序。迁移 8 加 `hosts.ap_external_check`、`ap_next_seq` 和 `tenants` 的七列，并把 M8-05 期间写成 2 的 `min_schema_revision` 按 03 第 3.2a 节改回（只有接入点和 `Access` 模板是 2）。

2026-12-15：加管理界面（《11-web-admin.md》）：第 1 节「时间」加登录会话这一处例外（待负责人确认）；第 2.5 节 `audit_log` 加 `actor`、加 `sessions` 表；第 2.6 节加登录、退出。还没实现。

2026-12-16：第 1 节「时间」里登录会话这一处例外，负责人已确认（08 第 8.7 条）。

2026-12-16：第 2.5 节加 `backup_remote` 表，`backups` 加 `remote_at`、`remote_result`（迁移 9）；第 2.6 节加一行（08 第 2.16 条）。

2026-12-16：第 1 节「只追加的表」写明审计和历史不清；第 2.5 节写明控制面怎么清事件；第 3.3 节 `actions` 写明按 `finished_at` 清、没结束的不清；第 3.4 节加清理的时机。原因：两边都没有调用清理的代码，agent 的本地库和控制面的事件表从接入起一直在长（方案 `docs/proposals/web-admin.md` 第 12 节第 5 条）。

2026-12-16：管理界面按负责人的新决定改（08 第 8.6、8.9 条）：第 2.5 节 `sessions` 加 `admin_token_fp`（换管理令牌后会话失效）、`scope`、`label`，「会话值」改称「会话令牌」，接管时清空；第 1 节写明 `events.acknowledged_at` 是只追加的唯一例外；第 2.3 节 `tenants` 加 `ap_host_pub`，组详情不再每次解开私钥；第 2.6 节登录一行写明撤销旧会话。

2026-12-16：M9-01、M9-02 实现后补：迁移 10 加 `sessions`（`scope` 带约束）、`audit_log.actor`、`tenants.ap_host_pub` 和 `tenant_history` 的 `(tenant_id, id)` 索引；`ap_host_pub` 改为控制面启动时补（要主密钥，迁移里做不了），读时为空就现算；`sessions` 的清理写成实际的三种情形，指纹对不上的按空闲期限清；按表排除数据已核。

2026-12-17：加开通时给工作 VM 装环境（08 第 5.16 条，M10）：第 2.3 节加 `software_items`、`software_revisions`、`tenants.software`；第 2.6 节开通、重装的事务里抄安装项，加「改一组的安装项」「新建、修改、删除安装项」两行；第 3.2 节 agent 加 `work_install`；第 3.5 节写明它丢了怎么办。还没实现。

2026-12-17：M10-05 写代码前补：`step_state` 加 `last_details`（02 第 7.2 节，失败的 `details` 一直带着）；`work_install` 加 `position`，加装完后验收的那一行，`fail_streak` 在新版本的声明时也清零。两样在同一个迁移里（agent 的第 4 号），只加表、加带缺省值的列。

2026-12-17：M10-05 实现了第 3.2 节的 `work_install` 和 `step_state.last_details`（agent 的第 4 号迁移）；写明验收那一行在有项没装好时回到 `Pending`。

2026-12-18：开组时由平台生成租户的登录密钥（08 第 5.18 条，方案 `docs/proposals/generated-access-key.md`）：第 2.3 节 `tenants` 加 `access_key_source`、`access_key_priv_ct`、`access_key_priv_nonce`（M10-10 的一次只加列的迁移）；第 2.6 节开通、登记撤销公钥写明登录密钥，加重新生成、删掉存着的私钥两行。

2026-12-18：第 3.1 节 `meta` 加 `upgrade_failed_reported`：agent 启动时据此给回滚补记 `AGENT_UPGRADE_ROLLED_BACK`（02 第 8 节；审查发现这个事件从来没记过）。

2026-12-18：全部改名为 claudam（08 第 3.5 条）：正文里的名字换新（变更记录和写明原名的几处不改）。

2026-12-18：控制面搬到宿主机并对公网（08 第 8.11 条）：迁移 13 加 `admin_credential`、`sessions.auth`、`sessions.reauth_at`、`audit_log.source`；`auth` 为 `password` 的会话不记管理令牌指纹。

2026-12-18：实现 M12-03 时补：`admin_credential` 加 `key_id`、`pending_key_id`（主密钥编号，第 1 节「密文」要求密文旁边存它，原表里漏了）；写明待确认的密文和正式的绑定同一个名字，确认时原样搬过去。

2026-12-20：迁移 14 加 `admin_credential.otp_required`（登录的一次性码可以关，08 第 8.11 条）。

2026-12-21：从外面用工作 VM 里的服务（08 第 5.20 条，M13）：第 2.3 节 `tenants` 加 `service_ports`；第 2.6 节加「改一组的服务端口」。迁移 15 只加这一列。agent 的本地库不用改。还没实现。

2026-12-22：迁移 15 做了（M13-06），和 2026-12-21 写的一样。

2026-12-24：加第 2.7 节用户端的表和事务边界，第 2.3 节 `tenants` 加 `owner_user_id`、`power_release`（M14，迁移 16 起）。agent 的本地库不变。还没实现。

2026-12-25：第 2.7、2.8 节补申请并发、注销、归属交接、绑定、操作和恢复。区分控制面与环境内授权服务的数据。

2026-12-25：第二轮审查。第 2.8 节把归属和交接单列成表，不依赖 Meridian：第一次分配直接生效，交接在开始的事务里就撤销公钥、清空服务端口，重装由负责人点。

2026-12-25：迁移 16 实现（M14-04）。第 2.7 节 `portal_settings` 的 `key_id` 分成 `smtp_key_id`、`google_key_id`；`audit_log` 另加 `(actor, id)` 索引，给用户自己的操作记录用。

2026-12-25：第 2.7 节写明 `portal_settings` 的密文绑住什么、`version` 怎么用（M14-05）。

2026-12-25：M14-07 实现。第 2.8 节「归属和交接」写明没排上的组记的代次、交接中拒收什么、四项清理各怎么算完、完成的审计怎么记、销毁后归属留给谁。

2026-12-25：第 2.5 节 `sessions` 加 `host`（迁移 16，M14-12）：管理界面换名字后，原来名字上的会话全部作废。

2026-12-26：第 2.8 节按 13 的新做法改：绑定、操作记录和连接私钥的表都不要了，换成 `meridian_keys` 一张（迁移 17）；交接的清理去掉 Meridian 一项。第 2.3 节 `service_ports` 每项加 `meridian`、`frozen`、`held`。

2026-12-27：第 2.3 节 `software_items` 加 `requires`（迁移 18，08 第 5.23 条），改安装项由按名字的锁改成一把锁。

2026-12-28：第 2.3 节 `software_items` 加 `position`（迁移 19，08 第 5.24 条），`tenants.software` 改为调度时写；第 2.6 节跟着改；第 2.7 节 `environment_requests.software` 不再用。

2026-12-28：迁移 20 换 `meridian` 的脚本；第 2.6 节重装时可能新开一个端口，开通的事务里同样写 `service_ports`（08 第 5.25 条）。

2026-12-29：迁移 21 更新未定制的 Meridian 安装项，新增 `meridian_ports` 记录新建工作 VM 各端口最近受保护的代次。`tenants.meridian_ready_inc` 对已有 VM 留空，不回填。新建工作 VM 时启用保护，0 表示尚未首次就绪，正数是最近确认就绪的代次。实例密钥使用加密 secrets 表。

2026-12-29 · 迁移 21 的 meridian_ca 单独保管加密签发密钥和公开根证书。受管入口就绪须有本代安装证明。

2026-12-29：第 2.4 节补代理轮换、编辑和删除的事务边界。

2026-12-29 · 补充同时上报相同出口和停用后恢复轮换标记的处理。

2026-12-31：迁移 24：`stripe_keys`、当前渠道、最近一次渠道故障、争议通知的交易号（14 第 5 节）。只加表、加列，旧版本照常能用这个库。
