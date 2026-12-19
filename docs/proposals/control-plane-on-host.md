# 方案：控制面直接装到宿主机上，用 systemd 跑

这是提给负责人的方案，不是设计文档。负责人确认后，结论写进 01、06、07、08、09、10、11 并记变更，然后才写代码（CLAUDE.md 硬性规则 1、4）。它回答 08 第 1.13 条要求的部署方案，逐条对应 11 第 10 节的问题。

- 2026-12-18 第一稿：用 Docker Compose 装在宿主机上。
- 同日第二稿：负责人定改用 systemd，不用 Docker。为什么不用 Docker，见第 11 节。
- 同日第三稿：按负责人对 H1 到 H6 的回复改。
- 同日补：仓库公开，宿主机下载不用令牌；N1 定为照常改防火墙规则。方案里要负责人定的都定了。
- 同日：第 12 节负责人定「只推一个新提交，真机的身份不进仓库」；改名落地后正文的名字换成新写法，域名和宿主机地址写作占位符（`claudam.example`、`203.0.113.121`）。结论已写进设计文档（01、03、07、08、09、10、11、06），以设计文档为准。

**现在**：claudam-control、`web`、PostgreSQL 在你的电脑上跑 Docker Compose（`deploy/compose.yaml`），经宿主机公网地址的 9443 连 agent。agent 已经在宿主机 `pve01` 上，由 systemd 管。

**本方案**：

- claudam-control、界面（Caddy 加页面）、PostgreSQL 都搬到宿主机上，和 agent 一样由 systemd 直接管，宿主机上不装 Docker。
- 界面一搬过去就经域名的 443 对公网。搬之前先做完 11 第 10 节下半张表的 8 件事。
- PostgreSQL 用 Debian 自带的包。claudam-control 和 Caddy 由 GitHub Actions 编成一个发布包，宿主机自己下载。
- 安装和升级由你电脑上的部署器经 SSH 发起，你不在宿主机上敲命令。
- agent 不用改，也不用升级。

---

## 0. 你定的

**你已经定的（2026-12-18）**：

| # | 决定 |
|---|---|
| 1 | 宿主机有公网地址和域名。控制面直接装在宿主机上，不放进 VM（11 第 10 节第 2 问） |
| 2 | 不用 Docker：claudam-control、界面、数据库都用 systemd 直接跑，和 agent 一样 |
| 3 | 暂时不考虑宿主机重启、丢失这类情况（第 3、5 问只记现状，不加设计） |
| 4 | 密钥目录等关键内容，你另存一份在别处（第 4 问） |
| 5 | 备份以后同步到一个自己部署的 MinIO（第 5 问；用现有的 S3 同步，`docs/proposals/backup-s3.md`） |
| 6 | 代码以后放到 GitHub 上，由 GitHub Actions 构建 |
| H1 | 一步到位：11 第 10 节下半张表的 8 件事做完再搬，搬过去当时就对公网（第 6 节） |
| H2 | 暂不做「从外面确认」，留作以后的事（第 5 节） |
| H3 | 部署器用控制面现有的 SSH 密钥（你电脑上 `deploy/keys/` 里那把，已经在宿主机的授权密钥里） |
| H4 | 宿主机自己从 GitHub 下载发布包（第 3 节） |
| H5 | 暂不核构建来源，只核摘要（第 3 节） |
| H6 | 等 GitHub 弄好了再搬，只做一条出发布包的路 |
| N1 | 搬过去以后照常改防火墙规则，确认只在本机做（第 5 节） |
| — | GitHub 仓库公开，宿主机下载发布包不用令牌 |

方案里要你定的都定了。8 件事的做法另出方案（第 6.1 节）；推到 GitHub 之前，先看第 12 节。

---

## 1. 搬过去之后的样子

| 部分 | 怎么跑 | 用户 | 地址 |
|---|---|---|---|
| agent | systemd（不变） | root | `203.0.113.121:9443`、`127.0.0.1:9443`（配置里没写监听地址时缺省就听这两个，`cmd/claudam-agent/main.go`） |
| claudam-control | systemd，`claudam-control.service` | `claudam-control` | `127.0.0.1:7080` |
| 界面（Caddy 和页面） | systemd，`claudam-web.service` | `claudam-web` | 公网 443，主域名（`web-admin-public.md` 的 P6） |
| PostgreSQL 17 | Debian 的包，`postgresql@17-main.service` | `postgres` | 不听任何 TCP 端口，只开 Unix 套接字，只有 `claudam-control` 连得上 |
| 你 | 你的电脑 | — | 浏览器打开 `https://claudam.example`。脚本和应急入口经 SSH 端口转发连 `127.0.0.1:7080`（11 第 10 节下半张表第 3、7 项） |

文件放在：

| 路径 | 内容 | 属于 |
|---|---|---|
| `/opt/claudam/releases/<版本>/` | 发布包解开的内容（第 3 节），只读 | root |
| `/opt/claudam/current` | 指向当前版本的链接 | root |
| `/var/lib/claudam/{keys,backups,recordings}` | 密钥目录、备份、录制 | `claudam-control`，0700 |
| `/etc/claudam/control.env` | claudam-control 的环境变量（不含密钥） | root，0644 |
| `/etc/systemd/system/claudam-{control,web}.service` | 两个单元，从发布包里拷 | root |

claudam-control 连 agent 时，用 `127.0.0.1:9443` 或公网地址都行，两种都走回环网卡，不出宿主机。claudam-control 用的是指纹固定，不核主机名（`internal/pki/pki.go` 的 `ClientConfig`，注释里写明了可以经回环或代理连），所以连 `127.0.0.1` 不用重签证书。

回环网卡上的连接放不放行，还没核实。07 第 2.9 节记的是宿主机入站链开头有 `-i lo` 的规则，但「是不是无条件放行」标了待核。所以部署器第一次装之前，先在宿主机上做一次只读的握手核对（第 4.4 节）。

---

## 2. 各部分怎么装、怎么隔开

### 2.1 PostgreSQL

用 Debian 13 自带的 `postgresql-17`，17.12，和现在用的是同一个大版本。2026-12-18 在 `debian:trixie` 容器里装过一次（Debian 13.8，和宿主机同版本），看到的是：

- **多装的包**：加 `--no-install-recommends` 多出约 50 个包，多半是库和 Perl 模块（PVE 本身就是 Perl 写的，宿主机上已有的不会重装）。
- **缺省配置**：
  - 装完自动建一个 `main` 实例并启动，听 `localhost:5432`；
  - 套接字在 `/var/run/postgresql`，权限 0777；
  - `pg_hba.conf` 允许本机任何系统用户按同名角色连（`local all all peer`）；
  - 主配置文件带 `include_dir = 'conf.d'`。

部署器在缺省配置上做这些改动：

| 改什么 | 改成 |
|---|---|
| `conf.d/claudam.conf` | `listen_addresses = ''`（不听 TCP）；`unix_socket_group = 'claudam-db'`、`unix_socket_permissions = 0770`（只有 `claudam-db` 组能连，组里只有 `postgres` 和 `claudam-control`） |
| `pg_hba.conf` | 整个重写，只留两行：`postgres` 用 peer 进任何库；`claudam` 库只认 `claudam-control` 这个系统用户，经 `pg_ident.conf` 对到库里的角色 `claudam` |
| 单元的附加配置 | `MemoryMax=1G` |

这样数据库没有密码：claudam-control 经套接字以自己的系统用户身份登录。原来 Compose 里的 `db_password`、`db_url` 两个秘密文件就不需要了，连接串里也没有密钥。

刚装好、还没改配置的那一小段时间，`main` 只听 `localhost`，里面还没有 `claudam` 库，不要紧。

小版本的安全更新跟着宿主机平常的软件包升级走（agent 的「升级软件包」动作）。升级时 PostgreSQL 会重启，claudam-control 要能自己重连：现在的代码是不是这样，到时要核。

### 2.2 claudam-control

它本来就是一个不带 cgo 的 Go 程序。单元里：

- `User=claudam-control`；
- `EnvironmentFile=/etc/claudam/control.env`，内容和现在 Compose 里的环境变量一样，只是路径改了：
  - 数据库地址是 `postgres:///claudam?host=/var/run/postgresql&user=claudam`；
  - 程序库（`CLAUDAM_ARTIFACTS_DIR`）指向 `/opt/claudam/current/agents`；
  - 另加 `CLAUDAM_EXTERNAL_CHECKS=off`（第 5 节）；
- `After=`、`Requires=` 数据库的单元。

备份用的 `pg_dump` 是 Debian 的 `postgresql-client-17`，和数据库的大版本一致。日志写到标准输出，进 journald。

### 2.3 界面

用发布包里带的 Caddy 官方程序，版本和现在 `web` 镜像里的一样。不用 Debian 的 `caddy` 包，原因有两个：

- 它是 2.6.2，比现在用的旧不少；
- 它一装就启用一个听 80 端口的缺省站点。

`web/admin/Caddyfile` 里写死的监听地址（`:8080`）和后端地址（`claudam-control:7080`）改成从环境变量读。这样同一个文件，你电脑上开发时的 Compose 和宿主机都能用。对公网的那些设置（证书、HSTS、主机名）按第 6 节加。

### 2.4 隔开

原来靠容器隔开的，现在靠 systemd 的沙箱：

| 单元 | 设置 |
|---|---|
| 两个单元都有 | `NoNewPrivileges`、`ProtectSystem=strict`、`ProtectHome`、`PrivateTmp`、`PrivateDevices`、`ProtectKernelTunables`、`ProtectKernelModules`、`ProtectKernelLogs`、`ProtectControlGroups`、`RestrictNamespaces`、`LockPersonality`、`SystemCallFilter=@system-service` |
| `claudam-control` | 空的 `CapabilityBoundingSet`；只有 `/var/lib/claudam` 可写；`MemoryMax=512M` |
| `claudam-web` | `CapabilityBoundingSet` 和 `AmbientCapabilities` 只有 `CAP_NET_BIND_SERVICE`（只为听 443）；`StateDirectory=claudam-web`（存证书，只有它自己能写）；`InaccessiblePaths=/var/lib/claudam /etc/claudam`，看不到密钥目录；`RestrictAddressFamilies=AF_INET AF_INET6`，没有 Unix 套接字，所以连不了数据库（它本来也不在 `claudam-db` 组里）；`MemoryMax=128M` |

和现在比，11 第 9 节第 3 项「界面的容器连不到数据库」照样成立，而且多了两层：Caddy 连密钥目录也看不到，连 Unix 套接字也开不了。

内存：数据库 1 GiB、claudam-control 512 MiB、界面 128 MiB。宿主机给 PVE 自己留了约 10 GiB（物理内存的 10% 加 4 GiB，07 第 3.5 节），够用，容量公式不改。

PostgreSQL 和 Caddy 都不碰宿主机的 iptables、转发开关和网卡。

---

## 3. 发布包：GitHub Actions 构建，宿主机下载

**怎么构建、包里有什么**

- 推到 `main` 时，工作流编出一个 `claudam-<版本>-linux-amd64.tar.gz`，作为这个版本的 GitHub Release 附件发出去。不用工作流的临时产物，因为那个缺省 90 天就过期。
- 包里有：
  - `bin/claudam-control`；
  - `agents/<版本>/claudam-agent`（`claudam-gw`、`claudam-ap` 已经编在它里面，`internal/guest`）；
  - `bin/caddy`；
  - `web/`（构建好的页面）和 `Caddyfile`；
  - 两个 systemd 单元；
  - `SHA256SUMS`。
- 版本名是提交号的前 7 位，和现在 `git describe` 在干净工作区里给的一样。一个版本名只登记一次（03 第 5 节），这条不变。

**构建环境**

- Go 在钉了版本的 `golang` 镜像里交叉编译。
- 页面照旧用 `web/admin/Dockerfile` 的构建阶段：按锁文件装依赖，断网构建。npm 只在容器里跑这条规矩在 CI 里一样守住。
- Caddy 程序：工作流从官方发布处下载钉住的版本，按钉住的 sha256 核过才放进包里。

**工作流的权限**

- 第三方动作按提交号钉住。
- 令牌权限只有 `contents: write`（发 Release 用）。

**宿主机怎么下载（H4、H5）**

- 部署器在你电脑上只决定装哪个版本，经 SSH 让宿主机自己去下载这个版本的发布包和 `SHA256SUMS`，核过摘要再解开。
- 摘要和包来自同一个 Release，所以只能证明「下载没出错」，证明不了「包是你的工作流编的」（H5 暂不核）。
- 宿主机要能连 `github.com` 和 GitHub 放附件的域名。它现在出方向不受限制。
- 仓库公开，下载不用令牌，宿主机上不存任何 GitHub 的凭据。

**信任边界变了，要你知道。** 原来 agent 的程序是你电脑上编的。现在是 GitHub 的构建机编的，claudam-control 启动时照样用发布签名私钥签它，然后装到宿主机上以 root 跑。所以能往 `main` 推代码、能改工作流、能改 Release 附件的人，就能让一个 agent 被签名、被装上去。暂不核构建来源（H5），这一层就全靠 GitHub 账号本身的安全：

- `main` 开分支保护，只有你能推；
- 你的 GitHub 账号开二次验证。

**不变的**：你电脑上开发照旧用 `deploy/compose.yaml` 和 Docker，npm 照旧在容器里跑，只是宿主机上不用。CI 里跑测试不在本方案里，要的话另说。

---

## 4. 部署器

### 4.1 是什么

一个在你电脑上跑的程序（`make host-deploy VERSION=<提交号>`），经 SSH（H3 的那把密钥）在宿主机上执行命令。这符合 08 第 1.4 条「接口做不了的……经 SSH 下发」：命令是程序发的，你不在宿主机上敲。每一步都把在宿主机上执行了什么打出来，输出里不带密钥。

### 4.2 第一次装

1. **检查。**
   - `/opt/claudam` 不存在；
   - 7080、443 没被占用；
   - 没装过 PostgreSQL；
   - 根分区剩余空间够（至少 10 GiB）；
   - 本机握手核对（第 4.4 节）通过。
2. **装数据库。** `apt-get install --no-install-recommends postgresql-17`，只用 Debian 的源。按第 2.1 节改配置，重启；建角色 `claudam` 和库 `claudam`。
3. **建用户和目录。** 建系统用户 `claudam-control`、`claudam-web` 和组 `claudam-db`（都不能登录），再建第 1 节表里的目录。
4. **下载和写配置。**
   - 宿主机下载发布包，按第 3 节核过后解开，`current` 指过去；
   - 写 `control.env`；
   - 密钥目录经 SSH 的标准输入传过去，不进命令行参数。
5. **起服务。** 装两个单元，`systemctl enable --now claudam-control claudam-web`。

每一步都能重复执行：已经做过的就跳过。

### 4.3 以后升级

替代 09 第 10 节。全程在你电脑上发起，经 SSH：

1. 经 `127.0.0.1:7080` 备份。
2. 宿主机下载、核对新的发布包，解到新的版本目录。
3. `current` 改指新版本，重启 claudam-control 和界面。
4. 核对 `controller.version`。

版本目录留最近 3 个。退回旧版本：

- 新版本没迁移数据库时，`current` 改指回去就行；
- 迁移过的，旧版本会拒绝启动（迁移只向前），只能用第 1 步的备份恢复。

这和现在一样。agent 照旧另走 03 第 3.4 节。

### 4.4 本机握手核对

在宿主机上从本机连 `127.0.0.1:9443` 和公网地址的 9443，只做 TLS 握手，看得到 agent 的证书就算通过。握手不带客户端证书，agent 会拒绝，但能确认回环网卡上的连接没被防火墙挡。这一步不改任何东西。

### 4.5 怎么测

部署器会改宿主机，合并前要有故障注入测试（CLAUDE.md「真机」一节）。它不经 PVE，所以测试不用 `test/fakepve`，用一个带 systemd 和 sshd 的 Debian 13 容器（07 第 2.8 节用过这种容器），发布包从一个本地的假下载点取：

- **正常装一次**：服务起来，`claudam-control` 经套接字连上库；
- **装完以后**：iptables、转发开关、网卡列表和装之前一样；
- **重复执行**：结果相同；
- **中途失败**：在装包、改配置、建目录、下载、起服务各步中途失败，再执行能接着做完，不留半截的状态；
- **下载出错**：摘要对不上时拒绝，不解开；
- **密钥不外泄**：密钥目录的内容不出现在进程的命令行参数和部署器的输出里；
- **升级与退回**：升级、退回各走一遍；
- **沙箱**：
  - `claudam-web` 读不到密钥目录，连不上数据库的套接字；
  - 别的系统用户连不上数据库；
  - `systemd-analyze security` 的结果记下来。

---

## 5. 从外面确认：暂不做（H2）

有三处要回答「外面的人现在连不连得进来」：

- 防火墙事务的确认（01 第 5.3 节第 0、5 步）；
- agent 升级的确认（01 第 5.7 节）；
- 接入点各组端口的探测（03 第 3.2a 节）。

控制面在宿主机上以后，这三处探测连的还是宿主机的公网地址，但从本机发出，走回环网卡，不经过公网和防火墙。不做任何改动的话，结果是这样（按现在的代码看的，`internal/control/fwconfirm`、`internal/control/sync/upgrade.go`、`internal/control/accesspoint/check.go`）：

| 哪一处 | 不改的话 | 要改成 |
|---|---|---|
| 防火墙事务第 5 步 | 9443、8006、22 都从本机连，总是通过。外面被锁住了也会确认 | 照常发起（N1）。`CLAUDAM_EXTERNAL_CHECKS=off` 时，第 5 步的结果和事件里写明是本机确认，不写成外部确认 |
| agent 升级的确认 | 从本机连新版本，能连上就确认。新版本只坏了对外的监听，也会被确认 | 照常做，结果是「本机确认」。搬过去以后控制面本来就经本机连 agent，公网的 9443 只剩外部确认在用 |
| 接入点的探测 | 端口转发只认从 `vmbr0` 进来的连接（04 第 14.4 节），本机发出的连不上。每个账号都会记成 `Unreachable`，每 10 分钟一轮，还会记 `CP_ACCESS_UNREACHABLE` 警告：全是误报 | `CLAUDAM_EXTERNAL_CHECKS=off` 时不跑。库里存的上一次结果清掉，界面上显示没测过 |

- `CLAUDAM_EXTERNAL_CHECKS` 是 claudam-control 新加的环境变量，缺省是 `on`，你电脑上开发时行为不变。代码里留 `TODO(owner)` 指向 TODO-owner.md。
- **残余风险**写进 01 第 11.6 节：防火墙规则、sshd、pveproxy 或 agent 的对外监听出了问题，控制面发现不了，要等你从外面打不开、连不上时才知道。没有带外管理，最坏的后果是重装。你选了照常改规则（N1），挡在前面的只剩底线 1（22、8006、9443 总在规则里）和 agent 确认前的核对（规则摘要相等、内核里有 9443 和 8006 的放行）。
- **以后要做时**：第二稿的做法仍是推荐。从代理池里留一个代理给平台，三处探测经它绕出去、从 `vmbr0` 连回来；代理不通按「不确定」处理。另外要先核代理商放行哪些端口。做完以后 `CLAUDAM_EXTERNAL_CHECKS` 改回 `on`。

---

## 6. 对公网（H1：一步到位）

### 6.1 搬之前要做完的 8 件事

11 第 10 节下半张表列了 8 件：

1. 登录加第二步（账号、密码、一次性码）；
2. 会话有效期调短、敏感操作前重新验证；
3. 管理令牌不对公网；
4. HTTPS、HSTS、cookie 加 `Secure` 和 `__Host-`；
5. 专门的主机名；
6. 按来源地址限速、审计记来源；
7. 应急入口；
8. 重写安全设计各节。

表里只写了「做什么」，没写「怎么做」。比如：

- 一次性码怎么绑定，绑的手机丢了怎么办；
- 密码由谁设、怎么改；
- 会话有效期取多长；
- 限速的阈值是多少。

这些要另出一份方案给你定，定了改 11、03、05，再写代码。这是搬家之前最大的一块活。

### 6.2 证书和端口

- **开 443**：用 `HostConfig` 的 `firewall.extraRules` 加一条 `vmbr0` 上 tcp 443 的放行，走防火墙事务。不涉及 22、8006、9443（底线 1），agent 不用改。这一次仍建议放在搬之前，由还在你电脑上的控制面发起：那时的外部确认是真的，不多花什么。443 上那时还没有服务在听，开早了不要紧。
- **证书**：用 TLS-ALPN-01，只要 443，并关掉 HTTP-01 验证。这样不用像 HTTP-01 那样再开 80，也不用像 DNS-01 那样把 DNS 服务商的凭据放到宿主机上。11 第 10 节第 4 项只写了 HTTP-01 和 DNS-01，6.1 那份方案里一并定。
- **域名**：界面用主域名（`web-admin-public.md` 的 P6），你把它的 A 记录指到 `203.0.113.121`。主域名上不开别的网页服务，PVE 的网页也不用它开（那份方案第 5 节）。

---

## 7. 顺序

2026-12-18 按改名（`docs/proposals/rename-claudam.md`）重排。排序的原则：控制面还在你电脑上时，外部确认是真的；搬过去以后只剩本机确认（H2、N1）。所以凡是动防火墙、SDN、升级 agent 的事，都排在搬家之前。

| 步 | 做什么 | 谁 | 碰不碰真机 |
|---|---|---|---|
| 0 | 改名的代码和文档落地、提交。它和本方案改同一批文档和代码（会话、Compose、`Caddyfile`、`Makefile`），同时动手会互相覆盖；本方案里的名字也按它的对照表换 | 另一个会话 | 不碰 |
| 1 | 第 6.1 节那 8 件事的方案，你定 | 我写，你定 | 不碰（已完成） |
| 2 | 本方案和 `web-admin-public.md` 的结论写进设计文档并记变更，含 06、10 的验收表 | 我 | 不碰 |
| 3 | 代码：8 件事（控制面、界面）；`deploy/host/`、部署器和测试；发布工作流；`Caddyfile` 改读环境变量；`CLAUDAM_EXTERNAL_CHECKS` | 我 | 不碰 |
| 4 | GitHub：先定第 12 节（原样公开，还是新建一个只有一个提交的仓库），再建公开仓库、推代码、开分支保护、跑出第一个 Release | 你（我可以帮你写工作流和说明） | 不碰 |
| 5 | 域名：`claudam.example` 的 A 记录，CAA 可选（`web-admin-public.md` 第 0 节） | 你 | 不碰 |
| 6 | 改名的真机五步（改名方案第 5 节）：<br>• 控制面换名字；<br>• 升级 agent；<br>• 迁移宿主机布局；<br>• 迁移 PVE 对象（含一次 SDN 事务和一次防火墙事务，先在沙箱演练）；<br>• 新模板和逐组重建 | 你发起 | 碰 |
| 7 | 你电脑上的控制面换成带 8 件事的版本，经本机接口设好密码和验证器，在本机登录试一遍 | 你发起 | 不碰 |
| 8 | 开 443：改 `HostConfig`、发起防火墙事务，由你电脑上的控制面做 | 你发起 | 碰 |
| 9 | 只读的预检，部署器做，不改任何东西：<br>• 本机握手（第 4.4 节）；<br>• `ssh -L` 能转发；<br>• `claudam.example` 解析到宿主机；<br>• 端口和磁盘；<br>• 宿主机的时钟在同步：一次性码靠它 | 你发起 | 只读 |
| 10 | 搬家（第 8 节） | 你发起，部署器做 | 碰 |
| 11 | 以后：MinIO 异地备份；外部确认（H2） | 你定什么时候 | — |

第 6、8、10 步之间各自做完、核对过，再做下一步。第 7 步只在你电脑上，用来在搬家之前先把新的登录方式用熟、出了问题还能退回去。

---

## 8. 搬家（一次性的）

用 09 第 3.1 节「换了一台电脑（有备份）」的流程，R12 演练过。不直接拷 PostgreSQL 的数据目录：你的电脑是 arm64、宿主机是 amd64，PostgreSQL 的数据目录不保证能跨平台用。

1. 你电脑上的控制面备份一份。
2. 停掉你电脑上的 Compose，停了就不再起来。万一两个都在跑，agent 只认代际号大的那个，旧的会被拒，记 `CONTROLLER_STALE_REJECTED`。
3. 部署器在你电脑上用恢复密钥解开备份。恢复密钥的路径由你给，部署器不打印它。
4. 部署器按第 4.2 节装好宿主机，把密钥目录放好。数据库导入先于起服务：以 `claudam-control` 的身份经套接字执行 `psql -v ON_ERROR_STOP=1`，和 09 第 8 节的恢复命令相同，只是不经 Docker。
5. 宿主机上的 claudam-control 以只读方式起来（恢复出来的库带只读标记）。经 SSH 转发调 `POST /api/v1/system/takeover`，换一个更大的代际号，逐台接管。
6. Caddy 第一次起来时经 443 申请证书。
7. 核对：
   - `status` 里控制器的版本和代际号是新的；
   - 宿主机 `Online`，防火墙 `Confirmed`；
   - 各组、接入点、模板的状态和搬之前一样；
   - 从你电脑的浏览器打开 `https://claudam.example`，按新的登录方式登录；
   - 不带会话、只带管理令牌经公网访问接口被拒；
   - 经 SSH 转发用管理令牌能访问。
8. 你电脑上留着恢复密钥、密钥目录的副本和这份备份。MinIO 配好之前，以后的备份只在宿主机上。

从密钥目录恢复时，claudam-control 不会再「第一次初始化」，所以不会打印恢复密钥。第一批审查留给你定的「恢复密钥留在 `docker compose logs` 里」，在宿主机上不会发生。

---

## 9. 对 11 第 10 节七个问题的回答

| # | 问题 | 回答 |
|---|---|---|
| 1 | 三处「从外面确认」从哪发 | 暂不做（H2）。防火墙事务和 agent 升级只在本机确认（N1），接入点的探测不跑（第 5 节） |
| 2 | 控制面跑在这台机器的哪里 | 直接装在宿主机上（你定的），用 systemd 跑，不用 Docker（你定的）。PostgreSQL 和 Caddy 都不碰宿主机的网络（第 2 节） |
| 3 | 宿主机重启、升级时控制面跟着停 | 你说暂不考虑。现状是：<br>• 三个服务都开机自启；<br>• 防火墙事务的进度在 claudam-control 的内存里，中途重启由 agent 的开机守卫回退（已有）；<br>• `Reboot` 动作发出后控制面跟着停，回来后动作的结果怎么接上，到时再核；<br>• 宿主机升级软件包时 PostgreSQL 可能重启，claudam-control 要能重连（第 2.1 节） |
| 4 | 密钥和不可信的工作 VM 在同一台机器上 | 你另存一份（你定的）。残余风险写进 01 第 11.6 节：<br>• 宿主机被攻破，等于控制面被攻破；<br>• 以后有第二台宿主机时，攻破这一台就能用发布签名私钥签出别的宿主机也信的 agent。签名私钥放哪，到时再定 |
| 5 | 备份放哪 | 以后同步到自己部署的 MinIO（你定的）。它要在这台宿主机以外的地方，不然算不上异地 |
| 6 | 09 第 2、3、4 节 | 重写自救矩阵：<br>• 9443、22 两条通道的凭据在宿主机上，你电脑上有副本；<br>• 「电脑丢失」一行改成「宿主机被入侵」；<br>• 第 3.1 节写明从宿主机搬回你电脑的做法（反过来走第 8 节） |
| 7 | 对公网要新开的端口 | 只开 443，在搬之前开（第 6.2 节） |

---

## 10. 要改的地方（确认之后）

| 哪里 | 改什么 |
|---|---|
| 01 | 第 1 节范围、第 3 节结构图、第 11.1、11.2、11.4、11.6 节（含第 5 节的残余风险） |
| 03 | 第 3.3 节写明外部确认关着时第 5 步只在本机做、结果怎么标；第 3.2a 节写明外部确认关着时不探测 |
| 07 | 新一节记两次实验：第 2.1 节 PostgreSQL 的缺省配置，第 11 节 Docker 的默认行为。实验脚本放进 `test/` |
| 08 | 1.2、1.13 改定。新加：控制面在宿主机上用 systemd 跑、不用 Docker；PostgreSQL 用 Debian 的包，只开 Unix 套接字；发布包由 GitHub Actions 构建、宿主机下载；外部确认暂不做；对公网一步到位 |
| 09 | 第 2 节自救矩阵、第 3.1 节、第 8 节的恢复命令、第 10 节换成部署器；新加「部署到宿主机」一节和应急入口 |
| 11 | 第 8.1 节：开发环境改连哪里（宿主机上的控制面只经 SSH 转发，开发服务器仍只读）；第 10 节：写上本方案的回答和 8 件事的做法 |
| 06、10 | 新的阶段、工作包和验收表 |
| 代码 | 第 7 节第 3 步 |
| agent | 不改 |

不在本方案里：

- 宿主机重启和丢失的处理（你说暂不考虑）；
- 从外面确认（H2，留作以后）；
- 核构建来源（H5，暂不做）；
- CI 跑测试；
- 多台宿主机。

---

## 11. 附：为什么不用 Docker

第一稿的实验，2026-12-18 在 `debian:trixie` 容器里做（Debian 13.8，容器有自己的网络命名空间）。

做法是：

1. 先摆出和宿主机一样的网络状态（07 第 2.16 节）：`iptables` 用 legacy 后端；全局转发关，网桥 `vmbr0` 的转发开；nat 表里有 agent 的 `CC-AP` 链和挂钩。
2. 从 Debian 的源装 `docker.io` 26.1.5，起 `dockerd`。
3. 对比起之前和起之后的四张表和各个转发开关。

| | Docker 默认配置 | 关掉 Docker 的 iptables、转发、网桥之后 |
|---|---|---|
| `filter` 表 `FORWARD` 的策略 | 由 `ACCEPT` 变成 `DROP`，另加 `DOCKER-*` 四条链和六条规则 | 不变 |
| nat 表 | `PREROUTING`、`OUTPUT` 各加一条跳到 `DOCKER`，`POSTROUTING` 加一条 `MASQUERADE` | 不变 |
| `net.ipv4.ip_forward` 和各网卡的 `forwarding` | 全局和每块网卡都变成 1 | 不变 |
| 网卡 | 多一块 `docker0` | 不变 |

按 07 第 2.16 节推：网关出网和接入点的端口转发都经宿主机路由，落到 `FORWARD` 的缺省策略。所以用默认配置一起 Docker，各组就断网，接入点也连不进。转发开关一开就是全部网卡，包括不让动的 `enp3s0f1`。

配置能压住，但每次 `docker.io` 升级都要指望那几行仍然有效，而这台机器网络出错的后果是重装。PVE 官方也建议不要把 Docker 直接装在宿主机上。claudam-control 是一个 Go 程序，界面是静态文件加 Caddy，数据库 Debian 自带同一个大版本，容器在这里带来的好处抵不过这个风险。

---

## 12. 仓库公开之前（第 7 节第 4 步）

2026-12-18 在本机仓库里查过一遍，查的是全部提交历史，不只是当前文件。

**没查到的：**

- **真的密钥**：历史里像私钥、GitHub 令牌、AWS 密钥的字符串一共二十几处，都是测试里的假值或文档里的写法举例（含 AWS 文档自己的示例密钥）。
- **密钥目录**：`deploy/keys`、`deploy/data`、`deploy/backups`、`deploy/recordings`、`.local` 都在 `.gitignore` 里，一个文件也没进过版本库。
- **别的公网地址**：除了宿主机自己的地址段，文档和代码里没有别的公网地址，也就没有你自己的地址。

**会公开的：**

- **宿主机的身份**：
  - 公网地址出现在 26 个文件里；
  - 节点名出现在 64 个文件里；
  - 服务商和机房出现在 2 个文件里；
  - 8006 的证书指纹出现在 2 个文件里。

  地址本来就扫得到（07 第 1 节记着 8006 早被扫过）。公开以后，别人不用扫，就知道这台机器是什么、在哪、跑着什么。
- **安全设计和残余风险**：01 第 11 节、11 第 4 节把弱点逐条写明了。这是设计文档该写的，但公开后攻击者也看得到。
- **运维记录**：`TODO-owner.md` 里有真机操作的经过、组编号、事件和时间。
- **作者信息**：提交里的作者名和邮箱。

这些不挡搬家。推之前你选一种（**2026-12-18 定：第二种**，并且宿主机的具体值一律换成占位符，提交用 GitHub 的 noreply 邮箱；做法见 CLAUDE.md「真机」一节和 `make check-public`）：

- 原样公开；
- 新建一个只有一个提交的仓库来公开，旧历史不上传。推之前把 `TODO-owner.md` 留在本地、把宿主机的具体值换成占位符。代价是文档里的例子不再是真值。
