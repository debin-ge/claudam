# 11 管理界面

日期：2026-12-15（北京时间），2026-12-18 改
配套：《01-architecture.md》v0.4、《03-protocol-and-api.md》第 4 节。
状态：设计已定。M9-01 到 M9-10 都已实现，M10-07（安装项）也已实现；各工作包做到哪、在真的控制面上核到哪一步，记在 10 的 M9、M10 两节。决定记在 08 第 1.9、1.12 到 1.15、2.14、2.15、7.20、7.21、8.6 到 8.9 条。当时比较过的做法在 `proposals/web-admin.md`；和本文不一致时以本文为准。

本文是管理界面的实现规格：结构、登录与会话、安全、页面、操作、前端工程、开发和测试。接口在 03 第 4.9 节，表在 05 第 2.3、2.5 节，任务和验收在 06 的 M9，工作包在 10 的 M9。

---

## 1. 是什么，不是什么

| 是 | 不是 |
|---|---|
| 只给你一个人用的管理界面 | 租户页面（以后做，第 2.4 节） |
| claudam-control 接口的又一个客户端：界面能做的事接口都能做，界面不绕过接口，没有另一条权限通道 | 浏览器里的终端 |
| 独立的前端工程和容器；claudam-control 的程序里没有界面代码 | 多用户、角色、权限 |
| 本期只在这台电脑上能打开 | 告警外发、流量图表、离线可用 |

08 第 2.2 条「不做命令行工具；查看和操作直接调 claudam-control 的接口」不变。接口和管理令牌照旧，09 里的 curl 写法都还能用。界面不算进上线门槛（06 第 6 节）：没有它照样可以用接口放第一位租户。

---

## 2. 结构

### 2.1 进程和地址

```
你的电脑（Docker Compose）
  浏览器      ──► http://claudam.localhost:7088    web 容器（Caddy）
                    /api/…  ──► claudam-control:7080（Compose 的内部网络）
                    其余      静态文件（前端的构建产物）
  curl、脚本  ──► http://127.0.0.1:7080       claudam-control（照旧，管理令牌）
  开发时      ──► http://dev.localhost:5173   开发服务器（容器）──► claudam-control:7080（第 8.1 节）
```

搬到宿主机以后（08 第 1.16 条，09 第 13 节）：

```
宿主机（systemd，不用 Docker）
  浏览器      ──► https://<域名>（443）      claudam-web（Caddy，自己申请证书）
                    /api/…  ──► 127.0.0.1:7080 claudam-control（Host 原样转发，加 X-Forwarded-For）
                    其余      静态文件
你的电脑
  curl、脚本、应急入口 ──► ssh -L 7080:127.0.0.1:7080 ──► claudam-control（管理令牌，本机名字）
  开发时      ──► http://dev.localhost:5173   开发服务器 ──► 经同一条 SSH 转发（只读会话，第 8.1 节）
```

| 项 | 做法 |
|---|---|
| 界面的地址 | `http://claudam.localhost:7088`（08 第 2.15 条）。不用 `127.0.0.1:7088`，原因见下 |
| `web` 容器 | Caddy，镜像按摘要固定。只听容器里的 `:8080`，关掉自动 HTTPS（`auto_https off`；不关时它会去绑 80、443，不以 root 运行就起不来）；关掉自己的管理端口和配置的自动保存；以用户 10002 运行；文件系统只读，Caddy 要写的 `/config`、`/data` 是属于这个用户的内存盘；去掉全部 Linux 能力，`no-new-privileges`。把 `/api/` 开头的请求转给 `claudam-control:7080`，其余发静态文件。访问日志不打开 `log_credentials`（Caddy 默认把 `Authorization`、`Cookie` 记成脱敏的） |
| 端口 | Compose 里写 `127.0.0.1:7088:8080`。claudam-control 的 `127.0.0.1:7080` 不动 |
| 网络 | Compose 分两个网络（M9-03 定，第 9 节第 3 项）：`backend` 是内部网络，只有数据库和 claudam-control；默认网络上是 claudam-control 和 `web`，两个发布端口、连外面都走它。数据库只有 claudam-control 连得到。`web` 连得到 claudam-control 的 7080，但也连得到外面：Docker Desktop 上发布端口的容器做不到只连内部（第 4.4 节） |
| 静态路径 | `/assets/` 下是文件名带内容指纹的文件，找不到返回 404；其余找不到的路径都返回 `index.html`，由页面自己按路径切换 |
| `Host` 头 | Caddy 原样转发给 claudam-control（已核，第 9 节第 2 项）。界面的地址是 claudam-control 的公网名字（`CLAUDAM_PUBLIC_HOSTS`，03 第 4.1 节）：你电脑上是 `claudam.localhost:7088`，宿主机上是域名。公网名字上 claudam-control 只认会话，不认管理令牌 |
| 来源地址 | 宿主机上的 Caddy 转发时用真实的对端地址写 `X-Forwarded-For`（不设 `trusted_proxies`，外面传进来的不信）；claudam-control 只在请求来自回环地址、`Host` 是公网名字时取它，只用于限速和审计（03 第 4.9 节「来源地址」）。你电脑上请求来自 `web` 容器，不是回环地址，来源记成容器的地址，全部浏览器请求算一个来源 |
| 宿主机上的 Caddy | 同一份页面和站点配置（`web/admin/site.caddy`），入口文件不同：`web/admin/Caddyfile` 给 Compose（`:8080`、关自动 HTTPS），`deploy/host/Caddyfile` 给宿主机。宿主机上的：站点地址只写域名；证书向 Let's Encrypt 申请，只用 TLS-ALPN-01，关掉 HTTP-01（不开 80）；`strict_sni_host on`，`Host` 和 SNI 不是域名的请求返回 421，不转给 claudam-control（挡冒充 `Host: 127.0.0.1:7080` 的请求，`test/weblab` 里核）；只开 TLS 1.2、1.3，不开 HTTP/3；页面和接口的响应都加 `Strict-Transport-Security: max-age=31536000`（不带 `includeSubDomains`、不加 `preload`）；证书存在 `claudam-web` 自己的状态目录。以 `claudam-web` 用户跑，只有绑 443 这一项能力（09 第 13.1 节）。写法（M12-06）：`site.caddy` 里是两段共用的配置（`site` 带两个参数：转给谁、页面放在哪；`security` 是第 4.3 节的头），两个入口文件各自 `import site.caddy`，再各定义一段 `transport`：每个响应都加的头，Compose 上是空的，宿主机上是 HSTS（出错的回答也带）。域名取自环境变量 `CLAUDAM_PUBLIC_HOSTS`：`claudam-web.service` 读的是 claudam-control 的同一份 `/etc/claudam/control.env`，两边的域名不会不一致。证书的申请地址默认是 Let's Encrypt，环境变量 `CLAUDAM_ACME_CA` 只给 `test/weblab` 改成 Pebble 用，宿主机上不设。发布包里两份文件都在 `/opt/claudam/current/host/`。`make weblab` 实测（Caddy 2.11.9，2026-12-18）：证书经 TLS-ALPN-01 从 Pebble 申请下来，没有走 HTTP-01；80 和 UDP 443 都没有在听；不带 SNI（用地址打开）或 SNI 不是域名的，握手时 Caddy 就拒了（没有对应的证书）；SNI 是域名、`Host` 是别的（`127.0.0.1:7080`、`www.` 开头的、地址）的返回 421，请求没到 claudam-control（经它发的备份请求没有备出文件）；TLS 1.0、1.1 握手被拒；`Host` 写成 `<域名>:443` 的会转过去，claudam-control 不认这个写法回 403（浏览器不会这样写） |
| 版本 | 两个镜像用同一个版本号构建、一起换（09 第 10 节）。界面在状态栏显示自己的和控制面的，不一样时提示 |

页面和接口在浏览器看来是同一个来源，所以不需要跨域许可。03 第 4.1 节「不返回任何跨域许可头」保持原样；这也是第 3.3 节不需要同源检查的前提。

**为什么用 `claudam.localhost`。** 会话令牌存在 cookie 里（第 3.2 节），而 cookie 不分端口：在 `127.0.0.1:7088` 存的 cookie，浏览器会带给这台电脑上 `127.0.0.1` 任何一个端口上的网页服务，那个服务就拿到了会话令牌。换成只给管理界面用的主机名，cookie 只跟着这个名字走。但它跟着这个名字的**所有端口**走：`*.localhost` 都指向本机，任何本机服务都能以 `http://claudam.localhost:<端口>` 被打开。所以 `claudam.localhost` 下除了 7088 不开任何别的端口，开发服务器用 `dev.localhost`（第 8.1 节）。浏览器要在内部把 `*.localhost` 直接映射到本机、不去问 DNS（待核，第 9 节第 1 项）。

### 2.2 目录

```
web/admin/
  package.json、pnpm-lock.yaml、pnpm-workspace.yaml（pnpm 的设置，第 4.2 节）、tsconfig.json、index.html
  vite.config.ts      开发服务器用 dev/proxy.ts 的转发和只读限制（第 8.1 节）
  dev/                只给开发服务器用的代码，不进构建产物
  src/api/            接口类型（schema.d.ts 由 OpenAPI 生成，进仓库）、请求的公共代码（client.ts）、登录退出、各资源的查询
  src/pages/          登录、总览、组、宿主机、代理池、模板、事件、系统
  src/components/     状态栏、条件排、确认框等
  src/components/ui/  从 shadcn/ui 拷进来的组件源码
  src/lib/            纯函数：阶段和条件怎么显示、中文说明、时间、会话令牌的存取
  src/fixtures/       固定数据：各种情形下的接口返回（第 8.2 节）
  e2e/                Playwright 的整页检查
  scripts/            构建产物的检查（check-dist.mjs，06 M9「没有外来的东西」）
  Dockerfile、Caddyfile   Dockerfile 的 tools 阶段也是 make web-check 用的工具镜像
  site.caddy          站点配置，Caddyfile 和 deploy/host/Caddyfile 共用（第 2.1 节）
deploy/host/Caddyfile              宿主机上 claudam-web 的入口文件（第 2.1 节，09 第 13.1 节）
web/dev.sh                         make web-dev：在容器外登录会话、起开发服务器、停掉时撤销（第 8.1 节）
test/weblab/                       web 容器、宿主机上的 Caddy 和开发服务器的实验（make weblab）
internal/control/api/session.go    登录、退出、会话令牌的认证、按档放行、登录限速
```

### 2.3 「和 control 的代码分开」指什么

- claudam-control 的程序和镜像里没有前端文件。Go 的构建和测试不需要 Node。
- 前端只经 `/api/v1` 和控制面打交道，不读数据库，不碰密钥目录。
- 前端镜像的构建上下文只有 `web/admin/`，看不到 `deploy/`。
- 两边共用的只有接口描述 `api/public/openapi.yaml`，和由代码生成、进仓库的两份文件：前端的接口类型（由 OpenAPI 生成）、固定数据里的 `meta.json`（由 `internal/resources` 生成，第 8.2 节）。

### 2.4 租户页面以后放哪

另一个工程 `web/tenant/`、另一个域名、另一组只给本组视图的接口，不是在管理接口上加筛选。管理界面的 cookie 只属于它自己的主机名，租户页面那边出问题碰不到它。本期只留一处位置：会话表里有「是谁」一列（现在只有 `admin`）。别的都不建。

---

## 3. 登录与会话

### 3.1 认证只看请求头

| 方式 | 谁用 | 怎么带 |
|---|---|---|
| 管理令牌 | 脚本、测试、09 里的 curl、应急入口 | `Authorization: Bearer <管理令牌>`，照旧。只在本机名字上认（本机或经 SSH 端口转发），公网名字上返回 401（03 第 4.1 节） |
| 会话令牌 | 浏览器里的界面；开发环境（第 8.1 节） | 界面的会话（`operate`）用密码加验证器的一次性码换（08 第 8.11 条）；开发环境的只读会话（`read`）用管理令牌换。页面把它存在 cookie 里，每个请求放进 `Authorization: Bearer <会话令牌>` |

claudam-control 只看 `Authorization` 头，不读 cookie：只带 cookie、不带这个头的请求就是没登录，返回 401。会话令牌以 `cls_` 开头。claudam-control 先和管理令牌做定长时间比较，不相等时，以 `cls_` 开头的按 SHA-256 查会话表。

会话令牌能调的接口比管理令牌少（08 第 8.8 条）：

- 不进界面的接口只认管理令牌。界面的操作逐档对会话放开；还没放开的那一档，会话令牌调它返回 403 `Forbidden`，`details.reason` 是 `NotOpenToSessions`。哪个接口归哪一档见第 6 节的表。
- 会话分两种范围。`operate`（界面登录用）能调已放开的各档。`read`（开发环境用，第 8.1 节）只能调读接口，看 root 密码的接口除外；调别的返回 403，`details.reason` 是 `ReadScope`。

### 3.2 会话

| 项 | 做法 |
|---|---|
| 登录 | 2026-12-18 起（08 第 8.11 条）：登录页问**密码**和**一次性码**，一次提交，`POST /api/v1/session`，正文 `{password, code, label?}`，只在公网名字上收。两样都对才发会话；对不上只说「密码或一次性码不对」，不说是哪一样。不要用户名，只有一个账号。只收 `Content-Type: application/json`，正文最多 4 KiB。成功时返回会话令牌，只这一次。开发环境的只读会话改由 `POST /api/v1/session/read` 用管理令牌换，只在本机名字上收（第 8.1 节）。账号怎么设见 09 第 13.2 节 |
| 会话令牌 | `cls_` 加 32 字节随机数的 base64url。库里只存它的 SHA-256（05 第 2.5 节）：拿到数据库的人冒用不了现有的会话 |
| cookie | 页面拿到会话令牌后自己写进 cookie：名字 `claudam_session`；`Path=/`、`SameSite=Strict`；**不写 `Max-Age`**（2026-12-18 起，关掉浏览器就没了；会话本身仍按下一行的期限在服务器上失效）；不写 `Domain`，只跟着界面的主机名。页面是 `https://` 时另加 `Secure`，名字改为 `__Host-claudam_session`。不能是 `HttpOnly`：页面要读它放进请求头。cookie 会跟着请求发到 claudam-control，claudam-control 不看它 |
| 有效期 | 界面的会话（密码登录）空闲 30 分钟（`CLAUDAM_SESSION_IDLE`）、最长 12 小时（`CLAUDAM_SESSION_MAX`），2026-12-18 起（08 第 8.11 条）。开发环境的只读会话照旧空闲 7 天、最长 30 天（`CLAUDAM_READ_SESSION_IDLE`、`CLAUDAM_READ_SESSION_MAX`）：它只能读，只在你电脑上用 |
| 每个请求 | 按 SHA-256 查一次库，撤销立即生效；不在内存里缓存「这个会话有效」。最后使用时间至多每分钟写一次库 |
| 失效 | 退出；在系统页被撤销（第二批接口）；空闲或最长期限到；**换了管理令牌**：只读的会话记着签发时管理令牌的指纹，和现在的对不上就失效；**换了密码或验证器**：全部会话作废（08 第 8.9 条）；接管（03 第 3.7 节）时全部清空；从备份恢复出来没有会话（下面「备份」一行）；登录请求的 `Authorization` 头里带着旧的会话令牌时，那个旧会话撤掉 |
| 退出 | `DELETE /api/v1/session`，撤销当前会话；响应带 `Clear-Site-Data: "cache", "storage"`。页面删掉 cookie；请求发不出去时也删 |
| 401 | 页面收到 401 就删掉 cookie、回到登录页 |
| 改名那一次（08 第 3.5 条） | 地址从 `cc.localhost` 换成 `claudam.localhost`，cookie 名、令牌前缀（原为 `ccs_`）、令牌指纹的输入都换了，改名前签发的会话全部失效：按 09 第 10.1 节切换之后在新地址重新登录一次 |
| 只读时 | 登录、退出照常。只读挡的是对资源的改动；会话是控制面自己的记录 |
| 审计 | `audit_log` 加一列 `actor`：`token`，或 `session:<会话标识>`；2026-12-18 起另加 `source`（来源地址或 `local`）。登录、重新验证、设账号这几条不用通用的脱敏，只写固定的摘要（03 第 4.9 节），正文不论写成什么样都不进审计；成功的 `actor` 记新会话的标识，失败的为空 |
| 备份 | 导出不带 `sessions` 的数据（待核，第 9 节第 5 项）。从备份恢复出来的控制面上没有任何会话，要重新登录 |

### 3.3 为什么不要同源检查

cookie 只是存放的地方，claudam-control 认证只看请求头。别的网页没法替你发带认证的请求：它加不了 `Authorization` 头（要跨域许可，claudam-control 不给），浏览器自动带上的 cookie 又不算数。所以不做防伪令牌，也不查 `Sec-Fetch-Site`、`Origin`。

剩下两条：

- `Host` 头校验照旧（03 第 4.1 节），挡域名重绑定。
- 登录接口只收 `application/json`。别的网页要发这种请求得先过跨域预检，过不了；所以它连失败的登录都替你发不出来。

### 3.4 缓存

| 层 | 做法 |
|---|---|
| 登录 | 会话令牌存在 cookie 里，不带 `Max-Age`（2026-12-18 起）：关掉浏览器就要重新登录 |
| 静态文件 | `/assets/` 下的文件缓存一年；`index.html` 每次向服务器核对，发了新版本立刻用上 |
| 接口数据 | 只缓存在页面的内存里：切换页面先显示刚才的数据，同时在后台刷新。HTTP 这一层是 `no-store`，不落到磁盘上 |
| 不做 | 离线可用；把接口数据存进浏览器的长期存储 |

最后一行的原因：磁盘上会留下各组的出口 IP、公钥指纹；重新打开页面时会先显示上一次的旧状态，而这套设计处处要求不拿过期状态当现状。

### 3.5 到期时间和墙上时钟

设计要点里有「安全相关的超时和有效期用单调时钟的时长，不比较墙上时间」。会话要跨 claudam-control 重启，到期时间只能按墙上时间存进数据库。这是那条要点的一处例外（05 第 1 节），负责人 2026-12-16 确认（08 第 8.7 条）。

补救：进程活着时，对它见过的每个会话，空闲期限和最长期限各按单调时钟另记一个时限，取第一次见到时剩下的时长；墙上时间和单调时钟两边都没到才算有效。把时钟往回拨，延长不了这个进程里正在用的会话。单调时钟先到期的会话随即在库里撤销（`revoked_at`），以后按墙上时间也不再有效。补救只在进程活着时有效：claudam-control 重启后，按库里的墙上时间重新起算。

### 3.6 登录失败的限速

2026-12-18 起（08 第 8.11 条，P8）按来源加全局，规则和来源地址怎么取在 03 第 4.9 节。要点：

- 按来源：一个来源连续错 5 次后锁 60 秒，之后每错一次翻倍，最长 15 分钟；成功一次清零。IPv6 按 /64 算一个来源。
- 全局：一小时内全部来源合计错满 50 次，全部来源暂停 15 分钟，你出示对的也一样。这挡的是换着地址慢慢试；代价是别人能让你暂时登不进来，这时走应急入口（09 第 13.3 节）。
- 计入的是登录和重新验证的失败。限速期间不做比较，直接 429 `RateLimited`，带 `Retry-After`。原来「出示对的令牌任何时候都照常成功」是因为管理令牌猜不中；密码可能被猜中，所以改了。
- 计数在内存里，按单调时钟，claudam-control 重启后清零。一个来源第一次被锁时记 `CP_LOGIN_FAILED`（Warning），全局暂停记 `CP_LOGIN_PAUSED`（Critical）。

检查的顺序：`Host` 头 → 内容类型和正文大小 → 限速 → 比较 → 计数。前两步就被拒的不计数。每次失败的登录在审计里有一条，被限速挡掉的也记（摘要 `result: "limited"`）。

### 3.7 重新验证

看 root 密码、看登录私钥、改备份上传的配置和测试连接、第三档的全部操作之前，会话要在 5 分钟内输过一次性码（08 第 8.11 条，P5）。登录算输过一次。过了 5 分钟，claudam-control 返回 403 `Forbidden`、`details.reason` 为 `ReauthRequired`；页面弹一个只问一次性码的框，调 `POST /api/v1/session/reauth`，对了再重发原请求，不对就留在框里说「一次性码不对」，取消就放弃这次操作。重新验证失败也计入限速。这个框和第 6 节的确认框是两回事：先过确认框（输入名字），发出去被要求重新验证时再弹这个框。

---

## 4. 安全

### 4.1 威胁和对策

| 威胁 | 怎么防 |
|---|---|
| 别的网页借你的浏览器调接口 | 认证只看请求头，cookie 不算数；别的网页加不了 `Authorization` 头（第 3.3 节） |
| 别的本机服务拿到 cookie 里的会话令牌 | 界面用专门的主机名 `claudam.localhost`，这个名字下不开别的端口；开发服务器用 `dev.localhost`（第 2.1 节） |
| 域名重绑定 | 已有：`Host` 头校验、无跨域许可 |
| 页面里的脚本拿走会话令牌 | 拿得走：cookie 不是 `HttpOnly`。内容安全策略只许页面向同源发请求，挡得住页面直接把它发往别处，挡不住页面跳转、DNS 预解析这一类外传。拿走的令牌只在这台电脑上用得了（7080、7088 都只绑本机），只能调已放开的那几档接口；退出、撤销、换管理令牌都让它失效 |
| 页面里混进别人的脚本 | 全部文件都来自自己的 `web` 容器，不从别的地址取脚本、样式、字体、图片；内容安全策略只许同源脚本、禁止内联脚本、只许向同源发请求 |
| 不可信的内容被当成网页执行 | 事件的 `message` 和 `details`、备注、租户公钥的注释、会话的标签和浏览器标识、从工作 VM 读回的任何字段，一律按文字显示。公钥注释是租户给的，工作 VM 里租户有 root（01 第 11.1 节）。代码里不用 `dangerouslySetInnerHTML`，用 lint 规则禁掉 |
| 页面被别的网页套进框里诱导点击 | 禁止被嵌入 |
| 会话越权 | 不进界面的接口只认管理令牌；各档逐档对会话放开；开发环境的会话只能读（第 3.1 节，第 6 节） |
| 手滑 | 第 6 节的分档和确认；一次只动一个对象，不做多选批量销毁；只读时改动按钮都禁用并写明原因；改 `HostConfig` 带版本前提（第 5 节第 11 条） |
| 密钥被显示出来 | 界面没有显示代理密码、平台私钥、主机私钥的地方，接口本来也不返回。工作 VM 的 root 密码只在你输入编号确认后显示，30 秒后隐藏，不进页面的内存缓存，不放复制按钮。平台替租户生成的登录私钥（08 第 5.18 条）同样只在输入编号确认后显示、不进查询缓存，60 秒后隐藏；它要转给租户，所以放了「复制私钥」按钮：复制后私钥留在系统剪贴板里，页面清不掉，剪贴板管理器可能记下来，这是接受的风险，确认框和显示处都写明 |

### 4.2 前端的依赖

上百个 npm 包（含间接依赖）会在构建时执行，其中一部分被打进页面。08 第 2.11 条「第三方依赖尽量少」管的是 Go 的部分；前端按下面的做法管。

| 做法 | 为什么 |
|---|---|
| 锁文件进仓库；安装只按锁文件，对不上就失败 | 每次构建用的是同一批代码 |
| 依赖的安装脚本一律不执行，确实需要的逐个列白名单。做法（第 9 节第 6 项已核）：`pnpm-workspace.yaml` 里 `strictDepBuilds: true`、`allowBuilds: {}`；没列出的依赖带安装脚本时，安装失败（`ERR_PNPM_IGNORED_BUILDS`），不是跳过。现在的依赖里没有带安装脚本的 | 安装时执行任意代码是最常见的投毒方式 |
| 发布不满 7 天的版本不用（`minimumReleaseAge`，M9-03 加） | 被劫持的版本多半几天内就被撤下；锁定时 `lucide-react`、`react-router` 因此用的是前一个版本 |
| 安装、构建、测试、开发服务器都在容器里跑，只挂 `web/admin/`。唯一的例外：检查和生成接口类型时，另把 `api/public/openapi.yaml` 这一个文件只读地挂进去 | 这台电脑上有 `deploy/keys/`，npm 包的代码不该读得到它 |
| 构建、测试的容器不给网络（安装那一步除外）；开发服务器只连得到 claudam-control 的接口，手里只有只能读的会话令牌（第 8.1 节） | npm 包的代码碰不到别的东西，也改不了在用的组 |
| Node、Caddy、Playwright 的镜像按摘要固定 | 同一个标签以后可能指向别的内容 |
| 运行时依赖的清单在第 7 节，新增一个记一行 | 知道页面里有谁的代码 |
| shadcn/ui 的组件是拷进仓库的源码，当自己的代码审，不自动更新 | 它的命令行工具是从一个登记处取源码，取回来的东西要看过 |
| 页面只许向同源发请求（第 4.3 节） | 某个依赖有问题时，不能直接用请求把数据发到别处；页面跳转一类的外传挡不住（第 4.4 节） |

### 4.3 响应头

```
静态文件和页面（web 容器发；回落的 index.html 和 404 也一样带）：
  Content-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self';
    img-src 'self' data:; font-src 'self'; connect-src 'self'; worker-src 'none';
    base-uri 'none'; form-action 'none'; frame-ancestors 'none'
  X-Content-Type-Options: nosniff
  Referrer-Policy: no-referrer
  Cross-Origin-Opener-Policy: same-origin
  Cache-Control: /assets/ 下 public, max-age=31536000, immutable；index.html 是 no-cache

接口（claudam-control 自己发）：
  Cache-Control: no-store        （全部响应都带，出错和 404 也一样，M9-01 起）
  X-Content-Type-Options: nosniff
  退出时另带 Clear-Site-Data: "cache", "storage"
```

`worker-src 'none'`：页面不用 Service Worker。不写这一项时它回落到 `script-src 'self'`，某一次被投毒的构建就能注册一个长期驻留的 worker，换回干净的镜像也去不掉。

`style-src 'self'` 能不能守住是待核的（第 9 节第 4 项）。脚本那一项任何情况下都不放宽。

### 4.4 残余风险

- 页面里的脚本连同全部依赖，等于以你的身份操作，也读得到会话令牌。第 4.2 节降低的是出事的概率，消不掉。
- 登录页在应用里，登录时密码和一次性码经过页面，也就经过全部依赖（2026-12-18 起；之前经过的是管理令牌）。被投毒的依赖拿到的是密码和一个 30 秒内有效、只能用一次的码：单拿密码登不进来，但它能在页面上直接以你的身份操作。怀疑出过事时，经应急入口换密码和验证器（09 第 13.2 节），全部会话随之失效。
- 一次性码挡不住实时转发的钓鱼页面：假页面把你输入的密码和码立刻转给真界面，就能拿到一个会话。只从书签或手输的地址打开界面。
- 手机丢了只能经 SSH 转发、用管理令牌重设密码和验证器（没有恢复码，08 第 8.11 条）。SSH 私钥或管理令牌也没了，就进不了界面。
- 拿到浏览器配置目录的人在会话的有效期内就拿到了会话（2026-12-18 起 cookie 不写 `Max-Age`，空闲 30 分钟、最长 12 小时）。
- 全局限速能被别人用来暂时挡住你登录（第 3.6 节），这时走应急入口。
- 装在浏览器里、对所有网址有权限的扩展能以你的身份操作页面。建议用一个不装扩展的浏览器配置专门开这个界面。
- 界面让危险操作离你更近：以前要写一条 curl，现在是几次点击加输入一个名字。第三档因此放在最后。
- `web` 容器连得到外面（第 9 节第 3 项）。Docker Desktop 上，只在内部网络里的容器发布不了端口；关掉网桥的地址转换也挡不住它连外面。所以发布 7088 的 `web` 容器既连得到外面，也连得到 `host.docker.internal:7080`（本机的 claudam-control）。`web` 里跑的只有 Caddy 和构建好的静态文件，没有 npm 包的代码在容器里执行；数据库它连不到。
- 开发服务器也连得到外面（08 第 8.10 条）。它和 `web` 不同：里面跑着上百个 npm 包的代码。其中一个被投毒，就能把只读会话令牌和经它转发的读接口的内容（各组的出口 IP、公钥指纹、事件）发到外面。令牌本身在别处用不上（7080 只绑本机），但容器里的代码自己就能拿它调 `claudam-control:7080` 的全部读接口，看 root 密码的除外。它碰不到管理令牌、密钥目录和数据库。`WRITES=1` 时同一个包拿到的是能改的会话令牌，能经 `claudam-control:7080` 直接发改动（不经开发服务器的拦截），所以 `WRITES=1` 只在要试操作时开，试完就停。

---

## 5. 页面

导航七项：总览、组、宿主机、代理池、模板、事件、系统。另有登录页。M10-07 加第八项「安装项」，排在模板后面。M9-10 起导航是左边固定的侧边栏，分三块：总览；「资源」下是组、宿主机、代理池、模板、安装项；「记录」下是事件、系统；底部是会话的范围和「退出」。

每一页顶上是同一条状态栏（M9-10 起是页面顶上的一条，左边写在哪一页，右边是下面几项）：界面和控制面的版本；代际号（`epochLabel`）；可写还是只读，只读时整条变成横幅，写明原因和处理办法；最近一次**成功**的备份的时间，超过一天变色（失败的那次不算）。状态栏取 `GET /api/v1/status/brief`，不取整个 `/status`。

| 页面 | 看什么 | 能做什么（档，第 6 节） |
|---|---|---|
| 总览 | 09 第 6 节的七项放在一屏：需要关注的组和原因（超过 100 组时写明总数）；各宿主机的阶段、连接、防火墙、agent 版本、已放几组和还能放几组、是否被阻断、换代理有没有熔断、接入点；组按阶段计数；严重事件；备份；代理池还剩多少空闲；接管后暂不下发的资源 | 立即备份（一） |
| 组列表 | 编号、宿主机、号位、阶段、原因、出口 IP、接入状态、交付时间、备注；按阶段（阶段的列表取自 `meta`）、宿主机筛选 | 开通（一）。M10-07：开通的表单里列出安装项的名字和说明，勾选要装的，可以调次序；一项都没有时这一栏不显示。M10-10：开通的结果里写一句「调度上的组都生成了登录密钥，到组详情看私钥」，这里不显示私钥 |
| 组详情 | 步骤条件和健康条件各一排，每个条件的 `details` 可以展开；在等什么（`status.waiting`）；代理和出口 IP；接入（状态、端口、公钥指纹、公钥的来源（平台生成或登记的）和私钥还存不存着、从外面测的结果）；最近 20 条阶段历史，往前翻另取；这一组的事件；这一组的动作记录（第二批）；`spec` 和 `status` 的原文可以展开 | 第一档、第二档里和组有关的各项；「复制发给租户的内容」（09 第 9.3 节的模板填好；公钥是平台生成的时候用带 `-i` 的那一版，不含私钥）；接入里的「看私钥…」「重新生成…」「删掉存着的私钥…」，没有平台生成的密钥时是「生成登录密钥…」（M10-10，第二档） |
| 宿主机详情 | 阶段、连接、是否封存、是否可调度和原因、是否被阻断；容量；`HostConfig` 的步骤条件和健康条件，`details` 可以展开；防火墙的状态、有没有待应用的改动、上一次事务、确认流程在不在跑；硬件和 PVE 版本（默认不取，点「取硬件信息」时向 agent 现取）；agent 的版本、最后联系时间、库标识、升级在不在跑；接入的进度；默认模板；换代理的熔断；这台宿主机的动作记录（第二批） | 封存、暂停、`run-checks`、`retry` 的 `Steps`（一）；`retry` 的另两种、`allow-bulk-delete`（二）；第三档各项。M11-07：`HostConfig` 还是旧家族（`sdn.zone` 为 `cczone`）时，第三档里多一组「名字的家族」，先是「迁移到新布局」（`migrate-layout`，M11-06，09 第 10.2 节；agent 的修订号低于 4 时灰掉；发出后跟着接入的进度 `MigrateLayout/…` 到结束），再是「把 PVE 上的对象迁到新名字」（`migrate-objects`，09 第 10.3 节）；发出后写明接下来看 `SDNReady`、`PoolsReady`、`ObjectsMigrated` 三个条件，都为真后再点「应用防火墙」，并写明接入点会断一会儿（换网卡到再应用一次 SDN，04 第 15.4.1 节）、已交付的工作 VM 不改名。新家族的宿主机上不显示 |
| 接入点（宿主机下的一页） | 阶段和条件，`details` 可以展开；对外的地址和端口段；各组账号的状态；从外面逐个端口测的结果 | `retry` 的 `Steps`（一）；`retry` 的另两种、设置、`rebuild`、删除（二）；「导出发给各组的内容」：逐组取组详情，套 09 第 9.3 节的模板拼成一个文本文件，改了端口段之后用 |
| 代理池 | 按状态筛选的列表：地址、端口、状态和原因、出口 IP、分给了谁、备注；每个代理的状态历史可以展开（第二批）；各宿主机换代理有没有熔断 | 导入（粘贴或选文件，结果逐行列出跳过的原因）、停用、放回重测、解除熔断（一） |
| 模板 | 各宿主机上的模板、角色、阶段、卡在哪一步；被几组用着、接入点用不用、是不是默认（`usedBy`、`default`） | 新建、`retry`、设默认（一）；删除（二）：被用着或是默认模板时按钮禁用，写明原因 |
| 安装项（M10-07） | 列表：名字、修订号、说明、核对命令、时限、脚本的大小和 SHA-256、被几组选着、改动时间；点开看脚本 | 新建、修改、删除（二）。编辑框里脚本有非 ASCII 字符、超长时当场标出，不等接口拒绝；写明「脚本是明文，不要放密钥」和「改了不影响已经有声明的组」 |
| 事件 | 从新到旧（按事件的时间）；按级别、宿主机、资源、代码、时间筛选，按标没标已看筛选（第二批）；标过的写明什么时候标的；`details` 可以展开 | 标为已看，可以一次标一页（第二批接口） |
| 系统 | 控制面的标识、代际号、版本；只读的原因；备份记录，每一份写明上传结果；备份上传的状态和配置（2026-12-19 起可在这里配置、测试连接、关掉，第 6 节；秘密访问密钥只写不读：密码框，修改时留空沿用原来的，保存或关掉对话框即清空，不进页面缓存，不放「显示」按钮；地址是 `http://` 时，地址的输入框下、保存的确认框里、这一节的配置里都写明「明文」的风险，09 第 8 节）；控制面的 SSH 公钥（复制）；控制面带的 agent 版本；审计日志；当前的会话（范围、标签） | 立即备份、撤销别的会话（一） |

M10-07 在组详情里加：第十个步骤条件 `WorkSoftwareInstalled`（条件取自 `meta`，自己会多出来）；`status.work.software` 各项的状态和用时，在装的那一项标明进行中；失败时展开 `details` 里的 `logTail`；这一组选的安装项和声明里各项的修订号、脚本的 SHA-256；改这一组的安装项（一）。重装的确认框里可以改安装项的列表。`logTail` 是工作 VM 里第三方程序的输出，和事件的 `details` 一样只当文字显示，等宽、保留换行，不解释成任何标记。

**发出操作之后怎么跟到结果。** 改动接口的返回有四种，界面按返回的种类跟，不让你自己刷新、翻事件：

| 返回 | 哪些操作 | 界面怎么跟 |
|---|---|---|
| 动作号 | 组的 `verify`、`restart-gateway-services`、`retry`；宿主机的 `run-checks`、`pause`、`resume`、`retry`、`allow-bulk-delete`、`upgrade-packages`、`reboot`、`firewall-apply`；模板和接入点的 `retry` | 查 `GET /api/v1/actions/{id}` 到结束（成功、失败、被拒、过期，或控制面标的 `Lost`），把结果显示出来。`firewall-apply` 的动作成功只说明 agent 应用了规则：还要看宿主机详情的确认流程和 `firewall.lastTransaction`，到 `Confirmed`、`Reverted` 或 `Aborted` 为止 |
| 版本号 | 改组（电源、限流、换代理、安装项）、`rebuild-gateway`、`reset-work`、改 `HostConfig`、删模板、接入点的设置、`rebuild`、删除 | 等对象的 `status.observedGeneration` 到这个版本号，再看条件；没到之前标明「等 agent 采纳第 n 版」 |
| 新的状态 | 开通、删除和撤销删除、登记和撤销公钥、封存、导入代理和改代理、建模板、设默认模板、解除熔断、立即备份、新建修改删除安装项、改还没调度的组的安装项（返回的版本号是 `null`）（M10-07）、生成登录密钥和删掉存着的私钥（M10-10） | 显示返回的内容，再刷新所在的页。建模板返回模板名和第 1 版，构建要几分钟，进度看模板页上它的阶段 |
| 在后台跑 | 升级 agent、`reinstall-agent`、`migrate-layout`（M11-06） | 看宿主机详情的「升级在不在跑」或接入的进度（迁移是 `MigrateLayout/…` 的各步）；结果看事件 `CP_AGENT_UPGRADED`、`CP_AGENT_UPGRADE_FAILED`、`CP_AGENT_REINSTALLED`、`CP_HOST_LAYOUT_MIGRATED`、`CP_HOST_LAYOUT_MIGRATION_FAILED` |

总览：

```
界面 a1b2c3d · 控制面 a1b2c3d · 代际 6-1a2b3c4d          上次备份成功 3 小时前 · 可写
总览  组  宿主机  代理池  模板  事件  系统                                    退出
--------------------------------------------------------------------------
需要关注 (1)
  ueNjDv   Degraded   ProxyHealthy/ProxyUnreachable                  查看 >

宿主机
  pve01   Ready · Online · 防火墙 Confirmed · agent db6e308
                已放 8 组，还能放 0 组 · 换代理没有熔断
                接入点 Ready · 从外面测 Pass · 账号 2 个生效

组    Ready 7 · Degraded 1            代理池  Free 3 · Assigned 8 · Used 6 · Bad 1

没标已看的严重事件 (0)
```

组详情：

```
aB3xQ9   Ready                    pve01 · 号位 7 · 交付于 12-14 16:07
[verify] [重启网关服务] [换代理…] [更多 v]

开通步骤   Admitted · NetworkReady · GatewayCreated · GatewayFirewalled ·
          GatewayConfigured · ProxyVerified · WorkCreated · WorkBooted · WorkVerified ·
          WorkSoftwareInstalled
健康       GatewayRunning · GatewayHealthy · ProxyHealthy · WorkPower · ConfigInSync
在等       —

代理       #16  198.51.100.190:1080  Assigned    出口 IP 198.51.100.190   换过 0 次
接入       Active · 端口 20007 · 从外面测 Pass（2 分钟前）
          公钥 ssh-ed25519 SHA256:…  claudam-aB3xQ9（平台生成，私钥存着）
          [看私钥…] [重新生成…] [删掉存着的私钥…] [换公钥] [撤销…]
          [复制发给租户的内容]

历史 | 事件 | spec | status
```

界面必须守住的几条：

1. 步骤条件和健康条件分两排显示，不合成一个「状态」。哪些条件、哪一类、什么顺序，以及各资源有哪些阶段，取自 `GET /api/v1/meta`，前端不另抄一份 02 的表。
2. 阶段只用控制面给的 `phase`，界面不自己从条件推阶段。`status.observedGeneration` 小于当前版本号时，条件一栏标明「等 agent 采纳第 n 版」，不把旧状态当成现状。
3. 在等不是失败：`status.waiting` 显示成「在等：…」，颜色是进行中；`overdue` 为真才标需要关注。
4. 接入点的状态不混进组的阶段（01 第 5.8 节）。
5. 阶段、条件、原因码、事件代码照 02 的英文拼写显示，旁边给中文说明，方便拿去文档里搜。中文说明是前端的一张表；表里没有的代码照原样显示，不隐藏也不猜。
6. 界面文字用中文。时间按浏览器所在的时区显示，悬停给 UTC（文档、事件、日志里都是 UTC）。
7. 定时刷新，不做推送：状态栏 15 秒一次；总览、列表、详情 10 秒一次，有操作在跟时 3 秒一次；标签页不在前台时停，出错时拉长间隔。宿主机详情的刷新不现取硬件信息。
8. 开通时界面生成一个幂等键，同一次提交重试用同一个，不会多开。
9. 总览的严重事件一栏，在「标为已看」的接口做好之前用 `GET /api/v1/status` 的 `events.criticalSince`（最近 24 小时），之后改为列出没标已看的，不限 24 小时。
10. 发出操作之后按上面的表跟到结果。
11. 改 `HostConfig` 时带上打开编辑框时的版本号（`If-Match`）。别处先改过时返回 412 `PreconditionFailed`，界面写明「已被改过」，重新载入后再改，不自动重试（08 第 7.21 条）。
12. 登录框标 `autocomplete="off"`，不放进会触发浏览器保存密码的表单提交流程；浏览器仍提示保存时选不保存（第 9 节第 7 项）。
13. 一眼看明白（M9-10，负责人定）。按钮写中文的动作和对象，不写接口名（如「自检网关和代理」，不是 `verify`）；每个操作下面一行写会发生什么：断不断网、要多久、能不能撤销。详情页的操作集中在一张「操作」卡片里，一项一行；第二档的放在下面的「危险操作」卡片里。灰掉的按钮把原因写在下面，不只放在悬停提示里。接口名写在确认对话框的副标题里，拿去 03、09 里搜。第 5 条的代码和中文两样都显示，中文在前、代码在后（灰色、等宽）。

---

## 6. 操作分三档

改动接口现有 43 条，加上第二批的两条（标为已看、撤销会话；改备注走现有的 `PATCH`）、M10 的两条（安装项的 `PUT`、`DELETE`）、M10-10 的两条（`generate-access-key`、删掉存着的登录私钥）、M11-06 的一条（`migrate-layout`）、M11-07 的一条（`migrate-objects`）、M12 的三条（`session/read` 和设密码的两条，都只认管理令牌），按下表分三档，逐档加（08 第 1.14 条）；登录、退出、重新验证（`session/reauth`，M12）三条不分档，会话总能调。这张表也是 claudam-control 对会话令牌的放行表（第 3.1 节，08 第 8.8 条），写成数据，测试逐条核对。一档在界面上做完、用固定数据全过之后，claudam-control 才对会话放开这一档（要重建控制面，由你同意）；再由你在真的控制面上各点一次，用一阵再开下一档。

**要重新验证的**（第 3.7 节，2026-12-18 起）：看 root 密码、看登录私钥，以及第三档的全部接口。放行表里每条路由另标「要不要重新验证」。

读接口对会话都放开，看 root 密码、看登录私钥（M10-10）的除外（都在第二档）；`GET /api/v1/system/admin-credential`（M12）只认管理令牌。读安装项（03 第 4.10 节）也放开，包括只读的会话：脚本里没有密钥。改安装项归第二档，是因为它决定了以后每台新开的工作 VM 里以 root 执行什么。开通、重装时带 `software` 不改这两条接口的档。同一个接口按请求的内容分档时，表里写明。

| 接口 | 档 | 接口要求的 `confirm` | 界面上要你输入的 |
|---|---|---|---|
| `POST /api/v1/tenants`（开通） | 一 | — | — |
| `PUT /api/v1/tenants/{id}/access-key`（登记公钥） | 一 | — | — |
| `POST …/tenants/{id}/actions/verify`、`restart-gateway-services` | 一 | — | —（重启网关服务时写明这一组的网络会断一下） |
| `POST …/tenants/{id}/actions/retry`，`scope` 为 `Steps` | 一 | — | — |
| `PATCH /api/v1/tenants/{id}`，只改 `work.power`、`diskLimits`、`limits`、`note`（`note` 是第二批）、`software`（M10） | 一 | — | —（关工作 VM 时写明租户会断开；改安装项时写明交付过的组要到下次重装才用到） |
| `POST …/tenants/{id}/actions/undelete` | 一 | — | — |
| `POST /api/v1/proxies/import`、`PATCH /api/v1/proxies/{id}` | 一 | — | — |
| `POST …/hosts/{h}/actions/resume-proxy-swap`（解除熔断） | 一 | — | — |
| `POST …/hosts/{h}/actions/cordon`、`uncordon`、`pause`、`resume`、`run-checks` | 一 | — | — |
| `POST …/hosts/{h}/actions/retry`、`…/hosts/{h}/access-point/actions/retry`，`scope` 为 `Steps` | 一 | — | — |
| `POST /api/v1/templates`、`POST /api/v1/templates/{name}/actions/retry`、`PUT …/hosts/{h}/default-templates` | 一 | — | — |
| `POST /api/v1/system/backup` | 一 | — | — |
| 第二批：`POST /api/v1/events/ack`、`DELETE /api/v1/sessions/{id}` | 一 | — | — |
| `DELETE /api/v1/tenants/{id}`（销毁） | 二 | `?confirm=<编号>` | 组编号 |
| `POST …/tenants/{id}/actions/reset-work` | 二 | 正文 `confirm: <编号>` | 组编号 |
| `POST …/tenants/{id}/actions/rebuild-gateway` | 二 | 不要求 | 组编号 |
| `PATCH /api/v1/tenants/{id}` 带 `proxy`（换代理，旧代理从此不能再用） | 二 | 不要求 | 组编号 |
| `DELETE …/tenants/{id}/access-key`（撤销公钥，会话立即断开） | 二 | 不要求 | 组编号 |
| `GET …/tenants/{id}/credentials`（看工作 VM 的 root 密码） | 二 | `?confirm=<编号>` | 组编号 |
| `GET …/tenants/{id}/credentials/access-key`（M10-10；看平台生成的登录私钥） | 二 | `?confirm=<编号>` | 组编号。写明显示 60 秒、复制后留在剪贴板里、每次看都记审计 |
| `DELETE …/tenants/{id}/credentials/access-key`（M10-10；删掉存着的登录私钥，删了就取不回） | 二 | `?confirm=<编号>` | 组编号。写明之后这里看不到私钥，租户丢了只能重新生成；接入不受影响 |
| `POST …/tenants/{id}/actions/generate-access-key`（M10-10；生成、重新生成登录密钥，替换登记的公钥） | 二 | 正文 `confirm: <编号>` | 组编号。写明租户手里的私钥从此登不进新连接、已经连着的不断，怀疑泄露请先撤销公钥 |
| 组、宿主机、接入点的 `retry`，`scope` 为 `Flapping`、`DeleteQuota` | 二 | 不要求 | 组编号或宿主机名。`Flapping` 写明要先查原因（09 第 9.5 节）；`DeleteQuota` 写明这会让被删除额度挡住的删除继续 |
| `DELETE /api/v1/templates/{name}` | 二 | 不要求 | 模板名 |
| `PUT /api/v1/software/{name}`（M10；新建或修改安装项） | 二 | 不要求 | 安装项的名字 |
| `DELETE /api/v1/software/{name}`（M10） | 二 | `?confirm=<名字>` | 安装项的名字 |
| `PATCH …/hosts/{h}/access-point`（设置；改端口段后各组的登录方式都变） | 二 | 不要求 | 宿主机名 |
| `POST …/hosts/{h}/access-point/actions/rebuild` | 二 | 不要求 | 宿主机名 |
| `DELETE …/hosts/{h}/access-point` | 二 | `?confirm=<宿主机名>` | 宿主机名（不是接入点的名字） |
| `PUT /api/v1/system/backup-remote`（配置或修改备份上传；2026-12-19 加，要重新验证） | 二 | 不要求 | `backup-remote`。写明保存后以后的备份都传到这里，并马上在后台传最新一份 |
| `DELETE /api/v1/system/backup-remote`（关掉上传；要重新验证） | 二 | `?confirm=backup-remote` | `backup-remote`。写明之后备份只在宿主机上，桶里已有的不动 |
| `POST /api/v1/system/backup-remote/test`（测试连接，不保存；要重新验证） | 二 | 不要求 | 不用输入：不改配置。结果显示在按钮下面 |
| `POST …/hosts/{h}/actions/allow-bulk-delete` | 二 | 正文 `confirm: <宿主机名>` | 宿主机名 |
| `PATCH …/hosts/{h}/config`（改 `HostConfig`） | 三 | 不要求；界面带 `If-Match` | 宿主机名 |
| `POST …/hosts/{h}/actions/firewall-apply` | 三 | 不要求 | 宿主机名 |
| `POST …/hosts/{h}/actions/upgrade-packages`、`reboot` | 三 | 正文 `confirm: <宿主机名>` | 宿主机名 |
| `PUT …/hosts/{h}/agent-release`（升级 agent） | 三 | 不要求 | 宿主机名 |
| `POST …/hosts/{h}/actions/reinstall-agent` | 三 | 正文 `confirm: <宿主机名>` | 宿主机名 |
| `POST …/hosts/{h}/migrate-layout`（M11-06；把改名之前的布局迁到新名字，03 第 4.3 节；按钮和 `migrate-objects` 在同一组，只在旧家族的宿主机上显示） | 三 | 正文 `confirm: <宿主机名>` | 宿主机名。写明中间 agent 停一会儿、VM 照常跑，失败时控制面退回旧布局，迁完删掉旧的 PVE 用户和角色；agent 的修订号低于 4 时按钮灰掉，写明先升级 agent |
| `POST …/hosts/{h}/migrate-objects`（M11-07；把 PVE 上的对象迁到新名字，04 第 15.4 节） | 三 | 正文 `confirm: <宿主机名>` | 宿主机名。写明只做一次、迁过不能迁回，接入点断一会儿（到 agent 再应用一次 SDN），之后要再点「应用防火墙」 |
| `POST /api/v1/hosts`（登记）、`POST …/hosts/{h}/enroll`（带 root 密码） | 不进界面 | — | — |
| `POST …/hosts/{h}/actions/probe-trial` | 不进界面 | 正文 `confirm: <宿主机名>` | — |
| `POST /api/v1/system/takeover` | 不进界面 | 正文 `confirm: "takeover"` | — |
| `POST …/hosts/{h}/resources/{kind}/{name}/held` | 不进界面 | 正文 `confirm: <资源名>` | — |
| `POST /api/v1/session/read`（只读会话）、`GET`、`PUT /api/v1/system/admin-credential`、`POST …/system/admin-credential/confirm`（设密码和验证器；M12） | 不进界面 | — | — |
| `DELETE /api/v1/hosts/{h}`（下线宿主机；还没实现，03 第 4.3 节） | 不进界面 | — | — |

界面上的确认：

- 第一档一次点击；会中断网络的写明中断什么。
- 第二、三档手动输入表里最后一列的名字，写明后果；输入框不预填，名字对不上不发请求。接口本身不要求 `confirm` 的，界面这一侧同样要求输入。确认框是盖住页面的对话框（M9-10；shadcn/ui 的 AlertDialog），Esc 和「取消」关掉。
- 第三档动手前先列出 09 第 5 节的前置检查结果：组列表的版本号和采纳到的版本号（有没有组正在更新）；宿主机详情的防火墙（有没有未决的事务、确认流程在不在跑）；状态栏的最近一次成功备份；重启前提醒你先通知租户（目前没有通知租户的机制）。

不进界面的理由：这几件事一台宿主机只做一次，或者只在从备份恢复之后才做；流程里夹着要你在节点 Shell 里做的手动步骤（09 第 3 节）；宿主机的 root 密码不该经过浏览器的表单。（存储桶的秘密访问密钥原来也在这条理由里；2026-12-19 起它可以经界面写入，只写不读，第 5 节系统页。）界面只显示它们的状态，并指到 09 的对应章节。

---

## 7. 前端工程

| 项 | 做法 |
|---|---|
| 技术 | Vite + React + TypeScript（08 第 2.14 条） |
| 包管理 | pnpm；锁文件进仓库 |
| 样式和组件 | Tailwind 加 shadcn/ui（08 第 2.14 条）。组件源码拷进 `src/components/ui/`，文字都是我们自己写的中文。M9-10 起用 shadcn/ui 的 Base UI 版本（`base-vega` 样式），不用 Radix：Radix 的弹层类组件在 `style-src 'self'` 下违规（第 9 节第 4 项）。应用最外层包 `CSPProvider disableStyleElements`，Base UI 原本自己插的那两行（藏滚动条）写进我们的 CSS。shadcn 的组件要用的 `data-open:` 一类写法的定义，从它的命令行工具包里拷进 `src/styles/shadcn.css`，不装那个包。侧边栏按 shadcn 的类名自己写：它那份要写记折叠状态的 cookie。页面上的下拉、复选、单选、多行输入、表格、折叠都用拷进来的组件，不用原生的 `select`、`details` 一类；表格一行 44 像素 |
| 运行时依赖 | `react`、`react-dom`、`react-router`、`@tanstack/react-query`（取数、内存缓存、定时刷新）；拷进来的组件要用的 Radix 基础组件，用到哪个加哪个；`class-variance-authority`、`clsx`、`tailwind-merge`、`lucide-react`（图标）。版本用动手时的稳定版，在 M9-03 锁定，清单补进 08 第 2.14 条。M9-03 拷进来的是 Button、Input、Label、Card，都不用 Radix：Button 去掉了要 Radix Slot 的 `asChild`，Label 是普通的 `label`。M9-10 加 `@base-ui/react`（组件的底子，代替 Radix），它带进 `@base-ui/utils`、`@floating-ui/*`、`use-sync-external-store`、`reselect`；构建时加 `tw-animate-css`（纯 CSS，弹层的淡入淡出）。不用 sonner：一加载就往页面里插样式标签，操作的结果本来就显示在页面上 |
| 先不引的 | 表单库、表格库、日期库、状态管理库、图表库、多语言库。表单用受控组件，时间用浏览器自带的 `Intl`。确实需要时再加，并在上一行记一行 |
| 字体和图标 | 系统字体；图标打进产物。不从别的地址取任何东西 |
| 类型 | 用 `openapi-typescript` 从 `api/public/openapi.yaml` 生成（`--empty-objects-unknown`：没写字段的对象是「什么都可能有」，不是「什么都没有」），生成结果进仓库；检查时重新生成一次，有差异就不过 |
| 测试 | 纯函数和组件用 Vitest（`jsdom`、Testing Library）；开发服务器的转发用 Vitest 的 node 环境，对着一个假的上游；整页的检查用 Playwright，接口由固定数据回答（第 8.2 节），进 `make ci` |
| lint | ESLint 加 `typescript-eslint`、`eslint-plugin-react-hooks`；禁用 `dangerouslySetInnerHTML`、给 `innerHTML`/`outerHTML` 赋值、`insertAdjacentHTML`、`document.write`（第 4.1 节），禁用 `navigator.serviceWorker`（第 4.3 节） |
| 进 `make ci` 的 | `make web-check`：按锁文件安装、接口类型和 OpenAPI 一致、类型检查、lint、单元测试、构建、构建产物里没有外来的东西，都在容器里，安装之后的步骤不给网络。有 Docker 才跑，没有就跳过并写明（和现在的 shellcheck 一样）。`web` 镜像的构建也一样：安装之后的构建步骤不给网络。`make web-e2e`（Playwright，第 8.2 节）也进，同样没有 Docker 就跳过 |
| 别的命令 | `make web-image`（构建 `web` 镜像）、`make web-types`（改了 OpenAPI 之后重新生成接口类型）、`make weblab`（web 容器的实验：另起一套 Compose，核对响应头、`Host` 头、网络和两个镜像的内容，手动跑）、`make web-dev`（开发环境，第 8.1 节；`WRITES=1` 可写）、`make web-e2e`（Playwright，第 8.2 节；它起的容器、网络和镜像标签都叫 `claudam-web-e2e`、`claudam-web:e2e`，同一台电脑上另一个检出要同时跑时带 `E2E=<别的名字>`，比如 `make web-e2e E2E=e2e-mine`）。`make weblab` 在 M9-04 加了开发服务器：对着实验环境跑 `web/dev.sh`，核转发、只读、容器里没有管理令牌、网络、停掉时撤销。M12-06 加了宿主机上的 Caddy：`deploy/host/Caddyfile` 在 claudam-control 的网络空间里跑（`127.0.0.1:7080` 就是 claudam-control，和宿主机上一样），证书经 TLS-ALPN 从本机起的 Pebble 申请，核第 2.1 节「宿主机上的 Caddy」各项。实验的名字是 `weblab-<名字>`（`WEBLAB=<名字>`，缺省 `lab`），端口每次挑空闲的，另一个检出能同时跑 |

---

## 8. 开发和测试

界面的开发环境在本机，连真的控制面的接口，不另建摆数据的假控制面（08 第 1.15 条）。真的控制面管着在用的组，所以开发环境只读，管理令牌不进开发容器；自动化测试用固定数据，不连任何控制面。

### 8.1 开发环境（`make web-dev`）

| 项 | 做法 |
|---|---|
| 起来时 | `make web-dev` 跑 `web/dev.sh`。它先在这台电脑上（容器外）读 `deploy/keys/admin.token`，向 `127.0.0.1:7080` 调 `POST /api/v1/session/read` 换一个 `label: "web-dev"` 的只读会话（2026-12-18 起；之前是 `POST /api/v1/session` 带 `scope: "read"`）：管理令牌经 curl 从文件读的请求头发出，登录的正文经标准输入，都不进命令行参数。会话令牌写进一个临时目录里只有你能读的文件，只读地挂进容器的 `/run/claudam-dev/session`。管理令牌不进容器 |
| 开发服务器 | Vite，在容器 `claudam-web-dev` 里，用 `web-check` 的工具镜像（node 按摘要固定），只挂 `web/admin/` 和 pnpm 的存储卷。放在 Compose 的默认网络里（08 第 8.10 条）。发布到 `127.0.0.1:5173`，浏览器打开 `http://dev.localhost:5173`。不放宽 Vite 自己的主机名检查（挡域名重绑定；Vite 默认认 `*.localhost`）。开发模式下没有第 4.3 节的响应头（Vite 的热更新要内联脚本）；响应头由 `make weblab` 和 `make web-e2e` 对着构建好的镜像核 |
| 转发 | `/api/` 转给 `claudam-control:7080`（经 Compose 的网络，第 2.1 节），`Host` 头写成 `127.0.0.1:7080`（claudam-control 现有的允许值，不用改它的配置）。浏览器带来的头只传 `Accept`、`Content-Type`、`Content-Length`、`If-Match`、`Idempotency-Key`，`Authorization`、`Cookie` 等其余的都去掉，换上这个会话令牌；回来的 `Set-Cookie`、`Clear-Site-Data` 不传给页面。浏览器里的页面不拿任何令牌：开发模式下跳过登录页，不显示「退出」；会话失效时页面不跳登录页，写明「重新运行 `make web-dev`」。转发的代码在 `web/admin/dev/proxy.ts`，只给开发服务器用，不进构建产物。开发服务器替所有到它的请求加令牌，所以转发先核来源，不对的回 403、不转发：带 `Origin` 的必须是这个页面自己的地址，带 `Sec-Fetch-Site` 的只认 `same-origin`（挡你浏览器里别的网页借这个会话，Vite 不核这两项）；`Host` 必须是 `dev.localhost:<发布的端口>`（挡域名重绑定；Vite 的主机名检查对 `/api/` 也先挡了一道，`make weblab` 核过，这是第二道） |
| 只读 | 两层。会话是 `read` 范围，claudam-control 自己拒绝改动和看密码（第 3.1 节）；开发服务器也只转发 `GET`，别的直接回 403，写明「开发环境只读」。地址按解码后的路径判断：不在 `/api/v1/` 下的、带 `..` 的、含 `credentials` 的（root 密码和 M10-10 的登录私钥都在这个路径下）都不转发；`/api/v1/session` 的登录和退出也不转发（会话由 `dev.sh` 管）。后两条 `WRITES=1` 时也不转发。页面顶上一条横幅：「开发环境 · 连的是真的控制面 · 只读」 |
| 要试操作时 | 只由你开：`make web-dev WRITES=1`。2026-12-18 起能改的会话要密码和一次性码：`dev.sh` 在终端里问你（不回显），向界面的地址（`WEB_URL`，缺省 `http://claudam.localhost:7088`，搬家后是 `https://<域名>`）登录一个 `label: "web-dev-writes"` 的会话，再经本机名字用它（会话在本机名字上照常可用）。开发服务器放行改动，横幅变红写明「可写」。会话令牌只能调已放开的档（第 6 节），第三档还要重新验证，开发环境里弹不出框，所以第三档在这里做不了。按钮由你点 |
| 结束时 | 在终端按 Ctrl-C 停掉开发服务器时，`dev.sh` 删掉容器、撤销这个会话（`DELETE /api/v1/session`，令牌经从文件读的请求头发出）、删掉临时目录；没撤成的（比如终端被强关）到空闲期限失效，也可以在系统页撤销 |
| 前提 | 真的控制面上已经有会话和读范围（M9-01）：要先把它部署上去（重建控制面，由你同意） |
| 搬家以后 | 真的控制面在宿主机上，只听它自己的 `127.0.0.1:7080`。你先开一条 SSH 端口转发（09 第 13.3 节），再 `make web-dev API=http://host.docker.internal:7080`：`dev.sh` 经这条转发换只读会话，开发服务器经它转发，`Host` 照旧写成 `127.0.0.1:7080`（本机名字）。管理令牌照旧只在容器外读，用的是你电脑上那份密钥目录的副本 |

开发环境碰得到的是：这台电脑上 claudam-control 的读接口返回的全部内容（各组的出口 IP、公钥指纹、事件），以及转发时经过开发服务器的会话令牌。开发服务器里跑着上百个 npm 包，它们拿到的是只能读的会话令牌，碰不到管理令牌、密钥目录和数据库。

### 8.2 固定数据和整页检查

自动化的检查都不连任何控制面：

- 固定数据放在 `src/fixtures/`：各种情形下各接口的返回，用 TypeScript 写，类型取自由 OpenAPI 生成的接口类型。接口一变，类型检查就不过。
- `meta.json`（第 5 节第 1 条要用的表）由 Go 的一个测试从 `internal/resources` 生成，进仓库；测试核对它和代码一致，前端不手抄 02 的表。
- 要摆出的情形：停在各个步骤的组；02 第 7 节的每个阶段和每个 `Blocked` 原因；`Failed`、`Degraded`、待删除、删除卡住、调度不上；在等别人的任务（包括超时的）；只读；某台宿主机被阻断；换代理熔断；接入点的各种账号状态；组的公钥是平台生成且私钥存着、平台生成而私钥已删、登记的、没有公钥（M10-10；私钥用一段明显不是密钥的占位文字，不放真的或像真的 PEM）；不认识的原因码；带脚本标签的不可信内容；版本没被采纳；`If-Match` 冲突；第 5 节四种返回的跟进；401 和 403。
- 页面上的状态类型（`status` 里的条件、在等、被阻断等）写在 OpenAPI 的 `TenantStatus`、`HostConfigStatus`、`TemplateStatus`、`AccessPointStatus` 里，Go 的一个测试核对它们和 `internal/resources` 里的结构字段一致；`spec` 在 OpenAPI 里是开放的对象。
- 固定数据按情形组织：每个情形是一张「方法 路径 → 状态码、正文」的表（`src/fixtures/scenarios.ts`），单元测试和 Playwright 用同一份。表里用的数据按内容分文件放在旁边：组（`tenants.ts`）、宿主机和接入点、模板（`hosts.ts`）、代理池（`proxies.ts`）、安装项（`software.ts`）、事件和状态、会话（`system.ts`）、三档改动的回答（`operations.ts`）、第二批（`secondbatch.ts`），回答的写法在 `common.ts`；加一种情形时改对应的那一份，`scenarios.ts` 只放各情形的表。值都是编的：地址用文档专用的网段（`192.0.2.0/24`、`198.51.100.0/24`、`203.0.113.0/24`），没有真的令牌、密码、密钥。
- Playwright 对着构建好的 `web` 镜像跑，`/api/` 的请求在浏览器这一层拦下（`page.route`），由固定数据回答，到不了 `web` 的转发。`web` 的容器放在一个内部网络里，Playwright 和它共用网络空间，页面开在 `http://claudam.localhost:8080`（和实际用时一样是浏览器认的安全上下文；开在别的名字上，页面连 Service Worker 的接口都看不到，「没有 Service Worker」就测不出来）；连不到外面，也连不到任何控制面。Playwright 的镜像按摘要固定，`@playwright/test` 的版本和镜像一致。手动运行（`make web-e2e`），不进 `make ci`。

### 8.3 在真的控制面上

只读页面做完后，由你在真的控制面上打开，对着在用的各组看一遍，和接口的内容对得上。每一档操作用固定数据全过、claudam-control 对会话放开这一档之后，由你在真的控制面上各点一次。

---

## 9. 待核

下面几条是设计依赖、但还没有核实的事。第 5 项在 M9-01 已核，第 2、3、4、6 项在 M9-03 核过（结论在各自那一行；第 3 项开发服务器那一半在 M9-04 核，第 4 项里弹层类的组件在 M9-10 核，用的是 Base UI、不是 Radix）；第 1、7 项由你在自己的浏览器里核过。核实之前不当作既定事实依赖。

| # | 事 | 不成立时 |
|---|---|---|
| 1 | 你用的浏览器在内部把 `*.localhost` 直接映射到本机，不发 DNS 查询（Chrome、Firefox 是这样；Safari 要核）。**已核（2026-12-16，负责人）**：你用的浏览器能直接打开 `http://claudam.localhost:7088` | 不用那个浏览器开界面；都不行时退回 `127.0.0.1:7088`，接受「别的本机服务会收到 cookie 里的会话令牌」，并在第 4.4 节记下 |
| 2 | Caddy 的反向代理原样转发 `Host` 头。**已核（M9-03）**：经 `web` 发的请求，`Host: claudam.localhost:<端口>` 时 claudam-control 返回 401（认得这个名字），换成不允许的名字时 claudam-control 自己返回 403（`make weblab`） | 在 Caddyfile 里显式写上 |
| 3 | Compose 的网络能做到：数据库只有 claudam-control 连得到；`web` 和开发服务器只连得到 claudam-control 的 7080；claudam-control 照常连得到宿主机、代理和存储桶。**部分成立（M9-03）**：数据库只有 claudam-control 连得到（`web` 按名字、按地址都连不上），claudam-control 连得到数据库和外面，`web` 连得到 claudam-control 的 7080（`make weblab`）。`web` 只连 claudam-control 做不到：Docker Desktop 上只在内部网络里的容器发布不了端口，关掉网桥的地址转换（`enable_ip_masquerade=false`）也挡不住它连外面，已写进第 4.4 节。开发服务器（M9-04）：内部网络加一个只转发 7080 的容器能做到，你定了不这样做，直接放在默认网络里（08 第 8.10 条）；它连不到数据库、连得到 claudam-control 的 7080 和外面（`make weblab`），已写进第 4.4 节 | 至少做到数据库只有 claudam-control 连得到；做不到的写进第 4.4 节 |
| 4 | shadcn/ui 用到的组件在 `style-src 'self'` 下正常：没有哪个组件在运行时往页面里加样式标签。**M9-03 用到的已核**：在 Chromium 里经一层只改 `Host` 头的转发打开实验环境的 `web`，登录页、状态栏、导航之下页面里没有样式标签，也没有 `style` 属性，控制台没有违反内容安全策略的报错。**M9-10 核了弹层类组件**（在 `/tmp` 下的小工程里，用 `web` 的 Caddyfile 和镜像发出来，Playwright 不给网络逐个打开）：Radix 1.8.4 的对话框、确认对话框、选择框、下拉菜单、滚动区都往页面里插样式标签，违规，对话框锁不住背景的滚动；Base UI 1.9.0 只有选择框和滚动区插一个藏滚动条的样式标签，包上 `CSPProvider disableStyleElements` 之后一个也不插，全部组件没有一条报错。Base UI 的弹层用脚本经 CSSOM 设位置，`style-src 'self'` 不拦这种（拦的是 HTML 里的 `style` 属性和样式标签），所以整页检查从「没有样式标签和 `style` 属性」改为「没有样式标签，并且没有内容安全策略的报错」 | 先换掉那几个组件的做法（比如对话框用浏览器原生的 `dialog` 元素）；实在不行才对样式放宽到允许内联。脚本不放宽 |
| 5 | 备份的导出能不带 `sessions` 的数据（`pg_dump` 按表排除数据），恢复出来表在、行不在。**已核（M9-01）**：`pg_dump --exclude-table-data=sessions`，在和 Compose 同一个镜像 `postgres:17-alpine` 上做了导出再恢复，表在、行不在，导出里搜不到会话那一行（`internal/control/backup` 的往返测试） | 导出照常带上。库里存的只是会话令牌的 SHA-256；接管时清空这张表（第 3.2 节），而从备份恢复之后本来就要接管 |
| 6 | pnpm 不执行依赖的安装脚本、只放行白名单里的，具体怎么配。**已核（M9-03，pnpm 12.29.0）**：`strictDepBuilds: true` 加 `allowBuilds`；没列出的依赖带安装脚本时安装失败（试装 `esbuild` 得到 `ERR_PNPM_IGNORED_BUILDS`），列为 `false` 的装上但不执行脚本（第 4.2 节） | 以动手时 pnpm 的文档为准 |
| 7 | 登录框标了 `autocomplete="off"`，你用的浏览器和密码管理器不提示保存。**不成立（2026-12-16，负责人）**：登录后浏览器提示保存，按右边一栏处理 | 提示时选不保存 |

---

## 10. 搬到 PVE 机器并对公网之前

2026-12-18 已定（08 第 1.16 到 1.18、8.11 条；方案 `proposals/control-plane-on-host.md`、`proposals/web-admin-public.md`）。下面两张表保留原来的问题，最后一列写怎么答的、写在哪。搬家的步骤在 09 第 13 节，工作包在 10 的 M12。

**部署方案要先回答的：**

| # | 问题 | 为什么是问题 |
|---|---|---|
| 1 | 三处「从外面确认」从哪发 | 防火墙事务的确认（01 第 5.3 节第 5 步）、agent 升级的确认（01 第 5.7 节）、接入点各组端口的探测（03 第 3.2a 节），要回答的都是「外面的人现在连不连得进来」。从宿主机自己发出的连接不经过端口转发（04 第 14.6 节）。发往本机自己地址的连接走回环接口，而宿主机入站链开头有 `-i lo` 的规则（07 第 2.9 节读回的字样；它是不是无条件放行，我是按 PVE 的惯例认的，待核）。从这台宿主机上的 VM 发出的连接不从 `vmbr0` 进来，匹配不上按 `iface=vmbr0` 写的放行规则，也匹配不上只认对外网桥的转发（按规则的写法推的，待核）。所以控制面搬上去以后，要有一个在这台机器外面的探测点，否则测不出把自己锁在外面的情况 |
| 2 | 控制面跑在这台机器的哪里 | 直接装在宿主机上，要在宿主机上装容器运行环境，它会动宿主机的网络和防火墙规则，而这台机器的网络出错只能重装。跑在一台平台自己的 VM 里，就要回答：谁建它、谁管它（它不能由自己下发的声明来建），占多少预留（08 第 4.5 条），它到宿主机 9443 和 22 的规则怎么写 |
| 3 | 宿主机重启、升级时控制面跟着停 | 防火墙事务的进度只在控制面的内存里（03 第 3.3 节）；`Reboot` 动作发出后控制面自己也跟着重启 |
| 4 | 密钥和不可信的工作 VM 在同一台机器上 | 主密钥、两个 CA、SSH 私钥原来在你的电脑上（01 第 11.1 节）。信任边界要重写。以后有第二台宿主机时，这一台被攻破等于全部被攻破 |
| 5 | 备份放哪 | 宿主机坏了，控制面一起没了，而设计不承诺宿主机故障后的恢复（08 第 1.7 条）。不在这台机器上的备份从「应该有」变成「必须有」 |
| 6 | 09 第 2、3、4 节 | 自救矩阵里 9443、22 两条通道的凭据搬到了宿主机上；「电脑丢失」变成「宿主机被入侵」 |
| 7 | 对公网要新开的端口 | 宿主机防火墙多一条放行，可能还多一条转发，要走防火墙事务，涉及底线 1 |

上表的回答：1. 暂不做外部确认，防火墙事务和 agent 升级只在本机确认、结果标明，接入点的探测不跑（08 第 1.17 条，03 第 3.2a、3.3、3.4 节）。2. 直接装在宿主机上，systemd 管，不用 Docker；PostgreSQL 和 Caddy 都不碰宿主机的网络（08 第 1.16 条，07 第 2.29 节）。3. 暂不考虑；三个服务开机自启，事务中途重启由开机守卫回退（已有）。4. 密钥目录你另存一份；残余风险写进 01 第 11.6 节。5. 以后同步到自己部署的 MinIO（用 08 第 2.16 条的上传）。6. 09 第 2、3、4 节已改，第 13 节是新的。7. 只开 443，搬家之前由还在你电脑上的控制面发起，那时的外部确认是真的。

**对公网之前，界面这一侧必须先做完的：**

| # | 事 |
|---|---|
| 1 | 登录加第二步：账号、密码（argon2id，`golang.org/x/crypto` 里有）、验证器的一次性码。管理令牌不再能换会话。换的时候清空全部会话：它们都是拿管理令牌换的 |
| 2 | 会话有效期调短；看工作 VM 的密码和第三档操作之前重新验证一次 |
| 3 | 管理令牌不对公网：claudam-control 自己对 `Host` 是公网域名的请求只认会话令牌、不认管理令牌，不靠代理剥头（界面本身也用 `Authorization` 头，代理剥不得）。本机的脚本照旧走 `127.0.0.1:7080`，所以 `CLAUDAM_ALLOWED_HOSTS` 留着它，另加公网域名 |
| 4 | HTTPS：证书、HSTS；cookie 加 `Secure` 和 `__Host-` 前缀。证书怎么签要定：HTTP-01 要开 80 端口，DNS-01 要把 DNS 服务商的凭据放到宿主机上，HTTP/3 要开 UDP 443；新开的端口都走防火墙事务（上表第 7 项） |
| 5 | 界面用专门的主机名，这个名字上不开别的服务：cookie 不分端口，同名上的 8006 之类也会收到会话令牌 |
| 6 | 登录限速改为按来源地址；来源地址只信自己的代理给的，前面再有一层代理时配 Caddy 的 `trusted_proxies`；审计加来源地址一列 |
| 7 | 留一个外面锁不死的应急入口：经 SSH 端口转发到那台机器本机，用管理令牌。写进 09 |
| 8 | 01 第 11.1、11.2、11.6 节重写；08 第 1.2、2.4、2.5、8.3 条改定；残余风险加「一次性验证码挡不住实时转发的钓鱼页面」 |

上表八件的做法：1、2 见第 3.2、3.7 节和 03 第 4.9 节；3 见 03 第 4.1 节（`Host` 分两类）；4 见第 2.1 节（证书用 TLS-ALPN-01，只开 443）和第 3.2 节（cookie）；5 是主域名，归界面独占（09 第 13.4 节）；6 见第 3.6 节和 03 第 4.9 节；7 见 09 第 13.3 节；8 见 01 第 11 节、08 第 8.11 条。

---

## 变更记录

2026-12-15：首版。负责人定：登录出示管理令牌；前端由单独的 `web` 容器发；控制面以后搬到 PVE 机器上；组件用 Tailwind 加 shadcn/ui。和方案第 2 稿相比新加的：界面的地址用 `cc.localhost`（第 2.1 节）；cookie 认证另核 `Host` 和 `Origin`（第 3.3 节）；审计只加 `actor` 一列，来源地址挪到对公网时（第 3.6 节）；第 9 节的待核清单。

2026-12-16：负责人确认首版里新加的三项，都采用：界面的地址用 `cc.localhost`（第 2.1 节，08 第 2.15 条）；会话到期时间按墙上时间存（第 3.5 节，08 第 8.7 条）；操作分三档（第 6 节，08 第 1.14 条）。

2026-12-16：总览草图里宿主机的连接写成 `Online`（接口改为 01 第 5.1 节的取值）；第 6 节「本期不进界面」加下线宿主机。

2026-12-16：设计审查之后负责人定四件（08 第 1.15、8.6、8.9 条）：开发环境在本机、连真的控制面，取消 `uilab`（第 8 节）；认证改为请求头带会话令牌，cookie 只用来存，去掉同源检查和 `CC_PUBLIC_ORIGIN`（第 3.1 到 3.3 节）；换管理令牌作废全部会话（第 3.2 节）；登录页在应用里（第 4.4 节）。其余按审查的推荐改：会话令牌按档放行、不进界面的接口只认管理令牌（第 3.1、6 节，08 第 8.8 条）；第 6 节改成逐条接口的表（43 条；`retry` 的 `Flapping`、`DeleteQuota` 挪到第二档，备份上传的配置不进界面，写明各操作的 `confirm` 和界面上输入的名字）；登录只收 JSON、审计写固定摘要、限速不挡对的令牌（第 3.2、3.6 节）；单调时钟的补救写明只在进程活着时有效（第 3.5 节）；`cc.localhost` 下不开别的端口，开发用 `dev.localhost`；Compose 分网络、Caddy 的配置要点（第 2.1 节）；响应头加 `worker-src 'none'`、`Cross-Origin-Opener-Policy`、`Clear-Site-Data`（第 4.3 节）；页面的数据来源和跟进结果的办法、刷新间隔、`If-Match`（第 5 节，08 第 7.20、7.21 条）；第 9 节改为 7 项；第 10 节补对公网前的几条。为守「上真机的每一步由负责人发起」，设计时加了 `read` 范围的会话和开发环境的改动开关（第 8.1 节）。

2026-12-16：负责人确认上一条里按理解写的两处：cookie 里存的是会话令牌，不是管理令牌（第 3.2 节）；「连接真机的 API」指这台电脑上的 cc-control，开发环境默认只读，可写由负责人打开（第 8.1 节）。

2026-12-16：第 5 节模板页加「被几组用着」和删除按钮何时禁用，系统页的备份记录逐份写上传结果（03 第 4.9 节）。

2026-12-16：第 9 节第 5 项在 M9-01 核实：`pg_dump --exclude-table-data=sessions` 成立。

2026-12-16：M9-03 实现后补：第 2.1 节 `web` 容器的运行方式和 Compose 的两个网络；第 2.2 节目录加 `pnpm-workspace.yaml`、`scripts/`、`test/weblab/`；第 4.2 节写明 pnpm 怎么挡安装脚本，加「发布不满 7 天的版本不用」，类型生成时只读地挂 `openapi.yaml`；第 4.4 节加「`web` 容器连得到外面」；第 7 节写明拷进来的组件不用 Radix、lint 规则、`web-check` 的内容和新命令；第 9 节第 2、6 项已核，第 3 项部分成立，第 4 项核了 M9-03 用到的组件。

2026-12-16：负责人核了第 9 节第 1、7 项：`cc.localhost` 能直接打开；登录后浏览器仍提示保存令牌，按「提示时选不保存」处理。

2026-12-16：M9-04 实现后补（08 第 8.10 条，负责人定开发服务器放在默认网络）：第 2.2 节目录加 `dev/`、`web/dev.sh`；第 4.4 节加「开发服务器连得到外面」；第 7 节写明类型生成的选项、开发服务器转发的测试和 `make weblab` 新加的检查；第 8.1 节写明 `dev.sh` 怎么交令牌、只传哪几个请求头、按解码后的路径判断、会话的登录退出也不转发、开发模式没有响应头；第 8.2 节写明 `status` 的结构补进了 OpenAPI、固定数据按情形组织、Playwright 在浏览器这一层拦 `/api/`；第 9 节第 3 项补开发服务器那一半。

2026-12-17：M9-04 审查后补第 8.1 节「转发」：转发自己核 `Origin`、`Sec-Fetch-Site` 和 `Host`。原来只有 Vite 的主机名检查，它挡得住域名重绑定（对 `/api/` 也挡），但不核来源：你浏览器里别的网页向 `dev.localhost` 发请求，开发服务器照样加上会话令牌转发，`WRITES=1` 时能改动。

2026-12-17：M9-05 实现后补（不改设计）：第 5 节的「中文说明是前端的一张表」在 `web/admin/src/lib/labels.ts`，单元测试核对 `meta.json` 里每个阶段、条件、原因码、事件代码都有说明；组列表和 `/status` 的复合原因（`<条件>/<原因>`、`Delete/<原因>`、`Rejected:<错误码>`）按最后一段给说明。条件只在 `status.observedGeneration` 和条件自己的版本号都等于当前版本号时按现状上色，否则一律灰色。宿主机详情的「取硬件信息」只在点按钮时带 `?facts=1`，定时刷新不带。系统页上第二批接口才有的几项（每一份备份的记录、控制面带的 agent 版本、审计日志、别的会话）写明等 M9-09。各页的「能做什么」一栏都没做，从 M9-06 起逐档加。

2026-12-17：M9-06 实现后补：第 5 节「怎么跟到结果」的表，建模板（`POST /api/v1/templates`）原来哪一行都没写，归「新的状态」；动作的结束状态补上控制面标的 `Lost`。第一档按第 6 节一次点击：按钮按「会话只能看」「控制面只读」（立即备份除外）「这台宿主机停止写入」三种情况灰掉，原因写在按钮下面；被拒时照原样显示错误码、说明和 `details`，没收到回答时写明「不知道控制面做了没有」。有操作在跟时各页 3 秒刷新一次；等 agent 采纳新版本超过 10 分钟，仍标「等 agent 采纳」，刷新回到 10 秒一次。操作之后刷新所在的页，往前翻开了几页的事件和历史不跟着刷新。封存和解除封存不按「宿主机停止写入」灰掉（接口不拒）。开通时上一次没收到回答又改了表单，按新的一次开通处理，并写明上一次可能已经开了。导入代理的内容发出去就清空，不进任何缓存。

2026-12-17：加安装项（M10-07，08 第 5.16 条，03 第 4.10 节）：第 5 节导航加第八项、开通表单、组详情、安装项页、重装的确认框；第 6 节 `PATCH` 组的 `software` 归第一档，安装项的 `PUT`、`DELETE` 归第二档，改动接口多两条。还没实现，排在 M9-07 之后。

2026-12-17：M9-07 实现后补（不改设计）：第二档的确认框是同一个组件，名字要一字不差（区分大小写，不去空格），发出后框关上、输入清空，再做一次要重新输入；框开着时按钮变灰（只读、宿主机被阻断、会话失效），框也关上，以后要重新打开，填过的都清掉。看 root 密码只对 `read` 会话和开发环境置灰（开发服务器不转发它），只读和宿主机被阻断时不置灰（它是读接口）；显示 30 秒，可以提前点「隐藏」，离开页面也就没了；不放复制按钮，免得它在剪贴板里留得比页面上久，要用时手动选中。删除一组的保留期按小时填，空着用控制面的默认，填 0 立即删。批删除额度的有效期按分钟填（1 到 60）。接入点的设置按 JSON Merge Patch 只发改了的项；没有接入点时同一个框用来建，建好的返回直接显示，接着页面换成接入点本身，条件一栏照第 5 节第 2 条标「等 agent 采纳第 n 版」。另两种 `retry` 在组详情、宿主机详情（作用在 `HostConfig` 上）和接入点页各有一处。换代理默认取编号最小的空闲代理，也可以从空闲的里面挑一个。

2026-12-17：M9-08 实现后补（不改设计）：第三档都在宿主机详情的「改配置、防火墙、升级、重启」一节，确认框和第二档是同一个，要输入宿主机名。每个框先列出 09 第 5 节的检查：这台宿主机上没收敛的组（阶段在开通、更新、删除的路上，或版本号和采纳到的不同）、在建的模板、未决的防火墙事务和确认流程、在跑的升级或重装、最近一次成功的备份（超过一小时标出来，按状态栏那次取数的时间算）；重启的框加一条先通知租户。只列不挡：重启和升级软件包由 agent 自己拒收，别的各有接口的规则。改 `HostConfig` 是整份 `spec` 的 JSON 在框里改，发的是和打开时那份比出来的 JSON Merge Patch（列表整个替换，删掉的字段发 `null`），框里列出要改的字段，改到 `firewall` 时写明还要「应用防火墙」；带打开时的版本号（`If-Match`），412 时写明「别处先改过（现在是第 n 版）」，不重试，重新打开就载入最新的。应用防火墙跟到动作结束，再看确认流程和上一次事务的结果。升级软件包跑完显示要不要重启和 PVE 版本。升级 agent 从程序库里挑版本（默认控制面带的那个；`GET /api/v1/artifacts` 只在框开着时取），标出现在用的和在这台失败过的，失败过的要勾「再试一次」才发 `force`，选现在的版本不发。重装 agent 在宿主机停止写入时也能点（接口不拒，agent 坏了就是用它修），三个选项默认都不勾，勾了换新本地库时写明后果。

2026-12-17：M9-08 审查后改：还没有 `HostConfig` 的宿主机，编辑框里什么都不改也能发（`{}`，`If-Match: "0"`），就是下发初始值；改到 `ssh.exposure`、`identity.wanBridge` 也提醒要「应用防火墙」（防火墙规则由它们和 `firewall` 一起算出）。升级 agent 只在控制面带的版本比现在用的登记得晚时预选它，否则不预选，挑了登记得更早的版本写明「多半是降级」。重装 agent 发出后先显示「等重装开始」，看到在跑之后不在跑了才算结束。动手前的检查里，`Failed`、`Deleted` 的组和 `Failed` 的模板版本号对不上不算「没收敛」。

2026-12-17：M9-09 实现时补：组详情、宿主机详情各加一栏动作记录（`GET /api/v1/actions` 按对象或宿主机筛），代理池每一行可以展开状态历史，事件页加「已看」的筛选和一栏标的时间；总览的严重事件按第 5 节第 9 条改为没标已看的，链到事件页去标。第 6 节第二批的改动接口是两条，不是三条：改备注走现有的 `PATCH`。

2026-12-17：M10-07 实现后补：第 5 节「怎么跟到结果」的表里，改组的安装项按版本号跟；还没调度的组返回的版本号是 `null`，按「新的状态」显示。其余不改设计：安装项页的新建、修改、删除都是第二档的确认框，编辑框就在框里，修改时在框打开那一刻重新取脚本；编辑框当场标出 02 第 4.3 节的各条（非 ASCII 列出行、列和码位，看不见的字符写名字；还有超长、名字、核对命令只能一行、时限、说明的字节数），密钥写法只由 cc-control 查，界面不另抄一份。开通表单、组详情、重装的框用同一个选择组件：选了的排在前面、按次序，可以往前往后挪；写出合计的项数、脚本大小、时限，超过一份列表的上限（16 项、64 KiB、3600 秒）当场标出、不让发；选着的项已被删的标「已经没有这一项」，去掉才能发；安装项列表还没取到时不标。重装的框里列表没改就不带 `software`（沿用）。组详情的安装项一栏列出声明里各项的修订号、核对命令、时限、脚本的 SHA-256，安装项现在的修订号不同时标出；还没调度的组只有名字。被拒的回答里有 `details.reason`（如 `AgentTooOld`）时连同中文显示。

2026-12-17：M9-10（样式和组件，负责人定：尽可能用组件、少用原生，文字一眼看明白；方案 `proposals/web-admin-style.md`）：第 5 节导航改为侧边栏、状态栏改为页面顶上的一条，加第 13 条「一眼看明白」（中文在前、代码在后，第 5 条的内容不变）；第 6 节确认框是对话框；第 7 节组件用 shadcn/ui 的 Base UI 版本、不用 Radix，运行时依赖加 `@base-ui/react`，构建时加 `tw-animate-css`；第 9 节第 4 项核了弹层类组件，整页检查改为「没有样式标签、没有报错」；第 7 节写明页面上的控件都用拷进来的组件。

2026-12-18：更新过时的状态：文首的状态行改为 M9-01 到 M9-10、M10-07 都已实现，进度指向 10；第 4.3 节接口的 `no-store` 去掉「现在只有 credentials 有」（M9-01 起全部响应都带）；第 9 节开头写明第 4 项的弹层类组件在 M9-10 核过。另：第 9 节之外，06 M9 验收「审计」一行在真的审计日志里查出看 root 密码那一条不记 `actor`（05 第 2.5 节），2026-12-18 修了，设计不变。

2026-12-18：第 7 节 `make web-e2e` 进 `make ci`，加 `E2E=` 让两个检出能同时跑；第 8.2 节写明固定数据按内容分文件（原来全在 `scenarios.ts`，两个会话同时改界面时总撞在这一个文件上）。

2026-12-17：负责人定还没调度的组选的安装项被删了调度时跳过（03 第 3.2 节）：删除安装项的确认框写明「还没调度的组调度时跳过它，照常开通，记一条事件」；组详情里还没调度的组选的项已删除时标「调度时跳过它」；事件 `CP_TENANT_SOFTWARE_SKIPPED` 的中文名「调度时跳过了已删的安装项」；`SoftwareInvalid` 的中文改为「选的安装项超出上限」。

2026-12-18：开组时由平台生成租户的登录密钥（M10-10，08 第 5.18 条，方案 `docs/proposals/generated-access-key.md`）：第 4.1 节「密钥被显示出来」加登录私钥、复制按钮和剪贴板的风险；第 5 节组列表的开通结果加一句提示，组详情加接入的来源和四个按钮、草图、「新的状态」；第 6 节加三行，都在第二档（删掉存着的私钥取不回，按破坏性算；方案里原写第一档加输入编号，和分档的规则不合，改为第二档）；第 8.1 节写明登录私钥也在 `credentials` 下、不转发；第 8.2 节加四种情形。还没实现。

2026-12-18：全部改名为 claudam（08 第 3.5 条）：正文里的名字换新（地址 `claudam.localhost`、cookie `claudam_session`、令牌前缀 `cls_`、`CLAUDAM_` 开头的环境变量、`claudam-control`；变更记录不改）；第 3.2 节加一行：改名前签发的会话全部失效，切换后重新登录一次。

2026-12-18：控制面搬到宿主机并对公网（08 第 1.16 到 1.18、8.11 条）：第 2.1 节加宿主机上的结构、来源地址、宿主机上的 Caddy；第 3 节改为密码加一次性码登录，会话改短、cookie 不写 `Max-Age`，换管理令牌只作废只读会话；第 3.6 节限速改按来源加全局；加第 3.7 节重新验证；第 4.4 节残余风险换掉登录页读得到管理令牌那条，加钓鱼、手机丢失、全局限速三条；第 6 节写明要重新验证的接口；第 8.1 节只读会话改用 `session/read`，`WRITES=1` 改用密码登录，加搬家以后怎么连；第 10 节写上回答。

2026-12-18：实现 M12-03 时补：第 6 节加 M12 的四条只认管理令牌的接口（`session/read`、设密码和验证器的三条），放行表按它核对；`session/reauth` 和登录、退出一样不分档。第 3.5 节补一句：单调时钟先到期的会话随即在库里撤销。原来只是从内存里忘掉，下一次请求又按墙上时间重新起算，墙上时间往回拨过时这个会话会活回来（M9 起就有，补测试时发现）。

2026-12-18：M11-07，第 5 节宿主机详情加「把 PVE 上的对象迁到新名字」（只在旧家族的宿主机上显示），第 6 节加 `migrate-objects` 一行（第三档，要重新验证）。

2026-12-18：第 6 节加第三档的 `migrate-layout`（布局的迁移，M11-06，03 第 4.3 节）；第 5 节「在后台跑」一行加它和它的两个事件，宿主机详情里它和 `migrate-objects` 同在「名字的家族」一组。

2026-12-18：M12-06 写明第 2.1 节「宿主机上的 Caddy」的写法：`site.caddy` 的两段（`site`、`security`）和各入口文件自己的 `transport`（宿主机上是 HSTS，出错的回答也带）；域名取自 `control.env` 的 `CLAUDAM_PUBLIC_HOSTS`，和 claudam-control 同一个值；`CLAUDAM_ACME_CA` 只给 `test/weblab` 用。第 2.2 节目录加 `site.caddy`、`deploy/host/Caddyfile`；第 7 节写明 `make weblab` 加了宿主机上的 Caddy 和 Pebble，实验的名字和端口可以并行。第 2.1 节记下 `make weblab` 里实测的行为。

2026-12-18：M11-07 按嵌套 PVE 的演练改：`migrate-objects` 的后果里「接入点断几秒」改成「断一会儿」，到 agent 再应用一次 SDN、删掉留在内核里的 `ccplat` 为止（04 第 15.4.1 节）。

2026-12-19：备份上传的配置进界面（负责人定，方案 `proposals/backup-remote-ui.md`）：第 3.7 节重新验证的范围、第 5 节系统页、第 6 节的表（`PUT`、`DELETE`、新加的 `test` 归第二档）；第 6 节「不进界面的理由」去掉秘密访问密钥。

2026-12-20：第 5 节系统页的备份上传：地址可以是 `http://`，界面写明风险。
