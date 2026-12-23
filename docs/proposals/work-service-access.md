# 方案（已定）：经子域名和 Cloudflare 从外面用工作 VM 里的服务

2026-12-19 起草，2026-12-20 改写，2026-12-21 负责人选定做法、答完全部待定项，按答复改写成这一稿。

**状态：已定（2026-12-21）。** 结论写进 08 第 5.20 条和各设计文档；和设计文档不一致时以设计文档为准。代码 2026-12-22 写完（10 的 M13-03 到 M13-09），真机还没做。

负责人的决定，原话（域名换成占位符，真值只在本地的 `TODO-owner.md`）：

> 经过多次和深度思考，决定采用方案3的方式：宿主机上的 Caddy 按子域名反代，同时前面加Clouflare代理

> 1. 域名：claudam.example
> 2. 子域名采用<编号><端口>.<服务域名>的方式
>
> 11. 支持多种协议选择
> 12. 认证方式交给Service
> 13. 接口认证不在平台，交给Service
> 18. 说明中禁止用户跑隧道等，其他不做限制
>
> 其他按照推荐处理

同一天补的两件事，原话：

> 宿主机的80端口已经开放
> 域名暂时没有接入Cloudflare，后续会接入

第 2.2、12、14 节按它们改了：写代码不用等，真机的两轮等域名接入。

几种做法的比较在 `work-service-access-options.md`，这里是其中的方案 3。

**范围**：工作 VM 的入网流量，也就是从外面连到工作 VM 里的服务。管理端不变（第 11 节）。

---

## 0. 结论

每组可以开放工作 VM 里的几个端口。开放的每个端口对应一个固定的网址，编号的小写和端口直接连着写：

```
https://ab3xq93456.claudam.example   →   组 aB3xQ9 的工作 VM 的 3456 端口
        └─┬──┘└┬─┘
        编号  端口
```

- **前面是 Cloudflare。** 客户端连的是 Cloudflare 的边缘，证书是它免费给的通配证书；大流量在边缘挡掉。Cloudflare 再回源到宿主机。
- **路由在宿主机上。** 宿主机上已有的 Caddy（`claudam-web`）按名字问 claudam-control 上游是谁，再经这一组的网关接到工作 VM 的那个端口。
- **认证不在平台，全交给服务。** 平台不核令牌、不发 cookie、不改请求里的凭据。**开放一个端口，就是把它对整个互联网敞开**：谁知道网址谁就能连，挡人的只有服务自己的认证（第 7 节）。
- **协议可选。** 对外每个端口选「只收 HTTPS」或「HTTP 和 HTTPS 都收」；到 VM 的那一段选 `http`、`h2c`、`https`（第 2 节）。HTTP/2、HTTP/3、WebSocket、SSE、gRPC 都支持。
- **通用。** VM 里多一个服务，在组详情里多开一个端口就行，平台不用为某个服务写任何东西。
- **代价：**
  - 服务网址挂在管理界面的域名下：整个域名的 DNS 要搬到 Cloudflare；租户的页面和管理界面在浏览器看来是同一个站，名声也连在一起（第 4.3 节）。
  - 要收明文 `http://`，宿主机得多开一个 80 端口，这一段没有加密，也没有客户端证书可核（第 2.2 节）。
  - Cloudflare 能看到租户流量的明文（负责人已接受）；有 125 秒等响应头、100 MB 上传的限制（第 5.4 节）。
  - 网关出新模板，要开端口的组先重建一次网关。
  - claudam-control 进入每个请求的路径：它停了，服务网址都不通。

| # | 问的是 | 定的 | 来自 |
|---|---|---|---|
| Q1 | 用哪个域名 | 管理界面那个注册域名，不另注册。服务用它下面一级的子域名，域名本身（顶点）照旧只给管理界面 | 负责人 |
| Q2 | 名字的格式 | `<编号的小写><端口>.<域名>`，中间没有分隔符，只有一级 | 负责人 |
| Q3 | 源站证书 | Cloudflare 的源站 CA 签，15 年，私钥在负责人电脑上生成。**只写通配的那一个名字，不带域名本身**（第 5.2 节） | 推荐，因 Q1 收窄 |
| Q4 | 开放哪些端口 | 逐个开，缺省一个都不开，每组至多 8 个；1024 到 65535，不能是 1080、2222、5353、7890、7891 | 推荐 |
| Q5、Q6 | 平台的令牌和它的存法 | 作废：平台没有令牌 | 由 Q12、Q13 |
| Q7 | 和管理界面共用一个 Caddy，claudam-control 在请求路径上 | 接受。`claudam-web` 的内存上限从 128 MiB 提到 1 GiB | 推荐；内存上限原来是 256 MiB，沙箱核对后你改成 1 GiB（2026-12-22） |
| Q8 | 已经开好的组 | 先重建网关才能开端口，不自动重建 | 推荐 |
| Q9 | 任意 TCP | 不在这里。另提 SSH 跳板的方案（要改 08 第 5.11、5.13 条） | 推荐 |
| Q10 | 到 VM 的那一段说哪种协议 | 每个端口选：`http`（缺省）、`h2c`、`https` | 推荐 |
| Q11 | 客户端用哪种协议 | 每个端口选：只收 HTTPS（缺省，`http://` 跳转）、HTTP 和 HTTPS 都收 | 负责人 |
| Q12 | 每个端口的认证方式 | 没有这个选项：一律交给服务 | 负责人 |
| Q13 | 接口客户端怎么认证 | 平台不管，凭据原样到服务 | 负责人 |
| Q14 | 流量 | 用宿主机的公网带宽，不计不限；每组 256 个并发连接 | 推荐 |
| Q15 | Cloudflare 上的设置 | 按第 5.1 节 | 推荐，按 Q1、Q11 改了几项 |
| Q16 | Cloudflare 带来的限制 | 接受，告诉租户 | 推荐 |
| Q17 | 管理端 | 保持现状，直连，不经 Cloudflare 代理 | 推荐 |
| Q18 | 租户自己跑隧道 | 发给租户的说明里写明**禁止**；只写在说明里，平台不做技术上的拦截，别的不限制 | 负责人 |

---

## 1. 现在为什么连不到

| 层 | 现状 | 依据 |
|---|---|---|
| 服务自己 | Meridian 缺省只听 `127.0.0.1:3456` | 07 第 2.23 节 |
| 工作 VM 的入口 | 只有一条：接入点 → 网关的中转口 2222 → 工作 VM 的 22。宿主机在组的专用网上没有地址；网关只为 ping 转发，TCP、UDP 不转发 | 04 第 5.5、6.1 节 |
| 接入点 | 只给终端和文件传输，不许端口转发 | 04 第 14.8 节 |
| 宿主机的 443 | Caddy 只认管理界面的域名 | 01 第 11.2 节，`deploy/host/Caddyfile` |

## 2. 协议

一个请求分三段：客户端到 Cloudflare；Cloudflare 回源到宿主机；宿主机经网关到 VM 里的服务。每一段各说各的协议，中间的网关只转 TCP 字节，不看内容。

### 2.1 客户端到 Cloudflare（Q11）

开端口时选一种：

| 选项 | 收什么 | `http://` 来的请求 |
|---|---|---|
| 只收 HTTPS（缺省） | `https://`、`wss://` | 308 跳到 `https://`，不到服务 |
| HTTP 和 HTTPS 都收 | 上面的，加 `http://`、`ws://` | 原样转给服务 |

HTTPS 这一边，下面这些都不用选，客户端和 Cloudflare 自己协商：

| 协议 | 说法 |
|---|---|
| HTTP/1.1、HTTP/2 | |
| HTTP/3（QUIC） | 在 Cloudflare 上打开。UDP 只到边缘，宿主机不开 UDP |
| WebSocket | 长时间没有数据的连接会被断，Cloudflare 维护时也会断，客户端要会重连（C3） |
| SSE、流式响应 | Cloudflare 不缓冲；会改写或压缩内容的功能不能把它攒起来（C3） |
| gRPC | 只能走 HTTPS。在 Cloudflare 上打开 gRPC，这个端口到 VM 的一段选 `h2c` 或 `https`（C4） |

**明文意味着什么。** `http://` 的请求从客户端到 Cloudflare、从 Cloudflare 到宿主机都不加密，路上的人看得到、改得了，包括请求里的密钥。只该用在客户端实在不支持 HTTPS 的情况，界面上选它时把这句话写出来。

跳转也救不了已经发出去的东西：客户端写错成 `http://` 时，第一个请求里的密钥已经以明文发出去了。发给租户的说明里写：网址一律写 `https://`。

### 2.2 Cloudflare 回源到宿主机

Cloudflare 在「完全（严格）」模式下，按客户端用的协议回源：`https://` 来的走 443，`http://` 来的走 80，明文（官方文档，2026-12-21）。只用加密回源的模式（「严格（仅限 SSL 源拉取）」）是企业版才有。所以**要收明文，宿主机必须开 80**，没有别的办法。

| | 443 | 80 |
|---|---|---|
| 现在 | 已经开着 | `pve01` 上已经放行（负责人 2026-12-21 说的），经平台的附加规则（2026-12-22，07 第 1 节），没有程序在听 |
| 加密 | TLS，Cloudflare 核源站证书（第 5.2 节） | 没有 |
| 怎么确认是 Cloudflare 来的 | 核它出示的客户端证书（第 5.3 节） | 只能看来源地址在不在 Cloudflare 公布的地址段里 |
| 收哪些名字 | 服务的名字；域名本身归管理界面 | 只收服务的名字。别的（包括域名本身、IP）直接断开，不回任何东西 |
| HTTP 版本 | HTTP/1.1；打开「HTTP/2 回源」后用 HTTP/2（gRPC 要它） | HTTP/1.1 |

分两步上：

1. **先只用 443。** Cloudflare 上开着「始终使用 HTTPS」，`http://` 在边缘就跳转，到不了宿主机。这时先不给任何端口选「HTTP 和 HTTPS 都收」。
2. **再收明文。** 先确认 80 是经平台放行的：`HostConfig` 的 `firewall.extraRules` 里有 `vmbr0` 进来的 tcp 80，防火墙是 `Confirmed`。不是的话，经防火墙事务加上这一条（和开 443 同一个做法，09 第 13.5 节），由负责人发起。然后关掉 Cloudflare 上的「始终使用 HTTPS」。从这时起，跳不跳转由宿主机按每个端口的选择决定。

控制面只看 `firewall.extraRules` 和防火墙状态来决定「都收」能不能选，不去试连；没放行时接口回 409。所以在 PVE 网页里手加的 80 平台不认，还会让防火墙状态变成 `Drifted`，新组放不进这台宿主机（09 第 15.5 节有对照表）。

顺序不能反：80 没放行就关「始终使用 HTTPS」，`http://` 会得到 Cloudflare 的 52x 错误。

80 已经放行，意味着装好服务站点的那一刻，80 上的 Caddy 就从外面连得到，不用等第 2 步。「只收 Cloudflare 地址段来的、服务的名字，别的直接断开」这条在沙箱里核过才能上真机。

### 2.3 宿主机到 VM 里的服务（Q10）

Caddy 猜不出 VM 里的服务说哪种协议，开端口时选一种：

| 上游协议 | 用在 | Caddy 怎么连 |
|---|---|---|
| `http`（缺省） | 大多数服务：Meridian、网页、接口；WebSocket 照常升级 | HTTP/1.1 明文 |
| `h2c` | 只说 HTTP/2 明文的服务，主要是 gRPC | HTTP/2 明文。同一个端口上又有 WebSocket 时行不行，V10 核 |
| `https` | 服务自己带证书（多半是自签的） | TLS，不核这张证书；HTTP/1.1 还是 HTTP/2 由握手协商 |

`https` 为什么不核证书：VM 里的证书平台没法事先知道；这一段走在宿主机和这一组的网关之间，是平台自己的网络。

两边的选择互不相干：对外收 HTTPS、里面是 `http`，是最常见的组合。

### 2.4 网关这一段

sing-box 的 direct 入站只转 TCP，不解析内容，上面这些协议都过得去。

### 2.5 API 服务

REST、JSON-RPC、GraphQL、OpenAI 或 Anthropic 兼容的接口、gRPC、WebSocket 接口、SSE 流，都走同一条路。

| 场景 | 说法 |
|---|---|
| 密钥、签名、cookie、跨域 | 平台不看不改，原样到服务。服务要什么，客户端就带什么；预检请求（`OPTIONS`）也原样转 |
| 分清是平台拒的还是服务拒的 | 平台自己回的错误带 `X-Claudam-Error` 头（第 7.2 节） |
| 服务要知道调用方的 IP | 服务看到的来源是网关（`10.210.0.1`）。调用方的地址在 `X-Forwarded-For` 里，由 Caddy 按 Cloudflare 给的 `CF-Connecting-IP` 写，客户端自己带来的不算 |
| 服务要知道客户端用的是 http 还是 https | `X-Forwarded-Proto` |
| 服务核 `Host`（比如开发服务器的允许列表） | 收到的 `Host` 是网址里的名字，要加进服务的允许列表 |
| 很久才回的调用 | Cloudflare 等响应头最多 125 秒，超过回 524。用流式 |
| 大的请求体 | Cloudflare 免费套餐最大 100 MB；平台自己不限 |

### 2.6 不支持的

- **不带名字的协议**：SSH、数据库、Redis、直连 TCP 的 MQTT、自定义的二进制协议。所有名字都指向同一个地址，这些协议的包里没有名字，分不出是哪一组；Cloudflare 的免费代理也只转 HTTP。走 WebSocket 的 MQTT 可以。给租户自己用的，另提 SSH 跳板（Q9）。
- **从外面进来的 UDP**：负责人定这一期不做（2026-12-20）。VM 往外发的 UDP 照旧经这一组的代理。
- **服务自己要客户端证书（mTLS）**：TLS 在 Cloudflare 上终结，客户端的证书到不了服务。

## 3. 链路

```
客户端 ──https:// 或 http://──> Cloudflare 边缘（*.claudam.example 的通配证书）
  │
  └ 回源 ──> 宿主机公网地址:443（TLS，出示客户端证书）
       │     宿主机公网地址:80 （明文，第二步才开）
       │
       ├ claudam-web（Caddy）：443 核客户端证书，80 核来源地址
       │   └ 问 claudam-control（127.0.0.1:7080，内部接口）：这个名字、http 还是 https
       │        ├ 开着：200，带上游 10.200.1.17:3456 和上游协议
       │        ├ 只收 HTTPS 而来的是 http：308 跳转
       │        └ 没有这个名字：404
       │
       └ Caddy 反代到 10.200.1.17:3456（从宿主机的 gwout 地址 10.200.1.1 发出）
            │
            └ 本组网关：PVE 防火墙、nftables 只收宿主机 gwout 地址来的、开放列表里的端口
                 └ sing-box 的 direct 入站：改写到 10.210.0.2:3456，走 to-work
                      └ 工作 VM：服务听 0.0.0.0:3456（或 10.210.0.2:3456），自己认证
```

| 段 | 谁管 | 新的还是已有的 |
|---|---|---|
| DNS：整个域名在 Cloudflare 上。域名本身一条 A 记录，不开代理；`*` 一条 A 记录，开代理 | 负责人，设一次 | 搬家；开组、删组、开端口都不用改 DNS |
| 边缘的证书、HTTP/3、挡流量 | Cloudflare | 新的（第 5 节） |
| 源站证书、按名字分流 | `claudam-web` 和 claudam-control | 新加一个站点 |
| 宿主机到网关 | 宿主机自己的路由（`gwout` 上宿主机是 `.1`） | 已有的网络，网关新加入方向规则 |
| 网关到工作 VM | sing-box 的 direct 入站加改写，和中转口 2222 同一个写法 | 照已有写法多几个入站 |

各段的取舍：

- **Cloudflare 只做边缘，不做路由。** 平台不调 Cloudflare 的接口，宿主机上没有 Cloudflare 的凭据。
- **不经接入点。** 接入点只连得到各网关的 2222，按 08 第 5.11 到 5.14 条它只管 SSH，这里不动它。
- **网关上不加新程序。** 开放的端口照中转口的样子各加一个入站，网关上听的端口号就是 VM 上的端口号，不用另做映射。
- **Caddy 的配置不随组变。** 上游从 claudam-control 的回答里取，开端口、关端口、开组、删组都不用改 Caddy、不用重启。`claudam-web` 照旧关着管理接口（`admin off`）。

## 4. 名字和域名

### 4.1 名字（Q2）

`<编号的小写><端口>.<域名>`，例如组 `aB3xQ9` 的 3456 端口是 `ab3xq93456.claudam.example`。

| 要点 | 说法 |
|---|---|
| 怎么拆 | 编号固定 6 个字符，所以前 6 个字符是编号，其余是端口，不会有歧义。格式：`^([2-9a-np-z]{6})([1-9][0-9]{3,4})$`，再核端口在 1024 到 65535 之间（编号的字母表没有 `0 O o 1 l I`，08 第 3.1 条；小写之后剩下 2 到 9 和除 `o` 以外的字母） |
| 大小写 | DNS 不区分大小写，所以用小写。编号查重时不分大小写，小写之后仍然一一对应 |
| 复用 | 编号发出去的永不复用（08 第 3.2 条），组删了以后旧网址不会落到新组头上 |
| 只有一级 | Cloudflare 免费的通配证书只盖域名本身和它下面一级的名字 |
| 和别的子域名撞 | 不会：`www`、`mail` 这样的名字不符合上面的格式，一律 404。哪个名字以后要另作他用，在 Cloudflare 上给它单独写一条记录，就不走通配的那一条 |
| 好不好认 | 编号末尾常常是数字，肉眼看不出从哪断开（`ab3xq9` 加 `3456`）。所以界面上网址旁边总是把编号和端口分开写，带复制按钮 |

编号不是秘密，它出现在 SSH 的用户名、发给租户的内容里；端口也猜得出来。**网址不能当密码用**，挡人的只有服务自己的认证。

### 4.2 域名（Q1）

用管理界面的那个注册域名。文档里写作 `claudam.example`，真值只在本地。

- **域名本身（顶点）照旧归管理界面**，直连，证书照旧由 Caddy 自己申请。08 第 8.11 条的「主域名归界面独占」改成只指这一个名字；HSTS 照旧不带 `includeSubDomains`（带了，明文的 `http://` 就用不了）。
- **两个变量分开。** 服务用 `CLAUDAM_SERVICE_DOMAIN`，界面用 `CLAUDAM_PUBLIC_HOSTS`，现在取值相同。以后要把服务挪到另一个域名，只改前一个。
- **整个域名的 DNS 搬到 Cloudflare。** 免费套餐要求把名称服务器改到 Cloudflare。步骤在第 5.5 节。

### 4.3 和管理界面同一个域名的后果

浏览器把同一个注册域名下的名字当作「同站」。租户的页面在 `ab3xq93456.claudam.example`，管理界面在 `claudam.example`。逐条看过：

| 担心的事 | 现状挡不挡得住 | 说法 |
|---|---|---|
| 租户的页面读、改管理界面的会话 cookie | 挡得住 | 会话 cookie 是 `__Host-` 开头的，浏览器不让别的名字写它；没有 `Domain`，子域名读不到 |
| 租户的页面冒用你的登录去调管理接口 | 挡得住 | claudam-control 只认 `Authorization` 头，不看 cookie（11 第 3.3 节），别的页面写不出这个头 |
| 租户的页面嵌入、操纵管理界面 | 挡得住 | 管理界面不许被嵌入，也不和打开它的窗口共用上下文（`frame-ancestors 'none'`、`Cross-Origin-Opener-Policy`） |
| 租户做一个和管理界面一模一样的登录页骗密码 | **挡不住，要靠习惯** | 网址只差前面一段，密码管理器缺省按注册域名匹配，会在租户的页面上提示填管理密码。做法：密码管理器里把这一条改成「主机名完全一致」；管理界面只从书签打开；一次性码保持开着 |
| 租户的内容被举报，域名进了浏览器的黑名单 | **挡不住** | 封的可能是整个注册域名，管理界面跟着打不开。应急入口照旧（SSH 转发，09 第 13.3 节） |
| 租户的页面清掉你的登录，或者塞很多大 cookie 让界面打不开 | **挡不住，只是麻烦** | 重新登录、清一次 cookie 就好 |
| 浏览器把同站的页面放进同一个进程 | 部分 | 用单独的浏览器用户打开管理界面，不在里面打开租户的网址 |
| 谁控制了 Cloudflare 账号 | **新的风险** | 能改管理界面的 DNS，把它指到别处，也能借此申请到真的证书。账号必须开二次验证、只有负责人一个人；登录邮箱同样要保护好 |
| 租户之间 | 平台不管 | 一组的页面能给父域写 cookie，别的组的服务会收到。服务自己的登录 cookie 用 `__Host-` 开头就不受影响，写进发给租户的说明 |

以后如果要减掉「挡不住」的那几条，办法是把服务挪到另一个域名：改 `CLAUDAM_SERVICE_DOMAIN`、换一张源站证书，网址跟着变。不把这个域名报进公共后缀名单（Public Suffix List）：管理界面就在顶点上，报进去会影响它自己。

## 5. Cloudflare

### 5.1 Cloudflare 上的设置（Q15）

负责人在 Cloudflare 的网页上设一次。平台不调它的接口。

| 设置 | 取值 | 为什么 |
|---|---|---|
| 套餐 | 免费 | 下面的都够用（C1 到 C12 核） |
| DNS：域名本身 | A 记录指向宿主机公网地址，**不开代理**（仅 DNS） | 管理界面直连（第 11 节）。开了代理，它的证书就续不了，管理界面的内容也会经过 Cloudflare |
| DNS：`*` | A 记录指向宿主机公网地址，**开代理** | 服务网址。别的名字有单独的记录时，以单独的为准 |
| 边缘证书 | Cloudflare 自带的通配证书 | 名字只有一级；公开的证书日志里只出现通配的那一个名字，看不出有哪些组 |
| SSL/TLS 模式 | 完全（严格） | 回源走 443 时核源站证书。不用「自动」，免得被改成别的 |
| 最低 TLS 版本 | 1.2 | 和管理界面一致 |
| 始终使用 HTTPS | 先开，收明文那一步关 | 第 2.2 节 |
| HSTS | 不在 Cloudflare 上开 | 开了，浏览器就不再用 `http://` |
| HTTP/3、WebSocket、gRPC、HTTP/2 回源 | 开 | 第 2.1、2.2 节 |
| 认证源站拉取 | 开，用我们自己签的客户端证书，不用 Cloudflare 全体共用的那一张 | 第 5.3 节 |
| 缓存 | 一条缓存规则：整个域名一律不缓存 | **最要紧的一条。** Cloudflare 缺省按扩展名缓存 `.js`、`.png` 一类的响应；服务认证之后才给的文件被缓存住，没登录的人也拿得到。源站另外在每个响应上加 `Cloudflare-CDN-Cache-Control: no-store` 兜底（第 8.1 节） |
| 防机器人（Bot Fight Mode）、浏览器完整性检查、挑战页 | 关 | 接口客户端过不了挑战 |
| 会改写内容的功能（Rocket Loader、电子邮件地址混淆等） | 关 | 不改租户的响应，不把流式响应攒起来 |
| 账号 | 开二次验证；只有负责人一个人能登 | 第 4.3 节 |

### 5.2 源站证书（Q3）

Cloudflare 回源到 443 时核宿主机的证书。这张证书只要 Cloudflare 认，不用浏览器认，所以用 Cloudflare 的源站 CA 签：

| 项 | 做法 |
|---|---|
| 名字 | **只有 `*.claudam.example` 一个。** Cloudflare 的表单缺省还填着域名本身，要删掉。带上它，Caddy 会认为域名本身已经有证书，不再替管理界面申请，浏览器打开管理界面就会报证书错误。能不能只填通配的，C10 核；不能的话，Caddy 那边要写成照样替管理界面申请（V1 一并核） |
| 有效期 | 15 年（Cloudflare 允许的最长） |
| 私钥 | 部署器在负责人电脑上生成，只把签名请求贴到 Cloudflare 的网页上，私钥不经过 Cloudflare。存在电脑的密钥目录和宿主机上，不进仓库、日志（CLAUDE.md 硬性规则 6） |
| 为什么不用 Let's Encrypt | 通配证书只能用 DNS-01，要把 Cloudflare 的接口令牌放到宿主机上。源站证书不用续期，什么都不用放 |

这张证书泄露了，别人也只能冒充源站骗 Cloudflare，前提还得截得到 Cloudflare 到宿主机的流量；浏览器不认它。

### 5.3 只让 Cloudflare 连源站

宿主机的公网地址本来就是公开的，谁都能绕过 Cloudflare 直接连 443、在握手里写服务的名字。

- **443：认证源站拉取。** Cloudflare 回源时出示一张客户端证书，Caddy 的服务站点只收这张证书的 CA 签的，别的在握手时就断。用我们自己签的：部署器在负责人电脑上生成一个只做这件事的 CA，签一张客户端证书，由负责人在 Cloudflare 的网页上传，作为区域级的证书（免费套餐能不能用这一种，C9 核）；CA 的证书装到宿主机上，CA 的私钥签完就删。
- **只管服务站点。** 管理界面那个站点不要客户端证书，照旧。
- **80：来源地址。** 明文没有握手，只能看来源在不在 Cloudflare 公布的地址段里，不在的直接断开。地址段写在发布包的一个文件里，变了就随版本更新（很少变）。这一层比客户端证书弱：Cloudflare 的别的客户也从这些地址段出来。因为名字不对的一律断开，而别的客户的区域带来的是它自己的名字，绕不进来。
- **为什么要它。** 一是绕过 Cloudflare 就绕过了它挡流量的那一层；二是调用方的地址取自 `CF-Connecting-IP`，只有确定是 Cloudflare 来的，这个头才可信。
- **不在宿主机防火墙上按地址段放行。** 改防火墙要走事务，地址段变了就要跟着改；443 上还有管理界面。

### 5.4 Cloudflare 带来的限制（Q16）

| 限制 | 影响 | 怎么办 |
|---|---|---|
| 等响应头最多 125 秒，超过回 524 | 不流式、很久才回的接口调用 | 用流式。Claude Code 本来就流式 |
| 往源站写请求 30 秒没进展就断 | 慢速的大上传 | 少见；分块传 |
| 上传最大 100 MB（免费套餐） | 大文件上传 | 分块传，或者不经服务网址 |
| 长时间没有数据的 WebSocket 会被断；Cloudflare 维护时连接也会断 | 长连接 | 发心跳；客户端要会重连 |
| 流量在 Cloudflare 上解密 | 服务的密钥、租户的内容（比如经 Meridian 的对话）以明文经过 Cloudflare | 负责人已接受；发给租户的说明里写明 |
| Cloudflare 故障，或者停了这个区域的代理 | 所有服务网址一起不通。管理界面不经代理，但它的 DNS 也在 Cloudflare 上：DNS 也停时用应急入口（09 第 13.3 节） | — |
| 条款 | 大量视频、大文件的分发，Cloudflare 的条款另有说法 | 用到时再看 |

### 5.5 把 DNS 搬到 Cloudflare

负责人做，每一步写进本地的 `TODO-owner.md`。

1. 注册商那边开着 DNSSEC 的话先关掉，等它过期。不关就换名称服务器，整个域名会解析失败。
2. 在 Cloudflare 上加这个域名，选免费套餐。它会导入现有的记录。
3. **换名称服务器之前逐条核对导入的记录**：域名本身的 A 记录是「仅 DNS」。这一条最容易错，Cloudflare 导入时缺省开代理。
4. 先把第 5.1 节的设置做好，`*` 的记录**先不加**：这时服务站点还没装，加了也只有错误页。
5. 在注册商那边把名称服务器换成 Cloudflare 给的两个。最长要一天生效。生效期间两边的记录相同，管理界面不会断。
6. 从外面核：域名本身解析到宿主机的公网地址，管理界面照常登录，证书还是 Let's Encrypt 签的。
7. 服务站点装好之后再加 `*` 的记录。

管理界面的证书照旧由 Caddy 用 TLS-ALPN-01 申请，不受影响。以后要是给域名加 CAA 记录，要同时放行 `letsencrypt.org` 和 Cloudflare 用的几家 CA。

## 6. 开放哪些端口（Q4）

- 每组一个开放列表，缺省是空的，至多 8 个。每一项：

  | 字段 | 取值 | 缺省 |
  |---|---|---|
  | `port` | 1024 到 65535，不能是 1080、2222、5353、7890、7891 | — |
  | `protocol` | 到 VM 的一段：`http`、`h2c`、`https`（第 2.3 节） | `http` |
  | `plainHttp` | 对外是否也收明文 `http://`（第 2.1 节） | `false` |
  | `note` | 一句备注，如「meridian」 | 空 |

- 不能用的那几个端口是网关自己在用的，留着不给。
- 加、删端口要改网关：配置几秒就换好。开第一个端口、关任何一个端口时，这一组已有的 TCP 连接断一次；已经开着端口时再加，不断。之后代理要重新自检，所以这一组会显示一两分钟 `Updating`。只改 `protocol`、`plainHttp`、`note` 只动控制面，马上生效。
- 平台不知道 VM 里哪个端口有服务，开放的端口上没服务时，访问得到 502。
- 只有交付过（第一次 `Ready`）、没在删除的组能开。组一进入删除，网址就回 404。

为什么不是「全部端口都能连」：平台这一层没有认证，VM 里常有只想自己用、没加认证的调试服务。逐个开放是平台唯一的一道关。

## 7. 认证交给服务（Q12、Q13）

### 7.1 平台做什么、不做什么

| 平台做 | 平台不做 |
|---|---|
| 只有开放列表里的端口能连 | 不核任何凭据，不发令牌、cookie，不弹登录框 |
| 组删了、端口关了，网址立即失效 | 不看、不删、不改 `Authorization`、`Cookie`、`X-Api-Key` 等任何凭据 |
| 告诉服务调用方的地址（`X-Forwarded-For`） | 不按地址限制，不限制试错次数；服务要防撞库得自己做 |
| 界面上、发给租户的说明里写明「这个网址对整个互联网开放」 | 不检查服务有没有认证 |

**后果要说清楚。** 有人会扫。服务自己没有认证，就等于谁都能用：

- **Meridian 缺省没有认证。** 不设 `MERIDIAN_API_KEY` 就把 3456 开出去，任何找到网址的人都能用租户登录的 Claude 订阅。它有自带的密钥（07 第 2.23 节），必须设。
- 开发服务器、数据库的网页控制台、Jupyter 一类，缺省多半没有认证或者只有弱密码，拿到就等于拿到 VM。

开端口的确认框里写这句话，要勾一下「这个服务自己有认证，或者就是要公开」。平台不核，勾选只为提醒，不存。

### 7.2 平台自己回的错误

调用方要分得清是平台回的还是服务回的。平台自己回的一律带 `X-Claudam-Error` 头，正文是一小段 JSON：`{"error":{"type":"claudam","code":"<代码>","message":"<一句话>"}}`。服务回的原样转；服务自己写的 `X-Claudam-` 开头的头会被去掉，冒充不了。

| 情况 | 状态码 | 代码 |
|---|---|---|
| 名字不合格式；没有这一组；端口没开；组在删除 | 404 | `not_found` |
| 连不上 VM 里的服务（VM 关着、服务没起、只听了 `127.0.0.1`、网关在重建、这一组的连接数或新建速率到了上限） | 502 | `upstream_unreachable` |
| claudam-control 没有回答，或者回了 5xx（包括刚启动还没读好的 503） | 502 | `route_unavailable` |

404 的四种情况回得一模一样，免得被人用来探哪些组存在。`message` 里不出现上游地址。只收 HTTPS 的端口收到 `http://`，回的是 308 和 `Location`，不算错误。Cloudflare 自己的错误（524、52x）不带这个头。

## 8. 各部分的改动

### 8.1 宿主机：`claudam-web`

服务站点放在发布包里单独的一个文件 `host/services.caddy`。主 `Caddyfile` 加一行 `import /etc/claudam-web/*.caddy`（另加一段日志过滤，见下）；功能打开时部署器在那里放一个一行的文件，指向 `services.caddy`。没打开时什么都没匹配到，Caddy 照常启动。不直接写在主文件里：变量没设时站点名会变成 `*.`，Caddy 起不来，管理界面跟着打不开。

写法在沙箱里核过（2026-12-22，07 第 2.35 节；原文 `docs/reference/service-lab/conf/services.caddy`）：

```
# Connections to one gateway port (V8). Idle ones count against the group's
# 256 on the gateway, so at most half are kept, and for less than the 5 s
# after which a Node.js service closes them itself.
(service_pool) {
	keepalive 4s
	keepalive_idle_conns_per_host 128
}

(service_upstream) {
	flush_interval -1
	header_up X-Forwarded-For {http.request.header.CF-Connecting-IP}
	header_up -X-Claudam-*
	header_down -X-Claudam-*
}

(service) {
	# Caddy 2.11 gives every read and write 60 s by default. On HTTP/1.1 the
	# write deadline of the last event also hits the end of the stream when
	# that comes later (V12), unless this handler re-arms it on return. The
	# read one would cut a gRPC stream whose caller stays silent.
	timeouts {
		write_timeout 1m
		read_timeout 24h
	}
	header >Cloudflare-CDN-Cache-Control no-store
	route {
		request_header -X-Claudam-*
		forward_auth 127.0.0.1:7080 {
			uri /internal/service-route
			header_up -*
			header_up Host 127.0.0.1:7080
			header_up X-Claudam-Service-Host {host}
			header_up X-Claudam-Service-Scheme {scheme}
			copy_headers X-Claudam-Upstream X-Claudam-Proto
			# claudam-control still loading (503) or failing: its answer
			# does not go to the caller.
			@failed status 5xx
			handle_response @failed {
				error 502
			}
		}
		# A WebSocket upgrade is an HTTP/1.1 request; Go's HTTP/2 client
		# refuses it, so on an h2c port it goes to the last reverse_proxy.
		@h2c {
			header X-Claudam-Proto h2c
			not header Upgrade websocket
		}
		reverse_proxy @h2c {http.request.header.X-Claudam-Upstream} {
			transport http {
				versions h2c
				import service_pool
			}
			import service_upstream
		}
		@tls header X-Claudam-Proto https
		reverse_proxy @tls {http.request.header.X-Claudam-Upstream} {
			transport http {
				tls
				tls_insecure_skip_verify
				import service_pool
			}
			# For a TLS upstream Caddy 2.11 sends the upstream's own
			# address as Host unless told otherwise.
			header_up Host {hostport}
			import service_upstream
		}
		reverse_proxy {http.request.header.X-Claudam-Upstream} {
			transport http {
				import service_pool
			}
			import service_upstream
		}
	}
	handle_errors 502 503 504 {
		header Cloudflare-CDN-Cache-Control no-store
		header Content-Type application/json
		# Set once claudam-control has answered.
		@routed header X-Claudam-Upstream *
		handle @routed {
			header X-Claudam-Error upstream_unreachable
			respond `{"error":{"type":"claudam","code":"upstream_unreachable","message":"The service did not answer."}}` 502
		}
		handle {
			header X-Claudam-Error route_unavailable
			respond `{"error":{"type":"claudam","code":"route_unavailable","message":"The platform cannot route this request right now."}}` 502
		}
	}
	handle_errors {
		respond "" {err.status_code}
	}
}

*.{$CLAUDAM_SERVICE_DOMAIN} {
	tls /etc/claudam-web/service-origin.crt /etc/claudam-web/service-origin.key {
		protocols tls1.2 tls1.3
		client_auth {
			mode require_and_verify
			trust_pool file /etc/claudam-web/service-origin-pull-ca.crt
		}
	}
	import service
}

http://*.{$CLAUDAM_SERVICE_DOMAIN} {
	import cloudflare_only
	import service
}

http:// {
	abort
}
```

`cloudflare_only` 在另一个文件里，要写成 `handle`：

```
(cloudflare_only) {
	@outside not remote_ip <Cloudflare 的地址段>
	handle @outside {
		abort
	}
}
```

上一稿写的是光一句 `abort`。Caddy 把 `abort` 排在 `route` 后面，地址段以外的来源照样进得来（沙箱里进来了）。

主 `Caddyfile` 的全局块里另加一段日志过滤，对两个站点都起作用：

```
	log default {
		format filter {
			wrap json
			request>headers delete
			request>uri delete
		}
	}
```

不记访问日志还不够：响应转到一半上游断了时，Caddy 自己记一条警告，里面有请求的全部头和网址，只遮 `Authorization`、`Cookie`，`X-Api-Key` 和查询串里的密钥是明文。

| 项 | 内容 |
|---|---|
| 新变量 | `control.env` 的 `CLAUDAM_SERVICE_DOMAIN`，Caddy 和 claudam-control 都读它。没设，功能整个关着 |
| 新文件 | `/etc/claudam-web/`（0750，root:claudam-web）：`services.caddy`（一行）、`service-origin.crt`、`service-origin.key`（0640）、`service-origin-pull-ca.crt`。由部署器装。不放在 `/etc/claudam` 下：`claudam-web` 单元看不见那里，保持不变 |
| Cloudflare 的地址段 | 发布包里的 `host/cloudflare-ips.caddy`，定义上面的 `cloudflare_only`（来源不在地址段里就 `abort`）。`make check-public` 会把公网地址拦下来，要给这一个文件开例外 |
| 头 | 不加 HSTS 和管理界面的那套安全头：租户的服务要不要是它自己的事 |
| 日志 | 不记访问日志。请求里有租户的凭据，平台也不归它排查。Caddy 自己的警告里去掉请求的头和网址（上面的日志过滤） |
| 到网关的连接 | 每个网关端口最多留 128 个空闲连接、留 4 秒。空闲的也算在这一组的 256 个里：留多了，刚忙过一个端口，另一个端口就连不上；留少了，忙的时候不停新建，会超过网关的新建速率 |
| `https` 的上游 | 要显式写 `Host`：Caddy 2.11 对 TLS 的上游缺省把 `Host` 换成网关的地址 |
| `h2c` 端口上的 WebSocket | 改走 HTTP/1.1：升级请求走不了 HTTP/2 的上游连接 |
| 超时、大小 | 不限请求体（限制在 Cloudflare，第 5.4 节）。Caddy 2.11 缺省给每次读、写各 60 秒，不改的话安静久了的流会断，所以服务站点单独设 `timeouts`：写照旧 1 分钟（只掐不收数据的客户端），读 24 小时。管理界面那个站点不动 |
| 和管理界面共用的 | `strict_sni_host on`、`protocols h1 h2`、`admin off` 都不变；管理界面那个站点一个字不改 |
| 内存 | `MemoryMax` 从 128M 提到 1G（Q7）。八组都开到上限是 2048 条同时开着的流，约 400 MiB；沙箱里 1G 之内开着 4800 条时最高用到 772 MiB。原定的 256M，2400 条时 Caddy 被内核杀掉，管理界面一起断（07 第 2.35 节） |
| `/internal/*` | 从公网到不了：管理界面的站点只转 `/api/*`；服务站点问 claudam-control 时路径是写死的。claudam-control 另外只在 `Host` 是本机名字时才认 `/internal/*` |

### 8.2 控制面

| 项 | 内容 |
|---|---|
| 内部接口 | `GET /internal/service-route`。入：`X-Claudam-Service-Host`、`X-Claudam-Service-Scheme`。出：200 带 `X-Claudam-Upstream`、`X-Claudam-Proto`；308 带 `Location`；404 带第 7.2 节的正文。查内存里的表，不查库。不要认证，只认本机名字，不进 OpenAPI 的对外部分 |
| 跳转的目标 | 按解析出来的编号和端口重新拼，不照抄请求里的 `Host`；路径和查询原样带上（Caddy 用 `X-Forwarded-Uri` 告诉它，V1 核） |
| 对外接口 | `PUT /api/v1/tenants/{id}/services`：`{"ports":[{"port":3456,"protocol":"http","plainHttp":false,"note":"meridian"}]}`，整表替换，第二档。`GET /api/v1/tenants/{id}` 加 `services`：每个端口的网址、各字段、在网关上生效没有，现在能不能新开、为什么不能，能不能选收明文（03 第 4.6 节） |
| 不能开时回什么 | 功能没打开、网关的模板太旧、agent 的结构修订号不够、宿主机的 80 没放行而 `plainHttp` 是真：都是 409，各有各的代码（02 第 7.4 节），界面据此提示下一步。**关端口不受这些限制** |
| 表 | `tenants` 加一列 `service_ports`（jsonb） |
| 声明 | `Tenant` 加 `gateway.services.ports`（可变，整数列表，排好序）。只有端口：协议只有 Caddy 用。列表是空的时整个字段不出现，不参与输入摘要，已有的组摘要不变 |
| Cloudflare | 不调它的接口，不存它的凭据 |

### 8.3 agent 和网关

| 项 | 内容 |
|---|---|
| 步骤的输入 | `gateway.services.ports` 进 `GatewayFirewalled`、`GatewayConfigured` 的输入 |
| 网关的 VM 防火墙 | 列表不空时加一条：入，`ACCEPT`，`iface=net0`，TCP，`source=10.200.<机器号>.1`，`dport=<逗号分隔的端口>`，备注 `claudam:svc` |
| `claudam-gw apply` 的输入 | 加 `"services": {"allowFrom": "10.200.1.1", "ports": [3456]}`，目标固定是 `inner.workAddress`，端口不改 |
| sing-box | 列表不空时多一个 redirect 入站 `svc-in`，只听出口地址的 7892；路由规则里把目标地址改写成 `10.210.0.2`（端口不动）、走 `to-work`，排在私网拒绝之前。上一稿是每个端口一个 direct 入站：端口号在 32768 以上、又刚被 sing-box 自己当本地端口用过时，要等约 1 分钟才听得上（沙箱里 49 秒），`apply` 只等 20 秒，会当成失败还原 |
| nftables | 出口网卡上来源是宿主机 gwout 地址、目的端口在列表里的 TCP，重定向到 7892；`input` 放行它。至多 256 个并发连接、每秒 500 个新建（突发 1000），超过的都回 RST，不丢弃：丢弃的话调用方要等超时 |
| 连接跟踪表 | 配方 4 从 16384 条加到 65536 条（哈希桶 16384 个），`TIME_WAIT` 从 120 秒减到 30 秒。原来的大小，每秒 450 个新建不到 20 秒就满，满了之后工作 VM 自己往外也连不上；新的大小下没有丢（07 第 2.35 节）。多占的内存不到 20 MiB |
| 关端口 | 改完规则还要重启一次 sing-box：已经连着的不看新规则，不重启就一直能用 |
| `claudam-gw status` | 开了服务端口时 `listeners` 加上 7892；`apply` 的「起来了」也要它由 sing-box 在听 |
| 底线（新加第 15 条） | 至多 8 个、不重复、在 1024 到 65535 之间、不是网关自己用的那几个；放行的来源只能是本机的 gwout 地址（按 `agent.yaml` 的机器号算，不信声明）；目标只能是这一组的工作 VM。`claudam-gw apply` 自己也校验一遍 |
| 网关模板 | 配方 4；agent 的结构修订号 7。已有的组要用就先重建网关（Q8） |

### 8.4 工作 VM

平台什么都不改，交付后照旧不进 VM（08 第 8.4 条）。服务要听 `0.0.0.0` 或 `10.210.0.2`，不能只听 `127.0.0.1`：网关是从 VM 外面连进来的。

### 8.5 管理界面

组详情加一块「服务」：开放的端口（加、删、两边的协议、备注），每个端口的网址（编号和端口另外分开写）、复制按钮、在网关上生效没有。开端口、改成收明文时弹确认框，写清后果（第 7.1、2.1 节）。「复制发给租户的内容」加上网址和第 9.2 节的几条。

### 8.6 部署器

| 做什么 | 说法 |
|---|---|
| 生成源站证书的私钥和签名请求 | 在负责人电脑上生成，私钥存进密钥目录；签名请求打印出来，贴到 Cloudflare 的网页上，把签好的证书存回密钥目录。装之前核：名字只有通配的那一个，和私钥配得上 |
| 生成回源客户端证书 | 生成一个 CA、签一张客户端证书，存进密钥目录，由负责人在 Cloudflare 的网页上传（区域级的那一块，只收末端证书，不能传 CA）；CA 的私钥签完就删 |
| 装到宿主机 | 把第 8.1 节的文件装到 `/etc/claudam-web/`，先用 `caddy validate` 核过再重启 `claudam-web`；核不过就不动。重启时管理界面断几秒 |
| 只读核对 | 域名本身解析到宿主机、证书是 Let's Encrypt 签的；`*` 解析到 Cloudflare；直连宿主机的 443、写服务的名字、不带客户端证书，被拒；没开放的名字回 404 带 `X-Claudam-Error`；`cf-cache-status` 不是 `HIT` |

## 9. 租户怎么用

### 9.1 例子

服务听 `0.0.0.0`，在终端断开后还在跑（`tmux`、`nohup`，或自己写一个 systemd 单元），**自己带认证**。

Meridian：密钥自己定，用足够长的随机数（比如 `openssl rand -hex 32`）。

```
# 工作 VM 里
MERIDIAN_HOST=0.0.0.0 MERIDIAN_API_KEY=<自己定的密钥> meridian
```

```
# 任何地方
export ANTHROPIC_BASE_URL=https://ab3xq93456.claudam.example
export ANTHROPIC_AUTH_TOKEN=<同一个密钥>
claude
```

别的服务：

```
# OpenAI 兼容的接口，VM 里听 8000；密钥是服务自己的
client = OpenAI(base_url="https://ab3xq98000.claudam.example/v1", api_key="<服务的密钥>")

# 收 webhook，VM 里听 9000：把网址直接填给对方，由服务自己验签
https://ab3xq99000.claudam.example/hooks/payment

# WebSocket，VM 里听 8080
websocat -H "Authorization: Bearer <服务的密钥>" wss://ab3xq98080.claudam.example/ws

# gRPC，VM 里听 50051，到 VM 的一段选 h2c
grpcurl -H "authorization: Bearer <服务的密钥>" ab3xq950051.claudam.example:443 list
```

### 9.2 发给租户的说明

| 写什么 | 性质 |
|---|---|
| **禁止在工作 VM 里跑隧道、内网穿透一类的程序**（cloudflared、ngrok、frp 等）。要从外面访问，请我们开端口 | 规定（Q18） |
| 开放的网址对整个互联网开放，平台不做认证。服务要自己带认证；Meridian 一定要设 `MERIDIAN_API_KEY` | 提醒 |
| 网址写 `https://` | 提醒 |
| 流量经 Cloudflare，在它那里解密 | 告知 |
| 很久才回的调用用流式（125 秒）；上传不超过 100 MB；长连接要会重连 | 告知 |
| 服务自己的登录 cookie 用 `__Host-` 开头，不要写到父域上 | 建议 |

Q18 只写在说明里：平台不检测、不拦截隧道，也不加别的限制。

## 10. 安全上变了什么

| 项 | 现在 | 之后 | 说法 |
|---|---|---|---|
| 工作 VM 里的服务 | 从外面连不到 | 开放的端口对整个互联网敞开 | **最大的变化。** 平台不认证（负责人定）；靠服务自己的认证，加上逐个开放、缺省不开（第 6、7 节）。VM 被攻破，影响限在这一组：它的邻居只有自己的网关 |
| 公网上的端口 | 22、8006、9443、443、接入点的那一段 | 第二步多一个 80 | 只收 Cloudflare 的地址段、服务的名字，别的断开（第 5.3 节） |
| 明文 | 没有 | 选了收明文的端口，整条路不加密 | 每个端口单独选，缺省不收 |
| 第三方解密 | — | Cloudflare 能看到服务网址上的全部明文 | 负责人已接受；告诉租户。管理端不经它 |
| Cloudflare 账号 | — | 控制整个域名的 DNS，包括管理界面 | 第 4.3 节 |
| 和管理界面同站 | 域名下没有别人的东西 | 租户的页面在子域名上 | 逐条看过，第 4.3 节 |
| 绕过 Cloudflare | — | 直连宿主机 443 写服务的名字 | 握手时就被拒 |
| Cloudflare 的缓存 | — | 服务认证后才给的内容可能被缓存 | 两道都关掉（第 5.1、8.1 节） |
| 宿主机上的新私钥 | — | 源站证书的私钥 | 泄露的后果只是能冒充源站骗 Cloudflare |
| 宿主机到网关 | 宿主机不连网关 | Caddy 从宿主机的 gwout 地址连网关的开放端口 | 网关只收这一个来源、只收开放的端口、只转到自己的工作 VM |
| claudam-control | 只服务管理界面和 agent | 每个租户请求问它一次，没有认证 | 只查内存里的表；客户端的头一个都不带过去；它停了服务网址都不通（Q7） |
| Caddy | 只有管理界面 | 管理界面和租户的流量 | 租户的流量大时可能拖慢管理界面；界面打不开时有应急入口 |
| `https` 上游不核证书 | — | 宿主机到 VM 这一段不核 VM 的证书 | 这一段在平台自己的网络里 |
| 带宽 | 工作 VM 的流量都经这一组的代理出去 | 经服务网址进出的流量用宿主机的公网带宽，不计也不限 | 挡它的只有每组 256 个并发连接（Q14） |

把订阅经公网网址给别人用，是否符合订阅的使用条款，平台判断不了，由负责人和租户自己把握。

## 11. 管理端（Q17）

保持现状：直连宿主机的 443，证书照旧 TLS-ALPN-01，登录照旧密码加一次性码（08 第 8.11 条）。变的只有 DNS 换到 Cloudflare 上，那一条记录不开代理。

| 理由 | 说法 |
|---|---|
| 界面上经过的东西 | 会话令牌、工作 VM 的 root 密码、租户的登录私钥。放到 Cloudflare 代理后面，这些都在它那里以明文经过 |
| 只有一个人用 | 不需要 CDN 来扛流量；扫描和撞库已经有登录限速 |
| 出事时要用得上 | 服务网址出问题时，正要靠管理界面排查 |
| 藏不住宿主机 | 22、8006、9443、接入点的端口都放不到 Cloudflare 的免费代理后面，宿主机的公网地址本来就公开 |

## 12. 先核的事

结论补进 07。编号沿用上一稿，去掉了平台认证的那几项。

**沙箱（不碰 Cloudflare）。** 2026-12-22 核过，数据在 07 第 2.35 节，不符的已经改进第 6、7.2、8.1、8.3 节：

| # | 要核的 | 结果 |
|---|---|---|
| V1 | Caddy 2.11.9：按请求头定上游；`header_up -*` 去掉全部客户端的头再加自己的；WebSocket 的请求经 `forward_auth` 不出错；非 2xx 的回答（308、404）原样回给客户端；按请求头分到三个 `reverse_proxy`；`handle_errors` 里分得清「问不到 claudam-control」和「连不上上游」；服务自己写的 `X-Claudam-*` 被去掉；`header >…` 盖掉服务自己写的同名头；通配站点用静态证书加 `client_auth`、管理界面站点自动申请证书，两者在同一个 443 上共存；`import` 的通配路径没有文件时照常启动 | 改了四处之后都对：`cloudflare_only` 的写法、421 被改成 502、claudam-control 的 5xx 漏给调用方、日志里的凭据 |
| V3 | WebSocket、SSE（Meridian 流式输出）、大的请求体，经 Caddy 和网关都正常 | 都正常 |
| V4 | sing-box 1.14.8 的 direct 入站听出口地址的任意端口、改写到工作 VM，排在私网拒绝之前；`claudam-gw status` 认得出这些监听 | 能用，但高位端口有占用的问题，改成一个 redirect 入站 |
| V5 | 宿主机连网关：源地址是宿主机的 gwout 地址；网关开了 PVE 防火墙时回包正常（连接跟踪分区，04 第 14.2 节那一类问题） | 都对（嵌套的 PVE 9.3.1） |
| V6 | Meridian 听 `0.0.0.0`、设了 `MERIDIAN_API_KEY`：不带密钥被拒，Claude Code 用 `ANTHROPIC_BASE_URL` 加 `ANTHROPIC_AUTH_TOKEN` 指向一个 HTTPS 网址能用；不带密钥能访问的路径有哪些 | 都对；不带密钥能到的路径见 07 第 2.23 节。登录过账号的 Meridian 没测，留给真机 |
| V8 | `claudam-web` 在几十个并发流式连接下的内存；每秒几百个小请求时 Caddy 和 claudam-control 的开销 | 开销小；空闲连接、新建速率、连接跟踪表的数值按实测改了，内存上限改成 1G |
| V10 | 上游三种协议：`h2c` 上跑 gRPC（一元、双向流、trailer）；`h2c` 端口上的 WebSocket；`https` 上游用自签证书；客户端 HTTP/2 对上游 HTTP/1.1 | 改了两处之后都通：`https` 上游的 `Host`、`h2c` 端口上的 WebSocket |
| V12 | 长时间的流：30 分钟的 SSE、几小时的 WebSocket，不被 Caddy、sing-box、网关的 nftables 和连接跟踪掐断 | WebSocket、一直有输出的流没断；安静超过 60 秒的流、上传、gRPC 会被 Caddy 的缺省时限掐断，加了 `timeouts` 之后都对。时长见 07 第 2.35 节 |
| V14 | 凭据原样到服务：`Authorization`、`Cookie`、`X-Api-Key`、预检请求；`X-Forwarded-For` 取自 `CF-Connecting-IP`、客户端伪造的被盖掉；`X-Forwarded-Proto` 对；平台的错误带 `X-Claudam-Error` | 都对 |
| V16 | 80：只收地址段里的来源和服务的名字，别的（域名本身、IP、别的名字）断开；`ws://`；只收 HTTPS 的端口回 308，路径和查询都在 | 改了 `cloudflare_only` 之后都对。例外：`Host` 是空的请求得到一个 400，不是断开 |

**Cloudflare 的边缘。** 隧道和代理表现不同（比较文档的 E4、E9），不能用 cloudflared 在电脑上代替，所以先按官方文档，能实测的放在真机那一轮用测试组核：

| # | 要核的 |
|---|---|
| C1 | 免费套餐：开代理的 `*` 记录能用；自带的通配证书盖住 `ab3xq93456.<域名>` |
| C2 | 「始终使用 HTTPS」对 `http://` 回 301；关掉之后 `http://` 回源到 80；HTTP/3 在边缘可用 |
| C3 | WebSocket 空闲多久被断；SSE 和其他流式响应不被攒起来 |
| C4 | gRPC 经 Cloudflare：一元、流式调用都通 |
| C5 | 125 秒：不流式的慢请求回 524；流式的不受影响。上传 100 MB 的上限 |
| C6 | 不缓存：取过的 `/x.png`、`/x.js` 再取时 `cf-cache-status` 不是 `HIT`；浏览器照服务的 `Cache-Control` 缓存 |
| C7 | 关掉防机器人和挑战之后，OpenAI、Anthropic 的 SDK、curl、grpcurl、websocat 都不被拦 |
| C8 | `CF-Connecting-IP` 是调用方的地址，客户端自己带的会被换掉 |
| C9 | 免费套餐能不能用区域级的、自己上传的客户端证书做认证源站拉取 |
| C10 | 源站证书能不能只填通配的一个名字 |
| C11 | 域名本身「仅 DNS」、`*` 开代理，两条并存时管理界面确实直连、证书照常续 |
| C12 | 认证源站拉取和 80 并存：打开之后，`http://` 的回源不受影响 |

**真机（新的一轮，由负责人发起，要等域名接入 Cloudflare）：** 先搬 DNS、核管理界面（第 5.5 节）；生成并装好证书；升级控制面和 agent；建新的网关模板，重建一组测试组的网关；开 3456；从外面用 Claude Code 经网址真的发一个请求，不带密钥被拒；C1 到 C12 能实测的在这个测试组上核；关掉端口，看网址回 404、网关不再听这个端口。再核 80 是经平台放行的，关「始终使用 HTTPS」，核明文的那几项。

## 13. 各文档改了什么

| 文档 | 哪里 |
|---|---|
| 08 | 第 5.20 条是总的一条；第 8.11 条补一句，主域名独占只指域名本身 |
| 01 | 第 1、3 节；第 6.8 节底线 15；第 7.6、11、16 节 |
| 02 | 第 2.1、3.1、4.1 节；新加第 4.4 节；第 5、7.3、7.4、9 节 |
| 03 | 第 3.2、3.2a、3.7、4.1、4.6 节；新加第 4.11 节；第 5 节 |
| 04 | 第 5.5 节；第 6.1 到 6.3、6.5 节；第 13 节第 31 到 34 项；第 15.3 节配方 4 |
| 05 | 第 2.3 节 `service_ports`（迁移 15）；第 2.6 节 |
| 06、10 | M13；10 第 5 节的真机窗口 R15、R16 |
| 07 | 第 2.23 节 Meridian 的认证；新加第 2.34 节 Cloudflare、第 2.35 节沙箱核对 |
| 09 | 第 9.3、12.2、13、13.1、13.4 节；新加第 15 节 |
| 11 | 第 4.1、4.4、5、6 节 |

`api/` 下的 OpenAPI 随代码改。

## 14. 先后

| 步 | 内容 | 碰不碰真机 |
|---|---|---|
| 1 | 沙箱里核 V 各项，结论补进 07，和这里不符的先改文档。做过了（2026-12-22） | 不碰 |
| 2 | 写代码：`claudam-gw` 和配方 4；agent 的规则、底线 15；控制面的内部接口、对外接口、迁移；Caddy 的站点；部署器；界面 | 不碰 |
| 3 | 域名接入 Cloudflare（第 5.5 节）。负责人说以后做，时间由负责人定；第 1、2 步不等它，第 4 步起要等 | 不碰宿主机，影响管理界面的域名 |
| 4 | 真机：装证书、升级、测试组，只用 443 | 碰，不动防火墙 |
| 5 | 真机：收明文，关「始终使用 HTTPS」 | 80 已经经平台放行的不碰；不是的走一次防火墙事务 |
| 6 | 要用的组重建网关、开端口 | 碰，每组断网约 2 分钟 |

## 15. 这一期不做的

- 平台一侧的任何认证：令牌、登录页、按来源 IP 限制、限制试错次数（Q12、Q13）。
- 任意 TCP（SSH、数据库）、从外面进来的 UDP（第 2.6 节）。
- Cloudflare 的 Tunnel、Access、Workers、Spectrum；控制面调 Cloudflare 的接口。
- 管理端放到 Cloudflare 代理后面（第 11 节）。
- 检测或拦截租户的隧道（Q18）。
- 流量统计和额度（01 第 1 节的「以后」）。
- 租户自己的域名。
- Meridian 做成开机自启的服务（08 第 5.17 条维持）。

## 16. 改掉的做法

| 上一稿 | 现在 | 为什么改 |
|---|---|---|
| 另注册一个域名给服务用 | 用管理界面的域名 | 负责人定（Q1）。隔离少了，后果和对策在第 4.3 节 |
| `<端口>-<编号>` | `<编号><端口>` | 负责人定（Q2） |
| `http://` 一律在边缘跳转，宿主机不开 80 | 每个端口可以选收明文，开 80 | 负责人定（Q11） |
| 平台令牌、几种带法、cookie、同源规则、按端口选认证方式 | 全部去掉 | 负责人定（Q12、Q13） |
| 租户跑隧道，不提供也不禁止 | 说明里禁止 | 负责人定（Q18） |

负责人问过「组名 + 域名 + 真实端口」（`https://ab3xq9.claudam.example:3456`）：Cloudflare 的代理只转少数几个固定的端口，任意端口过不去；不经 Cloudflare 时每多一个端口号就要改一次宿主机防火墙。没有选。
