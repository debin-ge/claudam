# 09 运维手册

> 2026-12-30 · [购买与续费](14-commerce.md)更新　普通构建禁用支付。接管时先停收和冻结自动销毁，核对订单、原组、归属和最近备份时间，在产品页「结束接管保护」后再按开关逐步恢复（14 第 4 节）。

日期：2026-12-09（北京时间）
配套：《01-architecture.md》v0.4 第 13 节。
本文写的是出了状况怎么办。正常使用时一切经 claudam-control 的接口，你不需要在宿主机上敲命令。下面标了「手动」的步骤是例外：只在对应的通道全都断了的时候才用，都在 PVE 网页的节点 Shell 里执行。这些流程在 M7 阶段要全部演练一遍（《06-implementation-plan.md》第 2 节）。

---

## 1. 接入前：读两个指纹

登记宿主机时要提交你自己读到的 SSH 主机密钥指纹和 8006 的证书指纹，控制面连上去比对。在 PVE 网页的节点 Shell 里执行，都是只读的：

```bash
for f in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf "$f"; done
openssl x509 -in /etc/pve/local/pve-ssl.pem -noout -fingerprint -sha256
```

如果你给 PVE 换过自定义证书，第二条里的文件换成 `/etc/pve/local/pveproxy-ssl.pem`。本机 2026-12-08 读到的 8006 证书指纹记在《07-facts-and-environment.md》第 1 节。

---

## 2. 自救矩阵

四条通道，按优先顺序用：

| 通道 | 依赖什么 | 能做什么 |
|---|---|---|
| A. 9443 | agent 在跑；控制面的证书；防火墙放行 | 一切日常操作 |
| B. 22 | sshd 在跑；控制面的 SSH 私钥；防火墙放行 | 重装 agent、读日志、任何命令 |
| C. 8006 | PVE 在跑；root 密码（和二次验证） | 网页里的节点 Shell，等于 root |
| D. 服务商面板 | 服务商账号 | 重装系统。宿主机上的一切都没了 |

各种故障下哪条还能用、该怎么办：

| 故障 | A | B | C | 处理 |
|---|---|---|---|---|
| agent 进程崩溃或卡死 | 断 | 通 | 通 | systemd 会自己重启；连续失败会自动回滚到最后确认的版本。还不行：调「重装 agent」接口（走 B） |
| agent 升级后连不上 | 断 | 通 | 通 | 等 10 分钟自动回滚。没回滚：重装 agent |
| 防火墙规则写错把 9443 挡了 | 断 | 可能断 | 可能断 | 事务没确认，5 分钟后自动恢复到改动之前。底线规则保证了 22、8006、9443 三条总在规则集里，所以这种情况只可能来自程序缺陷 |
| 防火墙事务期间宿主机重启 | — | — | — | 开机守卫在 agent 之前把规则恢复 |
| 有人在网页里把防火墙规则改坏了 | 视情况 | 视情况 | 通 | 走 C：手动执行 `pve-firewall stop` 先停掉防火墙，再让控制面发起一次防火墙事务把规则写回 |
| agent 的证书过期 | 断 | 通 | 通 | 调「重装 agent」接口并带上重签证书的选项（走 B） |
| 本机 PVE 接口不可用 | 通 | 通 | 断 | agent 暂停一切改动并报告；VM 继续运行。走 B 看 `pveproxy`、`pve-cluster` 的状态 |
| agent 的本地库损坏 | 通 | 通 | 通 | agent 自己建新库并等待重新播种；控制面发现库标识变了，自动重发 |
| agent 在和你对着改 | 通 | 通 | 通 | 发 `Pause` 动作；或手动 `touch /etc/claudam-agent/pause` |
| 你的电脑坏了或丢了 | 断 | 断 | 通 | 第 3、4 节 |
| SSH 私钥丢了但控制面还在 | 通 | 断 | 通 | 重新接入（第 3.3 节） |
| root 密码忘了 | 通 | 通 | 断 | 走 B 重设 |
| 应用 SDN 后 `vmbr0` 的地址或默认路由变了（严重事件 `HOST_UPLINK_CHANGED`） | 多半断 | 多半断 | 视情况 | agent 已自己停止一切改动（原因 `UplinkChanged`），VM 照常运行。不要重启宿主机，不要再改网络或 SDN。A 还通时先在控制面看事件和宿主机状态；能打开 8006 就在节点的网络页里看 `vmbr0` 的地址和网关，只看不改，把现象交给开发，按只读的结论再定怎么改回。改回后 agent 每分钟核对一次，对了就自动解除。A、B、C 都断就只剩 D |
| 网络配置或引导坏了 | 断 | 断 | 断 | 只剩 D。这就是设计上尽量不碰这两样的原因 |

A、B、C 同时断的情况只有最后一行。A 和 B 用的凭据都在你的电脑上，所以「电脑没了」时只剩 C，而 C 现在只靠 root 密码——这是把 8006 的加固定为上线门槛的原因。

**搬家以后（M12，第 13 节）。** A 和 B 的凭据（控制面的证书、SSH 私钥）都在宿主机上的密钥目录里，你电脑上有一份副本；控制面经本机连 agent，A 不再经过公网。上表照旧适用，另有这几种：

| 故障 | 处理 |
|---|---|
| 你的电脑坏了或丢了 | 控制面照常在宿主机上跑，各组不受影响。电脑上的副本（管理令牌、SSH 私钥、恢复密钥、密钥目录）是全部凭据，丢了按第 4 节处理；坏了而没有被别人拿到，就从你另存的副本恢复到新电脑上 |
| 宿主机被入侵 | 控制面和全部密钥随之泄露，按第 4 节处理：新的控制面先起在你的电脑上（第 3.1 节的「搬回你的电脑」）。宿主机本身要不要重装由你定，08 第 1.7 条不承诺恢复 |
| 界面打不开（证书没申请下来、Caddy 没起来）、被全局限速挡在外面、手机丢了 | 应急入口（第 13.3 节）：经 SSH 端口转发用管理令牌 |
| claudam-control 或数据库起不来 | 走 B：`systemctl status claudam-control postgresql@17-main`、`journalctl -u claudam-control`；退回上一个版本（第 13.7 节）。agent 照常按已有声明工作 |


---

## 3. 恢复流程

### 3.1 控制面数据库损坏，或者换了一台电脑（有备份）

1. 用恢复密钥解开备份文件；在新环境里放好其中的密钥目录，恢复数据库，启动 Compose。
2. claudam-control 以只读方式启动：恢复出来的数据库本身带着「从备份恢复」的只读标记（第 8 节）；代际号和密钥目录里的不一致时也只读。`GET /api/v1/status` 会写明原因。
3. 调 `POST /api/v1/system/takeover`。控制面换一个更大的代际号（写成「第几次-后缀」，如 `6-1a2b3c4d`），逐台宿主机接管，把 agent 上更新的资源导回数据库。
4. 看接管的结果（返回里，也记在 `CP_TAKEOVER_DONE` 事件里）：有没有「数据库里有而 agent 上没有」的资源等你决定（`GET /api/v1/status` 的 `held`；逐个调 `POST /api/v1/hosts/{h}/resources/{kind}/{name}/held`，`resend` 重发或 `drop` 丢弃）；有没有冲突（号位或代理被另一组占着），冲突的组没有导回，按返回里写的处理；备份之后开通的组，资源导回来了，但它们的工作 VM 密码明文和平台私钥在备份里没有，这几组以后需要时只能重装工作 VM。
5. 备份之后变化过的代理状态，按导回的 `Tenant` 里实际在用的代理重新对一遍（控制面在接管时自动做，结果列在返回里）。
6. 放开服务端口（M14 起）。没标成 Meridian 的端口在恢复之后都停着，逐组核对再放开；Meridian 的用户密钥全部作废，请用户重新创建（第 16.6 节表里「从备份恢复或接管之后」一行）。

**控制面在宿主机上时（M12 起）。** 第 1 步改由部署器做：`claudam-deploy restore --version <版本> --backup <文件> --recovery-key <文件>`，和搬家是同一条命令（第 13.6 节第 4 步）：在你电脑上解开备份，经 SSH 把密钥目录和 `db.sql` 送到宿主机，以 `claudam-control` 的身份经套接字导入（第 8 节），起服务，接管；之后第 3 到 5 步照旧，经 SSH 端口转发调接口（第 13.3 节）。

**从宿主机搬回你的电脑。** 反过来走搬家（第 13.6 节）：先经 SSH 转发备一份，`claudam-deploy stop` 停掉宿主机上的 claudam-control 和界面（停了就不再起来，两个控制面同时在跑时 agent 只认代际号大的那个，旧的被拒并记 `CONTROLLER_STALE_REJECTED`）；在你电脑上按本节第 1 步用 Compose 恢复这份备份；第 2 到 5 步照旧。这时界面又只在本机，`CLAUDAM_EXTERNAL_CHECKS` 回到 `on`。

### 3.2 agent 的本地库或数据密钥丢了

不需要你做什么。agent 建新库，控制面重新播种，agent 按归属标记认领现有的 VM；交付过的工作 VM 按标记里的 `delivered` 认领，不会再进 VM 探测（04 第 7.4 节）。数据密钥丢了的，控制面重发密钥。期间各组照常运行。

要等的：各组按开通位一组一组过一遍，每组重做一次代理自检（两轮，间隔 30 秒），所以组多时要过一阵才都回到 `Ready`；宿主机防火墙按当前生效的规则记基线（03 第 3.5 节）。补不回来的：各组 `status` 里工作 VM 的 SSH 主机密钥、验收探测结果和模板名，到下次重装才有。删除额度的计数从零开始。演练：`reinstall-agent` 带 `resetStore: true`（第 3.4 节），旧库改名留在宿主机上。

### 3.3 密钥目录丢了，没有备份（或者只丢了 SSH 私钥、CA）

这种情况下 A 和 B 都用不了。宿主机的 SSH 已经不收密码，所以要先经 C 手动放一把新的公钥，再重新接入：

1. 新起一个 claudam-control（它会生成全新的密钥目录和实例标识）。
2. 调 `GET /api/v1/system/ssh-public-key` 取新的控制面公钥。**手动**：在 PVE 网页的节点 Shell 里把这一行追加到 `/etc/pve/priv/authorized_keys`，并删掉旧的那一行。
3. 像第一次接入那样登记宿主机、提交两个指纹；调接入接口时带 `reenroll: true`（不需要 root 密码）。
4. 接入器用密钥登录，换掉宿主机上的控制面 CA 证书、`controller.json`（新的实例标识、代际号、指纹）、发布签名公钥；重新给 agent 签证书；重启 agent。**agent 的本地库保留。**
5. 数据库如果也没了：所有宿主机都重新接入后调 `POST /api/v1/system/takeover`（`confirm` 填 `takeover`），控制面从 agent 导入全部资源（《03-protocol-and-api.md》第 3.7 节）。能恢复的是每一组的声明；恢复不了的是只存在于控制面的东西——代理池清单和各代理的密码、工作 VM 的密码明文、平台私钥。各组会继续运行；导回的组用的代理不在池里，接管结果里会逐个列出；要换代理得重新导入代理清单。

改名之前接入、布局还没迁的宿主机（现在的 `pve01`）上，这一节的重新接入和「重装 agent」带的重签证书都做不了：接入器登录之后就停下，不动宿主机（04 第 15.1 节）。布局迁走之前，密钥目录的备份更要紧；迁布局见第 10.2 节。

所以密钥目录和数据库必须有一份不在这台电脑上的备份。

### 3.4 agent 彻底起不来

调「重装 agent」接口（走 B）。接入器换程序、保留本地库和密钥、重启。默认重装 agent 现在的版本；怀疑就是这个版本坏了，带 `bundledVersion: true` 装控制面带的版本（不走试用期，装上就算数）。连 B 也不通时，手动在节点 Shell 里看 `systemctl status claudam-agent` 和 `journalctl -u claudam-agent`，把输出给到开发的人。

---

## 4. 电脑丢失或被入侵

搬家以后（M12）：你电脑上的副本（管理令牌、SSH 私钥、恢复密钥、密钥目录）照样是全部凭据，丢了照本节处理；宿主机被入侵时同样照本节处理，新的控制面先起在你的电脑上。另加一步：经应急入口换界面的密码和验证器（第 13.2 节）。

电脑上有能控制所有宿主机的全部凭据，拿到电脑的人和你有同样的权限，代际号拦不住他。处置要快，顺序如下：

| 步 | 做什么 | 通道 |
|---|---|---|
| 1 | 切断：**手动**在每台宿主机上执行 `systemctl stop claudam-agent`，并从 `/etc/pve/priv/authorized_keys` 里删掉控制面的那一行公钥。此后旧凭据在 A、B 上都没用了。各组继续运行，只是暂时没有巡检和自愈 | C |
| 2 | 改 PVE 的 root 密码（它没存在电脑上，但稳妥起见） | C |
| 3 | 在新电脑上起 claudam-control，让它生成全新的密钥目录（记下这次显示的恢复密钥），然后停掉，按第 8 节把留着它的日志清掉。有备份时：把新目录里的 `master.key` 和 `instance.json` 换成备份里 `keys/` 下的那两个文件（其余文件**不要**恢复），按第 8 节恢复数据库，再启动。实例标识要和数据库对得上，接管才做得了；旧的 CA、客户端证书、SSH 密钥、发布签名都不再用 | — |
| 3a | 有备份时调 `POST /api/v1/system/takeover`。这时宿主机还只认旧证书，接管结果里它们都是「离线」，各宿主机被挡住写入；等第 4 步重新接入后，控制面连上时自动把每台的接管做完 | — |
| 4 | 按第 3.3 节重新接入每台宿主机（先经 C 手动加一行新公钥）。新的 CA、新的指纹、新的 SSH 密钥、新的发布签名随之换上 | C，然后 B |
| 5 | 数据库是从备份恢复的：旧密文要用旧主密钥解，所以第 3 步沿用了备份里的 `master.key`。这把主密钥在丢失的电脑上也有，它保护的代理密码和工作 VM 密码明文按第 6、7 步当作已泄露处理。换成新主密钥并重新加密全部密文的功能暂不做，后期再考虑（`key_id` 列已留好） | — |
| 6 | 把所有代理的账号密码当作已泄露：联系代理的提供方更换，或者逐组换代理 | A |
| 7 | 工作 VM 的 root 密码明文也在数据库里：视情况重设。重设的办法是在那一组的详情页点「重装工作 VM…」（接口 `reset-work`）：工作 VM 代次加一，生成新密码，**工作 VM 上的数据会清掉**，并计入删除额度。root 密码是「仅创建时」的字段（02 第 4.1 节的可变性表），不重装改不了 | A |
| 8 | 平台替租户生成、控制面还存着私钥的登录密钥（组详情「接入」里写着「平台生成，私钥存着」的组，08 第 5.18 条）也当作已泄露：逐组先「撤销公钥…」（断开正在进行的会话），再「生成登录密钥…」，把新私钥和发给租户的内容重新发给租户。私钥已经删掉的、用租户自己公钥的组不用动。不清数据 | A |

---

## 5. 有租户之后升级和重启宿主机

| 步 | 做什么 |
|---|---|
| 1 | 确认没有组正在开通、更新或删除；没有模板在建；没有未决的防火墙事务。有的话 agent 会拒绝。agent 看的是各组已发布的阶段：一组刚收下、第一步还没做完时看不出来；M10-09 之前的版本整个第一轮都看不出来（08 第 7.22 条）。以确认框里列的检查为准 |
| 2 | 确认控制面刚做过备份 |
| 3 | 发 `upgrade-packages`。看结果里的前后版本、是否需要重启、PVE 版本是否还在测试范围内 |
| 4 | PVE 版本超出了测试范围：先不要开通新组；对着真机跑一遍一致性用例（《06-implementation-plan.md》第 3 节），通过后再继续 |
| 5 | 需要重启时发 `reboot`。所有组的网络会中断几分钟。目前没有通知租户的机制，需要你自己提前告知 |
| 6 | 重启后确认：宿主机回到 `Ready`；防火墙仍是 `Confirmed`；各组回到 `Ready`；超线程仍是关的 |

每次只做一台宿主机。

管理界面上这几步在宿主机详情的「改配置、防火墙、升级、重启」里做（第三档，要输入宿主机名）：每个确认框先列出第 1、2 步的检查结果（有没有组没收敛、模板在建、防火墙事务未决、升级或重装在跑，最近一次成功的备份是不是在一小时之内），重启的框里提醒先通知租户；`upgrade-packages` 跑完显示要不要重启和 PVE 版本，重启之后列出第 6 步要看的几项。这些只是列出来，不替 agent 拒收。

**重启顺带清掉 PVE 重复加的规则。** 每应用一次 SDN（开一组、删一组），nat 表的两条 SNAT 各多一份、raw 表的连接跟踪分区规则多两份（《07-facts-and-environment.md》第 2.16 节）。不影响转发，重启后回到一份，不需要为它专门重启。以后要改宿主机的公网地址、出口网卡或开了 SNAT 的网段时，旧规则会排在前面先命中，改完必须重启一次。

---

## 6. 日常看什么

你的电脑上线时打开管理界面的总览页（M9-05 起，《11-web-admin.md》第 5 节），下表七样都在这一页上：需要关注的组和原因、各宿主机、组和代理池的计数、严重事件、备份、接管后暂不下发的资源。界面打不开时照旧调一次 `GET /api/v1/status`（带管理令牌），看的还是这几样：

| 看什么 | 正常应该是 |
|---|---|
| `controller.readOnly` | 假 |
| 各宿主机的阶段和连接 | `Ready`、`Online` |
| 各宿主机的 `firewall` | `Confirmed` |
| `tenants.attention` | 空。有 `Blocked`、`Failed`、`Degraded` 的组会列在这里，带原因。调度不上的组（`Unschedulable`）在 M9-02 之前的控制面上只在组列表里标出；M9-02 起（控制面重建之后）这里也列，最多列 100 组，总数看 `attentionTotal`（08 第 7.20 条） |
| 总览的「没标已看的严重事件」 | 空。离线期间发生的严重事件会在这里，不限多久以前；看过、处理过的在事件页标为已看（M9-09 起，控制面重建之后；之前是 `events.criticalSince`，只有最近 24 小时） |
| `backup.lastAt`、`backup.lastResult` | 一天之内，结果是成功。`lastAt` 是最近一次，失败的也算；M9-02 起（控制面重建之后）直接看 `backup.lastOkAt`（最近一次成功的） |
| `proxies.byState` | `Free` 的数量够用 |

离线期间发生的事要等上线才看得到，这是不做告警外发的代价。

**用完 PVE 控制台就关掉。** 在网页里打开某台 VM 的控制台，PVE 会把这个会话记成针对这台 VM 的活动任务（`vncproxy`），直到控制台关掉。agent 把有活动任务的 VM 当作进行中（04 第 4.1 节）。所以控制台开着时，agent 对这台 VM 的改动（重装、删除等）会一直等，不报错，状态停在 `Converging`。R7 重装工作 VM 时就因此等了约 9 分钟（07 第 2.12 节）。现在看得到在等什么：那一组的 `status.waiting` 写明是哪台 VM、什么任务、谁开的、从什么时候起；等别人的任务满 5 分钟，组列表和 `GET /api/v1/status` 的 `attention` 会列出它，并记 `TENANT_VM_BUSY`。看到「a console is open」就去关控制台。

---

## 7. 暂停开关

你要在宿主机上亲自处理问题时，先让 agent 停手：

| 方式 | 做法 |
|---|---|
| 远程 | 调 `pause` 动作，给一个时长；到时自动恢复，或调 `resume` |
| 本机（**手动**） | `touch /etc/claudam-agent/pause`；处理完 `rm /etc/claudam-agent/pause` |

暂停期间 agent 仍然观察和回报，只是不做任何改动。防火墙事务的回退和升级的回滚不受暂停影响。暂停状态会显示在宿主机的阶段里，不会被忘掉。

---

## 8. 备份

| 项 | 说明 |
|---|---|
| 内容 | 数据库的完整导出，加密钥目录的全部文件，打成一个文件。数据库里的密钥列（代理密码、root 密码、各组的平台私钥和主机私钥、还存着的登录私钥）在导出里是用主密钥加密的密文，主密钥在 `keys/` 里，整个文件再用恢复密钥加密。删掉一组存着的登录私钥后做的备份里就没有它了，之前的备份等按保留期轮换掉 |
| 加密 | 用密钥目录里的一把公钥加密。对应的私钥叫恢复密钥，在 claudam-control 第一次初始化时显示一次，由你抄走另存，不留在这台电脑上。**它显示在启动日志里，抄走之后要把日志清掉**：Compose 里重建这个容器就行（`docker compose -f deploy/compose.yaml up -d --force-recreate claudam-control`，旧容器的日志随它一起删）。装在宿主机上时密钥目录是部署器送去的，不在那里生成，日志里没有它。没有恢复密钥就解不开备份。格式是 age（X25519 接收方）：有恢复密钥，用标准的 `age` 工具就能解开，不需要 claudam-control |
| 频率 | 每天一次，保留 14 份；另可随时调接口做一次 |
| 存放 | 写到你电脑上的备份目录（M12 起是宿主机的 `/var/lib/claudam/backups`；MinIO 配好之前，以后的备份只在宿主机上，要另外拷一份出来：`claudam-deploy fetch-backup`）。配置了兼容 S3 的存储时（本节下面），每份写成后另传一份到存储桶；没配置时**你需要自己把它同步到另一个地方**（另一台设备或云盘）：只放在同一台电脑上等于没有备份 |
| 不备份的 | agent 的本地库（可以从控制面重建）；宿主机上的 VM 磁盘（本期不承诺故障恢复）；管理界面的登录会话（M9 起；从备份恢复出来要重新登录，05 第 2.5 节） |
| 检查 | `status` 里有最近一次备份的时间和结果；备份失败是严重事件 |
| 演练 | 上线前做一次完整的恢复演练（上线门槛第 5 项） |
| 文件 | `claudam-backup-<UTC 时间>-e<代际号的可读写法>.tar.age`（如 `-e6-1a2b3c4d`），先写临时文件再改名。解开后是一个 tar：`manifest.json`（版本、代际号、时间、`db.sql` 的 sha256）、`db.sql`（`pg_dump` 的纯 SQL 导出，不带属主和权限）、`keys/`（密钥目录的全部文件） |
| 恢复后只读 | `db.sql` 的最后一句把实例标成只读（原因写明「从备份恢复」）。所以任何一份备份恢复出来，claudam-control 都以只读方式启动，直到你做接管（第 3.1 节）。正在运行的那个数据库不受影响：这句只在导出的文件里 |

**上传到兼容 S3 的存储（2026-12-16 加，08 第 2.16 条）。** 都在你的电脑上经接口做，不碰宿主机。

1. 在服务商那边：建一个只给备份用的私有存储桶；建一把只能写入和读取这个桶的访问密钥（AWS 的写法是 `s3:PutObject`、`s3:GetObject`），不给删除和列目录；给桶设生命周期规则（比如 90 天后删除），要防误删可以再开对象锁。claudam-control 不删远端的对象。
2. 配置：在管理界面的系统页「备份上传」点「配置…」，先「测试连接」，再保存（2026-12-19 起；要 5 分钟内输过一次性码）；或用管理令牌调 `PUT /api/v1/system/backup-remote`（03 第 4.2 节）。测试连接按填的值传一个小的测试文件 `<前缀>claudam-connection-test` 再读回，不保存；这个文件每次覆盖，按桶的生命周期过期。秘密访问密钥只写不读，之后只改别的项时可以不再给它。保存后马上在后台把最新一份备份传上去。
   地址用 `https://` 或 `http://` 都行（2026-12-20 起）。用 http 时：密钥不上线路，备份内容本来是加密的，不会泄露；但线路上看得到对象名、大小和访问密钥 ID，能改包的中间人可以假装上传成功（控制面记了成功、桶里却没有）。宿主机到存储走公网时尽量用 https；用 http 的，隔一阵从桶里下载一份、用恢复密钥解开核对。
3. 核对：`GET /api/v1/status` 的 `backup.remote`，事件 `CP_BACKUP_UPLOADED`。失败是严重事件 `CP_BACKUP_UPLOAD_FAILED`，之后每小时补传最新一份。
4. 恢复时先从存储桶把文件下载下来（服务商的网页、`aws s3 cp`、`rclone` 都行），再照下面的命令解开。
5. 关掉：系统页的「关掉上传…」，或 `DELETE /api/v1/system/backup-remote?confirm=backup-remote`。桶里已有的对象不动。

配置存在数据库里，所以从备份恢复、接管之后，上传跟着恢复；只读时不上传。

从备份恢复数据库的命令（在你的电脑上，**不是**宿主机上；第 3.1 节第 1 步）：

```bash
age -d -i <恢复密钥文件> claudam-backup-….tar.age > backup.tar
mkdir restore && tar -xf backup.tar -C restore
docker compose -f deploy/compose.yaml stop claudam-control
docker compose -f deploy/compose.yaml exec -T db dropdb -U claudam claudam
docker compose -f deploy/compose.yaml exec -T db createdb -U claudam claudam
docker compose -f deploy/compose.yaml exec -T db psql -U claudam -d claudam -v ON_ERROR_STOP=1 < restore/db.sql
```

控制面在宿主机上时（M12 起）不用上面的 Docker 命令：部署器的 `restore` 在你电脑上解开备份，经 SSH 的标准输入把 `db.sql` 交给宿主机上以 `claudam-control` 身份运行的 `psql -v ON_ERROR_STOP=1 -d claudam`（经 Unix 套接字，不经 Docker），密钥目录同样经标准输入送过去（第 13.6 节）。备份文件、恢复密钥都不上命令行参数。

密钥目录：换电脑时把 `restore/keys/` 的内容放进 `deploy/keys/`；原来的密钥目录还在时不要覆盖它（第 4 节的情况只取 `master.key`）。然后 `docker compose -f deploy/compose.yaml up -d`。

恢复密钥丢了（控制面还在）：已有的备份都解不开了，等于没有备份，要马上换一把。claudam-control 只在启动时读一次 `backup.pub`，不需要别的改动。都在你的电脑上做：

1. 生成新的一对：`age-keygen -pq=false -o <私钥文件>`（X25519，08 第 2.12 节定的格式；age 1.4.0 默认生成的是抗量子的混合密钥，claudam-control 不认）。私钥只写进这个文件，屏幕上打印的是公钥（`age1…` 开头的一行）。
2. 把私钥文件另存到别处（不在这台电脑上），本机这份删掉。
3. `docker compose -f deploy/compose.yaml stop claudam-control`；把 `deploy/keys/backup.pub` 的内容换成新公钥（一行，文件权限保持只读）；再 `start`。
4. 立刻调 `POST /api/v1/system/backup` 做一份，用新私钥按上面的命令解开，看 `manifest.json` 里的代际号和时间对得上。
5. 旧的备份没有私钥谁也解不开，留着或删掉都行。

---

## 9. 平台接入点和租户接入

设计在 04 第 14 节。下面的操作都在你的电脑上做，不在宿主机上敲命令：管理界面上做得到的写在前面（第一、二档，11 第 6 节；第二档的按钮点开是一个确认框，要手动输入组编号或宿主机名），后面是同一件事的接口写法。`$CC` 指 `http://127.0.0.1:7080/api/v1`，请求都带管理令牌。

### 9.1 第一次设置

1. 建接入点的模板：管理界面的「模板」页，「建模板」里选宿主机、角色 `Access`，填镜像地址和校验和（镜像同网关模板），点「建模板」，输入宿主机名确认；在下面的列表里等它 `Ready`。接口：`POST $CC/templates`，`{"host":"pve01","role":"Access","image":{…}}`。
2. 设置接入点：在宿主机详情点「接入点」，这时写着「这台宿主机没有接入点」；点「设置接入点…」，选第 1 步建的模板，端口段和规格空着用缺省值（`basePort` 20000，第 n 号位的组用 `20000 + n`；2 核、2048 MiB、4 GiB），输入宿主机名确认。接口：`PATCH $CC/hosts/pve01/access-point`，`{"template":"ap-…"}`；要换一段端口才带 `"exposure":{"basePort":…}`。
3. 在宿主机详情点「接入点」，等阶段为 `Ready`（接口：`GET $CC/hosts/pve01/access-point` 的 `status.phase`）。这时还没有账号，没有端口在听，`externalCheck` 是空的；外面通不通要等第一组开了接入才测得到（第 9.2 节）。

### 9.2 给一组开接入

2026-12-18 起（08 第 5.18 条），开组时平台已经替每组生成了一把登录密钥并登记好公钥，不用再向租户要公钥；租户想用自己的，走下面的第 1、2 步换掉。

1. 默认：什么都不用做，公钥在调度时已登记（组详情「接入」里写着「平台生成」）。交付之后点「看私钥…」，输入组编号，私钥显示 60 秒，点「复制私钥」。接口：`GET $CC/tenants/<编号>/credentials/access-key?confirm=<编号>`，取 `privateKey`。每次看都记审计。复制后私钥会留在电脑的剪贴板里，页面清不掉：发完之后复制一段别的内容把它盖掉。
   租户要用自己的：让他发来一把公钥（`~/.ssh/id_ed25519.pub` 这样的一行）。RSA 不收，请他用 `ssh-keygen -t ed25519` 生成一把。在「接入」里点「换公钥」贴进这一行（没有登记过的是「登记」）。接口：`PUT $CC/tenants/<编号>/access-key`，`{"publicKey":"ssh-ed25519 AAAA… 他的注释"}`。平台生成的那把随之作废，存着的私钥删掉。
   已经开好、没有平台生成的密钥的组（2026-12-18 之前开的）：点「生成登录密钥…」，输入组编号；会替换已登记的公钥。接口：`POST $CC/tenants/<编号>/actions/generate-access-key`，`{"confirm":"<编号>"}`。
2. 私钥怎么发（到第 4 步发给租户时）：私钥和第 4 步的内容分两条发，最好走两个不同的渠道（比如一个用聊天、一个用邮件），不要贴进公开的频道或工单。私钥没有口令，租户收到后可以自己 `ssh-keygen -p -f ~/.ssh/claudam-<编号>` 加一个。发完、租户确认能登进去之后，可以点「删掉存着的私钥…」：之后平台给不出这把私钥，租户丢了只能重新生成。接口：`DELETE $CC/tenants/<编号>/credentials/access-key?confirm=<编号>`。
3. 在同一页等「接入」的状态为 `Active`（通常 1 分钟内），再等「从外面测」为 `Pass`（控制面从你的电脑连这一组的端口 `access.port`，读到的是这一组的主机公钥）。接口：`GET $CC/tenants/<编号>` 的 `access.state`、`access.externalCheck.result`。
   想自己再看一次：`ssh-keyscan -t ed25519 -p <access.port> 203.0.113.121`，输出的公钥应当和 `access.knownHosts` 里的一致。
4. 点「复制发给租户的内容」，发给他：复制的就是第 9.3 节的文字，已经填好 `access.login` 和 `access.knownHosts`；公钥是平台生成的时候用带 `-i` 的那一版。里面不含私钥。一次给好几组发，在接入点页点「导出发给各组的内容」，存下来的文本文件里每一组一段，还没 `Active` 的组写明原因。

### 9.3 发给租户的内容

```
Your environment is ready.

1. Add this line to ~/.ssh/known_hosts (it lets ssh verify the server the first time):
   <access.knownHosts>

2. Connect with:
   <access.login>

You are root on your own VM. This connection gives you a terminal only:
running a remote command, scp/sftp and port forwarding are not available.
Use git or curl inside the VM to fetch files.
```

公钥是平台生成的（`access.key.source` 为 `generated`）时用这一版，私钥另外发：

```
Your environment is ready.

1. Save the private key I sent you separately as ~/.ssh/claudam-<编号> and run:
   chmod 600 ~/.ssh/claudam-<编号>

2. Add this line to ~/.ssh/known_hosts (it lets ssh verify the server the first time):
   <access.knownHosts>

3. Connect with:
   ssh -i ~/.ssh/claudam-<编号> <access.login 里 ssh 之后的部分>

You are root on your own VM. This connection gives you a terminal only:
running a remote command, scp/sftp and port forwarding are not available.
Use git or curl inside the VM to fetch files.
```

用户名区分大小写，照原样发。

这一组开着服务端口（第 15 节）时，后面再接这一段。一个端口一行；收明文的端口多一行，`http://` 开头，行末加 `, unencrypted`：

```
Services on your VM can be reached from the internet at:
   https://<编号小写><端口>.<服务域名>   -> port <端口> on your VM

- These addresses are open to the whole internet. We do not add any login in
  front of them: your service must require its own password or key.
- The service must listen on 0.0.0.0, not only on 127.0.0.1.
- Always write https://. Over http:// everything, including keys, is sent
  unencrypted.
- Traffic passes through Cloudflare and is decrypted there.
- A request that sends nothing back for 125 seconds is cut off: use streaming
  for long calls. Uploads are limited to 100 MB per request. Long connections
  may be dropped from time to time, so clients should reconnect.
- If your service sets login cookies, give them names starting with __Host-.
- To open another port or close one, ask us.
```

有标成 Meridian 的端口时改两处，对用户写 AI service（08 第 1.29 条）。它那一行的末尾写 `-> AI service on port <端口> of your VM, API key required`；另加下面这两条，别的端口都没开时不要「These addresses」和「must listen on 0.0.0.0」那两条，开着时前一条开头的 These 写成 The other。恢复之后停着的端口不列。

```
- The AI service is already running on your VM. Log in to your own Claude
  account once, in the VM's terminal: claude auth login
- Its address only takes requests with an API key. Create one on the
  "API 密钥" page of your account.
```

不管开没开端口，两版的末尾都再加一条规定（08 第 5.20 条；只写在说明里，平台不检测、不拦截）：

```
Running tunnels or similar tools on the VM (cloudflared, ngrok, frp, etc.) is
not allowed. If you need a service to be reachable from outside, ask us to
open a port.
```

两段界面的「复制发给租户的内容」和接入点页的导出都会带上（M13 起）。控制面升级到带 M13 的版本之前，禁止隧道的那一段可以自己贴上发。

### 9.4 撤销一组的接入

在这一组的详情页，「接入」里点「撤销公钥…」，输入组编号确认。接口：`DELETE $CC/tenants/<编号>/access-key`。接入点上这一组的账号被撤掉，他正在进行的会话立即断开；平台生成、还存着的私钥一起删掉。组本身不受影响。怀疑私钥泄露时先这样撤销，再「生成登录密钥…」发新的：直接「重新生成…」挡得住新连接，挡不住已经连着的会话。删除一组、重装工作 VM 时会自动撤掉；重装之后新的工作 VM 交付了，控制面自动把账号加回来（公钥不用重新登记）。

要一下子关掉所有租户的接入：接入点页点「删除接入点…」，输入宿主机名（不是接入点的名字）确认。接口：`DELETE $CC/hosts/pve01/access-point?confirm=pve01`。先删端口转发、再删接入点。以后再「设置接入点」（`PATCH`）建回来，各组的端口（`basePort` 没改的话）和主机公钥都不变，租户那边不用改。

### 9.5 出问题时

| 看到的 | 意思 | 怎么办 |
|---|---|---|
| 某一组的 `externalCheck` 为 `Unreachable`，而接入点 `Ready` | 宿主机里面这一组正常，外面连不进这一组的端口 | 先看你的电脑能不能上网；再看 `PortForwardInSync`、`SSHReachable`（`details` 里有没有这个编号）。都正常而外面还是不通：只有个别组不通，多半是那个端口被扫描、被限速了，过一阵再测；所有组都不通，可能是服务商在网络上挡了这一段，换一段试（接入点页「改接入点设置…」改 `basePort`，接口是 `PATCH` 改 `exposure.basePort`；所有组的端口都会变，要把新的 `access.login`、`access.knownHosts` 重新发给每个租户，用接入点页的「导出发给各组的内容」） |
| 某一组的 `externalCheck` 为 `HostKeyMismatch` | 这个端口上答话的不是这一组的 sshd | 不要让这个租户连。先撤掉这一组的接入（第 9.4 节），再查 |
| `PortForwardInSync` 为假，`Flapping` | agent 一小时内写回了好几次，有别的东西在改宿主机的 nat 表 | agent 已经停下只报告。告诉我，先查是什么在改，再在接入点页点「解除抖动（retry Flapping）…」（接口：`POST $CC/hosts/pve01/access-point/actions/retry`，`{"scope":"Flapping"}`） |
| `SSHReachable` 为假 | 宿主机连不到接入点上 `details` 里那几组的 sshd | 看 `AccessPointHealthy`（agent 会重启停了的 sshd）；必要时在接入点页点「重建接入点…」（接口：`POST $CC/hosts/pve01/access-point/actions/rebuild`；所有组的会话全断，租户重连即可，端口和主机公钥不变） |
| 账号 `Failed`，`HostKeyMismatch` | 经中转看到的工作 VM 主机公钥和交付时记的不一样 | 租户自己换了主机密钥，或者出了别的事。先问租户；他确实换了，本期只能重装工作 VM（清数据）或请他换回 |
| 账号 `Failed`，`RelayUnreachable` | 接入点连不到这一组网关的中转口 | 看这一组的网关、工作 VM 的电源；工作 VM 关着时不核对 |
| 账号 `Inactive` | 这一组不满足生效条件 | 看 `reason`：没交付、在删、重装后还没交付 |

宿主机重启后，端口转发在 agent 起来后一分钟内写回；这之前租户连不上，各组照常运行。


---

## 10. 升级控制面

搬家以后（M12）控制面在宿主机上，升级改用部署器（第 13.7 节）；本节的 Compose 写法只用于你电脑上的开发环境，以及搬回你电脑的情况（第 3.1 节）。

都在你的电脑上做，不碰宿主机。M9 起 `web` 容器和 claudam-control 用同一个版本号，一起构建、一起换（11 第 2.1 节）。

1. 先备一份：`POST /api/v1/system/backup`。
2. 构建并换上新版本：

```bash
export CLAUDAM_VERSION=$(git describe --tags --always --dirty)
```

```bash
make agent VERSION=$CLAUDAM_VERSION
```

```bash
docker compose -f deploy/compose.yaml up -d --build
```

   **版本号已经是 GitHub 上的一个 Release 时**（M12-09 起，推到公开仓库 `main` 的每个提交都会发一个同名的 Release，第 13.1 节），agent 不在本机编，用那个 Release 包里的：一个版本名只登记一个摘要（03 第 5 节），而这台电脑（arm64）编出的 agent 和工作流（amd64）编的不一样（10 的 M12-09）；本机先按自己编的登记了，搬家后宿主机上的控制面拿到 Release 里那一份就拒收，这个版本也就装不上了。所以把上面的 `make agent` 换成下面这几条（只在你的电脑上，下载的东西放在一个新建的空目录里；`REPO` 和 `.local/deploy.env` 里的一样，第 13 节），再接着 `docker compose … up -d --build`：

```bash
d=$(mktemp -d) && gh release download "$CLAUDAM_VERSION" --repo "$REPO" -D "$d" && (cd "$d" && shasum -a 256 -c SHA256SUMS) && tar -xzf "$d/claudam-$CLAUDAM_VERSION-linux-amd64.tar.gz" -C "$d" "./agents/$CLAUDAM_VERSION/claudam-agent" && install -m 755 "$d/agents/$CLAUDAM_VERSION/claudam-agent" bin/linux-amd64/claudam-agent && rm -rf "$d"
```

   不在 `main` 上的本地版本（带 `-dirty` 的、开发分支上的）照旧 `make agent`：GitHub 上没有同名的 Release，不会撞。

3. 核对：`GET /api/v1/status` 的 `controller.version` 是新的版本号；M9 起界面的状态栏两个版本一样。

加了 `web` 之后的第一次（M9-03）：Compose 的网络变了（数据库挪进只有 claudam-control 连得到的内部网络，11 第 2.1 节），所以数据库和 claudam-control 的容器都会重建，数据在 `deploy/data/` 里不动；`web` 镜像构建时要连 npm 的登记处装依赖。核对时另在浏览器里打开 `http://claudam.localhost:7088`，能看到登录页。
4. 宿主机上的 agent 不跟着换。要升级它另走 03 第 3.4 节。

数据库的迁移只向前：新版本启动时把库迁到最新，之后再换回旧版本的镜像，它会因库的版本比自己新而拒绝启动。要退回只能用第 1 步的备份恢复（第 8 节）；恢复出来是只读的，要接管（第 3.1 节）。

### 10.1 改名为 claudam 后的第一次升级

2026-12-18 起全部改名为 claudam（08 第 3.5 条）。在这之前起的控制面：Compose 项目名 `cc-platform`，服务 `cc-control`，容器 `cc-platform-db-1`、`cc-platform-cc-control-1`、`cc-platform-web-1`，数据库的角色和库名都是 `cc`，环境变量 `CC_*`。现在的 `deploy/compose.yaml`：项目名 `claudam`，服务 `claudam-control`，角色和库名 `claudam`，环境变量 `CLAUDAM_*`（新程序看到旧的 `CC_*` 拒绝启动，说明改成什么）。这一次不能直接走上面的第 2 步：直接 `up` 会按新项目名另起一套，第二个 PostgreSQL 打开同一个 `deploy/data/postgres`，可能把库弄坏；新程序也连不上名叫 `cc` 的库。按下面的顺序做，只做一次，都在你的电脑上：

1. 在仓库根目录跑切换脚本。它会问一次，输入 `claudam` 才往下走：

```bash
sh deploy/rename-claudam.sh
```

   它依次：经还在跑的旧控制面备一份（管理令牌经标准输入交给 curl，不上命令行）；按旧项目名停掉并删掉旧的容器和网络；只按新名字起数据库；把角色和库从 `cc` 改名为 `claudam`（经一个临时超级用户，做完删掉）；用 `deploy/data/db_password` 里的密码按 claudam-control 的连法登录一次，登不上才重设密码；改写 `deploy/data/db_url` 里的角色和库名（密码部分不动，不显示）。数据、密钥、备份、录像都不动。每一步先看现状、做过的跳过，所以中途断了（或报错、按原因处理之后）再跑一次，从断的地方接着做。旧控制面已经不在跑时，备份做不了，它会停下：确认手里有一份新的备份（第 8 节）之后加 `--no-backup` 再跑。
2. 走上面的第 2 步（`CLAUDAM_VERSION`、`make agent`、`docker compose … up -d --build`）。
3. 核对：容器名是 `claudam-db-1`、`claudam-claudam-control-1`、`claudam-web-1`；下面这条什么也不输出（旧项目一个容器都不剩）：

```bash
docker ps -a --filter label=com.docker.compose.project=cc-platform --format '{{.Names}}'
```

   第 3 步的版本号核对照做；宿主机的 `connection` 是 `Online`，阶段不变（`GET /api/v1/status`）。
4. 在 `http://claudam.localhost:7088` 重新登录一次：地址、cookie 名、令牌前缀都换了，改名前签发的会话全部失效（11 第 3.2 节）。`make web-dev` 连的网络是 `claudam_default`。旧的镜像（`cc-control:…`、`cc-web:…`）留着不碍事，要省空间可以自己删。

控制面停着的这一会儿，宿主机上的 agent 照常按已有的声明收敛，claudam-control 起来后自己重连。它对还没升级的 agent 照旧说旧协议（03 第 1.2 节），所以之后照常能升级 agent（03 第 3.4 节）。宿主机上、PVE 上的名字不在这一步换：先升 agent（升到结构修订号 5 的版本，下面两步都够用），再迁布局（第 10.2 节，方案 `proposals/rename-claudam.md` 第 5.3 节），再迁 PVE 上的对象（第 10.3 节，方案第 5.4 节）；迁之前 agent 在那台宿主机上照旧写旧名字（04 第 15 节）。

改过名之后不要回到改名前的代码：它连的是名叫 `cc` 的角色和库。要退回，只能用第 1 步的备份按第 8 节恢复到新版本上。之后的升级照常走上面的第 2 步。


### 10.2 迁移宿主机上的布局（改名的第 5.3 步）

改名之前接入的宿主机（`pve01`）上，agent 的目录、单元、程序名和 PVE 用户还是 `cc-agent` 的（04 第 15.1 节）。这一步把它们换成 `claudam-agent` 的，一台宿主机做一次，由你发起；PVE 上的资源池、SDN、VM 名等不在这一步换（方案第 5.4 节）。控制面经 SSH 做完全部，不用你在宿主机上敲命令（04 第 15.5 节）。

1. 先做：agent 已经升到结构修订号不低于 4 的版本（升到 5 的，第 10.3 节也够用），试用期已过（第 10.1 节之后的「升级 agent」，宿主机详情里 agent 的修订号不低于 4）；立即备份一份（第 8 节）；宿主机详情里防火墙没有未决的事务、没有升级或重装在跑；最好挑没有组在开通的时候。
2. 在管理界面宿主机详情的「危险操作」里，「名字的家族」一组（只在改名之前建的宿主机上有）点「迁移到新布局」，输入宿主机名（第三档，11 第 6 节）；或者调接口 `POST /api/v1/hosts/pve01/migrate-layout`，正文 `{"confirm": "pve01"}`（03 第 4.3 节）。回 409 的，看 `message`：agent 的修订号不够就先升级；别的流程在跑就等它结束。
3. 跟着看宿主机详情里「接入的进度」：`MigrateLayout/Preconditions` 到 `MigrateLayout/Done`。中间 agent 停几十秒，宿主机的连接会变成 `Stale` 或 `Offline` 再回来，各组和防火墙不受影响。
4. 核对：事件 `CP_HOST_LAYOUT_MIGRATED`；宿主机 `Online`，阶段不变，agent 的版本、库标识没变；几分钟后 `HostConfig` 的条件都回到原样（agent 在新布局上把 SSH 加固、sysctl、关超线程的文件换成新名字，04 第 15.1 节）。

**失败了。** 看事件 `CP_HOST_LAYOUT_MIGRATION_FAILED` 的 `details`：`step` 是停在哪一步，`error` 是原因。

| 情形 | 做什么 |
|---|---|
| 停在 `Preconditions` | 宿主机上什么都没动。按 `error` 处理（等试用期过、等防火墙事务结束、等软件包升级结束、先处理待应用的网络改动，09 第 2 节），再点一次 |
| 停在 `Identity` | agent 一直在跑。多半是 `pvesh` 报错，看 `error`；处理后再点一次 |
| 停在 `StopAgent` 到 `Start`，`rolledBack` 为真，`agentAnswers` 为真 | 已经退回旧布局，旧 agent 在跑（Warning）。按 `error` 查原因，处理后再点一次 |
| 同上，`rolledBack` 为假或 `agentAnswers` 为假 | 严重事件：宿主机停在新旧之间，agent 可能没在跑，VM 照常运行。先再点一次迁移（往前做完是最快的恢复）；还不行，把事件的 `details` 给到开发的人 |
| 停在 `RemoveOldIdentity` | 新 agent 已经在跑、核过了，只是旧的 PVE 用户、角色或留作退回的文件没删完。再点一次 |

迁移途中 claudam-control 重启了的，`enrollment.step` 停在半路、没有事件：再点一次。

### 10.3 把宿主机上 PVE 的对象迁到新名字

方案 `proposals/rename-claudam.md` 第 5.4 节，做法在 04 第 15.4 节。迁之前这台宿主机上 PVE 的名字是旧的（区域 `cczone`、平台 VNet `ccplat`、资源池和 VM 名 `cc-…`），照常工作；迁不迁不影响开通和使用。迁的是 PVE 上的对象，不是宿主机上的目录和单元（那是布局，方案第 5.3 节）。

**之前。**

1. 宿主机的 agent 升到结构修订号 5 的版本，升级已经确认（03 第 3.4 节）。
2. 宿主机详情里的步骤条件都为真（配置收敛在当前一代）。
3. 没有在路上的组、接入点、模板：不在开通、换代理、重装、删除、建模板的中间。挑一个不开通新组的时候做。
4. SDN 那一段先在沙箱的嵌套 PVE 里演练过（04 第 15.4.7 节，06 第 3 节 M11 的验收表）。

不满足时接口回 409，界面上写明是哪一条，什么都没发。

**做。**

1. 宿主机详情的第三档操作里点「把 PVE 上的对象迁到新名字」，重新验证、手动输入宿主机名。控制面发出新一代的宿主机配置，返回新的代次。
2. 看宿主机详情的条件：`SDNReady`、`PoolsReady`、`ObjectsMigrated` 先变假、再依次变真，一般一两分钟。中间平台接入点断一会儿（从它的网卡换到 `plat` 到 agent 再应用一次 SDN、把留在内核里的 `ccplat` 删掉，04 第 15.4.1 节；沙箱里十几二十秒；真机上（2026-12-19）从外面每 3 秒连一次，一次也没断，不到 3 秒），各组的网关不断；接入点的端口转发随后由接入点自己改成新链（事件 `ACCESS_FORWARD_RESTORED`，这一次是预期的）。
3. 三个都为真之后，点一次「应用防火墙」：宿主机防火墙规则的备注换成 `claudam:` 开头，规则本身不变，照常走事务和外部确认（03 第 3.3 节）。在这之前宿主机详情里「有未应用的防火墙改动」为真，说的就是这件事。
4. 核对（只读，在 PVE 网页上看就行）：数据中心 → SDN 里只有区域 `claudam`，VNet 是 `gwout`、`plat` 和各组的 `tn…`；资源池只有 `claudam-gw`、`claudam-tpl`、`claudam-work`；网关、模板、接入点的名字是 `claudam-…`；**已交付的工作 VM 名字不变**（还是 `cc-work-…`，这是对的：名字是它的主机名，改了 cloud-init 会当成新机器，07 第 2.28 节）。之后新开的工作 VM 用新名字。

**停住了。**

| 看到的 | 意思 | 怎么办 |
|---|---|---|
| `SDNReady` 为假，`LegacyZoneUnsupported` | 旧区域设了 IPAM、DHCP 等 agent 不会迁的选项，消息里写着是哪一项；什么都没改 | 别在网页里动 SDN，把条件的消息发给我们，另行处理 |
| `SDNReady` 为假，`OwnershipConflict` | 已经有叫 `claudam` 的区域或叫 `plat` 的 VNet，不是 agent 建的 | 同上 |
| `SDNReady` 为假，`ForeignPendingSDNChanges` 或 `PendingNetworkChanges` | 有人在 PVE 网页里改了 SDN 或宿主机网络而没点应用 | 和平常一样：在网页里应用或撤掉那份改动，agent 定时重看，自己接着做 |
| `SDNReady` 为假，`UplinkChanged` | 应用之后 `vmbr0` 不对（严重事件 `HOST_UPLINK_CHANGED`） | 按第 2 节那一行处理 |
| `PoolsReady` 为假，`LegacyPoolNotEmpty` | 旧资源池里除了 VM 还有存储、网络资源或子池，agent 不删这个池 | 在网页里把那几项从旧池里拿走，agent 自己接着删 |
| `ObjectsMigrated` 为假，`InProgress` | 在等 SDN 那一段，或者某台 VM 带锁、有任务（控制台开着也算） | 等；消息里写着在等什么，控制台开着就关掉 |
| `ObjectsMigrated` 为假，`BridgeNotRemoved` | 接入点已换到 `plat`，但内核里的 `ccplat` 上还挂着别的网卡（条件的 `details` 里 `ports` 列着），agent 不重载；这时接入点不通 | 把条件的消息发给我们，另行处理；别在 PVE 网页里改网络。那块网卡拿走之后 agent 自己接着清理 |
| 迁的途中宿主机重启过，接入点停着 | 开机时 `ccplat` 已不存在，接入点起不来；`ObjectsMigrated` 把它的网卡（停着时也能改）换到 `plat` 之后，接入点的控制器把它起来（04 第 15.4.3 节） | 等；`AccessPointRunning` 变真就好了 |
| 接入点一直不通、`ObjectsMigrated` 为假而消息里有 `hotplug problem` | 运行中的接入点换网桥没成（07 第 2.30 节，演练要核的一项） | 把条件的消息发给我们，另行处理；别在 PVE 网页里改接入点 |

迁移中途 agent 重启、控制面重启都没关系：每一段都是先看现状再改，做过的跳过（04 第 15.4 节）。迁过之后不能迁回旧名字。

---

## 11. 换管理令牌

M9 起，换管理令牌会让全部会话失效（08 第 8.9 条）：浏览器要重新登录，开发环境要重新起。2026-12-18 起（M12）只作废用管理令牌换来的只读会话（开发环境），界面的会话不受影响；要一次撤销界面的全部会话，换密码和验证器（第 13.2 节）。什么时候换：怀疑令牌泄露；想撤销开发环境的会话。

控制面在宿主机上时用部署器：`claudam-deploy rotate-admin-token` 在你电脑上生成新令牌，写进你电脑上的副本，经 SSH 的标准输入写进宿主机的 `admin.token` 并重启 claudam-control；令牌不上屏幕、不进命令行参数。下面的命令是你电脑上 Compose 的写法。只撤销其中一个，在系统页「有效的会话」里点「撤销」（M9-09 起），不用换令牌。

都在你的电脑上做。claudam-control 只在启动时读一次 `admin.token`；密钥目录缺文件时它拒绝启动（03 第 5 节），所以是把文件内容换掉，不是删掉。M9-01 实现时核对过：claudam-control 读这个文件时去掉首尾的空白，要求至少 32 个字符；首次启动生成的令牌是 32 字节随机数的 base64url（43 个字符，权限 400），下面第二条命令生成的是同一种写法；换了令牌并重启后，之前的会话全部返回 401，用新令牌登录正常（单元测试）。

```bash
docker compose -f deploy/compose.yaml stop claudam-control
```

```bash
chmod u+w deploy/keys/admin.token && openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n' > deploy/keys/admin.token && chmod 400 deploy/keys/admin.token
```

```bash
docker compose -f deploy/compose.yaml start claudam-control
```

新令牌只写进文件，不在屏幕上显示、不进命令行参数。之后用旧令牌的脚本都返回 401，要改成读这个文件。已有的备份里是旧令牌：从那些备份恢复出来的控制面用旧令牌，上面没有会话。

## 12. 安装项：开通时给工作 VM 装环境

设计在 02 第 4.3 节、04 第 7.3a 节，接口在 03 第 4.10 节。M10 加，代码和管理界面都做了（M10-03 到 M10-07）；真机上还没开过带安装项的组（M10-08），下面经代理的用时和流量等那时再补。都在你的电脑上做：管理界面上做得到的写在前面（新建、修改、删除安装项和重装是第二档，确认框里要手动输入名字或组编号，11 第 6 节），后面是同一件事的接口写法。`$CC` 指 `http://127.0.0.1:7080/api/v1`，请求都带管理令牌。

**用之前。** 宿主机的 agent 要升到认识安装项的版本（结构修订号 3）并且升级已经确认，控制面要升到 M10-06 之后；先升 agent，再升控制面（10 的 M10）。没升的话，带安装项的组停在 `Unschedulable`（`AgentTooOld`，见第 12.4 节最后），不带的照常开通。

**是什么。** 一个安装项是一段脚本、一条核对命令和一个时限。每开一组，agent 在交付之前把全部安装项按次序在工作 VM 里以 root 逐项执行，全部装完、再验一遍网络和 SSH 主机公钥，这一组才 `Ready`。一项都没有就什么都不装。交付之后不进工作 VM：已经交付的组不会补装、不会升级，要装只能重装（数据清空）。

### 12.1 开通时自动装

不用选，也不能选（2026-12-28 起，08 第 5.24 条）：每开一组，都把「安装项」页上的全部按那里的次序装一遍，管理端直接开通、批准用户的申请、重装都一样。「开通」的表单里写着会装哪几项。不想装的，从「安装项」页删掉。

**有一项装不上，之后开的每一组都会停在这一步**，所以新加、改动一项之后，先自己开一组试过。

开通之后在组详情的「安装项」卡片里看：逐项显示「等着装」「正在装」「装好了」「失败」和用时，以及抄进声明的是第几版、核对命令、脚本的 SHA-256；安装项后来又改过的，旁边注明它现在是第几版。这些来自 `status.work.software`；`WorkSoftwareInstalled` 是第十个步骤条件，在「开通进度和健康」里。

还没调度的组（`Unschedulable`）到调度那一刻才取安装项，等的时候改了什么，都以那时的为准。

装的时候这一组占着开通位，后面的组等它；这期间宿主机不能重启、不能升级软件包。

### 12.2 仓库里带的两项

| 名字 | 装什么 | 沙箱里的实测（直接出网，07 第 2.25 节） | 真机上经代理（07 第 2.26 节） |
|---|---|---|---|
| `nodejs` | Node 官方的压缩包解到 `/usr/local`，再把 npm 升到最新。取的都是当时的最新版，不固定版本 | 19 秒；下载 76 MB；占磁盘 266 MB | 20 秒 |
| `meridian` | `npm install -g @rynfar/meridian @anthropic-ai/claude-code`（带 `--allow-scripts`），然后做成系统服务 `meridian.service`，用这一组的端口起来，确认 `/livez` 通。「要先装」`nodejs` | 39 秒；下载 267 MB；占磁盘 582 MB | 22 秒 |

下载走这一组自己的代理，流量算在它头上。真机上第一次经代理装（2026-12-17）：两项一次装成，安装这一步 49 秒，从提交到交付约 3 分钟；带两项的组比不带的多等不到 1 分钟。经代理的流量：工作 VM 开机以来收了约 509 MB，几乎都是这两项下的，比沙箱量的 343 MB 多（没有拆开多在哪，07 第 2.26 节）；连网关自己的在内，这一组那天在代理上下行约 511 MB、上行约 5 MB。两项是第一次升级时插进数据库的，之后改、删都随你，以后的版本不会改回去。

不固定版本的后果：不同日子开的组装到的版本不同；上游哪天发了一版坏的，开通会停在这一步，不会交付出去。

装完之后租户要知道的：

- Meridian 交付时已经在跑（`meridian.service`，08 第 5.25 条），开机自启，但没有登录任何账号。用户在工作 VM 里运行 `claude auth login` 登录自己的 Claude 账号，约一分钟内生效，不用重启（07 第 2.42 节）；要接几个订阅的用 `meridian profile add <名字> --headless`。平台不往 VM 里放任何账号和令牌。
- 受管 Meridian 只听特权回环端口，TLS 入口只听本组工作 VM 的内网地址，保留实例密钥和网关来源限制。用户向平台出示另外的用户密钥。
- `/var/lib/claudam-install/`、`/var/log/claudam-install/` 里是安装用的脚本和日志，可以删。

### 12.3 加一项、改一项

管理界面的「安装项」页（导航「资源」下）：

- 列表里每一项有修订号、说明、核对命令、时限、脚本的大小和 SHA-256、几组的声明里有它；点「看脚本」才去取脚本。
- 「新建安装项」：填名字、说明、要先装的项、脚本、核对命令、时限，点开确认框后输入这一项的名字。脚本里有非 ASCII 字符的，界面标出第几行第几列、是哪个字符，不发出去；密钥的写法只由控制面查，被拒时照原样显示它给的原因。
- 「修改安装项」：打开时重新取一次现在的脚本，取到了才能改。
- 「删除安装项」：确认框里写着几组的声明里有它。别的安装项「要先装」它时删不掉（409，`RequiredByOthers`），先在那几项里去掉。
- **「要先装」**（2026-12-27 起）：脚本要用到别的安装项装的东西，就在这里勾上它们。它们在「安装次序」里必须排在这一项前面：排在后面的勾不上，先挪再勾；次序反了的存不进去。改它不加修订号，也不影响已经有声明的组。`meridian` 出厂写着 `nodejs`。

接口：`PUT $CC/software/<名字>`，`{"description":"…","requires":["nodejs"],"script":"…","verify":"…","timeoutSeconds":600}`。整份替换：不写 `requires` 就是清空它。改了脚本、核对命令或时限，修订号加一；只改说明或 `requires` 不加。`GET $CC/software` 看列表，`GET $CC/software/<名字>` 看脚本。删除是 `DELETE $CC/software/<名字>?confirm=<名字>`；删掉再建同名的，修订号接着往上加。

**安装次序**（2026-12-28 起）：页面最上面一栏，用每一项旁边的箭头挪，挪好了点「存次序」。「要先装」的项必须在前面，会弄反的箭头点不了。新建的一项排在最后。接口：`PUT $CC/software`，`{"order":["nodejs","meridian"]}`，要写全部的名字。

全部安装项合起来不能超过一组的上限（16 项、脚本合计 64 KiB、时限合计 3600 秒），超了存不进去。

改安装项、改次序**不影响已经有声明的组**，包括正在开通的。要让一组正在开通的用上新内容：组详情「安装项」卡片里点「改安装项」，列表不变也可以直接存，存的时候按各项现在的内容重新抄进声明（接口 `PATCH $CC/tenants/<编号>`，`{"software":[…]}`）。各项内容都没变时，存了也不出新的一版声明。交付过的组只有重装才用得上。

删掉一项之后：以后开通、重装的都不再装它；声明里有它的组照旧，要对这一组「改安装项」时得先把它从列表里去掉。

脚本怎么写：

- 只能有可打印的 ASCII、换行和制表符，最长 16 KiB。不能有中文，注释也不行。
- **不能放密钥、令牌、密码。** 脚本在声明、历史、备份和 VM 里都是明文。
- 以 root 跑，`HOME=/root`，当前目录 `/root`，没有终端。不等人输入：`apt-get` 带 `-y`，别的工具带各自的「不问」参数。
- 重复执行结果一样。失败后重试是整项重跑。
- 开头写 `set -eu`，中间一步失败就停，不要带着错继续。
- 用 `apt-get` 时带 `-o DPkg::Lock::Timeout=300`：系统自己的更新任务可能正占着锁。
- 下载的东西能固定版本和校验值的就固定。`curl … | sh` 装的是对方当时给的内容，今天和明天可能不一样。
- 起了后台进程要自己停掉；只是试一下的话用临时的 `HOME`，别在 `/root` 下留东西。
- 用到别的安装项装的东西，就把它写进「要先装」；没写的，次序和有没有都没人替你核。
- 不要改 SSH 主机密钥、不要开密码登录、不要改网络和解析的配置：装完后的核对会因此不过。
- 核对命令是一条，60 秒内退出码为 0 才算装上了，例如 `node --version`。
- 时限 60 到 1800 秒；一组各项合计不超过 3600 秒，最多 16 项。

写新的一项之前，可以先在 `docs/reference/install-lab/` 的沙箱里跑通（那里的 VM 是 arm64、直接出网，和真机不完全一样）。

### 12.4 装失败了

这一组停在 `Failed`。组详情「安装项」卡片里那一项标着「失败」，下面是哪一项、第几版、停在哪（`script` 是脚本、`verify` 是核对命令、`interrupted` 是安装进程没了、`output` 是读不懂 VM 的回答）、退出码、用了几秒，以及这一项日志的最后 1 KiB（工作 VM 里安装程序的输出，原样显示成文字，内容不可信）。这些是 `WorkSoftwareInstalled` 条件的 `details`：`item`、`revision`、`stage`、`exit`、`seconds`、`logTail`。完整的日志在工作 VM 的 `/var/log/claudam-install/<名字>.<修订号>.log`，要看得用 PVE 控制台登进去（root 密码经 `credentials` 接口取）。同一项连续失败 3 次才停，前两次自己重试。

| 想怎样 | 界面上 | 接口 |
|---|---|---|
| 再试一次（比如刚才是代理抖了） | 组详情「操作」里的「重试失败的步骤」 | `retry`（`Steps`） |
| 改好脚本再试 | 「安装项」页里「修改安装项」，再到这一组的「安装项」卡片点「改安装项」，列表不变直接存（为的是重抄内容） | `PUT $CC/software/<名字>`，再 `PATCH` 这一组的 `software` |
| 漏选了它依赖的项，或次序反了（退出码 127 是找不到命令，多半是这个；写了「要先装」的不会这样，没写的补上它） | 「改安装项」加上缺的那一项，用箭头挪到前面，再存。只点「重试失败的步骤」没用 | `PATCH` 这一组的 `software`，`["nodejs","meridian"]` |
| 这一组不要这一项了，先交付 | 「改安装项」去掉它再存（只管这一组；以后开的组照旧装它，除非在「安装项」页删掉） | `PATCH` 这一组的 `software` 去掉它 |
| 要干净的环境 | 「危险操作」里的「重装工作 VM（清空数据）」，按「安装项」页上的全部重新装 | `reset-work` |

几点说明：

- 后三种都是新的一版声明，新的一版本身就让这一组走出 `Failed`（01 第 6.4 节），存完它就接着装，**不用再点重试**。装好的项不会重装。
- 「改好脚本再试」要真的改了脚本、核对命令或时限：只改说明的话修订号不加，存了也不出新的一版，组还停在 `Failed`。
- 「不要这一项了」：这一项装了一半的东西留在 VM 里。列表里还剩别的项时，交付之前照样再做一次装完后的核对；**全部去掉时这一步直接完成，不再核对**，装了一半的东西如果改过 SSH 或网络的设置也查不出来。拿不准就用重装。
- 重装：数据清空，计入删除额度。安装项换成现在的全部，这一组以前去掉过的也会装。

原因是 `PostInstallCheckFailed` 时，安装全做完了，但装完后的核对没过：`details` 里写哪一项检查不过，`hostKeyChanged` 是某个安装程序换了 SSH 主机密钥。改掉脚本里的问题之后重装，不要重试：VM 已经被改过了。

原因是 `AgentTooOld`（组停在 `Unschedulable`）：宿主机的 agent 还没升到认识安装项的版本（结构修订号 3），或者升了但升级还没确认（还在试用期里，或者这台控制面正在给它升级）。agent 升级并确认之后，控制面每分钟重新调度一次，它自己过去。对已经开通在旧 agent 上的组改安装项，会被拒（409，`details.reason` 是 `AgentTooOld`），界面上连同中文的原因一起显示；把列表改空不受这个限制。

原因是 `ServicesDisabled` 或 `GatewayTemplateTooOld`（组停在 `Unschedulable`）：有安装项要端口，而现在开不了（08 第 5.25 条）。前一个是没设服务域名，按第 15 节打开；后一个是缺省的网关模板早于配方 4，建一个新的、设成缺省。agent 不到修订号 7 时是 `AgentTooOld`。做完之后下一分钟自己过去。不想要端口的，在「安装项」页改掉写着 `@SERVICE_PORT@` 的那一项。

原因是 `SoftwareInvalid`（组停在 `Unschedulable`）：全部安装项合起来超出一组的上限（最多 16 项、脚本合计 64 KiB、时限合计 3600 秒），或者次序不合「要先装」。存的时候已经挡住，只有升级到自动装之前就存下的安装项会这样。在「安装项」页删掉或改小、排好次序，下一分钟就过去。

---

---

## 13. 控制面在宿主机上（M12）

2026-12-18 定（08 第 1.16 到 1.18、8.11 条；方案 `proposals/control-plane-on-host.md`、`proposals/web-admin-public.md`）。所有改动都由你电脑上的部署器经 SSH 发起（08 第 1.4 条「经 SSH 下发」），你不在宿主机上敲命令。部署器在仓库里用 `go run ./cmd/claudam-deploy <命令>` 跑，下面简写成 `claudam-deploy <命令>`。部署器每一步打出在宿主机上执行了什么，输出里不带密钥；密钥只经 SSH 的标准输入传，不进命令行参数。

部署器读你电脑上的 `.local/deploy.env`（不进版本库，CLAUDE.md「真机」一节）：

| 项 | 说明 |
|---|---|
| `HOST` | 宿主机的公网地址。只写地址，不写名字：部署器哪里都不用你电脑上的 DNS（第 13.6 节第 1 步） |
| `SSH_PORT` | 缺省 22 |
| `SSH_KEY` | 控制面的 SSH 私钥，缺省 `deploy/keys/ssh/id_ed25519`（它已经在宿主机的授权密钥里，08 第 1.16 条） |
| `SSH_HOST_KEY` | 宿主机的 SSH 主机公钥指纹（`SHA256:…`），对不上就不连。取自控制面登记宿主机时记下的那几个：宿主机有几把主机密钥时填 ECDSA 那把的，部署器协商到的是它（07 第 2.29 节）；填了别的那把，部署器拒连，报出它看到的指纹 |
| `DOMAIN` | 主域名：服务网址用它，以后的用户端用它；没写下一项时界面也用它 |
| `ADMIN_DOMAIN` | M14 加，可以不写。界面自己的名字，如 `admin.claudam.example`；不写就是 `DOMAIN`。写上不等于搬：宿主机上已经装好的，要跑 `move-admin` 才换（第 16.2 节）；`install`、`restore` 装新的一台时直接用它 |
| `USER_CONTACT` | M14 加，打开用户端时必须有。用户端页面上「联系我们」的邮箱（`CLAUDAM_USER_CONTACT`，03 第 5 节），任何人都看得到 |
| `REPO` | 发布包所在的 GitHub 仓库（`<账号>/<仓库>`） |
| `NODE` | PVE 的节点名，用来核对连对了机器 |
| `KEYS` | 你电脑上密钥目录的副本，缺省 `deploy/keys`。部署器从里面读管理令牌（经 SSH 转发调接口用）和 `ca-agents.crt`（预检时核 agent 的证书）；`rotate-admin-token` 把新令牌写回这里 |

不认识的项部署器拒绝（拼错了不会被悄悄忽略）。同一台宿主机同一时间只跑一个部署器：每次运行在宿主机上占着 `/run/claudam-deploy.lock`，另一个会被拒。

| 命令 | 做什么 |
|---|---|
| `check` | 只读预检（第 13.6 节第 1 步） |
| `restore` | 从备份装并接管：搬家，也是控制面在宿主机上时的恢复（第 13.6 节、第 3.1 节） |
| `install` | 用一个密钥目录从头装，不导入、不接管（只在测试里用，第 13.6 节） |
| `upgrade`、`rollback` | 升级、退回（第 13.7 节）；`make host-deploy VERSION=<版本>` 即 `upgrade` |
| `stop` | 停掉并停用 claudam-control 和界面，开机也不再起来（搬回你的电脑时用，第 3.1 节） |
| `restart` | 重启两者（清零登录限速，第 13.3 节）。`stop` 过的拒绝重启：要再起来用 `upgrade` 或 `restore` |
| `credential --save <文件>` | 设或换界面的密码和验证器（第 13.2 节） |
| `rotate-admin-token` | 换管理令牌（第 11 节） |
| `fetch-backup [--dir <目录>]` | 把宿主机上还没拷过来的备份拷到你电脑上，缺省 `deploy/backups`，逐个核对 sha256（第 8 节） |
| `services-cert`、`services-on`、`services-off`、`services-check` | M13 加：准备证书（只在你电脑上做，不连宿主机）、打开、关掉、只读核对「从外面用工作 VM 里的服务」（第 15 节） |
| `move-admin` | M14 加：把界面换到 `ADMIN_DOMAIN` 那个名字；申请不到证书就退回原来的（第 16.2 节） |
| `portal-check [--smtp <主机>:<端口>]`、`portal-on`、`portal-off`、`portal-pilot --emails <文件>`、`portal-pilot --off` | M14 加：用户端的只读核对、打开、关掉，装和撤受限演练的名单（第 16.3、16.5 节） |

每个命令每一步先看宿主机的现状，做过的跳过（输出里 `=` 开头），改了的写出来（`+` 开头）；任何一步断了，再跑一次同一条命令接着做完，不留半截。

### 13.1 宿主机上的样子

| 部分 | 怎么跑 | 用户 | 地址 |
|---|---|---|---|
| claudam-agent | systemd（不变） | root | 9443（公网地址和 `127.0.0.1`） |
| claudam-control | `claudam-control.service` | `claudam-control` | `127.0.0.1:7080` |
| 界面（Caddy 和页面） | `claudam-web.service` | `claudam-web` | 公网 443，只认域名。M13 起同一个进程还转服务网址：443 上的 `*.<服务域名>`，第二步加 80（第 15 节） |
| PostgreSQL 17 | Debian 的包，`postgresql@17-main.service` | `postgres` | 不听 TCP，只开 Unix 套接字 `/var/run/postgresql`，套接字属组 `claudam-db`（组里只有 `postgres` 和 `claudam-control`），权限 0770 |

| 路径 | 内容 | 属于 |
|---|---|---|
| `/opt/claudam/releases/<版本>/` | 发布包解开的内容，只读 | root |
| `/opt/claudam/current` | 指向当前版本的链接 | root |
| `/var/lib/claudam/{keys,backups,recordings}` | 密钥目录、备份、录制 | `claudam-control`，0700 |
| `/etc/claudam/control.env` | claudam-control 的环境变量（不含密钥） | root，0644 |
| `/etc/claudam/pilot-emails` | M14 加，只在受限演练时有：测试地址的名单（第 16.3 节） | root:claudam-control，0640 |
| `/etc/systemd/system/claudam-{control,web}.service` | 两个单元，从发布包里拷 | root |
| `/etc/systemd/system/postgresql@17-main.service.d/claudam.conf` | 数据库的 `MemoryMax=1G`，从发布包里拷 | root |
| `/var/lib/claudam-web` | Caddy 的证书和 ACME 账号（`StateDirectory`） | `claudam-web`，0700 |
| `/etc/claudam-web/` | M13 加，第 15.3 节装：`services.caddy`（一行，指向发布包里的服务站点）、`service-origin.crt`、`service-origin.key`、`service-origin-pull-ca.crt`。没打开这个功能时目录不存在或是空的 | root:claudam-web，0750；私钥 0640 |
| `/etc/postgresql/17/main/conf.d/claudam.conf`、`pg_hba.conf`、`pg_ident.conf` | `listen_addresses = ''`、套接字的属组和权限；`pg_hba` 只留两行：`postgres` 经 peer 进任何库，`claudam` 库只认系统用户 `claudam-control`，经 `pg_ident` 对到角色 `claudam` | postgres |

`control.env` 的要点：`CLAUDAM_LISTEN=127.0.0.1:7080`；`CLAUDAM_DATABASE_URL=postgres:///claudam?host=/var/run/postgresql&user=claudam`（没有密码）；`CLAUDAM_KEYS_DIR`、`CLAUDAM_BACKUP_DIR`、`CLAUDAM_RECORDINGS_DIR` 指向上表的目录；`CLAUDAM_ARTIFACTS_DIR=/opt/claudam/current/agents`；`CLAUDAM_LOCAL_HOSTS=127.0.0.1:7080,localhost:7080`；`CLAUDAM_PUBLIC_HOSTS=<界面的名字>`；`CLAUDAM_EXTERNAL_CHECKS=off`（08 第 1.17 条）。后面几行有才写，由各自的命令加上、去掉，升级时原样留着：`CLAUDAM_MAIN_DOMAIN=<主域名>` 和 `CLAUDAM_MAIN_SITE=closed` 或 `portal`（M14，界面有自己的名字时，第 16.2 节）；`CLAUDAM_USER_ORIGIN=https://<主域名>`、`CLAUDAM_USER_CONTACT=<联系邮箱>`（M14，用户端开着时，第 16.3 节）、`CLAUDAM_USER_PILOT_EMAILS_FILE=/etc/claudam/pilot-emails`（只在受限演练时）；`CLAUDAM_SERVICE_DOMAIN=<服务域名>`（M13，打开第 15 节的功能时才有）。claudam-control 连 agent 照旧用宿主机记录里的公网地址，从本机发出，走回环网卡、不出宿主机（07 第 2.29 节第 1 项）；登记和换证书时的 SSH 同理。claudam-web 也读这个文件（`EnvironmentFile`），Caddy 的配置从 `CLAUDAM_PUBLIC_HOSTS` 取域名；systemd 在套上沙箱之前读它，所以 `InaccessiblePaths=/etc/claudam` 不碍事（07 第 2.29 节）。

**隔离**（原来靠容器，现在靠 systemd 的沙箱）：两个单元都有 `NoNewPrivileges`、`ProtectSystem=strict`、`ProtectHome`、`PrivateTmp`、`PrivateDevices`、`ProtectKernelTunables`、`ProtectKernelModules`、`ProtectKernelLogs`、`ProtectControlGroups`、`RestrictNamespaces`、`LockPersonality`、`SystemCallFilter=@system-service`。claudam-control：能力为空，写入 `/var/lib/claudam` 和 systemd 分配的 `/run/claudam-route`，后者的 `origin.sock` 权限 0660，属主 claudam-control，属组 claudam-web，`MemoryMax=512M`。claudam-web：能力只有 `CAP_NET_BIND_SERVICE`；`StateDirectory=claudam-web` 存证书；`InaccessiblePaths=/var/lib/claudam /etc/claudam`，看不到密钥目录；`RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX`，允许连接 Meridian 鉴权套接字，隐藏 `/run/postgresql`，数据库另有限组权限和 peer 认证；`MemoryMax=128M`（M13 起 1G，它还要转服务的流量，07 第 2.35 节）。数据库 `MemoryMax=1G`。claudam-control 对数据库是 `Wants=` 加 `After=`，不是 `Requires=`：数据库重启时 claudam-control 不跟着停，自己重连（下一段）。三者合计约 1.6 GiB（M13 起约 2.5 GiB），在给 PVE 自己留的那份里（07 第 3.5 节），容量公式不改。PostgreSQL 和 Caddy 都不碰宿主机的 iptables、转发开关和网卡。

PostgreSQL 的小版本安全更新跟着宿主机平常的软件包升级走（「升级软件包」动作）；升级时库会重启，claudam-control 自己重连（07 第 2.29 节第 4 项）。

### 13.2 设密码和验证器；手机丢了

界面的账号只有一个，没有用户名（08 第 8.11 条）。设、换、手机丢了重设都是同一个做法，经 SSH 转发、用管理令牌：

```bash
go run ./cmd/claudam-deploy credential --save <文件>
```

它开一条 SSH 端口转发，在终端里问两次新密码（不回显，至少 12 个字符），调 `PUT /api/v1/system/admin-credential`；把返回的 `otpauth://` 链接写进你指定的本地文件（`--save`，权限 0600，不在屏幕上显示），你用验证器应用导入（大多数应用能扫二维码，也能手输链接里的 `secret`）；再问一次验证器上显示的码，调 `…/confirm`。确认成功后全部会话作废，用新密码和码重新登录。确认之前旧的密码和验证器照常能用。

- 验证器应用自己的备份（换手机时的迁移）由你管，平台不管。没有恢复码：手机丢了只能这样重设，所以 SSH 私钥和管理令牌的副本要和恢复密钥一样保管。
- 2026-12-20 起（08 第 8.11 条）：手机还在、要换手机或加一台设备时，不用重设：在界面的系统页「登录」一节点「看验证器的二维码…」，扫码或复制链接（要 5 分钟内输过一次性码，过了会先问一次）。
- **登录要不要一次性码**是个开关，缺省开。在系统页「登录」一节改（第三档，输入 `otp` 确认；开着时要先输一次一次性码），或者在你电脑上：

```bash
go run ./cmd/claudam-deploy credential --otp off
```

  （`--otp on` 打开，经 SSH 转发、用管理令牌。）改了之后，除了点按钮的这个会话，别的会话全部作废。**关着时**登录只要密码，看 root 密码、看登录私钥、改备份上传、第三档操作之前也不再问一次性码：密码泄露或会话令牌被偷，别人就能直接做这些事。验证器的密钥关着时留着，再打开照旧用手机上那一项。设、换密码和验证器照旧用上面的 `credential --save`，不受开关影响。
- 部署器第一次装完时会提示你做这一步。
- 搬家之前，控制面还在你电脑上时，用的是同样三条接口，只是不经 SSH：管理令牌经本机名字（`127.0.0.1:7080`）调设密码和确认，之后在 `http://claudam.localhost:7088` 用密码和码登录。这一份随备份搬到宿主机上，搬家后照样用。

### 13.3 应急入口

外面锁不死的入口，不经界面、不受登录限速：

```bash
ssh -N -L 7080:127.0.0.1:7080 -i deploy/keys/ssh/id_ed25519 root@<宿主机地址>
```

然后在你电脑上用管理令牌调 `http://127.0.0.1:7080`（`Host` 是本机名字）。

| 情况 | 用它做什么 |
|---|---|
| 证书申请不下来，界面打不开 | 看状态；经 SSH 看 `journalctl -u claudam-web` |
| 全局限速把你也挡在外面 | 等 15 分钟，或者重启 claudam-control 清零（部署器 `restart`） |
| 手机丢了 | 重设密码和验证器（第 13.2 节） |
| 怀疑界面的会话被偷了 | `DELETE /api/v1/sessions/{id}` 撤销，或换密码和验证器（全部作废） |

前提是宿主机的 sshd 允许端口转发（07 第 2.29 节第 2 项，部署器的预检里实际试一次）。这不是「手动」改宿主机，只是你电脑上的一条 ssh 命令。

### 13.4 主域名的规矩

管理界面 2026-12-26 从主域名搬到了 `admin.<域名>`（第 16.2 节）。主域名归用户端，打开之前回「还没开放」的页面；**别的前面多出一段的名字都是租户的服务**（第 15 节）：

- **PVE 的网页不要用域名开**：`https://admin.<域名>:8006` 也能打开 PVE，浏览器会把界面的会话令牌带给 pveproxy（cookie 不分端口）。PVE 照旧用 IP 开，或另起一个子域名。
- 主域名和 `admin.` 上都不能再开别的网页服务。
- 租户用 SSH 连主域名上的接入点端口不要紧：SSH 不带 cookie。
- 主域名和 `admin.` 的 A 记录都指向宿主机的公网地址；不加 AAAA（宿主机没有 IPv6）。CAA 记录 `0 issue "letsencrypt.org"` 可选；DNS 搬到 Cloudflare 以后要加的话，还得放行 Cloudflare 用的几家 CA，不然服务网址的边缘证书签不下来。
- DNS 搬到 Cloudflare 以后（第 15.1 节），主域名和 `admin.` 的记录一直是「仅 DNS」，不开代理：开了，界面的证书续不了，管理的内容也会经过 Cloudflare。HSTS 不在 Cloudflare 上开，界面自己发的那一条不带 `includeSubDomains`。
- 证书申请会写进公开的证书透明日志：域名和宿主机的对应关系是公开的。
- 子域名上有租户的页面以后（第 15 节），防的是仿冒的登录页：密码管理器里这一条改成「主机名完全一致」才填；界面只从书签打开，用单独的浏览器用户，不在里面打开租户的网址；一次性码（第 13.2 节）保持开着。除了 `admin.`，网址前面多出一段的，一律不是管理界面。

### 13.5 开 443

在搬家之前做，由还在你电脑上的控制面发起：那时防火墙事务的外部确认是真的（08 第 1.17 条）。443 上那时还没有服务在听，开早了不要紧。

`PATCH /api/v1/hosts/{h}/config`，在 `firewall.extraRules` 里加一条：`vmbr0` 进来、tcp 443、放行（第三档）。agent 照常走防火墙事务（03 第 3.3 节），控制面从外面确认。不涉及 22、8006、9443（底线 1），agent 不用改。

核对：443 上这时没有服务，从你电脑上连一下分不出开没开（你电脑的网络经透明代理时，任何端口都像是连上了）；在宿主机上看（只读）：`host.fw` 里有 `-dport 443` 那一条，`iptables-save` 里有 `--dport 443`。22、8006、9443 用握手核：SSH 的主机公钥、8006 的证书和接入时登记的一样，agent 照常连着。

### 13.6 第一次装和搬家

搬家只做一次，用第 3.1 节「换了一台电脑（有备份）」的流程（R12 演练过）。不直接拷 PostgreSQL 的数据目录：你的电脑是 arm64，宿主机是 amd64。先后：

1. **只读预检**：`claudam-deploy check`。不改任何东西：SSH 主机密钥对得上、节点名对得上；系统是 Debian 13、用得到的命令都在；本机握手（宿主机上连 `127.0.0.1:9443` 和公网地址的 9443，看得到 agent 的证书，且是 `KEYS` 里 `ca-agents.crt` 签的）；`ssh -L` 能转发（经部署器自己的 SSH 连接转发到宿主机的 `127.0.0.1:9443` 握手）；域名解析到宿主机；7080、443 没被占；`/opt/claudam` 不存在、没装过 PostgreSQL；根分区剩余至少 10 GiB；宿主机的时钟在同步。任何一项不过就停。域名在宿主机上解析（经 SSH 用宿主机的解析器，A 和 AAAA 一起查），不在你电脑上：本机的解析器可能是代理，给的是假地址。全部 A 记录都要等于 `HOST`，有 AAAA 记录也算不过（第 13.4 节）。
2. 你电脑上的控制面备一份（`POST /api/v1/system/backup`）。
3. 停掉你电脑上的 Compose（`docker compose -f deploy/compose.yaml stop`），停了就不再起来。
4. `claudam-deploy restore --version <版本> --backup <备份文件> --recovery-key <恢复密钥文件>`。部署器在你电脑上用恢复密钥解开备份，核过 `db.sql` 的摘要和密钥目录齐全（恢复密钥的内容不打印），然后在宿主机上依次（每一步先看现状，做过的跳过，断了再跑一次接着做）：
   1. 装数据库的包：`apt-get install --no-install-recommends postgresql-17`（只用 Debian 的源）。上次装到一半断了的，先 `dpkg --configure -a` 再由 `apt-get` 补齐；其中 dpkg 标了要重装、又从来没配置好过的包（就是这次新装的），带 `--reinstall` 重装，宿主机上原有的包不重装；
   2. 建系统用户 `claudam-control`、`claudam-web` 和组 `claudam-db`（都不能登录），把 `postgres` 和 `claudam-control` 加进组，建第 13.1 节的目录。要在写数据库的配置之前：套接字的属组设成 `claudam-db` 时这个组必须已经在、`postgres` 必须在组里；
   3. 宿主机自己从 GitHub 下载这个版本的发布包和 `SHA256SUMS`，核过摘要再解开（对不上就不解开）。先解到旁边的临时目录，核过包里的版本号和文件齐全再改名成版本目录，所以版本目录要么完整、要么没有。包按宿主机的架构取（`dpkg --print-architecture`；宿主机是 amd64，`test/hostlab` 在 arm64 的电脑上用 arm64 的包）；
   4. 数据库的配置（三个文件和 `MemoryMax` 都取自发布包），重启数据库，核对正在跑的库确实用上了（套接字的属组和权限、`listen_addresses` 为空）；建角色和库 `claudam`；核对 `claudam-control` 能经套接字以 `claudam` 登进去；
   5. 写 `control.env`；
   6. 密钥目录经标准输入送过去：先解到旁边，逐个核对文件的权限和 sha256 再改名就位。宿主机上已经有一个不同的密钥目录时不覆盖、停下（只比 claudam-control 自己不改的那些文件：`instance.json`、`admin.token`、客户端证书在接管、换令牌、换证书后会变）；
   7. 导入 `db.sql`：经标准输入送到只有 `claudam-control` 能读的文件，和备份清单里的 sha256 核对，再以 `claudam-control` 的身份经套接字 `psql -v ON_ERROR_STOP=1 --single-transaction` 导入，导完删掉文件。一个事务：失败时库还是空的，再跑一次重新导。库里已经是这份备份的控制器时不再导；库里是别的数据时不导、停下；
   8. 装两个单元，`current` 指过去，`systemctl enable` 并启动 claudam-control 和 claudam-web。恢复出来的库带只读标记，claudam-control 以只读方式起来；部署器经 SSH 转发等它报出这个版本、界面的单元在跑；
   9. 经 SSH 转发调 `POST /api/v1/system/takeover`，换一个更大的代际号、接管。
5. Caddy 第一次起来时经 443 申请证书。
6. 核对：`status` 里控制器的版本和代际号是新的；宿主机 `Online`、防火墙 `Confirmed`；各组、接入点、模板的状态和搬之前一样；在你电脑的浏览器打开 `https://<域名>`，用密码和一次性码登录；不带会话、只带管理令牌经公网访问接口被拒（401）；经 SSH 转发用管理令牌能访问。
7. 你电脑上留着恢复密钥、密钥目录的副本和这份备份。

从备份恢复时 claudam-control 不会「第一次初始化」，所以不打印恢复密钥。没有备份要从头装一台的（只在测试里用）：`claudam-deploy install --version <版本> --keys <密钥目录>`，做上面第 4 步的 1 到 6、8，不导入、不接管。

### 13.7 升级和退回

```bash
make host-deploy VERSION=<版本>
```

即 `claudam-deploy upgrade --version <版本>`：经 SSH 转发先备一份（备不成就不升级；备份留在宿主机上，用 `fetch-backup` 拷出来）；宿主机下载、核对新的发布包，解到新的版本目录；`current` 改指新版本，重启 claudam-control 和界面；核对 `controller.version`。版本目录留 3 个：`current` 指的那个，加最近下载或切换过的两个。已经是这个版本且在答话时什么也不做。新版本起不来时部署器停下并提示退回，不自己退。界面的名字照宿主机上现在的写，不跟着 `deploy.env` 换（换用 `move-admin`）；宿主机上的名字在 `deploy.env` 里两项都对不上时，部署器停下。

退回：`claudam-deploy rollback --version <旧版本>`（旧版本目录已经删了的重新下载）。新版本没迁移数据库时 `current` 改指回去就行；迁移过的，旧版本会因库比自己新而拒绝启动，部署器看到后把 `control.env` 和 `current` 都改回新版本的、等它答话，然后停下报错，只能用第 1 步的备份恢复（第 3.1 节）。agent 照旧另走 03 第 3.4 节。

## 14. 让各组的工作 VM 能 ping 外网

08 第 5.19 条：网关模板配方 3 的网关放行 ping。已有的组克隆自配方 2 的模板，换模板、重建网关之后才通。每一步在管理界面上做，由你发起。

1. 升级 agent（宿主机详情「升级 agent」，第三档），到结构修订号不低于 6 的版本，等试用期过去。
2. 「模板」页「建模板」（第二档，输入宿主机名）：宿主机、角色 `Gateway`，镜像和 sing-box 和上一个网关模板一样（控制面填的配方就是 3）；等它 `Ready`（约 1 分钟，07 第 2.1 节 R6）。
3. 把它设成这台宿主机的默认网关模板（宿主机详情，第二档，输入宿主机名）。之后新开的组直接是配方 3。
4. 对每个已有的组：组详情「重建网关」（第二档，输入组编号），选新模板。重建约 2 分钟，期间这一组断网；出口 IP 不变（R6）。回到 `Ready` 后等一两分钟，在组详情点「核对」并勾上工作 VM（`verify`，`includeWork`），`pingAllowed` 应该为真；也可以请租户在工作 VM 里 `ping 1.1.1.1`。重建后立即核对，第一次可能不过（07 第 2.33 节），过一会儿再核。
5. 所有组都换过之后，旧的网关模板没有组在用，可以删（第二档）。

不想放行了：没有开关（08 第 5.19 条），要改回去得另定。
注意：开通期间的 `WorkVerified` 对配方 3 的网关要求 ping 通（04 第 7.3 节 `pingAllowed`）；宿主机的出口不回 ICMP 时开通会停在这一步，原因 `ProbeFailed`，`details` 里写 `pingAllowed`。已交付的组重建网关时不再跑这一步，只能用第 4 步的「核对」。

2026-12-21 在 `pve01` 上做过一遍（07 第 2.33 节）：两组都换到了配方 3 的模板；旧的网关模板 `gw-2026.12.5` 当天删了（`DELETE …/templates/gw-2026.12.5?host=<宿主机>`，约 10 秒，PVE 上的模板 VM 随之删掉）。

## 15. 从外面用工作 VM 里的服务（M13）

2026-12-21 定（08 第 5.20 条；方案 `proposals/work-service-access.md`），代码 2026-12-22 写完，还没在真机上用过。打开以后，一组开放的端口从外面用 `https://<编号小写><端口>.<服务域名>` 访问，例如 `aB3xQ9` 这一组的 3456 是 `https://ab3xq93456.claudam.example`。流量先到 Cloudflare，再到宿主机的 Caddy，再经这一组的网关到工作 VM。

服务域名就是管理界面的域名。平台不做认证，**开了的端口对整个互联网开放**。

先后不能乱：先搬 DNS、做好 Cloudflare 上的设置（`*` 的记录除外），再装证书打开功能，再加 `*` 的记录，再逐组开端口，最后才收明文。每一步由你发起，做完记进本地的 `TODO-owner.md`。

2026-12-22 的现状：`pve01` 的 80 已经经平台放行（第 15.5 节第 1 步做过了）；域名还没接入 Cloudflare，以后接（你说的）。域名接入之前，服务网址不能用：宿主机只认 Cloudflare 来的连接。写代码和沙箱里的核对不用等它。80 上现在没有程序在听（`claudam-web` 只听 443），从外面连只会被拒绝。

### 15.1 搬 DNS

不碰宿主机，但影响管理界面的域名。什么时候做由你定；第 15.3 节起的每一步都要等它。

1. 注册商那边开着 DNSSEC 的先关掉，等旧的 DS 记录过期（按它的 TTL，常见一天）。不关就换名称服务器，整个域名会解析失败。
2. 在 Cloudflare 上注册账号，**先开二次验证**：以后谁进了这个账号，谁就能把管理界面的域名指到别处。登录用的邮箱同样保护好。
3. 加这个域名，选免费套餐。它会导入现有的记录。
4. **逐条核对导入的记录**，和注册商那边的一致；域名本身的 A 记录改成「仅 DNS」（灰色的云）。导入时缺省开着代理，这一条最容易错。`*` 的记录先不加。
5. 做第 15.2 节的设置。
6. 在注册商那边把名称服务器换成 Cloudflare 给的两个，最长一天生效。期间两边的记录相同，界面不会断。
7. 从外面核：域名解析到宿主机的公网地址；管理界面照常登录；浏览器里看证书还是 Let's Encrypt 签的。不对就先把名称服务器换回去，再查。

### 15.2 Cloudflare 上的设置

都在 Cloudflare 的网页上设一次，平台不调它的接口、不存它的凭据。

| 设置 | 取值 |
|---|---|
| DNS：域名本身 | A 记录，宿主机公网地址，「仅 DNS」 |
| DNS：`*` | A 记录，宿主机公网地址，「已代理」。**第 15.3 节装好以后才加** |
| SSL/TLS 模式 | 「完全（严格）」，自己选定，不用「自动」 |
| 最低 TLS 版本 | 1.2 |
| 始终使用 HTTPS | 先开着，做到第 15.5 节第 3 步再关 |
| HSTS | 不开 |
| HTTP/3、WebSocket、gRPC、HTTP/2 回源 | 开 |
| 认证源站拉取 | 用区域级的（Zone-level），上传第 15.3 节生成的证书再打开；不用全局那一种，那张证书是 Cloudflare 全体客户共用的 |
| 缓存规则 | 加一条：整个域名一律绕过缓存。**漏了这一条，服务认证之后才给的图片、脚本会被缓存住，没登录的人也拿得到** |
| 自动程序攻击模式（Bot Fight Mode）、浏览器完整性检查 | 关。接口客户端过不了挑战页 |
| Rocket Loader、电子邮件地址混淆 | 关。它们会改写租户的响应 |

### 15.3 证书与打开功能

1. `claudam-deploy services-cert`：在你电脑上生成两样东西，存进密钥目录的 `services/` 下：
   - 源站证书的私钥和签名请求，签名请求打印出来；
   - 回源客户端证书：生成一个只做这件事的 CA，签一张客户端证书（15 年）。CA 的私钥只在内存里用一次，不写进文件。

   已经有的不重做，可以重跑。私钥不打印，只说存在哪个文件。
2. 在 Cloudflare 的「SSL/TLS」「源服务器」页创建源站证书：选「使用我自己的私钥和签名请求」，贴签名请求；**主机名只留 `*.<域名>`，把域名本身删掉**；有效期 15 年。签好的证书存成密钥目录里命令提示的那个文件。带着域名本身的，Caddy 会以为它已经有证书，不再替管理界面申请，下一步会拒绝装。
3. 同一页的「经过身份验证的源服务器拉取」，「区域级」那一块上传客户端证书和它的私钥，打开开关。
4. 升级控制面到带 M13 的版本（第 13.7 节）。没打开功能时行为不变。这一次升级带数据库迁移 15，之后直接退回 M13 之前的版本会被拒绝，只能用升级前的那份备份恢复。
5. `claudam-deploy services-on`：
   - 先在你电脑上核对证书：名字只有通配的那一个、和私钥配得上、在有效期里。
   - 再看宿主机：装着的版本带服务站点，两个单元都开着，80 没有被别的程序占着。
   - 新的文件先放在旁边，用 claudam-web 的身份跑一遍 `caddy validate`；过了才换上去，不过就什么都没动、什么也不重启。
   - 换上去的是 `/etc/claudam-web/` 里的四个文件和 `control.env` 里的 `CLAUDAM_SERVICE_DOMAIN`，然后重启 claudam-control 和 claudam-web，等 443 和 80 都在听。重启时管理界面断几秒。只换了证书的，只重启 claudam-web。
   - 再跑一遍什么也不改。升级控制面、退回到另一个带 M13 的版本（第 13.7 节），它都还开着。
6. 在 Cloudflare 上加 `*` 的记录（已代理）。
7. `claudam-deploy services-check`（只读；域名在宿主机上解析，连接从你电脑上发起，**先关掉电脑上的代理**，不然直连 443、80 的两项会误报，07 第 2.40 节）：域名本身解析到宿主机、证书是 Let's Encrypt 签的；`*` 解析到 Cloudflare 的地址；不经 Cloudflare 直连宿主机的 443、写一个服务的名字，握手被拒；宿主机放行了 80 的，直连 80 被断开、不回任何东西（从这一步起 80 上有 Caddy 在听）；经 Cloudflare 访问一个没开的名字，回 404 带 `X-Claudam-Error: not_found`。再打开管理界面登录一次。

源站证书的私钥只在两处：你电脑上密钥目录的 `services/`，和宿主机的 `/etc/claudam-web/`。部署器往宿主机送密钥目录时不送 `services/`，**所以控制面的备份（第 8 节）里没有它**，要留就自己另存一份。丢了不要紧：重做一遍第 1、2、5 步，在 Cloudflare 上吊销旧的。宿主机重装、控制面恢复到新的宿主机之后，这个功能是关着的，再跑一次 `services-on`。证书 15 年后到期，Cloudflare 不提醒，记进 `TODO-owner.md`。

### 15.4 给一组开端口

先在宿主机上准备一次：

1. 升级 agent 到结构修订号不低于 7 的版本（宿主机详情「升级 agent」，第三档），等试用期过去。
2. 「模板」页建配方 4 的网关模板，等它 `Ready`，设成这台宿主机的默认网关模板。之后新开的组直接能开端口。

然后对要用的组：

1. 网关还是旧配方的，先在组详情「重建网关」（第二档），选新模板。约 2 分钟，期间这一组断网，出口 IP 不变（第 14 节第 4 步是同一个操作）。
2. 组详情「服务」加端口：端口号（1024 到 65535，1080、2222、5353、7890、7891 不能用，一组至多 8 个）；到 VM 的协议，一般选 `http`，gRPC 选 `h2c`，服务自己带证书的选 `https`；要不要也收明文 `http://`（第 15.5 节以后才能选）；备注。确认框里要勾「这个服务自己有认证，或者就是要公开」。
3. 组会显示一两分钟 `Updating`：网关的防火墙和配置要改，出口要重新核对。这一组第一次开端口、或者关掉端口时，已有的连接断一次（工作 VM 往外的也在内）；已经开着端口时再加，不断。回到 `Ready`、这个端口显示「已生效」就能用。
4. 核对：在外面 `curl -i https://<编号小写><端口>.<域名>/`。

   | 看到的 | 说明 |
   |---|---|
   | 服务自己的回答 | 通了。**再不带密钥试一次，确认服务会拒绝** |
   | 503，`X-Claudam-Error: upstream_unreachable` | 平台这一侧是通的，连不上 VM 里的服务：没起、只听了 `127.0.0.1`、协议选错了（服务是明文的 HTTP/1.1，却选了 `https` 或 `h2c`），或者 VM 关着。时有时无的，多半是这一组超过了 256 个并发连接或每秒 500 个新建 |
   | 503，`X-Claudam-Error: route_unavailable` | claudam-control 没有回答：看它在不在跑（第 13.3 节） |
   | 404，`X-Claudam-Error: not_found` | 端口没开、编号写错了、这一组在删除 |
   | 52x，没有 `X-Claudam-Error` | Cloudflare 自己的错误。522 是连不上宿主机；525、526 是源站证书或模式不对（第 15.2、15.3 节）；524 是 125 秒没等到响应头 |
   | `cf-cache-status: HIT` | 缓存规则漏了，马上补（第 15.2 节），并在 Cloudflare 上清一次缓存 |

5. 把网址和第 9.3 节的说明发给租户（组详情「复制发给租户的内容」）。

关端口随时可以，新的请求当即 404；已经连着的（WebSocket、流式响应）等网关改完、sing-box 重启时断，在一两分钟内。只改协议、明文、备注马上生效，不动网关。组进入删除，网址当即 404；撤销删除后照原来的恢复。

租户的服务被扫、被撞密码，平台不拦；怀疑出事时先把端口关掉。某组的内容让域名被举报时也是先关端口，再去申诉；管理界面跟着打不开时走应急入口（第 13.3 节）。

### 15.5 收明文（80）

只有真有客户端用不了 `https://` 时才需要。前提是第 15.4 节用测试组核过。选了收明文的端口，从客户端到 Cloudflare、从 Cloudflare 到宿主机两段都不加密，密钥和内容路上谁都看得到。

1. 80 要由平台放行。控制面只看 `HostConfig` 的 `firewall.extraRules` 里有没有 `vmbr0` 进来、tcp 80、不限来源的一条，而且防火墙是 `Confirmed`、没有待应用的改动；不去试连。在管理界面的宿主机详情里看：状态在「防火墙」一块，声明在页面最底下、「动作记录」后面的「原文」里，缺省收着，点开 `spec`，找 `firewall.extraRules`：

   | 看到的 | 说明 | 怎么办 |
   |---|---|---|
   | 声明里有 80，状态 `Confirmed` | 经平台开的 | 什么都不用做，看第 2 步 |
   | 声明里没有 80，状态 `Drifted` | 在 PVE 网页或宿主机上手加的。这时新开的组放不进这台宿主机，直到规则和声明又一致 | 照下面一段补进声明；或者先把手加的那条删掉，状态一分钟内回到 `Confirmed` |
   | 声明里没有 80，状态 `Confirmed` | 开的是别处：服务商那边（宿主机自己还挡着），或者 PVE 网页里数据中心一级的规则（平台只比节点一级的规则，看不到它，04 第 9.1 节） | 照下面一段加；数据中心一级手加的那条随后删掉 |

   加的办法：`PATCH /api/v1/hosts/{h}/config`，在 `firewall.extraRules` 里加这一条（第三档），原有的几条保留，再点「应用防火墙规则」，照常走防火墙事务。手加过的不用先删，事务会把它换成平台的那一条。控制面在宿主机上时外部确认是关着的（08 第 1.17 条），所以你自己从外面确认 22、8006、9443、443 都还在。
2. 核：不经 Cloudflare 直连宿主机的 80，连接被断开（Caddy 只收 Cloudflare 的地址段）。
3. **然后**才在 Cloudflare 上关「始终使用 HTTPS」。80 没放行就关，`http://` 的访问在中间这一段会得到 522。
4. 在要用的端口上打开「也收 `http://`」。没打开的端口，`http://` 照旧跳到 `https://`（308），只是改由宿主机来回。

不要了：先把各端口改回只收 HTTPS，再在 Cloudflare 上打开「始终使用 HTTPS」。80 可以留着；要关就去掉那条附加规则（又是一次防火墙事务）。

### 15.6 整个关掉

先在 Cloudflare 上删 `*` 的记录，网址当即（几分钟内）都不通；再 `claudam-deploy services-off`：删掉 `/etc/claudam-web/` 里的文件和 `CLAUDAM_SERVICE_DOMAIN`，重启两者。各组记着的端口不动，网关上还放行，但没有东西从外面转进来；要清干净就逐组把端口关掉。

急着断开所有外面的访问，只做第一步就够。

## 16. 用户端（M14）

设计在 12。管理界面 2026-12-26 在真机上搬好了（第 16.2 节，R17；结果在 07 第 2.40 节）。打开、关掉用户端和装演练名单（第 16.3、16.5 节，M14-09）2026-12-27 在真机上做过（R18；结果在 07 第 2.41 节）；撤掉名单（`portal-pilot --off`）只在 `test/hostlab` 里走过。

现在 `admin.` 是管理界面，主域名是用户端，公开注册关着，只有演练名单里的邮箱能注册。什么时候公开注册由你定（第 16.3 节第 7 步）。

### 16.1 你要准备的

| 事 | 说明 |
|---|---|
| `admin` 的 DNS 记录 | 在 Cloudflare 上加 A 记录，指向宿主机，**「仅 DNS」**，不开代理。写明的名字优先于 `*`（07 第 2.34 节） |
| Google Cloud 项目 | 「外部」类型，建一个「Web 应用」的 OAuth 客户端。回调地址从管理端系统页复制，一字不差。只用 `openid`、`email` |
| 品牌审核 | 官方写 2 到 3 个工作日，不保证。要有首页、同域名的隐私政策，并在 Search Console 证明域名是你的 |
| SMTP 账号 | 服务器、端口（465 或 587）、用户名、密码、发件地址；按服务商给的加 SPF、DKIM 记录，不然容易进垃圾箱。普通邮箱发得出去，但真机上试的那封进了垃圾箱（07 第 2.41 节），公开注册之前要换成用自己域名发信的服务。发信服务给的试用地址（例如 Resend 的 `resend.dev`）不能用：只发得到你自己的邮箱，测试能过，用户收不到；要先在它那里验证自己的域名，发件地址填这个域名下的。联系邮箱在主域名上时，另要加收信的 MX |
| 条款和隐私政策 | 定稿并标版本，替换预览中的占位正文和联系邮箱。写明留存信息、删除与备份保留、SMTP 和 Google 的用途、当前订阅和 Meridian 密钥怎么处理、服务流量经过 Cloudflare |
| 合规 | 06 第 6 节第 7 项，按「任何人都能申请」再确认一次 |

Google 的客户端密钥和 SMTP 密码你自己在系统页填，不用发给任何人。

### 16.2 管理界面搬到 `admin.`

1. 用部署器升级到带这个功能的版本（第 13.7 节）。这一步界面还在原来的名字上，只是要重新登录一次（11 第 2.4 节）。
2. 在 `.local/deploy.env` 加一行 `ADMIN_DOMAIN=admin.<域名>`，然后：

   ```bash
   go run ./cmd/claudam-deploy move-admin
   ```

   它依次：
   1. 在宿主机上核新名字已经解析到宿主机、不经代理（有 AAAA 或别的地址就停）。
   2. 写好新的 `control.env`，用 Caddy 验过才换上去，重启 claudam-control 和 claudam-web。原来的管理会话这时全部作废。
   3. 等 claudam-control 答话。
   4. 在宿主机上用新名字打开界面，等到证书是受信任的为止，最多 3 分钟。

   第 2 步换上去之后任何一步不成，都换回原来的名字、再重启一次，并报出 Caddy 记的申请错误。中途断了（断网、按了 Ctrl-C）再跑一次接着做，它记得原来的名字。已经搬好的再跑一次什么也不改。
3. 从外面核：`https://admin.<域名>` 能登录，证书是 Let's Encrypt 签的；主域名回一个「还没开放」的页面；服务网址照常（`services-check`，它核两个名字的解析和证书）。
4. 你要改的：书签换成新地址；**密码管理器里这一条改成只匹配 `admin.` 的主机名**，不改的话它会在用户端的登录页上提示填管理密码。

要搬回去：从 `deploy.env` 删掉 `ADMIN_DOMAIN` 再跑一次 `move-admin`。用户端开着时主域名归它，先关用户端（第 16.5 节），否则命令拒绝。

打不开时走应急入口（第 13.3 节），它不依赖域名。搬完以后各个名字归谁，见第 13.4 节。

<a id="meridian-ops"></a>

### 16.3 打开用户端

1. 核对（只读）：宿主机连得到 `oauth2.googleapis.com` 的 443 和 SMTP 服务器的端口。

   ```bash
   go run ./cmd/claudam-deploy portal-check --smtp <SMTP 主机>:<端口>
   ```

   打开之后再跑它，另核从外面看到的样子：主域名的证书、页面、用户接口有回答，管理接口在主域名上是 404，用户接口在管理界面的名字上是 404。
2. 在 `deploy.env` 写上 `USER_CONTACT`（真值只写在那里，不进仓库），打开用户端。**注册要先关着**：在系统页「用户端」看一眼，开着就先关掉；开着时 `portal-on` 拒绝，什么也不改。

   ```bash
   go run ./cmd/claudam-deploy portal-on
   ```

   它把 `control.env` 里主域名那一行改成 `portal`、加上 `CLAUDAM_USER_ORIGIN` 和 `CLAUDAM_USER_CONTACT`，用 Caddy 验过才换上去，重启两者，再在宿主机上打开页面核一遍。核不过就换回原来的「还没开放」。管理界面还在主域名上、版本里没有用户端的页面、没写联系邮箱，都什么也不改就停。换联系邮箱也是改了 `deploy.env` 再跑一次。
3. 在系统页「用户端」配置 SMTP（先点「发测试邮件」。写「发出去了」只说明发信服务器收下了，要到收件箱和垃圾箱里看到才算；收件地址要用一个不是发信账号自己的邮箱）。Google 登录先不配，以后再开（08 第 1.28 条）；没配时登录页不显示它，下面几步里 Google 的部分跳过。
4. **先做受限演练**。保持 `registration_open=false`。在你电脑上写一个文件（放 `.local/` 里），每行一个测试地址（可以有空行，不能有别的，最多 200 个），用 `claudam-deploy portal-pilot --emails <文件>` 送过去：部署器先核写法，经标准输入写成 `/etc/claudam/pilot-emails`，设 `CLAUDAM_USER_PILOT_EMAILS_FILE`，重启 claudam-control；输出只说有几个地址。按账号的邮箱比较规则匹配；改了名单再送一次。名单不进仓库和日志。页面显示“仅限测试账号”。未在名单内的邮箱注册统一回应 202，不发注册信，页面上看不出来；名单里的地址写错了也是这样。说收不到注册信时，先看「审计日志」里那条注册记录的正文摘要：`result` 是 `notListed` 就是不在名单里，`addressLimited` 是这个邮箱发得太多，`sent` 才是交出去发了。Google 建号也核已验证的地址。未核实邮箱前一律不创建账号。名单和公开注册互斥，配置异常保持关闭。
   已经对所有人开放注册时，`portal-pilot --emails` 拒绝，先在系统页暂停注册。
5. 负责人使用两个不同的地址分别完成邮箱、Google 注册。用其中一个申请、批准、查看登录密钥并连接（安装项自动装，申请页上只列出会装好什么，第 12.1 节），在自己的工作 VM 验证官方 Claude Code。验证首期没有开关机、重装和改端口入口，`ViewOnly` 拒绝已在模拟验收覆盖。这里不重装。核邮件正常且其他组不受影响。
6. 按第 16.6 节在自己的测试组上试一遍 Meridian：标记端口、签发密钥、真的调用一次、看当前订阅。不打算给用户开 Meridian 的话，只看页面写的「还没有开」对不对。
7. `claudam-deploy portal-pilot --off` 撤掉名单并重启，测试建号的待办随重启清掉（它们只在内存里）。确认重启后注册仍关闭、原链接不能用于建号、已建账号仍能登录。完成 06 第 6 节确认后，最后一步才在管理端开放注册。演练失败时保持关闭。

### 16.4 平时

| 事 | 怎么做 |
|---|---|
| 有人申请 | 总览和侧边栏有待批数。批准就是开通一组，会用掉一个代理；先看还能放几组 |
| 把已有的组分给用户 | 组详情「归属」。**还没有归属的**直接生效，磁盘和登录密钥原样归他：只用于给一直在用这一组的人补上账号；要给另一个人，先重装、重新生成登录密钥 |
| 把一个用户的组转给另一个人，或收回 | 组详情「归属」选新用户或「解除」。提交后原来的公钥当即撤销、服务端口全关，双方在用户端都看不到；再点「重装工作 VM」，重装好了自动完成交接（05 第 2.8 节）。盘上的东西会没有，先告诉原来的用户 |
| 停用一个人 | 用户页点停用。他当即登录不了，名下各组的 Meridian 入口停着、密钥全部作废。环境照常运行，SSH 要断开须另外撤销公钥。恢复账号后入口跟着恢复，密钥由他重新签发 |
| 有人说登不进来 | 查审计、走找回密码。邮箱也丢失时先核实身份。新账号属于跨用户交接，先告知数据清理影响，不能直接把原磁盘和密钥交给新账号 |
| 突然很多注册或邮件 | 系统页暂停注册，已有的用户不受影响。`CP_MAIL_LIMIT_REACHED` 是当天的邮件到了上限 |
| 邮件发不出去 | `CP_MAIL_FAILED` 的 `details` 只看状态码和固定分类；系统页点「测试」 |
| 收到举报，说某个网址是假登录页或有害 | 马上关掉那一组的那个端口，停用用户，再查。浏览器把域名标成危险后，用户端和管理界面都会受影响，去 Google Search Console 申请复查；这期间管理走应急入口 |

### 16.5 关掉

只是不想要新用户：暂停注册。整个关掉：`claudam-deploy portal-off` 去掉 `control.env` 里 `CLAUDAM_USER_` 开头的几行和演练名单，主域名回到「还没开放」，重启两者；账号和归属都留着，环境照常跑，用户用 SSH 照常能进。已经签发的 Meridian 密钥照常能用，要停掉某一组，在组详情里停掉它的 Meridian 入口。用户端开着时，升级或退回到没有用户端页面的版本会被拒：先关掉它。

### 16.6 给一组开 Meridian，和出事怎么办

新开的组不用做这一节：Meridian 已经在跑，端口随机挑好、开好、标好了（08 第 5.25 条）。告诉用户两件事：在工作 VM 里运行一次 `claude auth login`；在用户端「API 密钥」页创建密钥。旧组沿用旧认证，手工标记端口不能完成实例密钥迁移。换归属时端口全部关掉，照流程重装之后会另挑一个新的。

**换端口**需要先关闭受管端口，再经授权备份和重装。重装会清空工作 VM 的磁盘。

都在管理界面的组详情「服务」里做。

**重新开放原端口。**

1. 这一组能开服务端口（第 15.4 节），已经归属某位用户。
2. 「改服务端口」填入安装时的端口，勾「Meridian」，输入组编号。一两分钟后写「已生效」。
3. 告诉用户：受管 Meridian 由安装项启动，保留实例密钥，用户另在「API 密钥」页创建平台密钥。

**第一次用真的 Meridian 试**（R18，用你自己的测试组，不动在用的组）：创建一把密钥，在自己电脑上设 `ANTHROPIC_BASE_URL`（页面上的接入地址）和 `ANTHROPIC_AUTH_TOKEN`（密钥）跑一次 Claude Code；换一个错的密钥应当被拒；轮换之后旧的应当被拒；从外面打开 `/profiles` 应当是 404；「当前订阅」和 VM 里看到的一致。记下 Meridian 的版本。

| 现象 | 看哪里、怎么办 |
|---|---|
| 401，`invalid x-api-key` | 密钥不对、删了、轮换过，或者没带。请用户在页面上重新查看或轮换 |
| 401，别的话 | 是 Meridian 自己回的：先核对实例密钥交付及登录状态，不要去掉实例密钥 |
| 404，`path_not_open` | 这个路径不开放。只有 13 第 3 节列的模型接口能从外面调 |
| 404，`not_found` | 端口没开、入口停着，或者名字写错 |
| 503，`upstream_unreachable` | VM 关着，Meridian 没在跑，组内 TLS 服务未启动、证书不匹配或端口不对。检查 `meridian.service`、`meridian-tls.socket` 和 `meridian-tls.service`。受管实例监听回环地址是预期行为 |
| 用户说密钥泄露了 | 让他轮换那一把，当即生效。来不及的话先在组详情停掉入口，处理完再恢复 |
| 「当前订阅」读不到 | 同 401、503 两行；没登录账号时页面会写没登录 |
| 从备份恢复或接管之后 | 用户的密钥全部没了，请他们重新创建。没标成 Meridian 的服务端口都停着（回 404）：逐组打开「改服务端口」，是 Meridian 的勾上，不是的选「照旧打开」 |
| 退回到没有这个功能的版本 | 先关掉各组的 Meridian 端口。旧版不认识这个标记，会把它当普通端口放行 |

#### 新建工作 VM 启用方案 C

1. 控制面、两个 systemd 单元和 Caddy 配置一同更新，确认 agent 支持修订号 8。升级不改已交付工作 VM 的端口和密钥，不需要对旧组做操作。
2. 核对新开组采用受管安装项。请求自动端口的自定义脚本会阻止调度，需核对脚本和验证命令。迁移 21 仅替换未定制的内置脚本。用测试组核对网关来源、TLS 证书、实例认证、模型调用和订阅，再交付新组。
3. 控制面提交 CA 后再发布公开证书 `/run/claudam-route/ca.pem` 和鉴权套接字，Caddy 在控制面启动完成后读取。CA 有效期 20 年，实例证书 10 年，受签发 CA 到期时间限制。当前未实现自动续签，需在到期前安排证书更新。禁止关闭证书校验。
4. 新实例交付异常或实例密钥泄露时先冻结入口并隔离直连，核查上游会话。恢复或接管后缺失实例密钥时保持关闭。回滚到不认识保护记录的版本前先关闭受影响端口。

### 16.7 接 Stripe

做法和行为在 14 第 5 节。密钥你自己在产品页填，不发给任何人，也不写进文件。先用测试环境走一遍，再换正式的。

1. 升级到带这个功能的版本。产品页出现「Stripe」一节，测试和正式各一格。
2. 在 Stripe 后台建受限密钥：Checkout Sessions 写，PaymentIntents 读，Disputes 读，其余都不给。确认银行卡这种付款方式是启用的。填进测试那一格，保存时会当场核对。
3. 在 Stripe 后台建一个事件目标：回调地址从产品页复制，格式 Snapshot，事件选 14 第 5.3 节的六种。把它的签名密钥（`whsec_`）填进同一格。
4. **先关注册，或确认只有自己的账号能登录。** 测试环境的假卡人人都有，谁能登录谁就能开出真环境。
5. 「修改开关」选测试环境，打开收款和新购。用测试卡走：付款成功、被拒、额外验证、取消、放着过期、提争议。每一单对照订单页和 Stripe 后台。
6. 测完关掉新购和收款，处理完测试订单和测试环境，再按第 2、3 步填正式的一格，「修改开关」选正式环境，输入 `live` 确认。

| 现象 | 看哪里、怎么办 |
|---|---|
| 保存时说不认密钥或缺权限 | 对照缺的那一项，在 Stripe 后台改密钥的权限，再保存一次 |
| 「渠道故障」写 `RequestRefused` | 看后面的错误码。`amount_too_small` 是价格低于 Stripe 对这个币种的下限，改产品价格。这样的订单会自动关闭 |
| 付了款，「最近通知」不动 | Stripe 后台看事件目标的投递结果。400 是签名密钥不对，重新填。没有通知时订单靠每分钟回查，到账会慢一两分钟 |
| 换签名密钥 | 在 Stripe 后台轮换，旧的留 24 小时，把新的填进来。旧的在这边也再认 24 小时 |
| 密钥可能泄露了 | 马上在 Stripe 后台作废，再填新的。中间下单的会等着，填好后自动接着核对 |
| 退款 | 平台不做退款（08 第 1.32 条）。不要在 Stripe 后台退：系统不会跟着改订单 |

## 变更记录

2026-12-09：首版，随 v0.4 设计包。

2026-12-09：第 8 节写明备份的加密格式（10 第 7 节）。

2026-12-08：实现 M7 时补：第 8 节写明备份文件的名字与内容、恢复后只读的做法、从备份恢复数据库的命令。
2026-12-08：实现 M7 时补：第 3.1 节第 4 步写明接管结果在哪看、暂不下发的资源怎么决定。
2026-12-08：实现 M7 时改：第 3.3 节第 5 步写明数据库也丢了时用接管导回资源；第 4 节第 3、5 步改成沿用备份里的 `master.key` 和 `instance.json`、先接管再重新接入（新密钥目录的实例标识和恢复出来的数据库对不上时接管会拒绝），主密钥轮换未实现。

2026-12-08：负责人定：主密钥轮换暂不做，后期再考虑（第 4 节第 5 步）。

2026-12-10：第 6 节补：用完 PVE 控制台就关掉，开着时 agent 对这台 VM 的改动会一直等（R7 第 7 步，07 第 2.12 节）。

2026-12-13：第 8 节补：恢复密钥丢了时换一把新的（R12 前发现恢复密钥找不到，负责人定）。

2026-12-13：第 3.4 节补：重装默认装 agent 现在的版本，`bundledVersion` 装控制面带的版本（R12 第 8 步；负责人定）。

2026-12-13：第 3.1、8 节按新的代际号写法改（03 第 3.7 节）。

2026-12-13：第 6 节补：控制台开着时在 `status.waiting` 和 `attention` 里看得到（04 第 4.1 节）。

2026-12-14：第 3.2 节写明交付过的工作 VM 按标记认领、要等多久、补不回来的几项和演练方法。

2026-12-14：第 2 节矩阵加「应用 SDN 后 `vmbr0` 变了」一行；第 4 节第 7 步写明重设工作 VM 密码就是 `reset-work`，会清掉数据（负责人定）。

2026-12-14：加第 9 节「平台接入点和租户接入」（第一次设置、给一组开接入、发给租户的内容、撤销、出问题时）。都在你的电脑或你自己的服务器上做，不在宿主机上。

2026-12-14：负责人把外面怎么连到接入点改选甲（08 第 5.12 条）：第 9 节改写，不再需要你的服务器；第一次设置只剩建模板和设置对外端口；加「一下子关掉所有接入」和端口转发相关的排查。

2026-12-14：每组一个对外端口、每组一把主机密钥（08 第 5.14 条）：第 9.1 节不再设端口、不在这一步从外面核；第 9.2 节开接入后按组核外面的连通和主机公钥；第 9.4、9.5 节跟着改。

2026-12-15：第 8 节「不备份的」加管理界面的登录会话（M9，《11-web-admin.md》）。第 6 节「日常看什么」、第 9 节各步在界面上怎么做，等界面的只读页面和第一档操作做完再改（06 的 M9）。

2026-12-16：第 8 节「存放」改写，加「上传到兼容 S3 的存储」的配置、核对、恢复和关掉（08 第 2.16 条）。

2026-12-16：第 5 节加「重启顺带清掉 PVE 重复加的规则」，以及改公网地址、出口网卡、SNAT 网段后必须重启。

2026-12-16：第 6 节写明 `attention` 现在不含 `Unschedulable`、`backup.lastAt` 含失败的，M9 起各怎么看；加第 10 节「升级控制面」、第 11 节「换管理令牌」（换了全部会话失效，08 第 8.9 条；11 第 2.1、4.4 节引用）。

2026-12-16：M9-01 实现时核对第 11 节换管理令牌的命令，写明核对的结论；第 6 节的 `attention`、`lastOkAt` 写明从 M9-02 起、控制面重建之后才有。

2026-12-16：第 10 节写明加了 `web` 之后第一次升级时数据库和 cc-control 会重建、`web` 镜像构建要连 npm、核对时打开登录页（M9-03）。

2026-12-17：第 6 节改为日常看管理界面的总览页（M9-05），`GET /api/v1/status` 留作界面打不开时的备用。

2026-12-17：第 9 节写明管理界面上怎么做（M9-06 的第一档）：建接入点模板、登记公钥、看接入状态、复制或导出发给租户的内容；设置接入点和撤销公钥是第二档，仍用接口。

2026-12-17：加第 12 节「安装项」（M10，08 第 5.16 条）：开通时怎么选、仓库里带的两项和沙箱里的实测、怎么写和改、装失败了怎么办。还没实现；经代理的用时等真机上量过再补。

2026-12-17：第 9 节写明第二档在管理界面上怎么做（M9-07）：设置接入点、撤销公钥、删除和重建接入点、改端口段、接入点的 `retry`（`Flapping`）；第 4 节第 7 步写明界面上的「重装工作 VM」。

2026-12-17：第 5 节写明在管理界面上怎么做（M9-08）：第三档的确认框先列出检查结果，重启前提醒通知租户，升级软件包和重启之后显示要看的结果。

2026-12-17：M9-09 改第 6 节：严重事件看总览的「没标已看的严重事件」，不再只看最近 24 小时；第 11 节写明单个会话在系统页撤销。

2026-12-17：M10 审查后改第 12 节：去掉「还没实现」，各步写明管理界面上的做法（M10-07）。「装失败了」里改好脚本、去掉一项、重装之后不用再 `retry`：新的一版声明本身就是走出 `Failed` 的出口（01 第 6.4 节；原来写多了一步，对着 agent 的代码和模拟 PVE 的测试核过）。补：只改说明不出新的一版；去掉全部安装项时不再做装完后的核对；`AgentTooOld` 还要等升级确认；`SoftwareInvalid`；沿用的列表里有已删掉的项时返回 400。

2026-12-17：负责人定：还没调度的组选的安装项被删了，调度时跳过它照常开通，记 `CP_TENANT_SOFTWARE_SKIPPED`（第 12.3 节）；`SoftwareInvalid` 只剩超出上限（第 12.4 节）。

2026-12-17：第 12.2 节加真机上经代理的用时和流量（M10-08，07 第 2.26 节）。

2026-12-18：第 5 节第 1 步加一句：agent 按已发布的阶段判断，一组的第一步做完之前看不出来（08 第 7.22 条）。

2026-12-18：开组时由平台生成租户的登录密钥（08 第 5.18 条）：第 4 节加第 8 步；第 8 节备份「内容」写明密钥列是密文；第 9.2 节改为默认已生成、看私钥和怎么发，向租户要公钥成了可选；第 9.3 节加带 `-i` 的版本；第 9.4 节撤销会删掉存着的私钥、怀疑泄露时的顺序。还没实现（10 的 M10-10）。

2026-12-18：第 10 节加 10.1：项目改名后 Compose 项目名从 `cc-platform` 变成 `claudam`，第一次升级先按旧名 `down` 再 `up`，不能两套同时起。

2026-12-18：全部改名为 claudam（08 第 3.5 条）：正文里的名字换新（`claudam-control`、角色和库名 `claudam`、`CLAUDAM_` 开头的环境变量、登录密钥的文件名 `claudam-<编号>`；变更记录不改）。第 10.1 节重写：改名前起的控制面用 `deploy/rename-claudam.sh` 切换一次（停旧项目、只起数据库、改角色和库名、核对密码、改写 `db_url`），之后按第 2 步构建、重新登录。

2026-12-18：第 3.3 节写明改名之前的布局上不能重新接入、不能经重装重签证书，要等布局迁移（04 第 15.1 节）。

2026-12-18：控制面搬到宿主机并对公网（08 第 1.16 到 1.18、8.11 条）：加第 13 节（部署器、宿主机上的样子、设密码和验证器、应急入口、主域名的规矩、开 443、搬家、升级和退回）；第 2 节加搬家以后的四种故障；第 3.1 节加宿主机上的恢复和搬回你的电脑；第 4 节、第 8 节、第 10 节、第 11 节加搬家以后的写法；换管理令牌只作废只读会话。

2026-12-18：加第 10.2 节，迁移宿主机上的布局（方案 `proposals/rename-claudam.md` 第 5.3 步，04 第 15.5 节）：先做什么、怎么发起、怎么核对、失败了按停的步骤怎么办。第 3.3 节、第 10.1 节指过去。

2026-12-18：M11-07，加第 10.3 节：把宿主机上 PVE 的对象迁到新名字（`migrate-objects`，04 第 15.4 节）的前提、步骤、核对和停住时怎么办；第 10.1 节最后一段改为指向它。

2026-12-18：实现 M12-07 时补第 13 节：`deploy.env` 加 `KEYS`，`HOST` 只写地址；加命令一览和「每步先看现状、断了重跑」的说法、部署锁；第 13.1 节加数据库 `MemoryMax` 的附加配置和 `/var/lib/claudam-web` 两行，写明 claudam-web 也读 `control.env`、claudam-control 对数据库用 `Wants=` 不用 `Requires=`；第 13.2 节命令补 `--save`；第 13.6 节第 1 步写明域名在宿主机上解析（本机的解析器可能是代理）、不许有 AAAA、agent 的证书对 `ca-agents.crt` 核，第 4 步改成实际的先后（先建组和用户、再下载发布包、再写数据库的配置，因为套接字的属组要先有、配置文件来自发布包）、导入在一个事务里、包按宿主机的架构取；第 13.7 节写明备份不成不升级、版本目录按最近用过的留、升级失败不自动退。

2026-12-18：M11-07 按嵌套 PVE 的演练改：第 10.3 节接入点断网的时长改成从换网卡到再应用一次 SDN（04 第 15.4.1 节），「停住了」加 `BridgeNotRemoved` 和迁的途中重启过两行。

2026-12-19：第 10 节第 2 步加：版本号已是 GitHub 上的 Release 时，agent 用 Release 包里的，不在本机编（同一个版本名只登记一个摘要，本机和工作流编的不一样）。

2026-12-19：第 10.3 节第 2 步记上真机上接入点断开的时长（不到 3 秒）。

2026-12-19：第 13.2 节加一句：搬家之前在你电脑上的控制面上设密码和验证器的做法，随备份带到宿主机。

2026-12-19：第 13.5 节加开 443 之后怎么核对（真机上做过）。

2026-12-19：第 13 节 `SSH_HOST_KEY` 写明填 ECDSA 那把主机密钥的指纹。

2026-12-19：第 8 节备份上传可以在界面里配置、测试连接、关掉（方案 `proposals/backup-remote-ui.md`）。

2026-12-20：第 8 节备份上传的地址也可以用 `http://`，写明风险和核对办法。

2026-12-20：第 13.2 节加一次性码的开关（界面和 `credential --otp`）、关掉的风险，以及在界面上看验证器的二维码（08 第 8.11 条）。

2026-12-20：加第 14 节：让工作 VM 能 ping 外网，换配方 3 的网关模板、逐组重建网关（08 第 5.19 条）。

2026-12-21：第 14 节按真机改：重建约 2 分钟；重建后用「核对」带工作 VM 验证，刚重建完第一次可能不过；记上 `pve01` 做过一遍。

2026-12-21：第 14 节记上删了旧的网关模板。

2026-12-21：从外面用工作 VM 里的服务（08 第 5.20 条，M13，还没实现）：加第 15 节（搬 DNS、Cloudflare 上的设置、证书与打开功能、给一组开端口、开 80、整个关掉）；第 9.3 节加服务网址的一段和禁止隧道的一条；第 12.2 节写明怎么从外面用 Meridian；第 13 节的命令表、第 13.1 节的路径、环境变量和内存上限跟着加；第 13.4 节改为只有域名本身归界面独占，加 DNS 在 Cloudflare 上的规矩和防仿冒登录页的习惯。

2026-12-21：第 15 节按负责人说的两件事改（`pve01` 的 80 已经放行；域名以后才接入 Cloudflare）：写明接入之前服务网址不能用；第 15.3 节的只读核对加直连 80；第 15.5 节改名「收明文（80）」，先看 80 是不是经平台放行的，手加的会让防火墙状态变 `Drifted`、新组放不进来。2026-12-22 在 `pve01` 上核过，就是手加的，当天按第 15.5 节第 1 步补进声明并应用，防火墙回到 `Confirmed`。

2026-12-22：第 15.4 节按 M13 的沙箱核对改：什么时候断已有的连接，关端口时已经连着的什么时候断，502 时有时无的原因（07 第 2.35 节）。

2026-12-22：第 13.1 节：`claudam-web` 的内存上限 M13 起是 1G（08 第 5.20 条）。

2026-12-22：M13 的代码写完，第 9.3、13、15 节去掉「还没实现」。第 15.3 节按做出来的写：`services-cert` 不连宿主机、可以重跑；`services-on` 先核对再换文件，不过就什么都没动；`services-check` 从哪里解析、从哪里连。改正一处：源站证书的私钥不在控制面的备份里（部署器不送 `services/`），宿主机重装之后要再跑 `services-on`。第 9.3 节写明收明文的那一行的格式。

2026-12-23：第 12.2 节补一句：从外面用浏览器打开 Meridian 的页面要 1.99.0 以上。

2026-12-24：加第 16 节用户端（M14）：要准备的、管理界面搬到 `admin.`、打开、平时、关掉。都还没做，第 13.4 节的规矩现在不变。

2026-12-25：第 16 节改为受限演练后才开放注册，移除首期用户重装步骤，补交接、冻结、恢复和 Meridian 实测。

2026-12-25：第二轮审查。第 16.4 节分开「第一次分配」和「转给另一个人」的做法。

2026-12-25：第 16.3 节写明演练名单的写法（M14-05）。

2026-12-25：第 13 节加 `ADMIN_DOMAIN` 和 `move-admin`，第 13.7 节写明升级不换界面的名字、退回不成时 `control.env` 也改回来；第 16.2 节写成部署器实际的步骤（M14-12）。真机上还没搬。

2026-12-25：第 13 节加 `USER_CONTACT` 和 `portal-check`、`portal-on`、`portal-off`、`portal-pilot`，第 13.1 节加 `/etc/claudam/pilot-emails`；第 16.3、16.5 节改成部署器实际的步骤（M14-09）。真机上还没做。

2026-12-25：第 16 节开头改成现在的情况；第 16.3、16.5 节补部署器什么时候拒绝。

2026-12-25：第 16.1 节：Meridian 密钥不再另要合规的结论（08 第 1.24 条）。

2026-12-25：第 15.4 节两种错误从 502 改成 503；第 4、8 节写明抄走恢复密钥后清日志；第 16.3 节先只开邮箱注册；第 16.6 节标明待重写。

2026-12-26：第 16.6 节按 13 的新做法重写：在组详情里标记端口，出事怎么办；第 3.1 节加一步放开服务端口。

2026-12-26：第 9.3 节的租户说明加标成 Meridian 的端口怎么写；第 12.2 节指到第 16.6 节。

2026-12-26：第 13.6 节，数据库的包装到一半断了时，dpkg 标了要重装的新包由部署器重装。

2026-12-26：管理界面在真机上搬到 `admin.`（R17），第 13.4 节和第 16 节开头跟着改。

2026-12-26：第 15.3 节，跑 `services-check` 之前先关掉电脑上的代理。

2026-12-27：第 16.3 节第 2 步，注册开着时 `portal-on` 拒绝打开用户端。原来只假定注册是关着的，部署器不核；真机上打开时注册正开着，约半分钟后关回去了（R18）。

2026-12-27：第 16 节开头的状态改成真机上现在的样子：用户端开着，演练名单装上了。

2026-12-27：第 16.1、16.3 节写明普通邮箱发信会进垃圾箱，「发出去了」不等于收到，联系邮箱要有 MX。

2026-12-27：第 16.1、16.3 节写明发信服务的试用地址不能用，测试要发到别的邮箱。

2026-12-27：第 16.3 节第 4 步写明收不到注册信时怎么从审计日志分清原因。

2026-12-27：安装项的「要先装」（08 第 5.23 条）：第 12.1、12.2、12.3 节，第 12.4 节的 `SoftwareInvalid` 和漏选依赖项的处理，第 16.3 节第 5 步。

2026-12-27：第 16.3 节第 5 步去掉「要先装」升上去之前的手动核对，真机的控制面已经升级。

2026-12-28：安装项每一组全部自动装、在「安装项」页排次序（08 第 5.24 条）：第 12 节、第 16.3 节第 5 步。

2026-12-28：开组时自动启动 Meridian、自动开端口（08 第 5.25 条）：第 9.3 节的说明改写 AI service，第 12.2、12.4、16.6 节。

2026-12-29：增加新建工作 VM 启用方案 C 的步骤。

2026-12-29 · 增加新建 VM 受管安装项和 TLS 验收要求。工作 VM 证书有效期 10 年，专用根 20 年，到期前应安排凭据更新，未实现自动续期。

2026-12-31：加第 16.7 节，接 Stripe 的步骤和常见现象。
